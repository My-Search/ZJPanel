// Package relay 跨主机端口转发的面板中继数据面。
//
// 拓扑：
//
//	客户端 → 入口主机 Agent:监听端口 ──WSS(出站)──> 面板中继 <──WSS(出站)── 目标主机 Agent → DstAddr:DstPort
//
// 两端都主动连面板，因此双方都不需要额外公网入站端口；面板只做字节透传，
// 不落盘、不解析业务协议。
//
// 连接模型：**一条 WebSocket = 一条流**。
//   - TCP：入口每 accept 一条客户端连接，就开一条 relay 连接；目标侧也开一条，面板对接。
//   - UDP：每个客户端会话（按源地址+端口区分）一条 relay 连接；目标侧为该会话开一个
//     独立 UDP socket，一条 WS 消息承载一个数据报，天然保留数据报边界。
//
// 这样数据面无需自研多路复用/帧分片，直接复用 WebSocket 的消息边界与流量控制；
// 代价是每条流一次 WS 握手（后续可加连接池）。
//
// 首帧是 JSON 握手（hello / ready），之后全部是二进制业务消息。
package relay

import (
	"fmt"
	"time"
)

// dialTimeout 目标侧拨本地服务的超时。
const dialTimeout = 5 * time.Second

// hello 连接首帧：说明本连接的角色与配对信息。
//
//	role=entry  入口 Agent 发起，声明要转发到哪个主机、目标地址与协议。
//	role=target 目标 Agent 收到 relay_accept 后发起，带面板下发的一次性 ticket。
//	role=tunnel 开启三层隧道的主机发起，本连接承载该主机进出的全部 IP 包。
type hello struct {
	Role     string `json:"role"` // entry | target | tunnel
	Ticket   string `json:"ticket,omitempty"`
	StreamID string `json:"streamId,omitempty"`
	HostID   uint   `json:"hostId,omitempty"` // entry：入口主机；tunnel：隧道主机
	SpecID   uint   `json:"specId,omitempty"` // entry：规则 ID（用于事件与限流键）
	DstHost  uint   `json:"dstHostId,omitempty"`
	DstAddr  string `json:"dstAddr,omitempty"`
	DstPort  int    `json:"dstPort,omitempty"`
	Proto    string `json:"proto,omitempty"` // tcp | udp
}

func (h hello) validate() error {
	switch h.Role {
	case "entry":
		if h.HostID == 0 || h.SpecID == 0 || h.DstHost == 0 {
			return fmt.Errorf("entry 缺少主机/规则/目标主机")
		}
		if h.DstAddr == "" || h.DstPort < 1 || h.DstPort > 65535 {
			return fmt.Errorf("entry 目标地址非法")
		}
		if h.Proto != "tcp" && h.Proto != "udp" {
			return fmt.Errorf("entry 协议非法: %s", h.Proto)
		}
	case "target":
		if h.Ticket == "" || h.StreamID == "" {
			return fmt.Errorf("target 缺少 ticket 或 streamId")
		}
	case "tunnel":
		// 隧道连接的 hostId 由面板从 token 反查后回填（见 routes_mesh.go），
		// Agent 侧不传或传错都不影响准入。
	default:
		return fmt.Errorf("未知角色: %s", h.Role)
	}
	return nil
}

// ready 面板配对成功后回给 entry 的首帧，表示对端已就绪，可以开始发数据。
type ready struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// AcceptParams 面板下发给目标 Agent 的 relay_accept 指令参数。
type AcceptParams struct {
	StreamID string `json:"streamId"`
	Ticket   string `json:"ticket"`
	DstAddr  string `json:"dstAddr"`
	DstPort  int    `json:"dstPort"`
	Proto    string `json:"proto"`
}
