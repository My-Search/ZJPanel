// Package browser 内置插件：Agent浏览器（面板自带的无头浏览器）。
//
// 与「外接 Chrome/Edge 扩展」的方案不同，这里由面板进程直接拉起镜像内置的
// Chromium（Windows/macOS 开发环境自动找本机 Chrome/Edge），页面跑在面板容器里，
// 不需要人工浏览器在线，也不开放任何浏览器调试端口。
//
// 能力：
//   - AI 运维智能体经 MCP 工具 browser_admin 打开页面、读取快照、点击/输入/按键、
//     执行 JS、截图（截图落盘返回路径，模型可再用 read_file 查看）；
//   - 插件页 /plugin-assets/browser/ 实时查看标签页、画面、页面文本与操作时间线；
//   - 空闲自动回收浏览器进程，插件停用/设置变更时立即关闭。
//
// 浏览器进程生命周期由 internal 化在插件内的 chromedp 客户端管理；MCP 工具按
// 插件归属自动归入 plugin:browser 组，沿用面板插件工具的统一收纳与风险门控。
package browser

import (
	sdk "zjpanel/backend/sdk/plugin"
)

// Plugin Agent浏览器插件：面板自带的编译内置插件。
type Plugin struct {
	ctx sdk.Context
	svc *Service
}

// New 构造插件（boot 装配时注册，生命周期与面板一致）。
func New() sdk.Plugin {
	return &Plugin{}
}

func (p *Plugin) Meta() sdk.Meta {
	return sdk.Meta{
		ID:      "browser",
		Name:    "Agent浏览器",
		Version: "0.1.1",
		Icon:    "global",
		Description: "Agent浏览器：面板自带的无头 Chromium，AI 运维智能体通过 browser_admin MCP 工具打开网页、" +
			"读取页面快照、点击/输入/滚动、执行 JS 与截图；插件页可实时查看标签页、画面与操作时间线。" +
			"不依赖外部浏览器或浏览器扩展，容器镜像内已内置 Chromium。",
		MCPToolsSummary: "1 个域工具 browser_admin，action 选择：status/tabs/open/close/navigate/back/forward/" +
			"reload/snapshot/click/type/press/hover/scroll/select/wait/eval/logs/clear_logs/screenshot/stop。" +
			"snapshot 返回页面可交互元素引用，screenshot 把 JPEG 落到面板数据目录并返回路径（可再用 read_file 查看）。",
		Permissions: []string{"http"},
		Menu:        []sdk.Menu{{Title: "Agent浏览器", Icon: "global", Path: "/"}},
		Settings: []sdk.SettingDef{
			{Key: "executable", Title: "浏览器可执行文件（可选）", Type: "text",
				Help: "留空自动查找：容器镜像内置 /usr/bin/chromium；Windows/macOS 开发环境自动找本机 Chrome 或 Edge。也可用环境变量 ZJPANEL_BROWSER_EXECUTABLE 指定。"},
			{Key: "idle_timeout_sec", Title: "空闲回收秒数", Type: "text", Default: "600",
				Help: "最后一次操作后超过该秒数自动关闭浏览器释放内存；0 表示不自动关闭。"},
			{Key: "action_timeout_sec", Title: "单动作超时秒数", Type: "text", Default: "30",
				Help: "导航、快照、截图等单个动作的最长等待时间。"},
			{Key: "max_tabs", Title: "标签页上限", Type: "text", Default: "20",
				Help: "同时保留的标签页数量上限，超出需先关闭旧标签页。"},
			{Key: "extra_args", Title: "额外启动参数", Type: "textarea",
				Help: "每行一个 Chromium 参数，例如 --proxy-server=http://127.0.0.1:7890 或 --lang=zh-CN。留空使用默认值。"},
		},
	}
}

func (p *Plugin) OnInit(ctx sdk.Context) error {
	p.ctx = ctx
	p.svc = NewService(ctx)
	p.svc.Configure()

	p.svc.RegisterRoutes(ctx)
	registerMCP(ctx, p.svc)

	// 每分钟检查一次空闲与进程存活；开着页面时不会触发，开销仅一次原子读。
	ctx.RegisterCron("*/1 * * * *", p.svc.Reap)
	ctx.Logf("Agent浏览器就绪（可执行文件探测将在首次使用时进行）")
	return nil
}

func (p *Plugin) OnShutdown() {
	if p.svc != nil {
		p.svc.Shutdown()
	}
}
