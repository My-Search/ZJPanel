# MCP 插件工具按组收纳设计

## 目标

插件启用后，它通过 `RegisterMCPToolWithOptions` 声明的全部工具归入 `plugin:<插件ID>` 组，
默认不出现在 `/mcp` 的 `tools/list` 中，避免插件增多后工具 schema 撑爆模型上下文；
调用方需要时先 `expand_tools` 取工具定义，再用 `call_tool` 执行。

范围只覆盖插件工具。核心工具（7 个域级 action 工具 + 文件/通知/概览等基础工具）保持原样；
外部 MCP（`internal/extmcp`）仍只服务内置 AI 运维智能体，本期不纳入 `/mcp`。

## 关键决策

| 决策 | 选择 | 原因 |
|---|---|---|
| 收纳执行位置 | `/mcp` 服务端出口 | ZJPanel 是工具真源，服务端做一次，所有客户端同时省上下文 |
| 展开语义 | 返回工具定义，不改变 `tools/list` | `/mcp` 无会话、无 SSE `list_changed`；避免参考项目踩过的同轮展开+调用竞态 |
| 组状态 | 插件启用即收纳，无持久化展开态 | 插件停用/卸载即 `UnregisterByOwner`，组清单实时派生，重启/多客户端无残留 |
| 元工具 | `expand_tools` + `call_tool` 两个 | 一个只读下发定义，一个执行；职责、风险与审计归属清晰 |
| 直调兼容 | 外接客户端保留按名直调；内置 Agent 拒绝直调收纳工具 | 收纳是可见性/上下文优化，不是权限边界；内置 Agent 强制走统一入口避免模型幻觉 |
| 权限归属 | 一律作用于目标工具 | `call_tool` 本身不是权限放行器，必须复用目标 `ActionSpec`、API Key scope、确认与审计 |

## 数据流

```
插件启用
  → RegisterMCPToolWithOptions
  → Tool{Group:"plugin:<id>", GroupLabel, GroupSummary}
  → /mcp tools/list 隐藏组内工具，只留核心工具 + expand_tools + call_tool
  → initialize.instructions 列出组清单

模型
  → expand_tools({group:"plugin:cloudflare"})
  ← {tools:[{name,description,inputSchema,mutating,actions...}]}
  → call_tool({name:"cloudflare_create_dns_record",arguments:{...}})
  → 目标 ActionSpec / API Key scope / 内置 Agent 防御模式 / 审计（tool=目标, via=call_tool）
```

## 安全不变量

1. `call_tool` 不能绕过目标工具的 `Actions` 风险与 `Mutating` 标记。
2. `/mcp` 的 API Key scope 按目标动作校验；危险动作仍需内层参数 `confirm=true`。
3. 内置 Agent 的 observe / confirm / auto 三档防御按目标工具与目标 action 判定；
   `call_tool` 自身标记为非处置工具，否则“仅观察”模式会把统一入口一起过滤掉。
4. 审计必须记录目标工具名与 action，并带 `via=call_tool`，不能只审外层入口。
5. `call_tool` 只接受收纳组工具；核心工具直接调用，不允许经统一入口中转。
6. `expand_tools` 只读，不执行任何工具；不支持 `all`，每次一个组。

## 实现位置

| 位置 | 变更 |
|---|---|
| `backend/internal/mcp/server.go` | Tool 增加 Group/GroupLabel/GroupSummary/Nested；`tools/list` 用 `VisibleTools`；`tools/call` 嵌套解析后按目标门控与审计；initialize 下发 instructions |
| `backend/internal/mcp/groups.go` | 组清单实时派生、组内工具查询、组提示词生成 |
| `backend/internal/mcp/meta.go` | `expand_tools` / `call_tool` 注册、目标解析、展开结果 |
| `backend/internal/plugin/ctx.go` | 插件工具注册时自动填 `plugin:<id>` 组元数据 |
| `backend/internal/http/routes_mcp.go` | 注册元工具；`/api/mcp/tools` 返回组字段；审计 detail 带 via |
| `backend/internal/http/mcp_ops.go` | Legacy 白名单保留元工具 |
| `backend/internal/opsagent/tools.go` | 工具表跳过收纳组；`call_tool` 内层门控与执行；拒绝直调收纳工具 |
| `backend/internal/opsagent/service.go` | 确认门控解析内层目标；系统提示注入组清单 |
| `frontend/src/views/McpPage.vue` | 工具组卡片、所属组列与收纳说明 |

## 验收

- 启用 cloudflare 后 `/mcp tools/list` 不含 `cloudflare_*`，含 `expand_tools` / `call_tool`。
- `expand_tools({group:"plugin:cloudflare"})` 返回 6 个工具完整 schema。
- read Key 经 `call_tool` 调只读插件工具成功，调写操作被拒；admin + `confirm=true` 放行危险动作。
- 内置 Agent 工具表不再注入插件工具，提示词列出组；confirm 模式对 `call_tool` 内层写操作挂起等待。
- 插件停用后组与工具立即消失；面板重启后行为不变（无状态）。
- 外接旧客户端按名直调插件工具仍兼容。