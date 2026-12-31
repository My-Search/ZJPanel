package sitecheck

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"zjpanel/backend/internal/model"
)

func TestFirewallSiteCheckUsesNewConnection(t *testing.T) {
	var conns atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("healthy"))
	}))
	server.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	s := New(nil, nil, nil)
	site := model.Site{ID: 1, Domain: "app.example"}
	cfg := model.SiteCheckConfig{TargetURL: server.URL, ExpectedText: "healthy"}
	for i, run := range []func(model.Site, model.SiteCheckConfig) Result{s.Test, s.TestFresh, s.TestFresh, s.Test} {
		if got := run(site, cfg); got.Status != StatusOnline {
			t.Fatalf("探测 %d 失败: %+v", i, got)
		}
	}
	if conns.Load() != 3 {
		t.Fatalf("常规探测应复用连接，两次防火墙核验必须分别新建连接，实际 %d", conns.Load())
	}
	cfg.ExpectedText = "different"
	if s.TestFresh(site, cfg).Status != StatusOffline {
		t.Fatal("必须复用保存的正文判断，不能只判断 HTTP 200")
	}
}
