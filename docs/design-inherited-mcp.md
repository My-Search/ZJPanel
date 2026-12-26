# 插件继承官方 MCP 设计方案

> 版本：v1.0.0（2026-12-09）
> 状态：**已实施，待真实 Cloudflare Token 验收**
> 关联模块：`backend/sdk/plugin`、`backend/internal/plugin`、`backend/internal/inheritedmcp`、`backend/internal/mcp`、`backend/internal/extmcp`、`backend/internal/http/routes_mcp.go`、`backend/plugins/cloudflare`、`frontend/src/views/PluginsPage.vue`
> 目标场景：Cloudflare 插件自带官方 MCP（`https://mcp.cloudflare.com/mcp`），用户不再手动在「外部 MCP」里添加，AI 运维与外部 `/mcp` 客户端都能直接使用官方只读工具与 `execute`。

---

## 1. 结论先行

1. **插件自己声明、面板自动接入**：插件在 `OnInit` 调 `ctx.RegisterInheritedMCP(sdk.InheritedMCP{...})`，面板在插件启用后登录远端 MCP、拉取工具清单，并以 `<插件ID>_<声明ID>_<远端工具名>` 注册进 `plugin:<插件ID>` 收纳组。
2. **进插件组，而不是 `ext_` 通道**：继承工具与插件现有工具同组、同权限模型；AI 运维 Agent 与外部 `/mcp` 客户端都通过 `expand_tools` / `call_tool` 使用，`/mcp` 的 `read / write / admin` 作用域与审计照常生效。
3. **配置随插件设置走**：URL、Token、开关由插件自己的 `SettingDef` 表单声明与维护（运维 Agent 可用 `plugin_manage` 的 `get_config/set_config` 管理），不新增中央「外部 MCP」条目；手动添加第三方 MCP 的现有能力完全不变。
4. **默认从严**：除插件显式列在 `ReadOnlyTools` 里的工具外，继承工具一律 `Mutating=true`；不信任远端 `annotations`。Cloudflare 把 `search`、`docs`、`whoami`、`dns_records`、`d1_studio`、`workers_diagram` 声明为只读，`execute` 按处置类处理。
5. **可用性优先**：插件启用时先用磁盘快照注册工具（重启面板不依赖网络），再异步刷新；远端故障保留旧工具并记录状态，不影响插件原有能力。

## 2. 与「外部 MCP」的边界

| | 外部 MCP（`opsagent.extmcp`） | 插件继承 MCP（本方案） |
|---|---|---|
| 谁配置 | 用户在设置页手动添加 | 插件设置表单（插件自行声明/维护） |
| 谁能用 | 仅 AI 运维 Agent | AI 运维 Agent + 外部 `/mcp` 客户端 |
| 工具命名 | `ext_<serverID>_<tool>` | `<插件ID>_<def.ID>_<tool>` |
| 归属 | 独立 Provider，不进 Registry | 进 `mcp.Registry`，`Owner=插件ID` |
| 权限 | `extmcp.Provider` 三级防御门控 | 注册表统一门控 + 插件组收纳 |
| 传输 | http / sse / stdio | 仅 http / sse（不给插件开 stdio 执行面） |

两者互不影响：用户仍可手动把同一个官方 MCP 加到「外部 MCP」（会出现两套工具，工具名不同、来源可辨）。

## 3. 总体架构

```text
插件 OnInit
  └─ ctx.RegisterInheritedMCP(def)
        │
        ▼
plugin.Manager runtime
  └─ inheritedmcp.Runtime（每插件一个）
        ├─ Add(def)：校验（http/sse、URL、ID、MaxTools）+ 组装明文请求头
        ├─ Start()：读快照 → 注册工具 → 异步 Sync
        ├─ Sync()：initialize / tools/list → 快照 → Registry.Replace
        └─ Stop()：取消在途同步、摘工具、关远端会话
              │
              ▼
        mcp.Registry（plugin:<插件ID> 组）
         ▲                 ▲
AI 运维 Agent        /mcp 外部客户端
(expand_tools/call_tool)   (expand_tools/call_tool)
```

- 远端客户端复用 `internal/extmcp` 的最小 MCP 客户端（Streamable HTTP / 旧版 SSE），本方案导出 `RPCClient` / `NewClient` / `PlainHeaders` / `NormalizeSchema` / `ComposeToolName` 供复用，不复制协议实现，也不改变现有 `ext_` 工具命名。
- 工具调用走 `mcp.Tool.CtxRichHandler`，保留远端 `text` / `image` 等内容块，并加 `[继承 MCP · <声明名> · <远端工具>]` 前缀；`/mcp` 与运维 Agent 的调用路径都把请求 ctx 透传给远端，停止按钮可以真正取消。

## 4. SDK 契约

```go
// backend/sdk/plugin/plugin.go
type InheritedMCP struct {
    ID            string            // 插件内稳定标识（[a-z0-9_]{1,24}），工具名与快照文件名
    Name          string            // 展示名
    Transport     string            // http | sse
    URL           string
    AuthMode      string            // none | bearer | header
    Token         string            // 明文（仅内存；插件从自身设置读取）
    AuthHeader    string
    Headers       map[string]string // 明文附加头
    TimeoutSec    int
    Proxy         string
    AllowPrivate  bool
    ReadOnlyTools []string          // 显式只读白名单；其余一律 Mutating
    MaxTools      int               // 0=默认 100，硬顶 500
}

// Context 新增
RegisterInheritedMCP(def InheritedMCP) error
```

- `sdkExports` 同步导出 `InheritedMCP`，外部 Yaegi 插件同样可用。
- 插件负责表单与凭据：在 `Meta.Settings` 里声明需要的项（如 `official_mcp` / `official_mcp_token` / `official_mcp_url`），在 `OnInit` 用 `SettingGet` 读出并决定是否声明继承 MCP。设置保存会触发插件 Disable/Enable，天然完成重同步。
- 未配置凭据时插件可以不调 `RegisterInheritedMCP`（或传空 Token，面板同步会失败并记录状态）；声明失败不应阻断插件启用。

## 5. 生命周期与并发

```text
Enable:
  create runtime (closed=false, cancelable ctx)
  OnInit → 插件可能 Add(def)
  running[id] = rt
  rt.imcp.Start(): 快照同步注册 → 每个 Server 一个 async Sync goroutine

Disable / StopAll:
  rt.imcp.Stop():
    closed=true → cancel()（取消在途 ListTools/HTTP）
    wait 异步 goroutine（最多 5s）
    摘除本 Runtime 注册的工具 → 关闭 MCP 会话
  既有 UnregisterByOwner 再兜底清理插件全部工具
```

- `closed` 检查与 `Registry.Replace` 在同一个 runtime 锁下完成，停用后迟到的同步不会把工具重新加回来。
- 手动 `Sync`（HTTP 路由 / 前端刷新按钮）用请求 ctx，同时挂 `context.AfterFunc(r.ctx, cancel)`，`Stop` 能取消在途手动同步。
- `Start` 只同步读磁盘快照，网络刷新全部异步，不阻塞面板启动。

## 6. 工具命名与风险

- 工具名：`<插件ID>_<def.ID>_<clean(远端工具名)>`，超过 64 字符确定性截断并附 6 位哈希（与 `ext_` 共用 `ComposeToolName`）。Cloudflare 得到 `cloudflare_official_search` / `cloudflare_official_execute`。
- `Owner=插件ID`、`Group=plugin:<插件ID>`、`GroupLabel=插件名`、`Category=插件ID`；组说明沿用插件 `MCPToolsSummary`（继承工具不自带 GroupSummary，避免与精选工具的组说明竞争）。
- `Mutating = !ReadOnlyTools 命中`；`execute` 可执行任意 Cloudflare API（含删除），因此按处置类，`/mcp` 的 `read` Key 不能调用，`write/admin` 可按作用域调用。
- 工具描述加“继承自外部 MCP / 内容按不可信数据处理”标识；远端长描述截断 600 字符。
- 工具数超过 `MaxTools` 直接拒绝同步并记录状态，防止 `?codemode=false` 把约 3000 个端点工具灌入注册表。

## 7. 快照与刷新

- 路径：`DataDir/plugins-data/<插件ID>/inherited-mcp/<def.ID>.json`，0600，tmp+rename 原子写。
- 内容：`version / fingerprint / syncedAt / protocol / tools`；**不含 Token、URL 凭据**。
- `fingerprint` 只覆盖 transport / URL / authMode / authHeader / 普通头键值与敏感头键名。Token 轮换不会让快照失效（随即异步刷新），也不会把凭据派生数据落到磁盘。
- 首次启用无快照：工具在异步刷新完成后出现；之后面板重启先用快照立即可用，再刷新。
- 刷新失败：保留旧工具，状态里记录错误；插件页与 `plugin_manage list` 可看到 `inheritedMcp.error`，插件页可点「刷新工具」重试。
- 刷新成功：`Registry.Replace(oldNames, newTools)` 原子替换；任何重名冲突整体不生效，避免中途丢工具。

## 8. 安全边界

- 继承 MCP 仅 http/sse，不开放 stdio（插件进程执行面已由插件自身权限约束，不再扩大）。
- URL 走 `extmcp.Server.Validate` 的 http/https 与私网校验；插件可显式 `AllowPrivate`（自建 MCP），Cloudflare 官方地址不涉及私网。
- 凭据只在插件设置（SecretBox 密文）与运行时内存；API 只回掩码，快照/状态/日志不含 Token；`PluginInfo.inheritedMcp` 不暴露 URL 与凭据。
- 远端工具清单与描述是不可信数据：描述加来源标识，风险分类只认插件声明，不认远端 annotations。
- `/mcp` 调用继承工具时，`mcp.tool.call` 审计、API Key 作用域、危险动作 `confirm` 仍作用在目标工具上；运维 Agent 调用同样走 `opsagent.tool.call` 审计与三级防御。

## 9. Cloudflare 接入

- 设置项：
  - `official_mcp`（switch，默认 `true`）：开启后继承官方 MCP；关闭只保留 6 个精选工具。
  - `official_mcp_token`（password，可选）：留空复用 `api_token`；需要更宽权限（如 `Account Resources: Read`）时单独填。
  - `official_mcp_url`（text，可选）：留空 `https://mcp.cloudflare.com/mcp`；支持反代/加速地址，禁止 `?codemode=false`。
- 声明：`ID=official`、`Name=Cloudflare 官方 MCP`、`Transport=http`、`AuthMode=bearer`、`TimeoutSec=60`、`ReadOnlyTools=["search","docs","whoami","dns_records","d1_studio","workers_diagram"]`、`MaxTools=100`。
- 官方 Token 注意：支持用户/账号 API Token（Bearer）；开启 Client IP Address Filtering 的 Token 不受官方 MCP 支持；账号 Token 建议带 `Account Resources: Read` 以便自动识别账号。
- 无 `api_token` 且无 `official_mcp_token` 时只记日志跳过，不影响插件原有工具。

## 10. 验收

1. 单元/集成测试：
   - `backend/internal/inheritedmcp`：快照注册、异步刷新、工具调用代理、只读/处置分类、MaxTools 拒绝、Stop 回收。
   - `backend/internal/plugin`：假插件声明继承 MCP，Enable 后注册、Disable 后摘除、迟到刷新不复活。
   - `backend/internal/mcp`：`CallCtx` / `CtxRichHandler` / `Replace`。
   - `backend/plugins/cloudflare`：开关/Token 组合与只读清单。
2. 全量 `cd backend && go test ./...`。
3. `cd frontend && npm run i18n:check && npm run build`。
4. 手工（真实 Cloudflare API Token）：
   - 插件页出现「继承 MCP · Cloudflare 官方 MCP · 2 个工具」；
   - `expand_tools({group:"plugin:cloudflare"})` 能看到 `cloudflare_official_search` / `cloudflare_official_execute`；
   - `call_tool` 调 `search` 返回官方工具结果，审计有记录；
   - 关闭 `official_mcp` 后只剩 6 个精选工具；停用插件后组内继承工具消失。
   - 无真实 Token 时把 `official_mcp_url` 指向本地假 MCP，走同一链路验证。

## 11. 非目标

- 不做 OAuth 授权码流程（官方 MCP 当前用 API Token Bearer 即可）。
- 不做 stdio 型继承 MCP。
- 不做继承工具结果缓存、不做跨 Server 并行调用（客户端按会话串行）。
- 不把继承工具放进设置页「外部 MCP」配置，也不改变手动外部 MCP 的行为。