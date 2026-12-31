package plugin

import (
	"bytes"
	_ "embed"
	"net/http"
	"path"
	"slices"
	"strings"
)

//go:embed ui.js
var uiSDK []byte

// 仅约束来自页面桥接的请求，普通插件 API 客户端仍按原来的登录态访问。
func (rt *runtime) acceptsPage(w http.ResponseWriter, instance string) bool {
	if instance != "" && instance != rt.instance {
		w.WriteHeader(http.StatusConflict)
		return false
	}
	return true
}

// 即使用户直接打开页面也必须使用不透明来源；只支持离线单页包，不把外部 JS 当作面板同源脚本提供。
func (m *Manager) serveExternal(w http.ResponseWriter, r *http.Request, id, sub string) {
	rt := m.current(id)
	if rt == nil || rt.bundle == nil || !rt.active.Load() || !slices.Contains(rt.manifest.Permissions, "ui") {
		http.NotFound(w, r)
		return
	}
	if !rt.acceptsPage(w, r.URL.Query().Get("_instance")) {
		return
	}
	page := strings.TrimPrefix(path.Clean("/"+sub), "/")
	data := rt.bundle.assets[page]
	if !strings.HasSuffix(page, ".html") || data == nil {
		data = rt.bundle.assets["index.html"]
	}
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><script>"))
	_, _ = w.Write(uiSDK)
	_, _ = w.Write([]byte("</script>"))
	_, _ = w.Write(bytes.TrimPrefix(data, []byte("<!doctype html>")))
}
