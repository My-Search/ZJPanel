package plugin

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkerIOAndHTTPContract(t *testing.T) {
	const source = `package main
import (
    "net/http"
    sdk "zjpanel/backend/sdk/plugin"
)
type P struct{}
func New() sdk.Plugin {return &P{}}
func (p *P) Meta() sdk.Meta {return sdk.Meta{ID:"sample", Version:"1.0.0"}}
func (p *P) OnShutdown() {}
func (p *P) OnInit(c sdk.Context) error {
  c.RegisterRoute("GET", "/check", func(w http.ResponseWriter,r *http.Request) {
    if r.Header.Get("Cookie")!="" || r.Header.Get("Authorization")!="" {w.WriteHeader(403); return}
    if err:=sdk.WriteFile(c,"../outside",[]byte("no"));err==nil {w.WriteHeader(400);return}
    if err:=sdk.WriteFile(c,"dir/message",[]byte("ok"));err!=nil {w.WriteHeader(403);return}
    data,err:=sdk.ReadFile(c,"dir/message")
    if err!=nil {w.WriteHeader(500);return}
    w.Header().Set("Set-Cookie","example=1")
    w.Header().Set("Content-Type","text/html")
    w.Write(data)
  })
  return nil
}`
	for _, tc := range []struct {
		permissions string
		status      int
	}{{"http.route", 403}, {"http.route,fs.private", 200}} {
		t.Run(tc.permissions, func(t *testing.T) {
			m, _ := newBadgeTestManager(t)
			defer m.StopAll()
			data := pluginZip(t, "id: sample\nname: Sample\nversion: 1.0.0\npermissions: ["+tc.permissions+"]\n", source)
			installApproved(t, m, data)
			if err := m.Enable("sample"); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/plugin/sample/check", nil)
			req.Header.Set("Cookie", "example=1")
			req.Header.Set("Authorization", "fixture")
			resp := httptest.NewRecorder()
			m.DispatchRoute(resp, req, "sample", "/check")
			if resp.Code != tc.status {
				t.Fatalf("HTTP %d want %d", resp.Code, tc.status)
			}
			if tc.status == 200 && (resp.Body.String() != "ok" || resp.Header().Get("Set-Cookie") != "" || resp.Header().Get("Content-Type") != "text/plain; charset=utf-8") {
				t.Fatal("受控文件读写或响应头过滤不符")
			}
		})
	}
}

func TestInvalidManifestRules(t *testing.T) {
	for _, rule := range []string{
		"apiVersion: 2", "dependencies: {other: '=>1.0.0'}", "permissions: [unknown]",
		"permissions: [ui]\nmenu: [{path: /}, {path: /}]", "menu: [{path: /}]",
		"settings: [{key: a, type: text}, {key: b, type: text}]\nrenameSettings: {a: old, b: old}",
	} {
		data := pluginZip(t, "id: sample\nname: Sample\nversion: 1.0.0\n"+rule+"\n", "package main")
		if _, err := Inspect(data); err == nil {
			t.Errorf("accepted: %s", rule)
		}
	}
}
