// 跨主机端口转发的中继接入：把 portforward.ConnDialer 接到面板中继。
//
// 入口侧：portforward worker 每 accept 一条客户端连接，就调用 DialTCP 开一条
// 到面板的中继连接；UDP 则是每个客户端会话一条。
// 目标侧：收到面板下发的 relay_accept 指令后，连回面板并把字节流接到本地目标。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/portforward"
	"zjpanel/backend/internal/relay"
)

// relayState Agent 侧中继运行参数：面板地址与 token 来自配置，
// hostID 由面板 welcome 帧下发（Agent 本地配置里没有）。
type relayState struct {
	mu     sync.RWMutex
	cfg    relay.AgentConfig
	hostID uint
}

var relayRT relayState

func (r *relayState) setConfig(cfg relay.AgentConfig) {
	r.mu.Lock()
	r.cfg = cfg
	r.mu.Unlock()
}

func (r *relayState) setHostID(id uint) {
	r.mu.Lock()
	r.hostID = id
	r.mu.Unlock()
}

func (r *relayState) snapshot() (relay.AgentConfig, uint) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg, r.hostID
}

// relayDialer 实现 portforward.ConnDialer：跨主机规则走面板中继，本机规则直连。
type relayDialer struct {
	direct portforward.DirectDialer
}

func (d relayDialer) DialTCP(ctx context.Context, spec portforward.Spec) (net.Conn, error) {
	if spec.Relay == nil {
		return d.direct.DialTCP(ctx, spec)
	}
	cfg, hostID := relayRT.snapshot()
	if cfg.RelayURL == "" || cfg.Token == "" || hostID == 0 {
		return nil, fmt.Errorf("中继未就绪（等待面板下发主机身份）")
	}
	return relay.DialEntryTCP(ctx, cfg, hostID, spec.ID, relay.RelaySpec{
		DstHostID: spec.Relay.HostID,
		DstAddr:   spec.Relay.DstAddr,
		DstPort:   spec.Relay.DstPort,
	})
}

func (d relayDialer) ListenUDP(ctx context.Context, spec portforward.Spec) (net.PacketConn, error) {
	if spec.Relay == nil {
		return d.direct.ListenUDP(ctx, spec)
	}
	cfg, hostID := relayRT.snapshot()
	if cfg.RelayURL == "" || cfg.Token == "" || hostID == 0 {
		return nil, fmt.Errorf("中继未就绪（等待面板下发主机身份）")
	}
	return relay.DialEntryUDP(ctx, cfg, hostID, spec.ID, relay.RelaySpec{
		DstHostID: spec.Relay.HostID,
		DstAddr:   spec.Relay.DstAddr,
		DstPort:   spec.Relay.DstPort,
	})
}

// relayAcceptCmd 处理面板下发的 relay_accept：连回面板并接到本地目标。
func relayAcceptCmd(p map[string]any) (bool, string) {
	raw, _ := json.Marshal(p)
	var req relay.AcceptParams
	if err := json.Unmarshal(raw, &req); err != nil {
		return false, "参数格式错误: " + err.Error()
	}
	if req.StreamID == "" || req.Ticket == "" {
		return false, "缺少 streamId 或 ticket"
	}
	cfg, _ := relayRT.snapshot()
	if cfg.RelayURL == "" || cfg.Token == "" {
		return false, "中继未配置"
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
		defer cancel()
		if err := relay.ServeTarget(ctx, cfg, req); err != nil {
			logf("中继目标流结束: %v", err)
		}
	}()
	return true, "ok"
}

// relayAgentConfig 由面板 URL + token 推导中继接入参数。
// DialOptions 必须带上：入口/目标/隧道三类数据连接都要复用控制面的 TLS 配置。
func relayAgentConfig(panel, token string) relay.AgentConfig {
	return relay.AgentConfig{
		RelayURL:    panelRelayURL(panel),
		Token:       token,
		DialOptions: relayDialOptions(token),
	}
}

// panelRelayURL 把面板地址换成中继 WS 地址。
func panelRelayURL(panel string) string {
	p := strings.TrimRight(strings.TrimSpace(panel), "/")
	switch {
	case strings.HasPrefix(p, "https://"):
		p = "wss://" + strings.TrimPrefix(p, "https://")
	case strings.HasPrefix(p, "http://"):
		p = "ws://" + strings.TrimPrefix(p, "http://")
	case p != "":
		p = "ws://" + p
	}
	if p == "" {
		return ""
	}
	return p + "/api/agent/relay"
}
