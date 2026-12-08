package main

import (
	"context"
	"encoding/json"
	"net/netip"
	"sync"
	"time"

	"github.com/coder/websocket"

	"zjpanel/backend/internal/meshtun"
)

// 隧道运行时：Agent 侧单例。
//
// 生命周期与中继（relayRT）类似，但更重：它持有 TUN 网卡。
// 开关来自面板的 tunnel_apply 指令，重连后由 welcome 里的 tunnel 字段自动恢复。
type tunnelState struct {
	mu      sync.Mutex
	cfg     meshtun.AgentConfig
	meshIP  netip.Addr
	running bool
	cancel  context.CancelFunc
	// done 在 run 退出（含 TUN 清理完成）后关闭，用于重建前等旧链路彻底让位。
	done chan struct{}
	// rx/tx 最近一次上报的累计流量。状态帧要带着它一起发，
	// 否则 pending/down 帧会把面板上的用量清零。
	rx, tx uint64
}

var tunnelRT = &tunnelState{}

// setConfig 由 welcome / 启动时注入面板地址与 token。
func (t *tunnelState) setConfig(cfg meshtun.AgentConfig) {
	t.mu.Lock()
	t.cfg = cfg
	t.mu.Unlock()
}

// Apply 按面板指令开/关隧道。幂等：重复开启不会建第二张网卡。
func (t *tunnelState) Apply(enabled bool, meshIP string, mtu int) (bool, string) {
	t.mu.Lock()
	if !enabled {
		cancel, done := t.cancel, t.done
		t.cancel, t.done, t.running = nil, nil, false
		t.meshIP = netip.Addr{}
		t.mu.Unlock()
		if cancel != nil {
			cancel() // 关停由 run 的 defer 链路完成 TUN 清理
			<-done   // 等网卡与路由真正释放，避免紧接着重建时抢同名网卡
		}
		reportTunnelStatus("disabled", "", "")
		return true, "隧道已关闭"
	}

	addr, err := netip.ParseAddr(meshIP)
	if err != nil || !addr.Is4() {
		t.mu.Unlock()
		return false, "组网地址非法: " + meshIP
	}
	if t.running && t.meshIP == addr {
		t.mu.Unlock()
		return true, "隧道已在运行"
	}
	// 地址变了（重新分配过组网地址）：先停掉旧链路并等它释放网卡，再按新地址重建。
	prevCancel, prevDone := t.cancel, t.done
	t.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
		<-prevDone
	}

	// Windows 首次建隧道前需要 wintun.dll 就位（内嵌在 Agent 里，这里释放）。
	if err := ensureWintunDLL(); err != nil {
		t.mu.Lock()
		t.running = false
		t.mu.Unlock()
		return false, "准备 Wintun 驱动失败: " + err.Error()
	}

	t.mu.Lock()
	cfg := t.cfg
	cfg.MeshIP = addr
	cfg.MTU = mtu
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.meshIP, t.running, t.cancel, t.done = addr, true, cancel, done
	t.mu.Unlock()

	go func() {
		defer close(done)
		t.run(ctx, cfg)
	}()
	return true, "隧道正在建立"
}

// run 建链并在断开后按退避重连，直到 ctx 取消。
func (t *tunnelState) run(ctx context.Context, cfg meshtun.AgentConfig) {
	// 连通后上报 up，并把实际网卡名带上（面板 UI 显示 zj0 / ZJPanel / utunN）。
	cfg.OnUp = func(iface string) { reportTunnelStatus("up", iface, "") }
	// 运行期累计流量：面板侧连接活着时用它自己的实时值，断开后靠这份累计值。
	cfg.OnStats = func(rx, tx uint64) { reportTunnelTraffic(rx, tx) }

	backoff := 3 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		reportTunnelStatus("pending", "", "")

		start := time.Now()
		err := meshtun.RunAgent(ctx, cfg)
		if ctx.Err() != nil {
			// 主动关闭：RunAgent 已清理 TUN，直接退出。
			reportTunnelStatus("disabled", "", "")
			return
		}

		msg := ""
		if err != nil {
			msg = err.Error()
			logf("隧道断开: %v", err)
		}
		reportTunnelStatus("down", "", msg)

		// 稳定运行过一段时间就重置退避，避免长期跑通后偶发断线等太久。
		if time.Since(start) > 60*time.Second {
			backoff = 3 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// reportTunnelStatus 通过控制 WS 上报隧道状态（面板落库后 UI 可见）。
//
// 复用现有控制连接而不是新开端点：控制 WS 本来就常连，且状态量很小。
// 每帧都带上最近一次累计流量，避免状态变化时把面板上的用量清零。
func reportTunnelStatus(status, name, errMsg string) {
	tunnelRT.mu.Lock()
	rx, tx := tunnelRT.rx, tunnelRT.tx
	tunnelRT.mu.Unlock()
	sendTunnelFrame(map[string]any{
		"type":   "tunnel_status",
		"status": status,
		"name":   name,
		"error":  errMsg,
		"rx":     rx,
		"tx":     tx,
	})
}

// reportTunnelTraffic 只上报累计流量（status 留空，面板只更新字节数）。
func reportTunnelTraffic(rx, tx uint64) {
	tunnelRT.mu.Lock()
	tunnelRT.rx, tunnelRT.tx = rx, tx
	tunnelRT.mu.Unlock()
	sendTunnelFrame(map[string]any{"type": "tunnel_status", "rx": rx, "tx": tx})
}

func sendTunnelFrame(frame map[string]any) {
	activeClientMu.RLock()
	c := activeClient
	activeClientMu.RUnlock()
	if c == nil {
		return
	}
	c.send(frame)
}

// tunnelApplyCmd 面板 tunnel_apply 指令：开/关隧道。
// 与 relay_accept 同范式：立即 ack，实际建链在后台 goroutine。
func tunnelApplyCmd(p map[string]any) (bool, string) {
	enabled, _ := p["enabled"].(bool)
	meshIP, _ := p["meshIp"].(string)
	mtu := int(num(p["mtu"]))
	if mtu <= 0 {
		mtu = 1420
	}
	ok, msg := tunnelRT.Apply(enabled, meshIP, mtu)
	return ok, msg
}

// tunnelConfigFromWelcome 从 welcome 帧里取隧道期望状态。
//
// 面板在 welcome 里带 tunnel 对象：Agent 重连后无需再等一条 tunnel_apply，
// 直接按面板的期望状态恢复（避免面板重启后隧道永久不恢复）。
func tunnelConfigFromWelcome(msg map[string]any) (enabled bool, meshIP string, mtu int, ok bool) {
	raw, exists := msg["tunnel"]
	if !exists {
		return false, "", 0, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return false, "", 0, false
	}
	var t struct {
		Enabled bool   `json:"enabled"`
		MeshIP  string `json:"meshIp"`
		MTU     int    `json:"mtu"`
	}
	if json.Unmarshal(b, &t) != nil {
		return false, "", 0, false
	}
	return t.Enabled, t.MeshIP, t.MTU, true
}

// tunnelAgentConfig 组装隧道连接参数（复用中继的 token 头注入方式）。
func tunnelAgentConfig(panel, token string) meshtun.AgentConfig {
	return meshtun.AgentConfig{
		RelayURL:    panelRelayURL(panel),
		Token:       token,
		DialOptions: relayDialOptions(token),
	}
}

// relayDialOptions 与中继共用：注入 X-Agent-Token 头，并复用控制面同一套 TLS 配置。
//
// 不能只给 header：websocket.Dial 在 HTTPClient 为 nil 时回退 http.DefaultClient，
// 会绕过 ZJAGENT_CA_FILE / ZJAGENT_INSECURE_TLS，表现为「控制 WS 能连、relay/tunnel 连不上」。
func relayDialOptions(token string) *websocket.DialOptions {
	return &websocket.DialOptions{
		HTTPClient: panelHTTPClient(),
		HTTPHeader: map[string][]string{"X-Agent-Token": {token}},
	}
}
