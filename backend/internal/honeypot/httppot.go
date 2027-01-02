package honeypot

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"zjpanel/backend/internal/agentproto"
)

const fakeLoginHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>Site Admin · Sign in</title>
<style>body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#111827;font:14px/1.5 system-ui,Segoe UI,Arial}
.b{width:340px;background:#fff;border-radius:10px;padding:28px;box-shadow:0 20px 60px rgba(0,0,0,.45);color:#111827}
h1{margin:0 0 4px;font-size:18px}p.s{margin:0 0 18px;color:#6b7280;font-size:12px}
label{display:block;font-size:12px;color:#374151;margin:10px 0 4px}
input{width:100%;box-sizing:border-box;padding:9px 10px;border:1px solid #d1d5db;border-radius:6px;font-size:14px}
button{width:100%;margin-top:16px;padding:10px;border:0;border-radius:6px;background:#2563eb;color:#fff;font-weight:600;cursor:pointer}
.err{margin-top:10px;color:#b91c1c;font-size:12px}</style></head><body>
<form class="b" method="post" action="wp-login.php">
<h1>Site Admin</h1><p class="s">Sign in to manage your site</p>
<label>Username or Email Address</label><input name="log" autocomplete="username" value="">
<label>Password</label><input name="pwd" type="password" autocomplete="current-password">
<button type="submit">Log In</button>` + `
</form></body></html>`

const fakeEnvBody = `APP_NAME=production
APP_ENV=prod
APP_KEY=base64:dGVzdC1rZXktZm9yLW1vY2stb25seQ==
APP_DEBUG=false
DB_CONNECTION=mysql
DB_HOST=127.0.0.1
DB_PORT=3306
DB_DATABASE=app_prod
DB_USERNAME=app_user
DB_PASSWORD=decoy_password_9f2c
REDIS_HOST=127.0.0.1
`

const fakeGitConfig = `[core]
	repositoryformatversion = 0
	filemode = true
	bare = false
	logallrefupdates = true
[remote "origin"]
	url = git@github.com:example-org/backend-api.git
	fetch = +refs/heads/*:refs/remotes/origin/*
[branch "main"]
	remote = origin
	merge = refs/heads/main
`

func (e *Engine) startHTTP(ctx context.Context) error {
	cfg := e.snapshotCfg()
	bind := cfg.HTTPBind
	if bind == "" {
		bind = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", bind, cfg.Policy.HTTPPort))
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(e.handleHTTP),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	e.mu.Lock()
	e.httpLn = ln
	e.status.HTTPAddr = ln.Addr().String()
	e.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

func httpClientIP(r *http.Request) string {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remote = r.RemoteAddr
	}
	if a, err := netip.ParseAddr(remote); err == nil && a.IsLoopback() {
		if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); xr != "" {
			if p, err := netip.ParseAddr(xr); err == nil {
				return p.String()
			}
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if p, err := netip.ParseAddr(first); err == nil {
				return p.String()
			}
		}
	}
	return remote
}

func (e *Engine) handleHTTP(w http.ResponseWriter, r *http.Request) {
	ip := httpClientIP(r)
	bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	bodyPreview := string(bodyBytes)
	if len(bodyPreview) > 2048 {
		bodyPreview = bodyPreview[:2048]
	}
	uri := r.URL.RequestURI()
	if len(uri) > 512 {
		uri = uri[:512]
	}
	action, _ := e.hit(ip)
	e.mu.Lock()
	e.status.HTTPHits++
	e.mu.Unlock()

	if e.allowEmit(ip, "hp_http:"+r.URL.Path, 5*time.Second) {
		evAction := action
		if evAction != "banned" {
			evAction = "alert"
		}
		e.emit(agentproto.Event{
			Kind: "hp_http_hit", Severity: "warn", IP: ip, Method: r.Method, Path: uri,
			Process: "nginx", Detail: "蜜罐捕获 HTTP 诱饵访问", Action: evAction,
			Evidence: map[string]any{
				"userAgent": r.UserAgent(), "referer": r.Referer(), "host": r.Host,
				"body": bodyPreview, "windowAction": action,
			},
		})
	}

	p := r.URL.Path
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case strings.HasSuffix(strings.ToLower(p), ".env") || strings.Contains(strings.ToLower(p), "/.env"):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, fakeEnvBody)
	case strings.Contains(p, "/.git/"):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, fakeGitConfig)
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page := fakeLoginHTML
		if r.Method == http.MethodPost {
			page = strings.Replace(page, "</form>", `<div class="err">Error: The password you entered is incorrect.</div></form>`, 1)
		}
		_, _ = io.WriteString(w, page)
	}
}
