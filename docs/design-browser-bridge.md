# 浏览器桥（Browser Bridge）设计

> 目标：让 AI 运维智能体在**真实浏览器**里受控操作标签页，并在面板「浏览器」页实时看到 Agent 正在做什么；
> 人工打开/新增的标签页默认对 Agent 不可见，需要时由人工逐个开放。

## 1. 方案取舍

| 方案 | 结论 | 原因 |
|---|---|---|
| 面板容器内跑 headless Chromium | 不采用 | 与单二进制/单容器哲学冲突；看不到用户真实登录态；人工无法参与同一个浏览器 |
| 浏览器扩展 + 面板出站桥接 | **采用** | 扩展在用户浏览器内，天然拥有 Cookie/登录态与真实窗口；人工可随时看同一批标签页 |
| 仅用 CDP 远程调试端口 | 不采用 | 需要用户以 `--remote-debugging-port` 启动浏览器，暴露入站调试端口且容易被本机其他程序利用 |
| 仅用 content script | 不足 | 无法可靠截图、处理 iframe/键盘事件、页面无选择器时的坐标点击；扩展内 `chrome.debugger` 可覆盖完整 CDP |

## 2. 总体架构

```
┌──────────────── 用户浏览器 ────────────────┐
│  Chrome/Edge MV3 扩展                       │
│  ├─ background service worker               │
│  │   ├─ 出站 WebSocket → 面板 /api/browser/ext/ws
│  │   ├─ tabs 监听：标签页增删改/激活/移动    │
│  │   ├─ 标签元数据：owner=agent|human + 可见性│
│  │   └─ 命令分发：tabs.* / page.*            │
│  ├─ chrome.debugger（CDP）：导航/点击/输入/截图│
│  └─ popup/options：面板地址 + 配对令牌        │
└───────────────▲─────────────────────────────┘
                │ 出站 WSS（首帧 hello 带 token）
┌───────────────┴─────────────────────────────┐
│ ZJPanel 后端                                 │
│  internal/browser.Service                    │
│  ├─ profile token 校验 / 在线连接 / 指令 RPC   │
│  ├─ 标签页快照（含隐藏项，仅 UI 可读）         │
│  ├─ 可见性校验（MCP 只能操作 agentVisible）     │
│  ├─ 活动记录 ring + 截图预览缓存               │
│  └─ WS topic=browser 广播 state/activity/preview│
│  http/routes_browser.go                      │
│  ├─ 面板 UI API（登录态）                      │
│  ├─ 扩展安装包 zip（go:embed）                  │
│  └─ MCP：browser_admin / browser_screenshot    │
│  opsagent / 外部 MCP 客户端共用同一注册表        │
└───────────────▲─────────────────────────────┘
                │ /api/browser/state + WS + 预览图
┌───────────────┴─────────────────────────────┐
│ 前端 BrowserPage.vue（左侧菜单「浏览器」）      │
│  ├─ Profile / 标签页列表（人工可切换可见性）     │
│  ├─ Agent 当前操作 + 活动时间线                 │
│  └─ 页面截图实时预览                            │
└─────────────────────────────────────────────┘
```

## 3. 可见性模型（核心安全边界）

每个标签页在扩展侧有元数据：

```js
{ owner: 'agent' | 'human', agentVisible: boolean }
```

规则：

1. **人工标签默认不可见**：浏览器里人工打开、恢复、新增的标签页一律 `human + agentVisible=false`；
2. **Agent 新建标签默认可见**：MCP `browser_admin action=open` 创建的标签页 `agent + visible=true`；
3. **Agent 操作弹出的新标签继承可见性**：Agent 执行 click/type/press/select/eval 后的 2s 内，
   `target=_blank` / `window.open` 的 `openerTabId` 对应标签若已对 Agent 可见，新标签视为 Agent 操作产生、默认可见；
   人工自己点链接（不在 Agent 操作窗口内）或 opener 隐藏时，新标签仍为人工 + 不可见；
4. **人工是唯一开关**：面板标签页行的「可见性」开关调用 `POST /api/browser/tabs/:id/visibility`，
   MCP 没有“取消隐藏/枚举隐藏标签”的工具；
5. **双端校验**：面板侧所有需要 `tabId` 的 MCP 动作先查缓存，隐藏标签直接拒绝；
   扩展侧再次检查 `source=agent` 的指令，隐藏标签即使被绕过面板也无法执行。隐藏标签 ID 被猜到也无用。

标签页公开 ID 为 `p<profileId>_<nativeTabId>`，避免多浏览器/多配置时原生 tabId 冲突。

## 4. 连接与配对

- 面板 `POST /api/browser/profiles` 生成 `zbp_...` 令牌，**只返回一次明文**，数据库只存 SHA-256；
- 扩展设置页填写面板地址 + 令牌；Service Worker 出站连接
  `wss://<panel>/api/browser/ext/ws`，首帧：

```json
{ "type": "hello", "token": "zbp_...", "browser": "Google Chrome · Windows", "version": "1.0.0" }
```

- 面板回 `welcome { profileId, heartbeatSec, panelVersion }`；
- 面板每 20s 下发 `tick`，扩展回 `pong`；扩展每 20s 主动 `heartbeat`；读超时 75s；
- 同一 Profile 只保留最新连接（旧连接 4002 替换）；令牌轮换/撤销用 4001 断开，扩展进入 `auth-error` 不盲目重连；
- 扩展使用 `chrome.alarms` 30s 周期兜底：Service Worker 被回收后自动唤醒并重连。

## 5. 指令协议

面板 → 扩展：

```json
{ "type": "cmd", "id": "cmd_xxx", "method": "page.click", "params": { "tabId": 42, "source": "agent", "ref": "e3" } }
```

扩展 → 面板：

```json
{ "type": "cmdResult", "id": "cmd_xxx", "ok": true, "result": { "ok": true } }
{ "type": "event", "event": "tabs", "data": { "tabs": [ ... ] } }
{ "type": "event", "event": "preview", "data": { "tabId": 42, "data": "<jpeg base64>", "mimeType": "image/jpeg" } }
```

指令方法：

| 方法 | 说明 |
|---|---|
| `tabs.list` | 全量标签页（含人工隐藏；面板 UI 使用） |
| `tabs.open` | 新建标签页；`source=agent` 强制可见 |
| `tabs.close / activate / setVisible` | 关闭 / 切前台 / 人工改可见性 |
| `page.navigate / back / forward / reload` | 导航与历史 |
| `page.snapshot` | 页面文本 + 可交互元素（`data-zjp-ref=eN`），供 ref 操作 |
| `page.click / type / press / hover / scroll / select` | 真实鼠标/键盘事件（CDP Input） |
| `page.wait` | 等毫秒或等选择器出现 |
| `page.eval` | 页面内执行 JS（高危） |
| `page.screenshot` | `Page.captureScreenshot` JPEG；整页时按 1600px 宽缩放、最高 8000px |
| `page.logs / page.clearLogs` | 附加调试器后由 `Runtime.consoleAPICalled`、`Runtime.exceptionThrown`、`Log.entryAdded`、`Network.responseReceived/loadingFailed` 采集的环形诊断记录（每类 300 条） |

每次 Agent 页面操作成功后，扩展会额外截一帧并通过 `preview` 事件回传，面板只广播 `{tabId, seq}`，
图片由前端 `<img src=/api/browser/tabs/<id>/preview?fresh=1>` 按需拉取，避免大 base64 在 WS 里反复广播。

## 6. MCP 工具面

注册为**核心域工具**（始终出现在 `/mcp tools/list`、内置 Agent 可直接使用，不经过插件收纳组）：

### `browser_admin`

| action | 风险 | 说明 |
|---|---|---|
| `status` | read | 扩展连接、可见标签摘要、最近 Agent 操作 |
| `tabs` | read | 仅返回 `agentVisible=true` 的标签页 |
| `open` | write | 新建标签页，Agent 创建默认可见 |
| `activate` / `close` | write | 切前台 / 关闭（只允许可见标签） |
| `navigate / back / forward / reload` | write | 导航与历史 |
| `snapshot` | read | 页面文本 + 可交互元素 ref |
| `click / type / press / hover / scroll / select` | write | 页面交互 |
| `wait` | read / long-running | 等毫秒或等元素 |
| `logs` / `clear_logs` | read / write | 控制台、JS 异常、失败请求诊断记录（Agent `open` 的新标签从 `about:blank` 起附加调试器，首屏事件可捕获） |
| `eval` | destructive | 页面 JS，需 admin Key + `confirm=true`；内置 Agent 受三级防御门控 |

### `browser_screenshot`

只读、返回 MCP `image` 内容块（JPEG），`tabId` 省略时优先最近操作的可见标签页。

## 7. 面板「浏览器」页

- 左侧：Profile 选择 + 标签页列表（标题/URL/favicon/前台/AI 或人工/可见性开关/切前台/关闭）；
- 顶部：新增标签页（默认不可见，可勾选立即可见）、配对浏览器、下载扩展、配对管理；
- 右侧：Agent 当前操作横幅 + 页面预览 + 实时操作时间线（running/ok/error、耗时、错误）；
- 人工新增标签页、切换可见性、关闭、切前台都写入活动时间线（`source=human`），方便追溯；
- 页面通过 `GET /api/browser/state` 取初始快照，之后订阅 WS `topic=browser` 增量更新；
- 预览自动刷新默认 2.5s，只有 Agent 可见标签/Agent 创建的标签会自动拉帧，避免给人工隐藏标签附加调试器。

## 8. 安装

1. 面板「浏览器 → 下载扩展」得到 `zjpanel-browser-extension.zip`（随二进制内嵌，运行时由 Go `archive/zip` 生成）；
2. 解压，Chrome/Edge 扩展页开启开发者模式 →「加载已解压的扩展程序」；
3. 面板生成配对令牌，填入扩展设置；扩展出站连接后面板状态变为「扩展在线」；
4. Agent 首次操作时 Chrome 会显示“已开始调试此浏览器”提示条，这是 `chrome.debugger` 的正常行为；
5. 不需要在服务器开放额外端口，也不依赖 Chrome 远程调试端口。

## 9. 面板页面关闭后的运行边界

- 关闭 ZJPanel 页面只销毁前端 UI/WS 订阅，不影响后端 `browser.Service` 与扩展的 WebSocket；
  扩展仍然直连面板，MCP `browser_admin` / `browser_screenshot` 继续可用；
- 关闭页面不影响内置 AI 运维会话：runner 在面板后端 goroutine 中运行，消息与排队落库，重新打开页面可续聊；
- 活动时间线、截图预览缓存在后端内存；关闭页面期间 Agent 仍会写入，重新打开页面会拉到最近状态；
- 关闭扩展弹窗/选项页也不影响 Service Worker；Chrome MV3 由 WebSocket 心跳与 `chrome.alarms` 保活，被回收后自动重连；
- 真正会中断的是：关闭整个浏览器（扩展离线）、停止/重启面板容器（连接短暂断开，扩展自动重连）、或在扩展侧撤销配对；
- 目标站点必须从**运行扩展的那台浏览器**可达（公网域名、或该浏览器所在网络能访问的 IP:端口）；
  面板容器内能否访问不等于用户浏览器能否访问。

## 10. 限制与后续

- 仅 Chrome/Edge（MV3）；Firefox 的 `chrome.debugger` 语义不同，不在首版范围；
- `chrome://`、`edge://`、扩展页、`about:` 等内部页面不能调试；
- 同一标签页同时打开 DevTools 时无法附加调试器，扩展会返回明确错误；
- 页面若每秒自动截帧会消耗 CPU/带宽，默认只在 Agent 操作后回传 + 页面打开时 2.5s 拉帧；
- 标签页可见性保存在 `chrome.storage.session`：Service Worker 重启不丢，浏览器完整重启后全部回到“人工 + 不可见”的安全默认值；
- `logs` 只能看到调试器附加之后的事件，且记录在扩展 Service Worker 内存中：扩展被回收/浏览器关闭后会清空。Agent 通过 `browser_admin open` 新建的标签先打开 `about:blank`、启用 Runtime/Log/Network 后再导航，因此首屏 console/网络失败可捕获；对已存在的标签首次附加前的事件需要先 `reload` 一次。
