package browser

import (
	"encoding/json"
	"errors"

	"zjpanel/backend/internal/i18n"
	sdk "zjpanel/backend/sdk/plugin"
)

// registerMCP 声明浏览器域工具。工具名注册为 admin（插件前缀自动补成
// browser_admin），与面板核心域工具同构：一个 action 参数选择动作，
// 风险按动作细粒度标注，供 AI 运维智能体的观察/确认模式过滤。
func registerMCP(ctx sdk.Context, svc *Service) {
	props := map[string]any{
		"action": map[string]any{
			"type":        "string",
			"description": "动作选择。读：status/tabs/snapshot/logs/screenshot；写：open/close/navigate/back/forward/reload/click/type/press/hover/scroll/select/wait/clear_logs/stop；高危：eval",
		},
		"tabId":      map[string]any{"type": "string", "description": "标签页 ID（tabs 返回，如 t1）；省略用当前活动标签页"},
		"url":        map[string]any{"type": "string", "description": "open/navigate 的目标 URL，仅 http/https（或 about:blank）"},
		"ref":        map[string]any{"type": "string", "description": "snapshot 返回的元素引用（如 e12），页面重载或变化后失效，需重新 snapshot"},
		"selector":   map[string]any{"type": "string", "description": "CSS 选择器（与 ref 二选一）"},
		"x":          map[string]any{"type": "number", "description": "视口坐标 X（与 y 一起使用，适合 canvas 等无 DOM 目标）"},
		"y":          map[string]any{"type": "number", "description": "视口坐标 Y"},
		"text":       map[string]any{"type": "string", "description": "type 要输入的文本（走 IME 通道，支持中文）"},
		"clear":      map[string]any{"type": "boolean", "description": "type 前先清空输入框，默认 false"},
		"submit":     map[string]any{"type": "boolean", "description": "type 后按 Enter，默认 false"},
		"key":        map[string]any{"type": "string", "description": "press 按键：Enter/Tab/Escape/Backspace/Delete/ArrowUp/Down/Left/Right/Home/End/PageUp/PageDown/Space 或单个字符"},
		"modifiers":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "press 修饰键：ctrl/alt/shift/meta"},
		"deltaY":     map[string]any{"type": "integer", "description": "scroll 纵向像素，正数向下，默认 600"},
		"value":      map[string]any{"type": "string", "description": "select 下拉选项的 value（或显示文本）"},
		"ms":         map[string]any{"type": "integer", "description": "wait 等待毫秒数，默认 1000，上限 30000"},
		"limit":      map[string]any{"type": "integer", "description": "logs 返回条数，默认 100，上限 300"},
		"expression": map[string]any{"type": "string", "description": "eval 要执行的 JavaScript 表达式（高危，需 admin Key + confirm）"},
		"maxChars":   map[string]any{"type": "integer", "description": "snapshot 页面文本上限，默认 8000"},
		"maxElements": map[string]any{
			"type": "integer", "description": "snapshot 可交互元素上限，默认 120",
		},
		"fullPage": map[string]any{"type": "boolean", "description": "screenshot 是否整页（默认仅视口）"},
		"quality":  map[string]any{"type": "integer", "description": "screenshot JPEG 质量 20-95，默认 75"},
		"confirm":  map[string]any{"type": "boolean", "description": "eval 等危险动作必须显式传 true"},
	}
	actions := map[string]sdk.MCPActionSpec{
		"status":     {Mutating: false, Scope: "read", Desc: "浏览器可用性、运行态、标签页与最近操作"},
		"tabs":       {Mutating: false, Scope: "read", Desc: "列出标签页（自动收录页面新开的标签页）"},
		"open":       {Mutating: true, Scope: "write", Desc: "新建标签页（首次调用会自动启动浏览器）"},
		"close":      {Mutating: true, Scope: "write", Desc: "关闭标签页"},
		"navigate":   {Mutating: true, Scope: "write", Desc: "导航到 URL"},
		"back":       {Mutating: true, Scope: "write", Desc: "后退"},
		"forward":    {Mutating: true, Scope: "write", Desc: "前进"},
		"reload":     {Mutating: true, Scope: "write", Desc: "刷新页面"},
		"snapshot":   {Mutating: false, Scope: "read", Desc: "读取页面文本与可交互元素引用"},
		"click":      {Mutating: true, Scope: "write", Desc: "点击元素或坐标"},
		"type":       {Mutating: true, Scope: "write", Desc: "向输入框输入文本"},
		"press":      {Mutating: true, Scope: "write", Desc: "发送按键"},
		"hover":      {Mutating: false, Scope: "read", Desc: "鼠标悬停到元素或坐标"},
		"scroll":     {Mutating: false, Scope: "read", Desc: "滚动页面或把元素滚入视野"},
		"select":     {Mutating: true, Scope: "write", Desc: "选择下拉框选项"},
		"wait":       {Mutating: false, Scope: "read", Desc: "等待毫秒数或等待元素出现"},
		"eval":       {Mutating: true, Destructive: true, Scope: "admin", Desc: "在页面执行 JavaScript（高危）"},
		"logs":       {Mutating: false, Scope: "read", Desc: "读取控制台/JS 异常/网络失败"},
		"clear_logs": {Mutating: false, Scope: "read", Desc: "清空当前标签页的诊断日志"},
		"screenshot": {Mutating: false, Scope: "read", Desc: "截图落盘并返回路径"},
		"stop":       {Mutating: true, Scope: "write", Desc: "关闭浏览器进程"},
	}

	ctx.RegisterMCPToolWithOptions("admin",
		"操作面板内置的无头 Chromium 浏览器（插件自带，不依赖外部浏览器或扩展）。"+
			"首次调用会自动启动浏览器；url 仅允许 http/https/about:blank。"+
			"浏览器与面板同进程、同网络命名空间：宿主网络模式（network_mode: host 或非容器部署）下 127.0.0.1 就是宿主机，容器自带网络时只是容器自己。"+
			"受管主机标注「与面板同机」时，优先用它直接打开其本机服务，不要绕到 host_exec 里 curl。"+
			"推荐流程：action=status 确认可用 → action=open/navigate 打开页面 → action=snapshot 取得页面文本与元素 ref"+
			"（页面变化后 ref 失效，需重新 snapshot）→ action=click/type/press/select。"+
			"截图用 action=screenshot，返回面板本机文件路径，可再用 read_file（不要带 hostId）查看。"+
			"控制台与网络诊断用 action=logs；eval 为高危动作，需要 admin Key 且 confirm=true。",
		map[string]any{
			"type":       "object",
			"properties": props,
			"required":   []string{"action"},
		},
		sdk.MCPToolOptions{
			Category: "browser",
			Actions:  actions,
		},
		func(args map[string]any) (string, error) {
			action := str(args["action"])
			out, err := svc.Do(action, args)
			if err != nil {
				return "", errors.New(i18n.LocalizeDetail(i18n.LastSeen(), err))
			}
			b, err := json.Marshal(out)
			if err != nil {
				return "", i18n.Wrap(err, "plugin.browser.error.encode_result", nil)
			}
			return string(b), nil
		})
}
