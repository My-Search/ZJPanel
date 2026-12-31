// Package agentproto 面板与 zjagent 之间的共享通信类型。
//
// 这里只放纯数据结构与协议常量，不依赖 GORM/HTTP/WS，避免 zjagent 为了复用
// 类型而把整个面板控制面（sqlite、ws hub、model）打进 Agent 二进制。
package agentproto

import "time"

// Proto 面板与 Agent 的协议版本。任一侧不匹配时拒绝连接并提示升级。
const Proto = "1"

// ProtocolOK 协议兼容判断（当前只有一代，后续按主版本号比较）。
func ProtocolOK(v string) bool { return v == Proto || v == "" }

// Metrics Agent 上报的主机指标。
type Metrics struct {
	T            time.Time `json:"t"`
	Load1        float64   `json:"load1"`
	Load5        float64   `json:"load5"`
	Load15       float64   `json:"load15"`
	MemTotal     uint64    `json:"memTotal"`
	MemAvailable uint64    `json:"memAvailable"`
	DiskTotal    uint64    `json:"diskTotal"`
	DiskUsed     uint64    `json:"diskUsed"`
	Uptime       uint64    `json:"uptime"`
	Conns        int       `json:"conns"`
	SSHSessions  int       `json:"sshSessions"`
	CPU          float64   `json:"cpu"` // 0~100，由 Agent 侧采样差值计算
	// NetIn/NetOut 是主机全部非环回网卡的累计收发字节（自开机），面板据此算速率
	// 并落历史；旧版 Agent 不填这两个字段，面板按 0 处理（走势图不画网络线）。
	NetIn  uint64 `json:"netIn"`
	NetOut uint64 `json:"netOut"`
	Ports  []Port `json:"ports"`
}

// Port 监听端口。
type Port struct {
	Proto   string `json:"proto"`
	Addr    string `json:"addr"`
	Port    int    `json:"port"`
	Process string `json:"process,omitempty"`
}

// Event 主机侧事件（SSH 爆破、登录成功等）。
// Kind/Detail 保留为可直接展示的兜底文本；KindParams/DetailCode/DetailParams 为结构化增量字段：
// 新版 Agent 与面板生产端写入展示码，REST 出口按请求语言渲染，旧版忽略未知字段不受影响。
type Event struct {
	UID          string         `json:"uid,omitempty"` // Agent 生成，重传不变；面板按主机隔离去重
	Method       string         `json:"method,omitempty"`
	Path         string         `json:"path,omitempty"`
	Process      string         `json:"process,omitempty"`
	Evidence     map[string]any `json:"evidence,omitempty"`
	ID           int64          `json:"id"`
	Time         time.Time      `json:"time"`
	HostID       uint           `json:"hostId"`
	Kind         string         `json:"kind"`
	KindParams   map[string]any `json:"kindParams,omitempty"`
	Severity     string         `json:"severity"`
	IP           string         `json:"ip,omitempty"`
	User         string         `json:"user,omitempty"`
	Detail       string         `json:"detail"`
	DetailCode   string         `json:"detailCode,omitempty"`
	DetailParams map[string]any `json:"detailParams,omitempty"`
	Count        int            `json:"count"`
	Action       string         `json:"action,omitempty"` // banned/alert 等已采取的动作
	MappingID    uint           `json:"mappingId,omitempty"`
}
