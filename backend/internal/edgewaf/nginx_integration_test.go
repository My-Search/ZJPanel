//go:build linux && waf_nginx

package edgewaf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
    client_max_body_size 512m;
    include %s/conf.d/*.conf;
    include %s/sites-enabled/*.conf;
}
`, dir, dir, dir, dir))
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
	for _, site := range []string{"a.example.org", "b.example.org"} {
		write(dir+"/sites-enabled/"+site+".conf", fmt.Sprintf(`server {
    listen 127.0.0.1:8080;
    server_name %s;
    location / { proxy_pass %s; }
}
`, site, upstream.URL))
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
	send(a, "/verify", "", 429)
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
	send(a, "/closed", "", 503)
	send(a, "/mixed", "", 200)
	send(a, "/mixed", `{"ok":true}`, 200)
	send(a, "/mixed/secure", "", 503)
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
}
