package browser

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"zjpanel/backend/internal/i18n"
	sdk "zjpanel/backend/sdk/plugin"
)

// RegisterRoutes 插件页 API：/api/plugin/browser/*（面板登录态，由插件管理器派发）。
func (s *Service) RegisterRoutes(ctx sdk.Context) {
	ctx.RegisterRoute("GET", "/state", s.apiState)
	ctx.RegisterRoute("POST", "/start", s.apiStart)
	ctx.RegisterRoute("POST", "/stop", s.apiStop)
	ctx.RegisterRoute("POST", "/open", s.apiOpen)
	ctx.RegisterRoute("POST", "/navigate", s.apiNavigate)
	ctx.RegisterRoute("POST", "/close", s.apiClose)
	ctx.RegisterRoute("GET", "/snapshot", s.apiSnapshot)
	ctx.RegisterRoute("GET", "/logs", s.apiLogs)
	ctx.RegisterRoute("POST", "/clear_logs", s.apiClearLogs)
	ctx.RegisterRoute("GET", "/preview", s.apiPreview)
}

func (s *Service) apiState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Status())
}

func (s *Service) apiStart(w http.ResponseWriter, r *http.Request) {
	if err := s.EnsureStarted(); err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.Status()})
}

func (s *Service) apiStop(w http.ResponseWriter, _ *http.Request) {
	s.Stop()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) apiOpen(w http.ResponseWriter, r *http.Request) {
	body, err := readJSONBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, i18n.Wrap(err, "plugin.browser.error.request_body", nil))
		return
	}
	out, err := s.Do("open", body)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) apiNavigate(w http.ResponseWriter, r *http.Request) {
	body, err := readJSONBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, i18n.Wrap(err, "plugin.browser.error.request_body", nil))
		return
	}
	out, err := s.Do("navigate", body)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) apiClose(w http.ResponseWriter, r *http.Request) {
	body, err := readJSONBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, i18n.Wrap(err, "plugin.browser.error.request_body", nil))
		return
	}
	out, err := s.Do("close", body)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) apiSnapshot(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args := map[string]any{
		"tabId":       strings.TrimSpace(q.Get("tabId")),
		"maxChars":    atoiDefault(q.Get("maxChars"), 8000),
		"maxElements": atoiDefault(q.Get("maxElements"), 120),
	}
	out, err := s.Do("snapshot", args)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) apiLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args := map[string]any{
		"tabId": strings.TrimSpace(q.Get("tabId")),
		"limit": atoiDefault(q.Get("limit"), 100),
	}
	out, err := s.Do("logs", args)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) apiClearLogs(w http.ResponseWriter, r *http.Request) {
	body, err := readJSONBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, i18n.Wrap(err, "plugin.browser.error.request_body", nil))
		return
	}
	out, err := s.Do("clear_logs", body)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) apiPreview(w http.ResponseWriter, r *http.Request) {
	data, err := s.Preview(strings.TrimSpace(r.URL.Query().Get("tabId")))
	if err != nil {
		writeErr(w, r, http.StatusBadGateway, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// writeErr 把错误按请求语言本地化后写入 error 字段；状态码保持不变。
func writeErr(w http.ResponseWriter, r *http.Request, status int, err error) {
	loc := i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language"))
	writeJSON(w, status, map[string]any{"error": i18n.LocalizeDetail(loc, err)})
}

func readJSONBody(r *http.Request) (map[string]any, error) {
	if r.Body == nil {
		return map[string]any{}, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	return body, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
