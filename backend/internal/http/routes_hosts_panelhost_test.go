package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/panelself"
)

// 人工改判「与面板同机」：强制是/否都要立即生效，并返回浏览器是否可直达。
// 自动判定的依据是地址与面板网络栈重合，特殊网络/域名下会不准，所以必须留这个后门。
func TestPanelHostOverride(t *testing.T) {
	defer panelself.Set(nil)
	panelself.Set(&panelself.Scope{
		Containerized: true, NetworkMode: "host", LoopbackIsHost: true,
		Detection: "test", Addrs: []string{"127.0.0.1", "192.168.50.7"},
	})

	h := newHostSaveServer(t)
	host := model.SshHost{Name: "srv", Host: "203.0.113.20", Port: 22, AuthType: "password"}
	if err := h.db.Create(&host).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	path := "/api/hosts/" + strconv.Itoa(int(host.ID)) + "/panel-host"

	var resp struct {
		OK               bool `json:"ok"`
		OnPanelHost      bool `json:"onPanelHost"`
		BrowserReachable bool `json:"browserReachable"`
	}
	rec := h.do(t, http.MethodPost, path, map[string]any{"override": 1})
	if rec.Code != http.StatusOK {
		t.Fatalf("强制同机应成功，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if !resp.OK || !resp.OnPanelHost || !resp.BrowserReachable {
		t.Errorf("强制同机后应可直达: %+v", resp)
	}
	var got model.SshHost
	if err := h.db.First(&got, host.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.PanelHostOverride != 1 || !got.OnPanelHost {
		t.Errorf("覆盖值与派生列应落库: override=%d onPanelHost=%v", got.PanelHostOverride, got.OnPanelHost)
	}

	rec = h.do(t, http.MethodPost, path, map[string]any{"override": -1})
	if rec.Code != http.StatusOK {
		t.Fatalf("强制非同机应成功，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if resp.OnPanelHost || resp.BrowserReachable {
		t.Errorf("强制非同机后不应可直达: %+v", resp)
	}

	rec = h.do(t, http.MethodPost, path, map[string]any{"override": 5})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法覆盖值应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if code := errCodeOf(t, rec); code != "hosts.panel_host_invalid" {
		t.Errorf("错误码不符，实际 %s", code)
	}
}

// 自动判定：主机地址命中面板自身地址集合 → 标记为同机（无需人工覆盖）。
func TestPanelHostAutoDetectionOnSave(t *testing.T) {
	defer panelself.Set(nil)
	panelself.Set(&panelself.Scope{
		Containerized: true, NetworkMode: "host", LoopbackIsHost: true,
		Detection: "test", Addrs: []string{"127.0.0.1", "192.168.50.7"},
	})

	h := newHostSaveServer(t)
	rec := h.do(t, http.MethodPost, "/api/hosts", map[string]any{
		"name": "docker-host", "host": "192.168.50.7", "port": 22,
		"username": "root", "authType": "password", "password": "pw",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("保存应成功，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OnPanelHost      bool `json:"onPanelHost"`
		BrowserReachable bool `json:"browserReachable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应: %v", err)
	}
	if !resp.OnPanelHost || !resp.BrowserReachable {
		t.Errorf("地址命中宿主机应自动标记可直达: %+v", resp)
	}
	var got model.SshHost
	h.db.Where("host = ?", "192.168.50.7").First(&got)
	if !got.OnPanelHost {
		t.Error("派生列应落库")
	}
}
