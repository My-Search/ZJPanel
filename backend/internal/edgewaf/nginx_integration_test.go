//go:build linux && waf_nginx

package edgewaf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/security"
)

// 由 scripts/test-waf.sh 在无外网的临时运行层执行。真实 upstream 计数，不能仅凭 4xx 推断拦截。
func TestNginxInline(t *testing.T) {
	dir := t.TempDir()
	cfg := &pkg.Config{DataDir: dir, NginxPrefix: dir, NginxBin: dir + "/nginx", WAFSocket: dir + "/worker.sock", AppDir: "/app"}
	var reached atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		if r.URL.Path == "/diagnostic" {
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Add("Set-Cookie", "theme=blue; Path=/")
			// 重复的响应头在 ngx.header 中是数组，审计不能因此中断响应。
			w.Header().Add("X-Content-Type-Options", "nosniff")
			w.Header().Add("X-Content-Type-Options", "nosniff")
			io.WriteString(w, "SQLSTATE[")
			w.(http.Flusher).Flush()
			io.WriteString(w, "12345]")
			return
		}
		if _, err := io.Copy(w, r.Body); err != nil {
			t.Error(err)
		}
	}))
	defer upstream.Close()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(cfg.NginxBin, "#!/bin/sh\nexec /app/waf/nginx -c "+dir+"/nginx.conf \"$@\"\n")
	write(dir+"/nginx.conf", fmt.Sprintf(`user root;
worker_processes 2;
pid %s/nginx.pid;
error_log %s/error.log notice;
events { worker_connections 512; }
http {
    access_log off;
    client_body_buffer_size 4k;
    client_body_temp_path %s/body;
    client_max_body_size 512m;
    include %s/conf.d/*.conf;
    include %s/sites-enabled/*.conf;
}
`, dir, dir, dir, dir, dir))
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		data, _ := os.ReadFile(dir + "/error.log")
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "[error]") || strings.Contains(line, "[emerg]") {
				t.Log(line)
			}
		}
	})
	// 站点配置可能在 server 或 location 内 include server.inc（线上存在嵌套在
	// location 的配置）。两条路径都必须能先完成 nginx -t 加载 edge-waf.inc。
	write(dir+"/zjp-security/server.inc", fmt.Sprintf("include %s/zjp-security/edge-*.inc;\n", dir))
	for _, site := range []string{"a.example.org", "b.example.org"} {
		conf := fmt.Sprintf(`server {
    listen 127.0.0.1:8080;
    listen 127.0.0.1:8081 http2;
    server_name %s;
    location / { proxy_pass %s; }
}
`, site, upstream.URL)
		if site == "b.example.org" {
			conf = fmt.Sprintf(`server {
    listen 127.0.0.1:8080;
    listen 127.0.0.1:8081 http2;
    server_name %s;
    location / {
        include %s/zjp-security/server.inc;
        proxy_pass %s;
    }
}
`, site, dir, upstream.URL)
		}
		write(dir+"/sites-enabled/"+site+".conf", conf)
	}
	if out, err := exec.Command(cfg.NginxBin).CombinedOutput(); err != nil {
		t.Fatalf("nginx: %v %s", err, out)
	}
	defer exec.Command(cfg.NginxBin, "-s", "quit").Run()
	ng := nginx.New(cfg)
	sec := security.New(cfg, nil, ng, nil, nil)
	defer sec.Close()
	global := security.Policy{Enabled: true, AutoBan: true, Status: 403, RealIPEnabled: true, RealIPHeader: "X-Real-IP", RealIPFrom: []string{"127.0.0.1"}}
	if err := sec.SetPolicy(global); err != nil {
		t.Fatal(err)
	}
	manager, err := New(cfg, ng)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { manager.Close() }()
	start := func() func() {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- Serve(ctx, dir, cfg.WAFSocket) }()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if _, err := command(cfg.WAFSocket, "health", time.Second); err == nil {
				break
			}
			if time.Now().After(deadline) {
				cancel()
				t.Fatal("worker did not start")
			}
		}
		return func() {
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		}
	}
	stop := start()
	defer func() { stop() }()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	send := func(site, path, body string, want int) {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req, err := http.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = site
		req.Header.Set("Accept", "text/html")
		req.Header.Set("X-Real-IP", "192.0.2.3")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		before := reached.Load()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		delta := reached.Load() - before
		if resp.StatusCode != want || (want == 200 && (delta != 1 || string(data) != body)) || (want != 200 && delta != 0) {
			t.Fatalf("%s %s %s: status=%d want=%d upstream=%d bytes=%d", site, method, path, resp.StatusCode, want, delta, len(data))
		}
	}
	const a, b = "a.example.org", "b.example.org"
	send(a, "/closed", "", 200)
	c := policy()
	liveStrict := c.Profiles["live"]
	liveStrict.BodyLimitMode, liveStrict.ParseMode = "block", "block"
	c.Profiles["live"] = liveStrict
	c.Routes = []Route{{a, "/mixed", "", "off"}, {a, "/mixed", "POST", "standard"}, {a, "/mixed/secure", "", "live"}}
	c.Rules = []Rule{{Name: "maintenance", Action: "deny", Prefix: "/closed"}, {Name: "verify", Action: "challenge", Prefix: "/verify"}}
	gateway := time.Now()
	id, err := manager.Publish(0, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("publish incl. warm + reload + probe: %s", time.Since(gateway))
	if _, err = manager.Publish(0, c); !errors.Is(err, ErrStale) {
		t.Fatal("stale version accepted", err)
	}
	if health, err := manager.Health(); err != nil || !health.Active || !health.Ready || health.Revision != id {
		t.Fatalf("unverified publication: %+v %v", health, err)
	}
	send(a, "/normal", "", 200)
	send(a, "/closed", "", 403)
	send(b, "/closed", "", 200)
	send(a, "/verify", "", 403)
	send(a, "/normal", `{"field":"`+strings.Repeat("a", 10000)+`"}`, 200)
	send(a, "/normal", `{"unfinished":`, 403)
	send(a, "/mixed", `{"unfinished":`, 200)
	send(a, "/mixed/secure", `{"unfinished":`, 403)
	send(a, "/large", strings.Repeat("a", 1048577), 413)
	awaitReport := func(checks, matches, blocked int64) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(30 * time.Millisecond) {
			report, err := manager.Report(a, 1)
			if err != nil {
				t.Fatal(err)
			}
			if report.Checks == checks && report.Matches == matches && report.Blocked == blocked && report.Unconfirmed == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("want %d checks, %d matches, %d confirmed: %+v", checks, matches, blocked, report)
			}
		}
	}
	awaitReport(8, 6, 5)
	// 回滚时检查的不是函数返回值，而是磁盘、运行版本和业务行为。
	broken := dir + "/conf.d/test-invalid.conf"
	write(broken, "not_a_directive;\n")
	if _, err = manager.Publish(id, Defaults()); !errors.Is(err, ErrDeploy) {
		t.Fatalf("expected nginx -t failure: %v", err)
	}
	if err = os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	// 再覆盖已重载、只差持久化提交时失败的路径。返回错误时旧 worker 必须已切回。
	if err := manager.db.Exec(`CREATE TRIGGER fail_publish BEFORE UPDATE OF published ON revisions BEGIN SELECT RAISE(ABORT, 'fixture'); END`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Publish(id, Defaults()); !errors.Is(err, ErrDeploy) || errors.Is(err, nginx.ErrRollback) {
		t.Fatalf("expected commit failure and successful rollback: %v", err)
	}
	if err := manager.db.Exec("DROP TRIGGER fail_publish").Error; err != nil {
		t.Fatal(err)
	}
	if live, _, err := manager.current(); err != nil || live != id || manager.running() != id {
		t.Fatal("failed to restore version", err)
	}
	send(a, "/closed", "", 403)
	manager.Close()
	send(a, "/closed", "", 403)
	manager, err = New(cfg, ng)
	if err != nil {
		t.Fatal(err)
	}
	// log_by_lua 通过定时器异步回执。先确认管理进程关闭期间的两次拒绝，再停判定进程。
	awaitReport(10, 8, 7)
	stop()
	stop = func() {}
	if health, err := manager.Health(); err != nil || health.Ready || health.Worker.Online {
		t.Fatalf("reported online without worker: %+v %v", health, err)
	}
	// TimeoutMode 默认 off：判定进程离线时不返回 503，站点请求继续放行。
	send(a, "/closed", "", 200)
	send(a, "/mixed", "", 200)
	send(a, "/mixed", `{"ok":true}`, 200)
	send(a, "/mixed/secure", "", 200)
	send(b, "/closed", "", 200)
	stop = start()
	send(a, "/closed", "", 403)
	// 使用同一环境交替请求关闭和已启用的站点，仅记录本次联测延迟，不冒充生产吞吐量。
	timings := map[string][]time.Duration{}
	for range 100 {
		for _, site := range []string{a, b} {
			begin := time.Now()
			send(site, "/normal", "", 200)
			timings[site] = append(timings[site], time.Since(begin))
		}
	}
	for _, site := range []string{a, b} {
		v := timings[site]
		sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
		t.Logf("%s n=%d p50=%s p95=%s p99=%s", site, len(v), v[49], v[94], v[98])
	}
	// 仅访问当前无网络容器内的固定假站点，4 个连接并发，检查正常请求不误杀、不漏计。
	seconds, err := strconv.Atoi(os.Getenv("WAF_SOAK_SECONDS"))
	if err != nil || seconds < 0 {
		seconds = 0
	}
	var before, after syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &before)
	baseline := reached.Load()
	started := time.Now()
	var wg sync.WaitGroup
	var total atomic.Int64
	for range 4 {
		wg.Go(func() {
			for i := 0; i < 64 || time.Since(started) < time.Duration(seconds)*time.Second; i++ {
				req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/normal", nil)
				req.Host = a
				req.Header.Set("Accept", "text/html")
				resp, err := client.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				_, err = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != 200 {
					t.Errorf("status=%d read=%v", resp.StatusCode, err)
					return
				}
				total.Add(1)
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(started)
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &after)
	cpu := time.Duration(after.Utime.Nano() + after.Stime.Nano() - before.Utime.Nano() - before.Stime.Nano())
	t.Logf("inline parallel=4 n=%d elapsed=%s req/s=%.1f test process CPU=%s peak RSS=%d KiB", total.Load(), elapsed, float64(total.Load())/elapsed.Seconds(), cpu, after.Maxrss)
	if reached.Load()-baseline != total.Load() {
		t.Fatal("normal requests lost or duplicated")
	}
	// 恢复后另有一次拒绝，串行的站点 a 基线请求和并发请求全部允许。
	awaitReport(11+int64(len(timings[a]))+total.Load(), 9, 8)
	// 模拟面板在候选版本重载之后、提交之前退出。恢复必须重新核验 Nginx 而不只是改数据库。
	interrupted := Revision{Data: []byte(`{}`)}
	if err := manager.db.Create(&interrupted).Error; err != nil {
		t.Fatal(err)
	}
	conf, inc, err := render(Defaults(), interrupted.ID, cfg.WAFSocket, cfg.AppDir)
	if err != nil {
		t.Fatal(err)
	}
	files := policyFiles(dir)
	if _, err := ng.ApplyConfigChange(files.paths(), func() error { return files.write(conf, inc) }, func() error {
		return nginx.Probe(cfg.WAFSocket + ".probe").Wait(uint64(interrupted.ID))
	}); err != nil {
		t.Fatal(err)
	}
	send(a, "/closed", "", 200)
	if err := manager.RecoverPending(); err != nil || manager.running() != id {
		t.Fatal("interrupted publish", err)
	}
	send(a, "/closed", "", 403)
	if _, err = manager.Publish(id, Defaults()); err != nil {
		t.Fatal(err)
	}
	send(a, "/closed", "", 200)
	out, err := sec.BanResults([]security.BanRequest{{IP: "192.0.2.3", Minutes: 1}})
	if err != nil || out["192.0.2.3"] != "applied" {
		t.Fatal(out, err)
	}
	send(a, "/normal", "", 403)
	if err = sec.UnblockIP("192.0.2.3"); err != nil {
		t.Fatal(err)
	}
	send(a, "/normal", "", 200)

	// 同一客户端的站点封禁不得扩散；清除也只能影响对应站点。
	global.SiteAutoBan = true
	if err = sec.SetPolicy(global); err != nil {
		t.Fatal(err)
	}
	if _, err = sec.BanResults([]security.BanRequest{{Site: a, IP: "192.0.2.3", Minutes: 1}}); err != nil {
		t.Fatal(err)
	}
	send(a, "/normal", "", 403)
	send(b, "/normal", "", 200)
	if err = sec.UnblockSiteIP(a, "192.0.2.3"); err != nil {
		t.Fatal(err)
	}
	extended := policy()
	live := extended.Profiles["live"]
	live.Inspection, live.MaxConcurrent, live.MaxPerIP, live.TimeoutMode = "block", 4, 2, "block"
	live.BodyLimitMode = "block"
	live.ResponseHeaders, live.ResponseKB, live.ResponseMIME = true, 2, []string{"text/plain"}
	live.ParseMode = "block"
	extended.Packs = []RulePack{{Name: "browser", Version: 1, Rules: []Rule{{Name: "verify", Action: "captcha", Prefix: "/human"}}}}
	extended.Profiles["live"] = live
	previous, _, err := manager.current()
	if err != nil {
		t.Fatal(err)
	}
	extendedID, err := manager.Publish(previous, extended)
	if err != nil {
		t.Fatal(err)
	}
	pack, err := manager.Pack("browser", 1)
	if err != nil || len(pack.Rules) != 1 || pack.Rules[0].Action != "captcha" {
		t.Fatal("missing published pack", err)
	}
	pack.Rules[0].Action = "log"
	conflicting := extended
	conflicting.Packs = []RulePack{pack}
	if _, err := manager.Publish(extendedID, conflicting); !errors.Is(err, ErrPackVersion) || manager.running() != extendedID {
		t.Fatal("changed content under an existing pack version", err)
	}
	send(a, "/normal", `{"message":"order 42"}`, 200)
	send(a, "/normal", `{"q":"1' OR 1=1--"}`, 403)
	send(b, "/normal", `{"q":"1' OR 1=1--"}`, 200)
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	h2 := &http.Client{Transport: &http.Transport{Protocols: protocols}, Timeout: 5 * time.Second}
	defer h2.CloseIdleConnections()
	for _, tt := range []struct {
		site, method, body string
		declared           bool
		status             int
	}{
		{a, "GET", "", false, 200},
		{a, "POST", "", false, 200}, // 空 DATA 结束的未知长度流
		{a, "POST", `{"message":"order 42"}`, false, 200},
		{a, "POST", `{"message":"` + strings.Repeat("x", 10000) + `"}`, false, 200},
		{a, "POST", `{"q":"1' OR 1=1--"}`, false, 403},
		{a, "POST", `{"message":"` + strings.Repeat("x", 10000) + `","q":"1' OR 1=1--"}`, false, 403},
		{a, "POST", `{"message":"declared length"}`, true, 200},
		{a, "POST", strings.Repeat("x", 1048577), false, 413},
		{b, "POST", `{"q":"1' OR 1=1--"}`, false, 200},
	} {
		var body io.Reader
		if tt.method == http.MethodPost {
			body = io.NopCloser(strings.NewReader(tt.body))
		}
		req, err := http.NewRequest(tt.method, "http://127.0.0.1:8081/normal", body)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tt.site
		if body != nil {
			req.ContentLength = -1
			if tt.declared {
				req.ContentLength = int64(len(tt.body))
			}
			req.Header.Set("Content-Type", "application/json")
		}
		before := reached.Load()
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		delta := reached.Load() - before
		if err != nil || resp.ProtoMajor != 2 || resp.StatusCode != tt.status || tt.status == 200 && (delta != 1 || string(data) != tt.body) || tt.status != 200 && delta != 0 {
			t.Fatalf("H2 %s %s size=%d declared=%t status=%d want=%d upstream=%d bytes=%d err=%v", tt.site, tt.method, len(tt.body), tt.declared, resp.StatusCode, tt.status, delta, len(data), err)
		}
	}
	coverage, err := manager.Coverage()
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(coverage.Sites, func(s SiteCoverage) bool { return s.Domain == a })
	// 两条空流、五条完整检查、一条超过检查上限。关闭站点的请求不进入判定器。
	if idx < 0 || coverage.Sites[idx].HTTP2 != 8 || coverage.Sites[idx].HTTP2Inspected != 5 || coverage.Sites[idx].Skipped != 1 {
		t.Fatalf("H2 coverage: %+v", coverage.Sites)
	}
	for _, path := range []string{"/diagnostic", "/human"} {
		req, _ := http.NewRequest("GET", "http://127.0.0.1:8080"+path, nil)
		req.Host = a
		req.Header.Set("Accept", "text/html")
		before := reached.Load()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if path == "/human" {
			if resp.StatusCode != 403 || resp.Header.Get("X-Zjp-Mitigated") != "captcha" || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") ||
				reached.Load() != before || !strings.Contains(string(data), "data:image/png;base64,") || !strings.Contains(string(data), "ZJPanel") ||
				strings.Contains(string(data), `rel="icon"`) {
				t.Fatalf("captcha: status=%d headers=%v bytes=%d", resp.StatusCode, resp.Header, len(data))
			}
		} else if resp.StatusCode != 200 || reached.Load() != before+1 || string(data) != "SQLSTATE[12345]" || resp.Header.Get("Set-Cookie") != "theme=blue; Path=/" || !slices.Equal(resp.Header.Values("X-Content-Type-Options"), []string{"nosniff", "nosniff"}) {
			t.Fatal("response changed")
		}
	}
	req, _ := http.NewRequest("GET", "http://127.0.0.1:8080/human", nil)
	req.Host = a
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 || !strings.Contains(string(data), `<html lang="en">`) || !strings.Contains(string(data), "Verify you are human") || strings.Contains(string(data), `rel="icon"`) {
		t.Fatalf("captcha language negotiation: status=%d lang-en=%t", resp.StatusCode, strings.Contains(string(data), `<html lang="en">`))
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		var events []Event
		if err := manager.db.Where("path IN ?", []string{"/diagnostic", "/human"}).Find(&events).Error; err != nil {
			t.Fatal(err)
		}
		var scanned, verified bool
		for _, ev := range events {
			raw, _ := json.Marshal(ev)
			if strings.Contains(string(raw), "SQLSTATE") || strings.Contains(string(raw), "theme=blue") {
				t.Fatal("response data persisted")
			}
			scanned = scanned || ev.Phase == "response" && ev.RequestID != "" && slices.Contains(ev.Signals, "database_error") && slices.Contains(ev.Signals, "cookie_http_only") && !slices.Contains(ev.Signals, "nosniff")
			verified = verified || ev.Pack == "browser" && ev.PackVersion == 1 && ev.Action == "captcha" && ev.Outcome == "blocked"
		}
		if scanned && verified {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("response=%t captcha receipt=%t", scanned, verified)
		}
	}
	if files, err := os.ReadDir(dir + "/body"); err != nil || len(files) != 0 {
		t.Fatalf("request body temp files left after completion: %d err=%v", len(files), err)
	}
	// 启用/关闭各 50 次（共 100 次真实发布重载），逐次核对生效行为并记录发布耗时分布。
	publishTiming := make([]time.Duration, 0, 100)
	lastID := extendedID
	for range 50 {
		for _, enabled := range []bool{true, false} {
			cfg := extended
			cfg.Sites = maps.Clone(extended.Sites)
			if enabled {
				cfg.Sites[b] = "live"
			} else {
				delete(cfg.Sites, b)
			}
			begin := time.Now()
			next, err := manager.Publish(lastID, cfg)
			if err != nil {
				t.Fatal(err)
			}
			publishTiming = append(publishTiming, time.Since(begin))
			lastID = next
			want := 200
			if enabled {
				want = 403
			}
			send(b, "/normal?q=1%27+OR+1%3D1--", "", want)
		}
	}
	sort.Slice(publishTiming, func(i, j int) bool { return publishTiming[i] < publishTiming[j] })
	t.Logf("publish toggles n=%d p50=%s p95=%s p99=%s", len(publishTiming), publishTiming[49], publishTiming[94], publishTiming[98])
	// 站点 b 只在 location 内 include server.inc；启用后无长度 HTTP/2 正文也必须
	// 由该 location 的 zjp_waf_preread 缓冲并交给 Lua 检查。
	liveB := extended
	liveB.Sites = maps.Clone(extended.Sites)
	liveB.Sites[b] = "live"
	lastID, err = manager.Publish(lastID, liveB)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		body string
		want int
	}{{`{"message":"order 42"}`, 200}, {`{"q":"1' OR 1=1--"}`, 403}} {
		req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:8081/normal", io.NopCloser(strings.NewReader(tt.body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = b
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/json")
		before := reached.Load()
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		delta := reached.Load() - before
		if err != nil || resp.ProtoMajor != 2 || resp.StatusCode != tt.want ||
			(tt.want == 200 && (delta != 1 || string(data) != tt.body)) || (tt.want != 200 && delta != 0) {
			t.Fatalf("location H2 POST size=%d status=%d want=%d upstream=%d bytes=%d err=%v", len(tt.body), resp.StatusCode, tt.want, delta, len(data), err)
		}
	}
	if health, err := manager.Health(); err != nil || !health.Ready || health.Revision != lastID {
		t.Fatalf("location health: %+v %v", health, err)
	}
	// CC 超限的交互验证对任何请求类型返回 403 验证页与明确响应头；验证通过前持续要求验证。
	cc := liveB
	cc.Profiles = maps.Clone(liveB.Profiles)
	liveCC := cc.Profiles["live"]
	liveCC.Rate, liveCC.Burst, liveCC.OnLimit = 1, 0, "challenge"
	cc.Profiles["live"] = liveCC
	lastID, err = manager.Publish(lastID, cc)
	if err != nil {
		t.Fatal(err)
	}
	ccGet := func(path, accept string, headers map[string]string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = a
		req.Header.Set("Accept", accept)
		req.Header.Set("X-Real-IP", "192.0.2.3")
		req.Header.Set("User-Agent", "ZJPanelChallengeTest/1.0")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(data)
	}
	if resp, _ := ccGet("/normal", "text/html", nil); resp.StatusCode != 200 {
		t.Fatalf("CC first request: %d", resp.StatusCode)
	}
	resp, body := ccGet("/normal?over=1", "application/json", nil)
	if resp.StatusCode != 403 || resp.Header.Get("X-Zjp-Mitigated") != "challenge" ||
		!strings.Contains(resp.Header.Get("Content-Type"), "text/html") || !strings.Contains(body, "ZJPanel") || !strings.Contains(body, "<svg") ||
		strings.Contains(body, `rel="icon"`) {
		t.Fatalf("CC over-limit page: status=%d headers=%v bytes=%d", resp.StatusCode, resp.Header, len(body))
	}
	const marker = "var token = '"
	startPos := strings.Index(body, marker)
	if startPos < 0 {
		t.Fatal("challenge token missing from page")
	}
	rest := body[startPos+len(marker):]
	tokenEnd := strings.IndexByte(rest, '\'')
	if tokenEnd <= 0 {
		t.Fatal("challenge token truncated")
	}
	token := rest[:tokenEnd]
	// 等待令牌桶恢复后仍必须持续要求验证，证明待验证状态已生效。
	time.Sleep(1100 * time.Millisecond)
	if resp, body := ccGet("/normal", "application/json", nil); resp.StatusCode != 403 || resp.Header.Get("X-Zjp-Mitigated") != "challenge" || !strings.Contains(body, "ZJPanel") {
		t.Fatalf("pending challenge lost: status=%d headers=%v", resp.StatusCode, resp.Header)
	}
	var valid string
	for nonce := uint64(0); nonce < 1<<24; nonce++ {
		value := token + ":" + strconv.FormatUint(nonce, 10)
		if fnv1a32(value)&(1<<challengeBits-1) == 0 {
			valid = value
			break
		}
	}
	resp, _ = ccGet("/normal", "text/html", map[string]string{"X-Zjp-Challenge": valid})
	if resp.StatusCode != 204 {
		t.Fatalf("challenge solve: status=%d", resp.StatusCode)
	}
	cookie := strings.SplitN(resp.Header.Get("Set-Cookie"), ";", 2)[0]
	if !strings.HasPrefix(cookie, "zjp_verified=") {
		t.Fatalf("challenge cookie missing: %q", resp.Header.Get("Set-Cookie"))
	}
	if resp, _ := ccGet("/normal", "text/html", map[string]string{"Cookie": cookie}); resp.StatusCode != 200 {
		t.Fatalf("verified request rejected: %d", resp.StatusCode)
	}
	if _, err := manager.Publish(lastID, Defaults()); err != nil {
		t.Fatal(err)
	}
	stop()
	stop = func() {}
	send(a, "/normal", "", 200)
}
