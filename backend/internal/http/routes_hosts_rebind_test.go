package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"zjpanel/backend/internal/model"
)

// 换绑的完整链路：旧机器用引导 token 上线 → 换绑 → 旧连接被踢、旧凭据作废
// → 新机器拿同一个 hostID 的引导 token 上线，名称/组网地址/隧道期望态还在。
func TestAgentRebindClosesOldAgentAndAcceptsNew(t *testing.T) {
	h := newHostSaveServer(t)
	host := model.SshHost{
		Name: "生产机", Group: "华东", AuthType: "none", AgentStatus: "pending",
		MeshIP: "10.10.0.7", TunnelEnabled: true, TunnelStatus: "up",
	}
	if err := h.db.Create(&host).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	srv := httptest.NewServer(h.s.r)
	defer srv.Close()

	login, err := http.Post(srv.URL+"/test-login", "application/json", nil)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	cookies := login.Cookies()
	_ = login.Body.Close()
	if len(cookies) == 0 {
		t.Fatal("登录未签发 cookie")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/agent/ws"

	// 1) 旧机器上线
	oldTok := h.s.Agent.IssueBootstrap(host.ID)
	oldConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("旧机器连接失败: %v", err)
	}
	oldLong := helloOnAgent(t, ctx, oldConn, oldTok, "old-machine")

	var online model.SshHost
	if err := h.db.First(&online, host.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if online.AgentStatus != "online" || !online.Claimed || online.Hostname != "old-machine" {
		t.Fatalf("旧机器应已上线: status=%q claimed=%v hostname=%q", online.AgentStatus, online.Claimed, online.Hostname)
	}

	// 2) 生成换绑命令
	raw, _ := json.Marshal(map[string]any{"panelUrl": "https://panel.example.com"})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/hosts/"+strconv.Itoa(int(host.ID))+"/agent/rebind", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("rebind: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("换绑应成功，实际 %d", resp.StatusCode)
	}
	var rebind struct {
		Token  string `json:"token"`
		Name   string `json:"name"`
		MeshIP string `json:"meshIp"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rebind); err != nil {
		t.Fatalf("解析换绑响应: %v", err)
	}
	if rebind.Token == "" || rebind.Name != "生产机" || rebind.MeshIP != "10.10.0.7" {
		t.Fatalf("换绑响应应保留身份并给新 token: %+v", rebind)
	}

	// 3) 旧连接应被关闭，旧的两类凭据都应失效
	readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
	if _, _, err := oldConn.Read(readCtx); err == nil {
		t.Error("换绑后旧 Agent 连接应被关闭")
	}
	cancelRead()
	_ = oldConn.CloseNow()
	if _, _, ok := h.s.Agent.ResolveToken(oldLong); ok {
		t.Error("旧长期凭据应失效")
	}
	if _, _, ok := h.s.Agent.ResolveToken(oldTok); ok {
		t.Error("旧引导 token 应失效")
	}

	var pending model.SshHost
	if err := h.db.First(&pending, host.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if pending.AgentStatus != "pending" || pending.AgentVersion != "" || pending.Host != "" {
		t.Errorf("换绑后应回到待回连且清空旧机器信息: status=%q ver=%q host=%q", pending.AgentStatus, pending.AgentVersion, pending.Host)
	}

	// 4) 新机器拿换绑命令里的 token 上线，接管同一条记录
	newConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("新机器连接失败: %v", err)
	}
	defer newConn.CloseNow()
	_ = helloOnAgent(t, ctx, newConn, rebind.Token, "new-machine")

	var takeover model.SshHost
	if err := h.db.First(&takeover, host.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if takeover.AgentStatus != "online" || takeover.Hostname != "new-machine" {
		t.Errorf("新机器应接管成功: status=%q hostname=%q", takeover.AgentStatus, takeover.Hostname)
	}
	if takeover.Name != "生产机" || takeover.Group != "华东" || takeover.MeshIP != "10.10.0.7" || !takeover.TunnelEnabled {
		t.Errorf("主机身份与组网配置应保留: name=%q group=%q meshIp=%q tunnel=%v",
			takeover.Name, takeover.Group, takeover.MeshIP, takeover.TunnelEnabled)
	}
	if takeover.Claimed != true {
		t.Error("新机器 hello 后应自动认领")
	}
}

// helloOnAgent 完成首帧认证并返回 welcome 里签发的长期 token。
func helloOnAgent(t *testing.T, ctx context.Context, conn *websocket.Conn, token, hostname string) string {
	t.Helper()
	hello, _ := json.Marshal(map[string]any{
		"type": "hello", "token": token, "version": "1.6.6", "proto": "1",
		"os": "linux", "arch": "amd64", "hostname": hostname,
		"caps": []string{"metrics", "tunnel", "portfwd", "transfer", "shell"},
	})
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatalf("发送 hello 失败: %v", err)
	}
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("读取 welcome 失败: %v", err)
	}
	var msg map[string]any
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("解析 welcome 失败: %v %s", err, data)
	}
	if msg["type"] != "welcome" {
		t.Fatalf("首帧应为 welcome，实际 %v", msg)
	}
	long, _ := msg["token"].(string)
	if long == "" {
		t.Fatalf("welcome 应签发长期 token: %s", data)
	}
	return long
}
