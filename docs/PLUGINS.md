> 本文是 README 的详细附录：外部插件结构、SDK 用法、参考实现与插件页国际化约定。

# 插件开发（详解）

外部插件 = `plugin.yaml + main.go`（可含 `dist/` 前端页），打进 zip 在「插件」页安装，也可直接填 GitHub 仓库地址（`owner/repo` 或仓库/Release 的 zip 直链）在线拉取（仓库需公开、插件文件在根目录）：

```yaml
# plugin.yaml
id: my-plugin
name: 我的插件
version: 0.1.0
menu:
  - title: 我的页面
    path: /
i18n:
  en-US:
    name: My Plugin
    description: My first ZJPanel plugin
    menu:
      "/": My Page
```

```go
// main.go（Yaegi 解释执行，可用全部标准库）
package main

import sdk "zjpanel/backend/sdk/plugin"

type P struct{ ctx sdk.Context }

func New() sdk.Plugin { return &P{} }

func (p *P) Meta() sdk.Meta {
	return sdk.Meta{ID: "my-plugin", Name: "我的插件", Version: "0.1.0",
		Menu: []sdk.Menu{{Title: "我的页面", Path: "/"}}}
}
func (p *P) OnInit(ctx sdk.Context) error {
	p.ctx = ctx
	ctx.RegisterMCPTool("hello", "打个招呼",
		map[string]any{"type": "object", "properties": map[string]any{
			"name": map[string]any{"type": "string"}}},
		func(args map[string]any) (string, error) { return "hello " + args["name"].(string), nil })
	ctx.SubscribeEvent("sitecheck.down", func(payload map[string]any) { /* 告警 */ })
	return nil
}
func (p *P) OnShutdown() {}
```

参考实现：`backend/plugins/notifywebhook/`（Webhook 通知：事件订阅 + MCP 工具 + 声明式设置）；`backend/plugins/cloudflare/`（第三方 API 代理型插件：凭证设置 + 域名/DNS 管理页 + 六个精选 MCP 工具，并在设置开启时继承 Cloudflare 官方 MCP 的 search/execute；前端页在 `plugin-assets/cloudflare/dist/`）；`backend/plugins/browser/`（编译内置插件：直接用 chromedp 驱动镜像内置无头 Chromium，提供 `browser_admin` MCP 工具与插件页，不依赖外部浏览器）。

### 菜单角标

插件可以给自己的侧栏菜单项加一个数字角标（红底数字，超 99 显示 99+），适合「未读条数 / 运行中实例数 / 已打开标签页数」这类运行时状态：

```go
func (p *P) OnInit(ctx sdk.Context) error {
	ctx.SetMenuBadge(3) // >0 显示；<=0 清除
	return nil
}
```

角标是纯运行时状态，不落库；插件每次变化时调用一次即可，面板通过 `plugin-menu` WS 主题实时推力给已打开的面板页面。插件停用、重启或面板重启后角标自动归零。

`backend/plugins/browser/` 就是用它展示「浏览器已打开标签页数」：启动/打开/关闭/停止/空闲回收时同步 `len(tabs)`。
`backend/plugins/cronjobs/`（定时任务）与 `backend/plugins/webhooks/` 用它展示「进行中的执行数」：每次触发执行 +1、收尾时 -1，全部结束自动清除；短命令可能在角标还没发出时已结束，所以两个插件都用递增序号丢弃乱序下发，避免旧值把清零覆盖回去。

### 插件国际化

- 插件名称、描述、菜单、设置项的英文覆盖：`plugin.yaml` 的 `i18n` 块，或 `sdk.Meta.I18n`（字段同构，`menu` 按 `path`、`settings` 按设置 `key` 覆盖）。缺省字段回落默认中文。
- 插件页（`dist/index.html`）在 `<head>` 加共享运行时，并按 `i18n/<locale>.json` 维护页面文案：
  ```html
  <script src="/plugin-shared/zjp-i18n.js" data-catalog="./i18n"></script>
  <span data-i18n="myPlugin.title">我的页面</span>
  ```
  动态字符串用 `ZJPI18n.t('myPlugin.saved', { name })`，初始化函数可包进 `ZJPI18n.ready.then(init)`；日期/数字用 `ZJPI18n.fmtDateTime/fmtNumber`。
- 插件 API 错误：`ctx.Locale(r)` 取当前请求语言（`X-ZJPanel-Locale` > `Accept-Language` > `en-US`），插件自行返回对应文案；内置插件统一用 `internal/i18n` 的错误码目录。
- MCP 工具名/参数名是稳定协议，不翻译；工具描述可在 `internal/i18n/catalog/en-US/mcp_tools_*.json` 里加 `mcp.tool.<完整工具名>.description` 英文覆盖。
