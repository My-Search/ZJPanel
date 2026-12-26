package cloudflare

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// fakeCF 起一个最小的 Cloudflare API 替身：按 method+path 返回预置响应。
// 只覆盖插件实际调用的接口，便于在无网络、无真实凭证的情况下验证请求构造与解析。
type fakeCF struct {
	t        *testing.T
	routes   map[string]string // "GET /zones" → JSON 响应体
	status   map[string]int    // "GET /zones" → HTTP 状态码（缺省 200）
	lastBody map[string][]byte // "POST /zones/z1/dns_records" → 请求体
	lastAuth string
}

func newFakeCF(t *testing.T) (*fakeCF, func()) {
	f := &fakeCF{t: t, routes: map[string]string{}, status: map[string]int{}, lastBody: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		f.lastAuth = r.Header.Get("Authorization")
		if r.Body != nil {
			var buf [1 << 16]byte
			n, _ := r.Body.Read(buf[:])
			f.lastBody[key] = buf[:n]
		}
		body, ok := f.routes[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":7003,"message":"no route"}]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if code, ok := f.status[key]; ok {
			w.WriteHeader(code)
		}
		_, _ = w.Write([]byte(body))
	}))
	old := apiBase
	apiBase = srv.URL
	return f, func() {
		apiBase = old
		srv.Close()
	}
}

func newTestPlugin() *Plugin {
	p := New().(*Plugin)
	p.token = "test-token"
	return p
}

func TestZoneListAndCache(t *testing.T) {
	f, done := newFakeCF(t)
	defer done()
	f.routes["GET /zones"] = `{"success":true,"result":[
		{"id":"z1","name":"example.com","status":"active","plan":{"name":"Free"},
		 "account":{"id":"a1","name":"主账号"},"name_servers":["ns1.example.net"]},
		{"id":"z2","name":"demo.org","status":"pending","paused":true,"plan":{"name":"Pro"},
		 "account":{"id":"a1","name":"主账号"}}
	],"result_info":{"page":1,"total_pages":1,"total":2}}`

	p := newTestPlugin()
	zones, err := p.fetchZones("")
	if err != nil {
		t.Fatalf("fetchZones: %v", err)
	}
	if len(zones) != 2 || zones[0].Name != "example.com" || !zones[1].Paused {
		t.Fatalf("解析域名列表不符合预期: %+v", zones)
	}
	if zones[0].AccountName != "主账号" || zones[0].Plan != "Free" {
		t.Fatalf("账号/套餐解析错误: %+v", zones[0])
	}
	// 第二次应命中缓存（把替身路由删掉，若仍发请求会报 no route）
	delete(f.routes, "GET /zones")
	if _, err := p.fetchZones(""); err != nil {
		t.Fatalf("缓存未命中，重复请求了 Cloudflare: %v", err)
	}
}

func TestCreateDNSRecordSendsNormalizedName(t *testing.T) {
	f, done := newFakeCF(t)
	defer done()
	f.routes["GET /zones"] = `{"success":true,"result":[{"id":"z1","name":"example.com","status":"active"}],"result_info":{"page":1,"total_pages":1}}`
	f.routes["POST /zones/z1/dns_records"] = `{"success":true,"result":{
		"id":"r1","type":"A","name":"www.example.com","content":"203.0.113.10",
		"ttl":1,"proxied":true,"proxiable":true,"created_on":"2026-01-01T00:00:00Z"}}`

	p := newTestPlugin()
	// 预热域名缓存，供 resolveZoneID / normalizeRecordName 使用
	if _, err := p.fetchZones(""); err != nil {
		t.Fatal(err)
	}
	zoneID, err := p.resolveZoneID("example.com")
	if err != nil || zoneID != "z1" {
		t.Fatalf("resolveZoneID = %q, %v", zoneID, err)
	}

	name := "www"
	typ := "A"
	content := "203.0.113.10"
	ttl := 1
	proxied := true
	d := dnsPayload{Type: &typ, Name: &name, Content: &content, TTL: &ttl, Proxied: &proxied}
	if err := validateDNS(d, true); err != nil {
		t.Fatalf("validateDNS: %v", err)
	}
	body := d.body()
	body["type"] = strings.ToUpper(*d.Type)
	body["name"] = normalizeRecordName(*d.Name, p.zoneName(zoneID))

	if _, _, err := p.do("POST", "/zones/z1/dns_records", nil, body); err != nil {
		t.Fatalf("创建记录失败: %v", err)
	}

	var sent map[string]any
	if err := json.Unmarshal(f.lastBody["POST /zones/z1/dns_records"], &sent); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if sent["name"] != "www.example.com" {
		t.Fatalf("相对名未补全为 FQDN: %v", sent["name"])
	}
	if sent["proxied"] != true || sent["ttl"] != float64(1) {
		t.Fatalf("代理/TTL 未按预期发送: %+v", sent)
	}
	if f.lastAuth != "Bearer test-token" {
		t.Fatalf("Authorization 头错误: %q", f.lastAuth)
	}
}

func TestValidateDNS(t *testing.T) {
	s := func(v string) *string { return &v }
	i := func(v int) *int { return &v }
	b := func(v bool) *bool { return &v }

	cases := []struct {
		name    string
		d       dnsPayload
		create  bool
		wantErr bool
	}{
		{"新建缺类型", dnsPayload{Name: s("www"), Content: s("1.1.1.1")}, true, true},
		{"新建缺内容", dnsPayload{Type: s("A"), Name: s("www")}, true, true},
		{"非法类型", dnsPayload{Type: s("FOO"), Name: s("www"), Content: s("1.1.1.1")}, true, true},
		{"TXT 开代理", dnsPayload{Type: s("TXT"), Name: s("@"), Content: s("hi"), Proxied: b(true)}, true, true},
		{"TTL 越界", dnsPayload{Type: s("A"), Name: s("www"), Content: s("1.1.1.1"), TTL: i(30)}, true, true},
		{"合法 A", dnsPayload{Type: s("a"), Name: s("www"), Content: s("1.1.1.1"), TTL: i(1), Proxied: b(true)}, true, false},
		{"更新仅改代理", dnsPayload{Proxied: b(false)}, false, false},
		{"更新空载荷允许", dnsPayload{}, false, false},
	}
	for _, c := range cases {
		err := validateDNS(c.d, c.create)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: wantErr=%v, got %v", c.name, c.wantErr, err)
		}
	}
}

func TestNormalizeRecordName(t *testing.T) {
	cases := map[string]string{
		"@":                    "example.com",
		"www":                  "www.example.com",
		"www.example.com":      "www.example.com",
		"example.com":          "example.com",
		"mail.sub.example.com": "mail.sub.example.com",
	}
	for in, want := range cases {
		if got := normalizeRecordName(in, "example.com"); got != want {
			t.Errorf("normalizeRecordName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestZoneFromPath(t *testing.T) {
	mk := func(p string) *http.Request {
		r := httptest.NewRequest("GET", "http://panel/api/plugin/cloudflare"+p, nil)
		r.Header.Set("X-Plugin-Path", p)
		return r
	}
	z, rec := zoneFromPath(mk("/zones/z1/dns_records"))
	if z != "z1" || rec != "" {
		t.Fatalf("列表路径解析错误: zone=%q record=%q", z, rec)
	}
	z, rec = zoneFromPath(mk("/zones/z1/dns_records/r9"))
	if z != "z1" || rec != "r9" {
		t.Fatalf("单记录路径解析错误: zone=%q record=%q", z, rec)
	}
}

func TestPayloadFromArgsSkipsAbsentFields(t *testing.T) {
	d := payloadFromArgs(map[string]any{"content": "1.1.1.1", "ttl": float64(300)})
	if d.Type != nil || d.Name != nil || d.Proxied != nil {
		t.Fatalf("未提供的字段不应出现在 payload: %+v", d)
	}
	if d.Content == nil || *d.Content != "1.1.1.1" || d.TTL == nil || *d.TTL != 300 {
		t.Fatalf("已提供字段解析错误: %+v", d)
	}
}

func TestCfErrorMessagePropagation(t *testing.T) {
	f, done := newFakeCF(t)
	defer done()
	f.routes["GET /zones/bad/dns_records"] = `{"success":false,"errors":[{"code":7003,"message":"Could not route to /zones/bad"}]}`
	f.status["GET /zones/bad/dns_records"] = http.StatusNotFound

	p := newTestPlugin()
	_, _, err := p.do("GET", "/zones/bad/dns_records", url.Values{}, nil)
	if err == nil {
		t.Fatal("应返回 Cloudflare 错误")
	}
	ce, ok := err.(*cfError)
	if !ok {
		t.Fatalf("错误类型应为 *cfError, got %T", err)
	}
	if ce.status != http.StatusNotFound || !strings.Contains(ce.msg, "7003") {
		t.Fatalf("错误信息未透传: status=%d msg=%q", ce.status, ce.msg)
	}
}

func TestZoneNameResolvesOnColdCache(t *testing.T) {
	f, done := newFakeCF(t)
	defer done()
	// 未预热域名列表缓存：zoneName 应自行按 ID 查询，而不是返回空串。
	f.routes["GET /zones/z1"] = `{"success":true,"result":{"id":"z1","name":"example.com","status":"active"}}`

	p := newTestPlugin()
	if got := p.zoneName("z1"); got != "example.com" {
		t.Fatalf("冷缓存下 zoneName = %q, want example.com", got)
	}
	// 接口不可用时返回空串，不应 panic 或阻断
	if got := p.zoneName("missing"); got != "" {
		t.Fatalf("查询失败时应返回空串, got %q", got)
	}
}

func TestInheritedMCPDef(t *testing.T) {
	p := newTestPlugin()
	p.officialMCP = true

	def, ok := p.inheritedMCPDef()
	if !ok {
		t.Fatal("有 API Token 且开关开启时应声明官方 MCP")
	}
	if def.ID != "official" || def.Transport != "http" || def.AuthMode != "bearer" || def.URL != officialMCPURL {
		t.Fatalf("官方 MCP 声明字段不符: %+v", def)
	}
	if def.Token != "test-token" {
		t.Fatalf("留空 official_mcp_token 应复用 api_token，实际 %q", def.Token)
	}
	gotReadOnly := map[string]bool{}
	for _, name := range def.ReadOnlyTools {
		gotReadOnly[name] = true
	}
	for _, want := range []string{"search", "docs", "whoami", "dns_records", "d1_studio", "workers_diagram"} {
		if !gotReadOnly[want] {
			t.Fatalf("只读清单缺少 %q: %+v", want, def.ReadOnlyTools)
		}
	}
	if len(def.ReadOnlyTools) != 6 || def.MaxTools != 100 {
		t.Fatalf("只读清单/工具上限不符: %+v", def)
	}

	p.officialMCPToken = "mcp-token"
	p.officialMCPURL = "https://example.com/mcp"
	def, _ = p.inheritedMCPDef()
	if def.Token != "mcp-token" || def.URL != "https://example.com/mcp" {
		t.Fatalf("专用 Token/端点未生效: %+v", def)
	}

	p.officialMCP = false
	if _, ok := p.inheritedMCPDef(); ok {
		t.Fatal("开关关闭时不应声明官方 MCP")
	}

	p.officialMCP = true
	p.token = ""
	p.officialMCPToken = ""
	if _, ok := p.inheritedMCPDef(); ok {
		t.Fatal("无任何 API Token 时不应声明官方 MCP")
	}
}

func TestOfficialMCPSettingDefaults(t *testing.T) {
	meta := New().Meta()
	var found bool
	for _, sd := range meta.Settings {
		if sd.Key != "official_mcp" {
			continue
		}
		found = true
		if sd.Type != "switch" || sd.Default != "true" {
			t.Fatalf("official_mcp 应默认开启: %+v", sd)
		}
	}
	if !found {
		t.Fatal("缺少 official_mcp 设置项")
	}
}
