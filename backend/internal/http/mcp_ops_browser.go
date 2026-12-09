package httpapi

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"zjpanel/backend/internal/browser"
	"zjpanel/backend/internal/mcp"
)

// regBrowserAdmin 浏览器域工具：通过 Chrome/Edge 扩展操作真实标签页。
// 可见性由人工在面板「浏览器」页控制；MCP 只能看到/操作 agentVisible 的标签页。
func (s *Server) regBrowserAdmin() {
	if s.Browser == nil {
		return
	}
	props := map[string]any{
		"tabId":      map[string]any{"type": "string", "description": "标签页 ID（browser_admin tabs 返回的 id，形如 p1_42）"},
		"profileId":  map[string]any{"type": "integer", "description": "浏览器配对记录 ID；多浏览器时指定，省略用最近操作的浏览器"},
		"url":        map[string]any{"type": "string", "description": "open/navigate 的目标 URL（仅 http/https）"},
		"active":     map[string]any{"type": "boolean", "description": "open 时是否切到前台，默认 false（后台打开，避免打断人工）"},
		"ref":        map[string]any{"type": "string", "description": "snapshot 返回的元素引用（如 e12），用于 click/type/hover/scroll/select"},
		"selector":   map[string]any{"type": "string", "description": "CSS 选择器（与 ref 二选一）"},
		"x":          map[string]any{"type": "number", "description": "视口坐标 X（与 y 一起使用，适合无 DOM 的 canvas）"},
		"y":          map[string]any{"type": "number", "description": "视口坐标 Y"},
		"text":       map[string]any{"type": "string", "description": "type 要输入的文本"},
		"clear":      map[string]any{"type": "boolean", "description": "type 前先清空输入框，默认 false"},
		"submit":     map[string]any{"type": "boolean", "description": "type 后按 Enter，默认 false"},
		"key":        map[string]any{"type": "string", "description": "press 按键：Enter/Tab/Escape/Backspace/Delete/ArrowUp/Down/Left/Right/Home/End/Space 或单字符"},
		"modifiers":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "press 修饰键：ctrl/alt/shift/meta"},
		"deltaY":     map[string]any{"type": "integer", "description": "scroll 纵向滚动像素，正数向下"},
		"value":      map[string]any{"type": "string", "description": "select 下拉选项的 value"},
		"ms":         map[string]any{"type": "integer", "description": "wait 等待毫秒数，默认 1000，上限 30000"},
		"limit":      map[string]any{"type": "integer", "description": "logs 返回的最大条数，默认 100，上限 300"},
		"expression": map[string]any{"type": "string", "description": "eval 要执行的 JavaScript 表达式（高危）"},
		"maxChars":   map[string]any{"type": "integer", "description": "snapshot 页面文本上限，默认 8000"},
		"maxElements": map[string]any{
			"type": "integer", "description": "snapshot 可交互元素上限，默认 120",
		},
		"confirm": map[string]any{"type": "boolean", "description": "eval 等危险动作必须显式传 true"},
	}
	s.regDomainTool("browser_admin", "browser",
		"浏览器自动化（通过已配对的 Chrome/Edge 扩展操作真实标签页）。"+
			"只有「对 Agent 可见」的标签页会被列出和操作：人工打开/新增的标签页默认不可见，需人工在面板「浏览器」页打开可见性；Agent 用 open 新建的标签页默认可见。"+
			"建议流程：action=tabs 获取 tabId → action=snapshot 取得页面文本、可交互元素 ref 与诊断摘要 → click/type/press；截图使用独立工具 browser_screenshot；控制台/网络错误用 action=logs 读取（Agent open 的新标签从 about:blank 起就附加调试器，首屏错误可捕获；已存在标签首次附加前的事件需先 reload）",
		props, []mcpDomainAction{
			{Name: "status", Desc: "查看扩展连接与可见标签页摘要"},
			{Name: "tabs", Desc: "列出对 Agent 可见的标签页"},
			{Name: "open", Desc: "打开新标签页（默认对 Agent 可见、后台打开）", Mut: true},
			{Name: "activate", Desc: "把标签页切到前台，便于人工观看", Mut: true},
			{Name: "close", Desc: "关闭标签页", Mut: true},
			{Name: "navigate", Desc: "标签页导航到 URL", Mut: true},
			{Name: "back", Desc: "后退", Mut: true},
			{Name: "forward", Desc: "前进", Mut: true},
			{Name: "reload", Desc: "刷新页面", Mut: true},
			{Name: "snapshot", Desc: "读取页面 URL/标题/可见文本与可交互元素（ref，仅当前页面有效）"},
			{Name: "click", Desc: "点击元素（ref/selector）或视口坐标（x/y）", Mut: true},
			{Name: "type", Desc: "向输入框输入文本，可清空/回车提交", Mut: true},
			{Name: "press", Desc: "发送按键（Enter/Tab/方向键等）", Mut: true},
			{Name: "hover", Desc: "悬停元素或坐标", Mut: true},
			{Name: "scroll", Desc: "滚动页面像素或把元素滚入视野", Mut: true},
			{Name: "select", Desc: "选择下拉框选项", Mut: true},
			{Name: "wait", Desc: "等待毫秒数或等待元素出现", Long: true},
			{Name: "logs", Desc: "读取控制台/JS 异常/网络失败记录（调试用）"},
			{Name: "clear_logs", Desc: "清空控制台/网络日志", Mut: true},
			{Name: "eval", Desc: "在页面执行 JavaScript（高危，需 admin Key + confirm）", Dest: true},
		}, func(action string, args map[string]any) (string, error) {
			profileID := mcpUint(args, "profileId")
			tabRef := browserTabRef(args)
			switch action {
			case "status":
				return mcpJSON(s.Browser.AgentState())
			case "tabs":
				return mcpJSON(map[string]any{"tabs": s.Browser.AgentTabs(profileID)})
			case "open":
				rawURL := mcpStr(args, "url")
				active := false
				if v, ok := args["active"].(bool); ok {
					active = v
				}
				tab, err := s.Browser.OpenTab(profileID, rawURL, browser.SourceAgent, true, active, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true, "tab": tab})
			case "activate":
				tab, err := s.Browser.ActivateTab(tabRef, profileID, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true, "tab": tab})
			case "close":
				if err := s.Browser.CloseTab(tabRef, profileID, browser.SourceAgent); err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true})
			case "navigate":
				res, err := s.Browser.Navigate(tabRef, profileID, mcpStr(args, "url"), browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "back", "forward", "reload":
				res, err := s.Browser.History(tabRef, profileID, action, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "snapshot":
				res, err := s.Browser.Snapshot(tabRef, profileID, mcpInt(args, "maxChars"), mcpInt(args, "maxElements"), browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "click":
				target, err := browserTarget(args)
				if err != nil {
					return "", err
				}
				res, err := s.Browser.Click(tabRef, profileID, target, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "type":
				target, _ := browserTarget(args)
				if target == nil {
					target = map[string]any{}
				}
				text := mcpStr(args, "text")
				clear := pfBool(args["clear"])
				submit := pfBool(args["submit"])
				if text == "" && !clear && !submit {
					return "", fmt.Errorf("type 需要 text（或 clear/submit）")
				}
				res, err := s.Browser.Type(tabRef, profileID, target, text, clear, submit, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "press":
				key := mcpStr(args, "key")
				if key == "" {
					return "", fmt.Errorf("press 需要 key")
				}
				res, err := s.Browser.Press(tabRef, profileID, key, mcpStrings(args, "modifiers"), browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "hover":
				target, err := browserTarget(args)
				if err != nil {
					return "", err
				}
				res, err := s.Browser.Hover(tabRef, profileID, target, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "scroll":
				target, _ := browserTarget(args)
				if target == nil {
					target = map[string]any{}
				}
				res, err := s.Browser.Scroll(tabRef, profileID, target, mcpInt(args, "deltaY"), browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "select":
				target, err := browserTarget(args)
				if err != nil {
					return "", err
				}
				value := mcpStr(args, "value")
				if value == "" {
					return "", fmt.Errorf("select 需要 value")
				}
				res, err := s.Browser.Select(tabRef, profileID, target, value, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "wait":
				res, err := s.Browser.Wait(tabRef, profileID, mcpStr(args, "selector"), mcpInt(args, "ms"), browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "logs":
				res, err := s.Browser.Logs(tabRef, profileID, mcpInt(args, "limit"), browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "clear_logs":
				res, err := s.Browser.ClearLogs(tabRef, profileID, browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			case "eval":
				res, err := s.Browser.Eval(tabRef, profileID, mcpStr(args, "expression"), browser.SourceAgent)
				if err != nil {
					return "", err
				}
				return mcpJSON(res)
			default:
				return "", fmt.Errorf("未知 action: %s", action)
			}
		})

	_ = s.MCPReg.Register(&mcp.Tool{
		Name: "browser_screenshot",
		Description: "截取浏览器标签页画面并返回 JPEG 图片内容。只对「对 Agent 可见」的标签页生效；" +
			"tabId 省略时自动选择最近操作的可见标签页。需要先 browser_admin action=open 或 action=tabs 获取可用标签页。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tabId":     map[string]any{"type": "string", "description": "标签页 ID；省略用最近操作的可见标签页"},
				"profileId": map[string]any{"type": "integer", "description": "多浏览器时指定配对记录 ID"},
				"fullPage":  map[string]any{"type": "boolean", "description": "是否截取整页（默认 false，只截视口）"},
			},
		},
		Owner:    "core",
		Category: "browser",
		RichHandler: func(args map[string]any) (*mcp.ToolResult, error) {
			shot, err := s.Browser.Screenshot(browserTabRef(args), mcpUint(args, "profileId"), pfBool(args["fullPage"]), browser.SourceAgent)
			if err != nil {
				return nil, err
			}
			meta, _ := mcpJSON(map[string]any{
				"ok": true, "tab": shot.Tab, "mimeType": shot.Mime, "bytes": len(shot.Data),
			})
			return &mcp.ToolResult{Content: []mcp.Content{
				{Type: "image", Data: base64.StdEncoding.EncodeToString(shot.Data), MimeType: shot.Mime},
				{Type: "text", Text: meta},
			}}, nil
		},
	})
}

func browserTabRef(args map[string]any) string {
	if v, ok := args["tabId"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if n := mcpInt(args, "tabId"); n > 0 {
		return strconv.Itoa(n)
	}
	return ""
}

func browserTarget(args map[string]any) (map[string]any, error) {
	out := map[string]any{}
	if v := mcpStr(args, "ref"); v != "" {
		out["ref"] = v
	}
	if v := mcpStr(args, "selector"); v != "" {
		out["selector"] = v
	}
	if _, ok := args["x"]; ok {
		out["x"] = numOf(args["x"])
	}
	if _, ok := args["y"]; ok {
		out["y"] = numOf(args["y"])
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("需要 ref、selector 或 x/y 之一")
	}
	return out, nil
}
