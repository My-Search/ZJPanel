package model

import (
	"encoding/json"
	"strings"
	"time"

	"zjpanel/backend/internal/firewall"
)

type User struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Username  string    `gorm:"size:64;uniqueIndex" json:"username"`
	Password  string    `json:"-"` // bcrypt
	CreatedAt time.Time `json:"createdAt"`
}

type Setting struct {
	Key   string `gorm:"primaryKey;size:128" json:"key"`
	Value string `json:"value"`
}

// ApiKey MCP 访问密钥：仅存哈希与前缀，明文只在创建时展示一次。
type ApiKey struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	Name       string     `gorm:"size:64" json:"name"`
	Prefix     string     `gorm:"size:16;index" json:"prefix"`
	Hash       string     `gorm:"size:64;uniqueIndex" json:"-"`
	Scope      string     `gorm:"size:16" json:"scope"` // read | write | admin；空按 admin 兼容旧 Key
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

// SshHost 主机：既是 SSH 终端的目标，也是 Agent 管理的宿主。
// 一张表承载两种形态（未装 Agent / 已装 Agent），避免「终端主机」与「受管主机」两套清单。
type SshHost struct {
	ID            uint      `gorm:"primaryKey" json:"id"`
	Name          string    `gorm:"size:64" json:"name"`
	Host          string    `gorm:"size:255" json:"host"`
	Port          int       `json:"port"`
	Username      string    `gorm:"size:64" json:"username"`
	AuthType      string    `gorm:"size:16" json:"authType"` // password | key
	PasswordEnc   string    `json:"-"`
	PrivateKeyEnc string    `json:"-"` // AES-GCM
	PassphraseEnc string    `json:"-"`
	CreatedAt     time.Time `json:"createdAt"`

	// ---- 主机分组与 Agent 状态 ----
	Group         string     `gorm:"size:64" json:"group"`
	Tags          string     `gorm:"size:255" json:"tags"` // 逗号分隔
	Local         bool       `json:"local"`                // 内置「本机」伪主机：永不卸载、无 SSH。注意：旧库加列前的历史行此值为 NULL（启动迁移会归一为 0），新增 SQL 过滤须兼容 `OR local IS NULL`
	AgentID       string     `gorm:"size:64;index" json:"agentId"`
	AgentStatus   string     `gorm:"size:16" json:"agentStatus"` // none|pending|online|offline|uninstalled
	AgentVersion  string     `gorm:"size:32" json:"agentVersion"`
	AgentProto    string     `gorm:"size:16" json:"agentProto"`
	AgentLastSeen *time.Time `json:"agentLastSeen"`
	RemoteIP      string     `gorm:"size:64" json:"remoteIp"`
	OSArch        string     `gorm:"size:64" json:"osArch"`
	// 富系统信息（Agent hello 上报）：Windows/macOS/Linux 统一存，HostsPage 与 AI 均可读。
	OS          string `gorm:"size:16;not null;default:''" json:"os"`
	OSName      string `gorm:"size:128;not null;default:''" json:"osName"`
	OSVersion   string `gorm:"size:128;not null;default:''" json:"osVersion"`
	Kernel      string `gorm:"size:128;not null;default:''" json:"kernel"`
	DeviceModel string `gorm:"size:128;not null;default:''" json:"deviceModel"`
	CPUModel    string `gorm:"size:128;not null;default:''" json:"cpuModel"`
	Cores       int    `gorm:"not null;default:0" json:"cores"`
	Hostname    string `gorm:"size:128;not null;default:''" json:"hostname"`
	// Agent 能力位（逗号分隔）：metrics,transfer,transferdir,browse,fsresolve,fsread,fswrite,upgrade,defense,audit,firewall,portfwd,relay,tunnel,shell。
	// 旧版 Linux Agent 不上报 caps，面板按 legacy 能力兜底。
	AgentCaps string `gorm:"size:255;not null;default:''" json:"agentCaps"`
	TokenHash string `gorm:"size:64;index" json:"-"` // sha256(host token)，明文只在 Agent 配置里
	Claimed   bool   `json:"claimed"`                // 命令安装的主机：回连后等待人工认领

	// ---- 与面板同网络命名空间（浏览器可直达） ----
	// NetAddrs 是 Agent hello 上报的本机单播地址（逗号分隔），面板据此判断该主机是否
	// 与面板处于同一个网络命名空间；旧 Agent 不上报时为空。
	NetAddrs string `gorm:"size:512;not null;default:''" json:"netAddrs"`
	// OnPanelHost 是派生结论：该主机与面板共用网络命名空间（浏览器可用 127.0.0.1 /
	// 本机地址直接访问）。由 internal/panelself 在保存主机、Agent 上线、启动时计算。
	OnPanelHost bool `gorm:"column:on_panel_host;not null;default:false" json:"onPanelHost"`
	// PanelHostOverride 人工判定：0 自动、1 强制是、-1 强制否；人工值优先于自动判定。
	PanelHostOverride int `gorm:"not null;default:0" json:"panelHostOverride"`

	// ---- 端口转发控制面 ----
	PortFwdRevision     int64 `gorm:"not null;default:0" json:"portFwdRevision"`
	PortFwdSyncRequired bool  `gorm:"not null;default:false" json:"portFwdSyncRequired"`

	// ---- 虚拟组网 ----
	// MeshIP 是组网地址（10.10.0.0/24），分配在 mesh.Service 内加锁保证唯一。
	// 开启隧道的主机在宿主机上会建 TUN 网卡并注入该网段路由，因此可直接 ping；
	// 未开隧道时它只是跨主机端口转发的目标标识。
	MeshIP string `gorm:"size:45;not null;default:''" json:"meshIp"`

	// ---- 三层隧道（按主机开关） ----
	// TunnelEnabled 是用户的期望状态；TunnelStatus 是 Agent 上报的实际状态。
	// 两者分开存：面板重启或 Agent 掉线时，期望值不丢，回连后自动重建隧道。
	TunnelEnabled bool   `gorm:"not null;default:false" json:"tunnelEnabled"`
	TunnelStatus  string `gorm:"size:16;not null;default:''" json:"tunnelStatus"` // disabled|pending|up|down|error
	TunnelName    string `gorm:"size:64;not null;default:''" json:"tunnelName"`   // 实际网卡名（zj0 / ZJPanel / utunN）
	TunnelError   string `gorm:"size:512;not null;default:''" json:"tunnelError"`
	// 隧道收发字节（Agent 上报的累计值，面板只做展示，不参与对账）。
	TunnelRxBytes uint64 `gorm:"not null;default:0" json:"tunnelRxBytes"`
	TunnelTxBytes uint64 `gorm:"not null;default:0" json:"tunnelTxBytes"`
}

// AgentBootstrap 一次性引导 token 的哈希。
// 只存哈希（明文只在生成安装命令时展示一次）；落库是为了面板重启后，
// 用户手里还没执行的安装命令在有效期内仍然可用，而不是立刻变成 invalid token。
type AgentBootstrap struct {
	TokenHash string    `gorm:"primaryKey;size:64"`
	HostID    uint      `gorm:"index"`
	ExpiresAt time.Time `gorm:"index"`
}

// AgentCommand 一次下发给 Agent 的指令（审计 + 幂等 + 超时重试）。
type AgentCommand struct {
	ID        string     `gorm:"primaryKey;size:32" json:"id"`
	HostID    uint       `gorm:"index" json:"hostId"`
	Kind      string     `gorm:"size:32" json:"kind"`
	Params    string     `gorm:"type:text" json:"params"`
	Status    string     `gorm:"size:16" json:"status"` // queued|sent|ok|failed|timeout
	Output    string     `gorm:"type:text" json:"output"`
	Error     string     `gorm:"type:text" json:"error"`
	Attempts  int        `json:"attempts"`
	CreatedAt time.Time  `json:"createdAt"`
	AckedAt   *time.Time `json:"ackedAt"`
}

// HostTransfer 主机间文件传输任务。文件内容不落面板磁盘，由面板 io.Pipe
// 把源 Agent 的 POST 与目标 Agent 的 GET 直接对接；这里只存元数据/进度/校验值。
type HostTransfer struct {
	ID           uint       `gorm:"primaryKey" json:"id"`
	SourceHostID uint       `gorm:"index" json:"sourceHostId"`
	TargetHostID uint       `gorm:"index" json:"targetHostId"`
	SourceName   string     `gorm:"size:64" json:"sourceName"`
	TargetName   string     `gorm:"size:64" json:"targetName"`
	SourcePath   string     `gorm:"size:1024" json:"sourcePath"`
	TargetPath   string     `gorm:"size:1024" json:"targetPath"`
	IsDir        bool       `gorm:"not null;default:false" json:"isDir"`
	Size         int64      `gorm:"not null;default:0" json:"size"`
	Transferred  int64      `gorm:"not null;default:0" json:"transferred"`
	SHA256       string     `gorm:"size:64" json:"sha256"`
	Status       string     `gorm:"size:16;index" json:"status"` // queued|running|verifying|success|failed|canceled
	Error        string     `gorm:"type:text" json:"error"`
	CreatedAt    time.Time  `json:"createdAt"`
	StartedAt    *time.Time `json:"startedAt"`
	FinishedAt   *time.Time `json:"finishedAt"`
}

// HostCheck 主机防御检查的最近结果（按主机 + 检查类型唯一），
// 页面刷新/面板重启后仍能展示上一次检查，而不是退回「未检查」。
type HostCheck struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	HostID    uint      `gorm:"uniqueIndex:idx_host_check" json:"hostId"`
	Kind      string    `gorm:"size:32;uniqueIndex:idx_host_check" json:"kind"`
	CheckedAt time.Time `json:"checkedAt"`
	OK        bool      `json:"ok"`
	Result    string    `gorm:"type:text" json:"result"` // Agent 返回的 JSON
	Error     string    `gorm:"type:text" json:"error"`
}

// QuickCmd 终端页常用命令（点击即发送到当前 SSH 会话执行）。
type QuickCmd struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Name      string    `gorm:"size:128" json:"name"`
	Command   string    `gorm:"type:text" json:"command"`
	Color     string    `gorm:"size:16" json:"color"` // chip 背景色（可空）
	Usage     int       `json:"usage"`
	CreatedAt time.Time `json:"createdAt"`
}

// HostFirewallPolicy 每台主机的前置云防火墙策略（一台一行）。面板是规则事实源，
// 执行器（本机 runner 或远程 zjagent）只负责把完整规则集声明式落到独立表 inet zjpanel。
type HostFirewallPolicy struct {
	Settings          firewall.Settings `gorm:"serializer:json;type:text" json:"settings"`
	HostID            uint              `gorm:"primaryKey" json:"hostId"`
	Enabled           bool              `json:"enabled"` // 前置云防火墙总开关：true=公网默认拒绝
	ConfirmTimeoutSec int               `gorm:"column:confirm_timeout_sec" json:"confirmTimeoutSec"`
	Revision          int64             `json:"revision"`        // 单调递增策略版本号
	AppliedRevision   int64             `json:"appliedRevision"` // 执行器已确认生效的版本号
	Status            string            `gorm:"size:24" json:"status"`
	LastError         string            `gorm:"type:text" json:"lastError"`
	Dirty             bool              `json:"dirty"` // 有未应用改动（离线/失败后）
	UpdatedAt         time.Time         `json:"updatedAt"`
}

// HostFirewallRule 公网入站白名单；应用时整包下发给执行器生成 nftables。
type HostFirewallRule struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	HostID     uint      `gorm:"index" json:"hostId"`
	Protocol   string    `gorm:"size:8" json:"protocol"` // tcp | udp | both
	PortSpec   string    `gorm:"size:32;column:port_spec" json:"portSpec"`
	SourceCIDR string    `gorm:"size:512;column:source_cidr" json:"sourceCidr"` // 多个 IP/CIDR 逗号分隔，IPv4/IPv6
	Comment    string    `gorm:"size:255" json:"comment"`
	Enabled    bool      `json:"enabled"`
	SortOrder  int       `gorm:"column:sort_order" json:"order"`
	CreatedAt  time.Time `json:"createdAt"`
}

// HostFirewallRevision 一次应用快照，用于历史、审计与回滚定位。
type HostFirewallRevision struct {
	RestoredFrom   int64      `json:"restoredFrom,omitempty"`
	ManualRequired bool       `json:"manualRequired"`
	CheckStatus    string     `gorm:"size:16" json:"checkStatus,omitempty"`
	CheckCode      int        `json:"checkCode,omitempty"`
	CheckedAt      *time.Time `json:"checkedAt,omitempty"`
	ID             uint       `gorm:"primaryKey" json:"id"`
	HostID         uint       `gorm:"index" json:"hostId"`
	Revision       int64      `gorm:"index" json:"revision"`
	PolicyJSON     string     `gorm:"type:text" json:"-"`
	RulesJSON      string     `gorm:"type:text" json:"-"`
	Hash           string     `gorm:"size:64" json:"hash"`
	Status         string     `gorm:"size:16" json:"status"` // applying|pending|confirmed|rolled_back|failed
	Error          string     `gorm:"type:text" json:"error"`
	CreatedAt      time.Time  `json:"createdAt"`
	AppliedAt      *time.Time `json:"appliedAt"`
	ConfirmedAt    *time.Time `json:"confirmedAt"`
}

// Site 站点（nginx vhost 的面板元数据；配置实体在 sites-available/<domain>.conf）
type Site struct {
	ID         uint   `gorm:"primaryKey" json:"id"`
	Domain     string `gorm:"size:255;uniqueIndex" json:"domain"`
	Type       string `gorm:"size:16" json:"type"`      // proxy | static
	Upstream   string `gorm:"size:255" json:"upstream"` // 127.0.0.1:port（proxy）
	Root       string `gorm:"size:255" json:"root"`     // 静态目录（static）
	SSL        bool   `json:"ssl"`
	CertTaskID *uint  `json:"certTaskId"`
	// 手动指定证书路径（成对填写才生效）；空 = 自动约定 <NginxPrefix>/ssl/<域名>/。
	// 「从证书仓库选择」不落库：保存时一次性复制到约定目录，续期由部署目标覆盖同目录。
	SSLCertPath      string `gorm:"size:255" json:"sslCertPath"`
	SSLKeyPath       string `gorm:"size:255" json:"sslKeyPath"`
	Advanced         bool   `json:"advanced"` // 高级模式：整文件 raw 编辑
	Maintenance      bool   `json:"maintenance"`
	MaintenanceHTML  string `json:"maintenanceHtml"` // 站点级覆盖；空则用全局模板
	ComposeProjectID *uint  `json:"composeProjectId"`
	// 站点所属的 compose 文件：空 = 项目一级文件（老数据同义），二级变体存文件名。
	ComposeFile string `gorm:"size:128" json:"composeFile"`
	Remark      string `gorm:"size:255" json:"remark"`
	// 最近一次探测结果缓存：进程重启后站点列表仍能显示上次状态，探测服务启动后覆盖。
	CheckStatus    string     `gorm:"size:16" json:"checkStatus,omitempty"`
	CheckCode      int        `json:"checkCode,omitempty"`
	CheckLatencyMs int64      `json:"checkLatencyMs,omitempty"`
	CheckCertDays  int        `json:"checkCertDays,omitempty"` // -1=无证书/未取到
	CheckErrorType string     `gorm:"size:32" json:"checkErrorType,omitempty"`
	CheckError     string     `gorm:"size:255" json:"checkError,omitempty"`
	CheckedAt      *time.Time `json:"checkedAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

// ComposeProject 导入映射：项目目录保持原位，面板仅记录解析结果与关联站点。
type ComposeProject struct {
	ID       uint   `gorm:"primaryKey" json:"id"`
	Name     string `gorm:"size:128;index" json:"name"`
	Dir      string `gorm:"size:512;uniqueIndex" json:"dir"` // compose 文件所在目录
	Services string `gorm:"type:text" json:"services"`       // JSON: 一级文件的 [{name,image,ports:[]}]
	Files    string `gorm:"type:text" json:"files"`          // JSON: 全部文件 [{file,primary,services:[]}]，一级在首位
	SiteID   *uint  `json:"siteId"`
	Imported bool   `json:"imported"`
	Hidden   bool   `gorm:"index;default:false" json:"hidden"` // 已从面板删除：扫描/列表跳过，重新导入或「恢复」后可见
	// 应用运维状态：正常（默认）/ 停用。停用只是面板上的状态标记（通常由「一切安好」
	// 按容器是否全部停止写入），不停止容器、不影响网站状态通知与安全中心判定。
	Disabled   bool       `gorm:"index;default:false" json:"disabled"`
	DisabledAt *time.Time `json:"disabledAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// AcmeAccount ACME 账户（certd 的 Access 概念）
type AcmeAccount struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Email     string    `gorm:"size:128" json:"email"`
	Type      string    `gorm:"size:16" json:"type"` // staging | prod | custom
	DirURL    string    `gorm:"size:255" json:"dirUrl"`
	Reg       string    `gorm:"size:255" json:"-"` // ACME 注册 URI（空=未注册）
	KeyEnc    string    `json:"-"`
	CreatedAt time.Time `json:"createdAt"`
}

// DnsCredential DNS 提供商凭证
type DnsCredential struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Name      string    `gorm:"size:64" json:"name"`
	Provider  string    `gorm:"size:64" json:"provider"` // 注册表中的 provider name
	ConfigEnc string    `gorm:"type:text" json:"-"`      // JSON（AES-GCM）
	CreatedAt time.Time `json:"createdAt"`
}

// CertTask 证书申请任务（certd 式管线定义）
type CertTask struct {
	ID              uint      `gorm:"primaryKey" json:"id"`
	Name            string    `gorm:"size:128" json:"name"`
	Domains         string    `gorm:"type:text" json:"domains"` // JSON array，支持 *.example.com
	Challenge       string    `gorm:"size:16" json:"challenge"` // http | dns
	AcmeAccountID   uint      `json:"acmeAccountId"`
	DnsCredentialID *uint     `json:"dnsCredentialId"`
	RenewDays       int       `json:"renewDays"` // 临近到期 N 天内续期
	CronSpec        string    `gorm:"size:64;column:cron_spec" json:"cronSpec"`
	Enabled         bool      `json:"enabled"`
	DeployTargets   string    `gorm:"type:text" json:"deployTargets"` // JSON: [{type, config}]
	LastRunID       *uint     `json:"lastRunId"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

func (t *CertTask) DomainList() []string {
	var out []string
	if t.Domains == "" {
		return out
	}
	if err := json.Unmarshal([]byte(t.Domains), &out); err == nil {
		return out
	}
	return strings.Split(t.Domains, ",")
}

func (t *CertTask) RenewDaysOrDefault() int {
	if t.RenewDays <= 0 {
		return 20
	}
	return t.RenewDays
}

// CertInfo 证书仓库
type CertInfo struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	TaskID    *uint     `gorm:"index" json:"taskId"`
	Domains   string    `gorm:"type:text" json:"domains"`
	NotBefore time.Time `json:"notBefore"`
	NotAfter  time.Time `json:"notAfter"`
	Status    string    `gorm:"size:16" json:"status"` // active | inactive
	CertPath  string    `gorm:"size:512" json:"certPath"`
	KeyPath   string    `gorm:"size:512" json:"keyPath"`
	IssuedAt  time.Time `json:"issuedAt"`
}

// CertRun 一次任务执行（含各节点日志）
type CertRun struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	TaskID     uint       `gorm:"index" json:"taskId"`
	Status     string     `gorm:"size:16" json:"status"` // running | success | error | skip
	Log        string     `gorm:"type:text" json:"log"`  // 追加式 JSONL/文本日志
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	CertInfoID *uint      `json:"certInfoId"`
}

// PluginRecord 已装插件
type PluginRecord struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	PluginID       string    `gorm:"size:64;uniqueIndex" json:"pluginId"`
	Name           string    `gorm:"size:128" json:"name"`
	Version        string    `gorm:"size:32" json:"version"`
	Enabled        bool      `json:"enabled"`
	Builtin        bool      `json:"builtin"`
	Manifest       string    `gorm:"type:text" json:"manifest"` // plugin.yaml 原文
	InstalledAt    time.Time `json:"installedAt"`
	ApprovedDigest string    `gorm:"size:64" json:"-"` // 授权绑定整个插件包，旧安装默认未授权
	PackageDigest  string    `gorm:"size:64" json:"-"` // 最近一次成功安装的包，崩溃恢复用
	Source         string    `json:"source"`           // zip / github / catalog
	Verified       bool      `json:"-"`                // 当前摘要已通过初始化和挂载
	FallbackID     uint      `json:"-"`                // 待验证升级的恢复点
	ManualRestart  bool      `json:"-"`                // 旧记录默认自动恢复
	ResourceScope  string    `gorm:"type:text" json:"-"`
}

// PluginSetting 插件独立设置（KV）
type PluginSetting struct {
	PluginID  string `gorm:"primaryKey;size:64" json:"pluginId"`
	Key       string `gorm:"primaryKey;size:128" json:"key"`
	Value     string `gorm:"type:text" json:"value"`
	Kind      string `gorm:"size:16" json:"kind"` // 空值仅代表旧库未迁移
	Encrypted bool   `json:"encrypted"`
}

// MetricSample 监控历史采样
type MetricSample struct {
	ID       uint      `gorm:"primaryKey" json:"id"`
	Time     time.Time `gorm:"index" json:"time"`
	CPU      float64   `json:"cpu"`
	MemUsed  uint64    `json:"memUsed"`
	MemTotal uint64    `json:"memTotal"`
	NetIn    uint64    `json:"netIn"`
	NetOut   uint64    `json:"netOut"`
	Load1    float64   `json:"load1"`
}

// HostMetricSample Agent 主机指标历史采样，供主机概览的「走势监控」曲线使用。
// 采样来源是 Agent 每 15s 一次的心跳指标；保留 24 小时，每个服务器每小时清理一次。
type HostMetricSample struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	HostID    uint      `gorm:"index:idx_host_metric_time,priority:1" json:"hostId"`
	Time      time.Time `gorm:"index:idx_host_metric_time,priority:2;index:idx_host_metric_expiry" json:"time"`
	CPU       float64   `json:"cpu"`
	MemUsed   uint64    `json:"memUsed"`
	MemTotal  uint64    `json:"memTotal"`
	DiskUsed  uint64    `json:"diskUsed"`
	DiskTotal uint64    `json:"diskTotal"`
	Load1     float64   `json:"load1"`
	Conns     int       `json:"conns"`
	// NetIn/NetOut 为累计字节（与 Agent 上报一致）；速率由接口差分后下发，
	// 落库保留累计值，避免采样间隔变化时历史速率失真。
	NetIn  uint64 `json:"netIn"`
	NetOut uint64 `json:"netOut"`
}

// AuditLog 审计日志。Action 保持稳定机器 token（落库语言中立）；
// ActionLabel 是读取时按当前语言填充的展示标签，不落库。
type AuditLog struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	Time        time.Time `gorm:"index" json:"time"`
	Action      string    `gorm:"size:128" json:"action"`
	ActionLabel string    `gorm:"-" json:"actionLabel,omitempty"`
	Detail      string    `gorm:"type:text" json:"detail"`
	IP          string    `gorm:"size:64" json:"ip"`
}

// Notification 统一通知（站内信）：Type 即消息类型（事件主题/插件自定义），ReadAt 为空表示未读。
type Notification struct {
	ID        uint       `gorm:"primaryKey" json:"id"`
	Type      string     `gorm:"size:64;index" json:"type"`
	Level     string     `gorm:"size:16" json:"level"` // info | warn | error
	Title     string     `gorm:"size:255" json:"title"`
	Body      string     `gorm:"type:text" json:"body"`
	Source    string     `gorm:"size:64" json:"source"`  // core 或插件 ID
	CreatedAt time.Time  `json:"createdAt" gorm:"index"` // 30 天清理的 DELETE 条件
	ReadAt    *time.Time `json:"readAt" gorm:"index"`    // 未读 COUNT 轮询的过滤列（无索引时全表扫）
}

// OpsAgentSession AI 运维会话。会话在后端 goroutine 里运行（前端只是视图），
// 页面刷新/关闭不影响执行；面板重启后 running 会话被标记 interrupted，可发消息续聊。
type OpsAgentSession struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	Title       string `gorm:"size:255" json:"title"`
	Source      string `gorm:"size:64" json:"source"`       // manual | event:<topic> | inspect
	SourceKey   string `gorm:"size:255;index" json:"-"`     // 事件/巡检去重键（source 内唯一），手动会话为空
	Status      string `gorm:"size:16;index" json:"status"` // running|waiting_confirm|idle|interrupted|error
	DefenseMode string `gorm:"size:16" json:"defenseMode"`  // 会话级防御模式（创建时快照，空闲可切换）：observe|confirm|auto
	// ReasoningEffort 会话级思考强度（创建时取配置默认值，空闲可切换）。
	// 空 = 未指定，运行时按全局默认/回落规则解析；实际发给模型的是解析后的有效值。
	ReasoningEffort string `gorm:"size:32" json:"reasoningEffort"`
	HostID          *uint  `json:"hostId"` // 可选：会话绑定的主机上下文
	Error           string `gorm:"type:text" json:"error"`
	// ---- 子代理（subagent）会话关联 ----
	// ParentID 非空表示这是子代理会话：不出现在会话列表、不占父会话并发槽位；
	// 默认后台执行，完成后以通知消息唤醒父会话；详情页通过 sessionId 直接读消息。
	ParentID            *uint  `gorm:"index" json:"parentId,omitempty"`
	ParentToolCallID    string `gorm:"size:64" json:"parentToolCallId,omitempty"`
	ParentToolMessageID uint   `gorm:"index;not null;default:0" json:"-"` // 可跨批复用 callId；用父工具行定位这次派生。
	SubAgentType        string `gorm:"size:32" json:"subAgentType,omitempty"`
	// Result 子代理最终报告：完成通知/subagent_wait 直接读取，避免再查消息表。
	Result string `gorm:"type:text" json:"-"`
	// 子代理用量快照（通知卡片展示）。
	SubAgentTokens     int   `json:"-"`
	SubAgentToolUses   int   `json:"-"`
	SubAgentDurationMs int64 `json:"-"`
	// ParentNotifiedAt 父会话是否已收到完成通知；nil=待通知。父会话忙时通知先挂起，
	// 由父 runner 在轮次边界统一落库，避免插进 tool_calls/工具结果中间破坏协议。
	ParentNotifiedAt *time.Time `gorm:"index" json:"-"`
	// Todos 本会话的任务清单（JSON 数组，由内置 todo_write 工具维护；空串表示无清单）。
	Todos string `gorm:"type:text" json:"-"`
	// ViewedAt 用户最后一次打开会话的时间（前端打开会话/正查看的会话跑完时调用标记接口）。
	// 未读 = 终态(idle/interrupted/error) 且 viewed_at 为空或早于 updated_at（即"完成后没再看过"），
	// 列表据此把未读完成/失败的会话排在已读之前。
	ViewedAt  *time.Time `json:"viewedAt"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// WafHit WAF 命中事件（聚合后一条：同 IP+同规则 30s 窗口内合并计数）。
// 持久化到 SQLite：重启不丢失——此前只存内存环形缓冲（上限 1000 条），重启即清零；
// 另有 data/waf/hits.jsonl 证据文件回溯原始载荷，两者并存（库表供查询列表，jsonl 供取证）。
type WafHit struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	IP        string    `gorm:"size:64;index" json:"ip"`
	Country   string    `gorm:"size:32" json:"country"`
	Site      string    `gorm:"size:128;index" json:"site"`
	Method    string    `gorm:"size:8" json:"method"`
	Path      string    `gorm:"size:512" json:"path"`
	Snippet   string    `gorm:"type:text" json:"snippet"`
	UA        string    `gorm:"size:255" json:"ua"`
	Status    int       `json:"status"`
	RuleID    string    `gorm:"size:64;index" json:"ruleId"`
	RuleName  string    `gorm:"size:128" json:"ruleName"`
	Category  string    `gorm:"size:32;index" json:"category"`
	Severity  string    `gorm:"size:16" json:"severity"`
	Action    string    `gorm:"size:16" json:"action"`
	Outcome   string    `gorm:"size:24" json:"outcome"`
	Count     int       `json:"count"`
	Time      time.Time `gorm:"index" json:"time"`
	CreatedAt time.Time `json:"createdAt"`
}

// OpsAgentAttachmentRef 消息/排队项引用的附件元数据（文件实体在 OpsAgentAttachment 表，
// 路径不暴露给前端；前端用 /api/opsagent/attachments/:id 取图片）。
type OpsAgentAttachmentRef struct {
	ID       uint   `json:"id"`
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	Size     int64  `json:"size"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

// OpsAgentAttachment 智能体会话附件实体：用户粘贴/选择的图片，或 read_file 工具读取的图片。
// 入库前统一做高清压缩（长边/体积双上限），磁盘只存压缩后的成品 + 小缩略图。
type OpsAgentAttachment struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	SessionID uint      `gorm:"index" json:"sessionId"`
	Kind      string    `gorm:"size:16" json:"kind"` // user | tool
	Name      string    `gorm:"size:255" json:"name"`
	MimeType  string    `gorm:"size:64" json:"mimeType"`
	Size      int64     `json:"size"`
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	Path      string    `gorm:"type:text" json:"-"` // 压缩后的原图绝对路径
	ThumbPath string    `gorm:"type:text" json:"-"` // 列表/气泡用的小缩略图路径
	CreatedAt time.Time `json:"createdAt"`
}

// OpsAgentRef 用户消息引用的面板资源（composer @ 选择器选中的「应用/网站/主机/主机文件或目录」）。
// 只存身份（ID / hostId+path）与展示标签；模型上下文在消息发送时解析成 ReferenceContext 快照，
// 避免每轮重建上下文时对历史消息重复查询数据库/主机目录（SFTP）。
type OpsAgentRef struct {
	Kind   string `json:"kind"`             // app | site | host | dir | file
	ID     uint   `json:"id,omitempty"`     // app / site / host 的资源 ID
	HostID uint   `json:"hostId,omitempty"` // dir/file：所属主机
	Path   string `json:"path,omitempty"`   // dir/file：绝对路径
	Label  string `json:"label,omitempty"`  // 服务端快照的展示名（应用名 / 域名 / 主机名 / 主机:路径）
}

// OpsAgentMessage 会话消息。role=user|assistant|tool|event；tool 消息记录工具名/参数，
// Meta 存 JSON（confirm 模式下待确认动作的完整信息，前端据此渲染确认卡片）；
// Reasoning 仅 assistant 行使用（思考模型的推理过程，仅前端展示，不回流模型上下文）。
type OpsAgentMessage struct {
	ID          uint                    `gorm:"primaryKey;index:idx_ops_msg_session_id,priority:2" json:"id"`
	SessionID   uint                    `gorm:"index:idx_ops_msg_session;index:idx_ops_msg_session_id,priority:1" json:"sessionId"`
	Role        string                  `gorm:"size:16;index:idx_ops_msg_session" json:"role"`
	Content     string                  `gorm:"type:text" json:"content"`
	Reasoning   string                  `gorm:"type:text" json:"reasoning,omitempty"`
	ToolBatchID uint                    `gorm:"index;not null;default:0" json:"toolBatchId,omitempty"` // 工具行所属的 assistant 行；旧记录为 0。
	ToolName    string                  `gorm:"size:128" json:"toolName,omitempty"`
	ToolArgs    string                  `gorm:"type:text" json:"toolArgs,omitempty"`
	Meta        string                  `gorm:"type:text" json:"meta,omitempty"`
	Attachments []OpsAgentAttachmentRef `gorm:"serializer:json;type:text" json:"attachments,omitempty"`
	References  []OpsAgentRef           `gorm:"serializer:json;type:text" json:"references,omitempty"`
	// ReferenceContext 发送时生成的面板资源事实快照（模型上下文用，不返回前端）。
	ReferenceContext string    `gorm:"type:text" json:"-"`
	CreatedAt        time.Time `json:"createdAt"`
}

// OpsAgentFileChange 会话文件变更记录：write_file / edit_file 成功执行时落一行完整原始参数。
// 为什么不复用消息表的 ToolArgs：那里为控制体积做了脱敏+截断（2000 字符、content 4000 字符），
// 长文件内容会残缺，导出的回退清单还原不了文件。这里存完整参数，回退时导出成 md 交给模型/用户。
// ToolMessageID 关联触发本次变更的工具消息行（同一 callId 可能重试，以最后一行为准）。
type OpsAgentFileChange struct {
	ID            uint      `gorm:"primaryKey" json:"id"`
	SessionID     uint      `gorm:"index:idx_ops_file_change_session" json:"sessionId"`
	ToolMessageID uint      `gorm:"index" json:"toolMessageId"`
	Tool          string    `gorm:"size:32" json:"tool"` // write_file | edit_file
	Path          string    `gorm:"size:1024" json:"path"`
	HostID        uint      `json:"hostId"`
	Arguments     string    `gorm:"type:text" json:"-"` // 完整原始参数 JSON（含 content / old_string / new_string）
	CreatedAt     time.Time `json:"createdAt"`
}

// OpsAgentQueueItem 会话排队中的待发送消息：会话运行中用户仍可继续输入，
// 消息先落到这张表（页面刷新/关闭/切后台都不丢），当前一轮结束后由 runner 逐条取出，
// 每次只把队首一条转成用户消息并继续下一轮（不会一次性把整队全部塞给模型）。
// Priority=true 是「立即发送」产生的优先项：即使会话刚被中断/出错，也会立即下发。
type OpsAgentQueueItem struct {
	ID          uint                    `gorm:"primaryKey" json:"id"`
	SessionID   uint                    `gorm:"index" json:"sessionId"`
	Content     string                  `gorm:"type:text" json:"content"`
	Priority    bool                    `json:"priority"`
	Attachments []OpsAgentAttachmentRef `gorm:"serializer:json;type:text" json:"attachments,omitempty"`
	References  []OpsAgentRef           `gorm:"serializer:json;type:text" json:"references,omitempty"`
	// ReferenceContext 入队时的资源事实快照，出队转消息时原样使用（排队期间目录变化不回溯）。
	ReferenceContext string    `gorm:"type:text" json:"-"`
	CreatedAt        time.Time `json:"createdAt"`
}

// OpsAgentDraft 会话暂存区：放输入框里来不及发送、或被「编辑排队消息」换下来的内容。
// 存服务端而不是浏览器 localStorage：换一台电脑打开同一个会话也能看到并点回输入框继续编辑。
// 按会话归属（与附件一致）：排队消息里的图片/文件只能回到原来那个会话。
type OpsAgentDraft struct {
	ID          uint                    `gorm:"primaryKey" json:"id"`
	SessionID   uint                    `gorm:"index" json:"sessionId"`
	Content     string                  `gorm:"type:text" json:"content"`
	Attachments []OpsAgentAttachmentRef `gorm:"serializer:json;type:text" json:"attachments,omitempty"`
	References  []OpsAgentRef           `gorm:"serializer:json;type:text" json:"references,omitempty"`
	CreatedAt   time.Time               `json:"createdAt"`
	UpdatedAt   time.Time               `json:"updatedAt"`
}

// OpsAgentMemory 智能体持久记忆：跨会话生效。Scope=global 全局事实 / host 主机事实（RefID=主机ID）。
type OpsAgentMemory struct {
	Kind      string     `json:"kind"` // fact | preference | dependency | procedure | success | failure
	Source    string     `json:"source"` // session:<id> | mcp；只由服务端填写
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	ID        uint      `gorm:"primaryKey" json:"id"`
	Scope     string    `gorm:"size:16;index" json:"scope"` // global | host
	RefID     string    `gorm:"size:32;index" json:"refId"` // host 作用域的主机 ID
	Key       string    `gorm:"size:255" json:"key"`
	Content   string    `gorm:"type:text" json:"content"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// OpsAgentKnowledge 运维知识库：人工维护的操作规范/手册/约定（区别于智能体自己积累的记忆），
// 供会话中经 kb_search / kb_read 内建工具查阅。Persistent=true 的条目为「常驻知识」，
// 每次会话（含事件与巡检会话）的系统提示词全量携带；注入总量有字符上限保护（见 opsagent/knowledge.go）。
type OpsAgentKnowledge struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	Title      string    `gorm:"size:255" json:"title"`
	Tags       string    `gorm:"size:255" json:"tags"` // 逗号分隔，便于检索
	Content    string    `gorm:"type:text" json:"content"`
	Persistent bool      `json:"persistent"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// OpsAgentJob 运维会话的后台命令任务。host_exec 前台阻塞等待超时后转后台：
// 面板继续持有 SSH 连接采集输出，命令结束时以完成通知唤醒会话；
// 会话本轮结束前必须用 await 等待或用 cancel 终止，不能把任务悬空。
type OpsAgentJob struct {
	ID        uint   `gorm:"primaryKey" json:"id"`
	SessionID uint   `gorm:"index" json:"sessionId"`
	Kind      string `gorm:"size:16" json:"kind"` // command
	HostID    uint   `json:"hostId"`
	HostName  string `gorm:"size:255" json:"hostName"`
	Command   string `gorm:"type:text" json:"command"`
	// Status running | completed | failed | cancelled | interrupted
	Status string `gorm:"size:16;index" json:"status"`
	// Background 是否已经越过前台阻塞等待（只有后台任务会出现在工作台列表/通知里）。
	Background bool `json:"background"`
	ExitCode   int  `json:"exitCode"`
	// Output 只保留有界尾部（防止一次输出把库撑大）；前端列表只回传更短的 Tail。
	Output string `gorm:"type:text" json:"-"`
	Error  string `gorm:"type:text" json:"error"`
	// BlockingWaitSec 本次前台阻塞等待秒数（转后台时记录，便于 UI 说明为什么转后台）。
	BlockingWaitSec int `json:"blockingWaitSec"`
	// ToolMessageID / ToolCallID 用于后台状态变化时回写触发它的工具行。
	ToolMessageID uint       `gorm:"index" json:"-"`
	ToolCallID    string     `gorm:"size:64" json:"-"`
	NotifiedAt    *time.Time `gorm:"index" json:"-"` // nil=完成通知尚未送达父会话
	StartedAt     time.Time  `json:"startedAt"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}
