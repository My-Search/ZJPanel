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
  → initialize.instructions 仅在存在插件组时列出组清单并提示按需展开

模型
  → expand_tools({group:"plugin:cloudflare"})
  ← {tools:[{name,description,inputSchema,mutating,actions...}]}
  → call_tool({name:"cloudflare_create_dns_record",arguments:{...}})
  → 目标 ActionSpec / API Key scope / 内置 Agent 防御模式 / 审计（tool=目标, via=call_tool）
```

## 安全不变量

1. `call_tool` 不能绕过目标工具的 `Actions` 风险与 `Mutating` 标记。
2. `/mcp` 的 API Key scope 按目标动作校验；危险动作与内置 Agent「自动处置」同口径，受 AI 设置「允许自动执行危险动作」开关控制（默认关闭，不再有 `confirm=true` 绕过）。
3. 内置 Agent 的 observe / confirm / auto 三档防御按目标工具与目标 action 判定；
   `call_tool` 自身标记为非处置工具，否则“仅观察”模式会把统一入口一起过滤掉。
4. 审计必须记录目标工具名与 action，并带 `via=call_tool`，不能只审外层入口。
5. `call_tool` 只接受收纳组工具；核心工具直接调用，不允许经统一入口中转。
6. `expand_tools` 只读，不执行任何工具；无参只列插件组，`core` / `all` 仅保留显式兼容；没有插件组时不生成任何展开提示。

## 实现位置

| 位置 | 变更 |
|---|---|
| `backend/internal/mcp/server.go` | Tool 增加 Group/GroupLabel/GroupSummary/Nested；`tools/list` 用 `VisibleTools`；`tools/call` 嵌套解析后按目标门控与审计；initialize 下发 instructions |
| `backend/internal/mcp/groups.go` | 组清单实时派生、组内工具查询、组提示词生成 |
| `backend/internal/mcp/meta.go` | `expand_tools` / `call_tool` 注册、目标解析、展开结果 |
| `backend/internal/plugin/ctx.go` | 插件工具注册时自动填 `plugin:<id>` 组元数据 |
| `backend/internal/http/routes_mcp.go` | 注册元工具；`/api/mcp/tools` 返回组字段；审计 detail 带 via |
| `backend/internal/http/mcp_ops.go` | 域级 action 工具注册与通用入参解析 |
| `backend/internal/opsagent/tools.go` | 工具表跳过收纳组；`call_tool` 内层门控与执行；拒绝直调收纳工具 |
| `backend/internal/opsagent/service.go` | 确认门控解析内层目标；系统提示注入组清单 |
| `frontend/src/views/McpPage.vue` | 工具组卡片、所属组列与收纳说明 |

## 组说明来源

组说明（`summary`）只取插件 `Meta.MCPToolsSummary`（外部插件为 `plugin.yaml` 的 `mcpToolsSummary`），
**不回退到 `Description`**。原因：`Description` 描述的是「含前端页的完整能力」，
直接当组说明下发给模型会诱导它调用并不存在的工具——dbadmin 就是典型：
描述里写着库表浏览 / DDL / 行编辑，而 MCP 侧只开放了只读子集。
新增插件时若省略该字段，组说明为空（只剩组名与工具数），比说错更安全。

工具名统一为 `<插件ID>_<工具名>`，插件内部重复写前缀会被去重（`cronjobs_list` → `cronjobs_list`，
而不是 `cronjobs_cronjobs_list`）。

## 验收

- 启用 cloudflare 后 `/mcp tools/list` 不含 `cloudflare_*`，含 `expand_tools` / `call_tool`。
- `expand_tools({group:"plugin:cloudflare"})` 返回 6 个工具完整 schema。
- `expand_tools` 无参返回的组 summary 与 `MCPToolsSummary` 一致，且只描述实际注册的工具。
- read Key 经 `call_tool` 调只读插件工具成功，调写操作被拒；admin 在 AI 设置开启「允许自动执行危险动作」后放行危险动作（默认拦截）。
- 内置 Agent 工具表不再注入插件工具，提示词列出组；confirm 模式对 `call_tool` 内层写操作挂起等待。
- 插件停用后组与工具立即消失；面板重启后行为不变（无状态）。
- 外接旧客户端按名直调插件工具仍兼容。