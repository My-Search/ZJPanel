// Package plugin 是 ZJPanel 的插件 SDK（稳定接口）。
// 外部插件以 Go 源码形态安装（plugin.yaml + main.go），由独立子进程解释运行；
// 插件通过 Context 声明能力：HTTP 路由、菜单、设置、cron、MCP 工具、事件订阅、
// 证书 DNS 提供商与部署目标。所有 MCP 工具聚合到面板唯一 /mcp 端点对外提供。
package plugin

import (
	"context"
	"errors"
	"net/http"
)

// ErrExecTimeout 命令执行超时哨兵错误（SSHExec 超时返回包装此错误，用 errors.Is 判定）。
var ErrExecTimeout = errors.New("执行超时")

// ErrExecStopped 命令被调用方主动停止的哨兵错误（可取消执行被 ctx 取消时返回包装此错误）。
var ErrExecStopped = errors.New("执行已停止")

// Plugin 插件入口接口。
type Plugin interface {
	Meta() Meta
	OnInit(ctx Context) error
	OnShutdown()
}

// Meta 插件元数据（plugin.yaml 同构；内置插件在代码里声明）。
type Meta struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	// Icon 为 kebab-case 图标名（与 menu.icon 同一图标池），用于插件卡片与侧栏菜单展示。
	Icon string `json:"icon,omitempty" yaml:"icon,omitempty"`
	// Description 描述插件整体能力（含 iframe 前端页），用于插件列表与设置页。
	Description string `json:"description"`
	// MCPToolsSummary 只描述 MCP 工具面，作为收纳组说明下发给模型与 MCP 页。
	// 必须与实际注册的工具一致：Description 里写着但没注册成工具的能力不要写进来，
	// 否则模型会照着描述去调用不存在的工具。留空表示不展示组说明。
	MCPToolsSummary string       `json:"mcpToolsSummary,omitempty" yaml:"mcpToolsSummary"`
	Permissions     []string     `json:"permissions,omitempty"` // 外部插件必须在清单中声明权限，管理员按包授权
	Menu            []Menu       `json:"menu,omitempty"`
	Settings        []SettingDef `json:"settings,omitempty"`
	// NotifyTypes 声明插件可能发出的通知类型。宿主统一加 "<插件ID>." 命名空间，
	// 在面板通知设置中展示标题/描述，并按 Default 决定管理员未显式设置时是否外发。
	// 声明需同时具备 notify.send 权限（外部插件）。
	NotifyTypes []NotifyType `json:"notifyTypes,omitempty" yaml:"notifyTypes,omitempty"`

	// I18n 语言覆盖层：key 为 locale（如 en-US），缺省字段回落上面的默认中文。
	// 外部 plugin.yaml 同构（yaml 解析同样支持 i18n 块）。
	I18n map[string]MetaI18n `json:"i18n,omitempty" yaml:"i18n,omitempty"`
}

// MetaI18n 插件元数据的单语言覆盖。列表型贡献按稳定键覆盖：
// Menu 用 path，Settings 用 setting key，避免数组顺序在翻译时漂移。
type MetaI18n struct {
	Name            string                    `json:"name,omitempty" yaml:"name,omitempty"`
	Description     string                    `json:"description,omitempty" yaml:"description,omitempty"`
	MCPToolsSummary string                    `json:"mcpToolsSummary,omitempty" yaml:"mcpToolsSummary,omitempty"`
	Menu            map[string]string         `json:"menu,omitempty" yaml:"menu,omitempty"`         // path -> title
	Settings        map[string]SettingI18n    `json:"settings,omitempty" yaml:"settings,omitempty"` // key -> title/help
	NotifyTypes     map[string]NotifyTypeI18n `json:"notifyTypes,omitempty" yaml:"notifyTypes,omitempty"`
}

// NotifyType 插件声明的一种通知类型。Key 在插件内唯一，宿主拼为 "<pluginID>.<Key>"。
// Default 表示管理员未显式设置时，是否默认向邮件/企业微信/钉钉/飞书等外发渠道投递；
// 站内信始终记录，不受该开关影响。
//
// 示例（plugin.yaml）：
//
//	notifyTypes:
//	  - key: job_failed
//	    title: 任务执行失败
//	    description: Webhook 任务执行失败时通知
//	    level: error
//	    default: true
//
// 外部插件声明 notifyTypes 时必须同时申请 notify.send 权限。
type NotifyType struct {
	Key         string `json:"key" yaml:"key"`
	Title       string `json:"title" yaml:"title"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Level       string `json:"level,omitempty" yaml:"level,omitempty"`     // info | warn | error，默认 info
	Default     bool   `json:"default,omitempty" yaml:"default,omitempty"` // 未显式设置时是否默认开启外发
}

// NotifyTypeI18n 通知类型的单语言覆盖。
type NotifyTypeI18n struct {
	Title       string `json:"title,omitempty" yaml:"title,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// SettingI18n 设置项的单语言覆盖。OptionLabels 只覆盖显示标签，存储值仍是 Options 原值。
type SettingI18n struct {
	Title        string            `json:"title,omitempty" yaml:"title,omitempty"`
	Help         string            `json:"help,omitempty" yaml:"help,omitempty"`
	OptionLabels map[string]string `json:"optionLabels,omitempty" yaml:"optionLabels,omitempty"`
}

// Menu 菜单贡献：前端侧边栏项，页面为 /plugin-assets/<id>/（iframe 承载）。
type Menu struct {
	Title string `json:"title" yaml:"title"`
	Icon  string `json:"icon,omitempty" yaml:"icon"`
	Path  string `json:"path" yaml:"path"` // 相对插件页内路由，如 / 或 /config
}

// SettingDef 声明式设置项（前端自动渲染表单，值存面板 DB）。
type SettingDef struct {
	Key     string   `json:"key" yaml:"key"`
	Title   string   `json:"title" yaml:"title"`
	Type    string   `json:"type" yaml:"type"` // text | textarea | password | select | switch
	Default string   `json:"default,omitempty" yaml:"default"`
	Help    string   `json:"help,omitempty" yaml:"help"`
	Options []string `json:"options,omitempty" yaml:"options"` // select 用：存储值
	// OptionLabels select 的显示标签（value -> label），缺省用 Options 原值显示。
	OptionLabels map[string]string `json:"optionLabels,omitempty" yaml:"optionLabels"`
}

// FieldDef 表单字段（DNS 提供商凭证 / 部署目标参数共用）。
type FieldDef struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Type     string `json:"type"` // text | password | select
	Default  string `json:"default,omitempty"`
	Help     string `json:"help,omitempty"`
	Required bool   `json:"required"`
}

// DNSProvider 插件实现的最小 DNS 挑战接口（与 ACME 库对齐）。
type DNSProvider interface {
	Present(ctx context.Context, domain, token, keyAuth string) error
	CleanUp(ctx context.Context, domain, token, keyAuth string) error
}

// DeployArgs 部署目标入参。
type DeployArgs struct {
	TaskID   uint
	Domains  []string
	CertPEM  []byte
	KeyPEM   []byte
	NotAfter string // 2006-01-02
	Config   map[string]any
}

// MCPActionSpec 插件域工具的分动作风险（与面板内置域工具同构）。
type MCPActionSpec struct {
	Mutating    bool   `json:"mutating"`
	Destructive bool   `json:"destructive"`
	LongRunning bool   `json:"longRunning"`
	Scope       string `json:"scope,omitempty"` // read | write | admin
	Desc        string `json:"desc,omitempty"`
}

// MCPToolOptions 插件 MCP 工具的风险与分类元数据。
type MCPToolOptions struct {
	Mutating    bool                     `json:"mutating"`
	Destructive bool                     `json:"destructive"`
	LongRunning bool                     `json:"longRunning"`
	Category    string                   `json:"category,omitempty"`
	Actions     map[string]MCPActionSpec `json:"actions,omitempty"`
}

// InheritedMCP 插件继承的远程 MCP Server 声明（如 Cloudflare 官方 MCP）。
// 面板在插件启用后连接远端、拉取工具清单，注册到 plugin:<插件ID> 收纳组，
// AI 运维 Agent 与外部 /mcp 客户端都可用；不进入设置页「外部 MCP」配置。
//
// 凭据（Token/Headers）由插件从自身设置读取后传入，面板只在内存中使用，
// 不落库、不回显；远端不可用不影响插件启用。
type InheritedMCP struct {
	ID   string `json:"id"`   // 插件内稳定标识（工具名与快照文件名），只允许小写字母/数字/下划线，1-24 位
	Name string `json:"name"` // 展示名（工具描述与状态）

	Transport string `json:"transport"` // http（Streamable HTTP）| sse；不支持 stdio
	URL       string `json:"url"`

	AuthMode   string            `json:"authMode"`   // none | bearer | header
	Token      string            `json:"token"`      // 明文（仅内存）
	AuthHeader string            `json:"authHeader"` // AuthMode=header 时的头名
	Headers    map[string]string `json:"headers"`    // 明文附加头

	TimeoutSec   int    `json:"timeoutSec"`   // 单次调用超时，默认 30，范围 5-120
	Proxy        string `json:"proxy"`        // http(s) 代理（可选）
	AllowPrivate bool   `json:"allowPrivate"` // 允许连私网/回环（自建 MCP 时打开）

	// ReadOnlyTools 显式声明为只读的远端工具名。未列出的工具一律按处置类处理
	// （不信任远端 annotations）。
	ReadOnlyTools []string `json:"readOnlyTools"`
	// MaxTools 工具数上限；0 取默认 100，超过上限直接拒绝同步（防止全量模式灌入数千工具）。
	MaxTools int `json:"maxTools"`
}

// Context 插件运行时上下文。注册类方法仅在 OnInit 内使用，实例停止后由宿主统一回收。
type Context interface {
	Logf(format string, args ...any)
	DataDir() string // 原生插件数据目录
	// ReadFile / WriteFile 读写插件私有目录内的相对路径；Fetch 仅向公网 HTTPS 发请求。
	// 外部插件无法直接导入 os 或使用 http.Client。
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte) error
	Fetch(method, url string, headers map[string]string, body []byte) (int, []byte, error)

	// Locale 返回插件 HTTP 请求的协商语言（"zh-CN" / "en-US"）：
	// 优先级 X-ZJPanel-Locale > ?locale= > Accept-Language > en-US。
	// 外部插件可据此返回自己的翻译；内置插件可直接用 internal/i18n 的 T。
	Locale(r *http.Request) string

	SettingGet(key string) (string, error)
	SettingSet(key, value string) error

	// RegisterRoute 注册插件 API（自动挂在 /api/plugin/<id>/ 前缀下，需面板登录态）。
	RegisterRoute(method, path string, h http.HandlerFunc)
	// RegisterPublicRoute 注册免鉴权公开路由（挂在 /api/pub/plugin/<id>/ 前缀下）。
	// 用于外部服务回调场景（如 CI 系统 POST webhook），安全性由插件自行校验（签名/令牌）。
	RegisterPublicRoute(method, path string, h http.HandlerFunc)
	// RegisterCron 注册定时任务（标准 5 段 cron）。
	RegisterCron(spec string, fn func())
	// RegisterMCPToolWithOptions 声明 MCP 工具（聚合到面板唯一 /mcp；名称自动加 <pluginId>_ 前缀）。
	// 必须显式声明风险元数据；只读工具务必 Mutating=false。
	RegisterMCPToolWithOptions(name, description string, inputSchema map[string]any, opts MCPToolOptions, handler func(args map[string]any) (string, error))
	// RegisterInheritedMCP 声明一个由插件继承的远程 MCP Server（如官方 MCP）。
	// 面板在插件启用后连接远端拉取工具清单，并以 <插件ID>_<def.ID>_<工具名> 注册到
	// plugin:<插件ID> 收纳组，AI 运维 Agent 与外部 /mcp 客户端都可用。
	// 凭据由插件从自身设置读取后传入，面板只在内存中使用、不落库；远端不可用不会
	// 影响插件启用。配置变更随插件设置保存（设置保存会重启插件）自动重新同步。
	RegisterInheritedMCP(def InheritedMCP) error
	// SubscribeEvent 订阅面板事件（sitecheck.down / sitecheck.up / cert.issued / cert.expiring / cert.failed / site.created 等）。
	SubscribeEvent(topic string, fn func(payload map[string]any))
	// SetMenuBadge 设置插件菜单项上的数字角标（如「浏览器正在运行且打开了 N 个标签页」）。
	// 只影响侧边栏展示，纯运行时状态、不落库；插件停用/重启后自动清除。
	// count<=0 清除角标；超过 999 按 999 下发，前端超过 99 显示 99+。
	SetMenuBadge(count int)
	// RegisterDNSProvider 注册证书 DNS 提供商（出现在申请向导中）。
	RegisterDNSProvider(name, title string, fields []FieldDef, factory func(cfg map[string]string) (DNSProvider, error))
	// RegisterDeployTarget 注册证书部署目标。
	RegisterDeployTarget(typ, title string, fields []FieldDef, runner func(args DeployArgs) (string, error))
	// Notify 发送统一通知：站内信必记录；邮件/企业微信/钉钉/飞书按面板「通知设置」的
	// 渠道订阅决定是否外发。插件应在 Meta().NotifyTypes 中声明可能发出的类型，
	// 宿主使用 "<插件ID>.<Key>" 作为最终类型名（内置插件沿用已有核心类型时可直接传核心类型）。
	// level 取 info|warn|error；未声明的类型仍可发送，但外发订阅默认关闭。
	Notify(nType, level, title, body string)
	// SSHExec 在主机页中已保存的主机上执行命令（非交互；登录 shell 包裹，PATH 与手动开终端一致）。
	// 目标主机 Agent 在线且支持 exec 时优先走 Agent 通道（不依赖 SSH 密码/密钥），否则回退 SSH。
	// hostID 为主机管理中的 ID；timeoutSec<=0 按 3600 处理。
	// 返回 stdout+stderr 合并输出与远端退出码；连接失败/超时 exitCode=-1，
	// 超时错误可用 errors.Is(err, ErrExecTimeout) 判定。
	SSHExec(hostID uint, command string, timeoutSec int) (output string, exitCode int, err error)

	// SSHExecStream 与 SSHExec 相同，但把 stdout+stderr 合并输出分块实时回调给 sink，
	// 供插件展示进行中的执行日志。sink 可能被并发调用（stdout/stderr 各一路），
	// 且可能在函数返回后仍收到尾部数据，回调内需自行加锁并容忍迟到写入。
	// timeoutSec<=0 表示不设超时。超时/连接失败 exitCode=-1，超时错误可用
	// errors.Is(err, ErrExecTimeout) 判定。
	SSHExecStream(hostID uint, command string, timeoutSec int, sink func(chunk []byte)) (exitCode int, err error)

	// SSHExecStreamCtx 与 SSHExecStream 相同，但额外接受 ctx：ctx 取消时会真正结束远端命令
	// （按 pid 文件回收整棵进程树，先 TERM 让脚本清理、超时再 KILL，确认退出后才返回），
	// 而不是只断开连接留下还在跑的部署。错误可用 errors.Is(err, ErrExecStopped) 判定（用于面板「停止执行」）。
	// 通道选路同 SSHExec：Agent 在线且支持 exec 优先走 Agent，否则回退 SSH。
	// ctx 为 nil 时等价于 SSHExecStream。
	SSHExecStreamCtx(ctx context.Context, hostID uint, command string, timeoutSec int, sink func(chunk []byte)) (exitCode int, err error)

	// HostPath 把面板容器内的路径换算成宿主机路径（容器部署时 /data 等挂载点
	// 在宿主机上是另一个路径）。非容器部署或路径不在任何挂载点内时原样返回。
	// 插件把「文件已写到磁盘」的路径交给模型/用户时必须过一遍：模型的文件工具
	// 作用于宿主机文件系统，直接给容器内路径会读不到。
	HostPath(p string) string
}
