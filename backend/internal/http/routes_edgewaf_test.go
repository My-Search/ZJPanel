package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"zjpanel/backend/internal/edgewaf"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/nginx"
	"zjpanel/backend/internal/pkg"
)

func TestEdgeWAFAPI(t *testing.T) {
	dir := t.TempDir()
	cfg := &pkg.Config{DataDir: dir, NginxPrefix: dir}
	m, err := edgewaf.New(cfg, nginx.New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	r := gin.New()
	s := &Server{EdgeWAF: m, Logmap: &logmap.Service{}}
	s.registerEdgeRoutes(r.Group("/edge"))
	(&Server{}).registerEdgeRoutes(r.Group("/unavailable"))
	request := func(method, path, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, want)
		}
		return w.Body.String()
	}
	var view edgewaf.View
	if err := json.Unmarshal([]byte(request("GET", "/edge/view", "", 200)), &view); err != nil || view.Config.Default != "off" || view.Active || view.Ready {
		t.Fatalf("initial view: %v", err)
	}
	config, err := json.Marshal(view.Config)
	if err != nil {
		t.Fatal(err)
	}
	request("GET", "/unavailable/health", "", 503)
	request("GET", "/edge/health", "", 200)
	request("GET", "/edge/report?days=2", "", 400)
	request("GET", "/edge/events?days=7&review=1", "", 200)
	request("GET", "/edge/versions/1", "", 400)
	request("PUT", "/edge/events/missing/review", `{"reason":"sample"}`, 400)
	request("POST", "/edge/preview", string(config), 200)
	request("POST", "/edge/preview", strings.Replace(string(config), `"routes":[]`, `"routes":null`, 1), 400)
	request("POST", "/edge/preview", string(config)+` {}`, 400)
	request("POST", "/edge/preview", strings.Repeat(" ", 1<<20)+string(config), 400)
	request("PUT", "/edge/policy", `{"config":`+string(config)+`}`, 400)
	request("PUT", "/edge/policy", `{"revision":0,"config":`+string(config)+`,"extra":true}`, 400)
	request("PUT", "/edge/policy", `{"revision":0,"config":`+string(config)+`}`, 503)
	if !strings.Contains(request("PUT", "/edge/policy", `{"revision":1,"config":`+string(config)+`}`, 409), "waf.edge.stale") {
		t.Fatal("conflict must be distinguishable from invalid configuration")
	}
}
