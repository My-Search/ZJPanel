> 本文是 README 的详细附录：MCP 端点、工具分组、API Key 作用域与插件继承官方 MCP 的完整规则。

# MCP 接入（详解）

面板「MCP」页生成 API Key，客户端配置：

```json
{ "mcpServers": { "zjpanel": { "url": "http://面板IP:9000/mcp", "headers": { "X-Api-Key": "<key>" } } } }
```

v1.2 起核心能力收敛为域级 action 工具，统一用 `action` 参数选择动作：`app_admin`（compose 应用/给应用加网站/启停/删除恢复）、`site_admin`（站点/nginx conf/维护页）、`cert_admin`（证书任务/ACME/DNS 凭证）、`host_admin`（主机接入/Agent 安装升级/指标/基线）、`firewall_admin`（主机 nftables/安全中心/WAF）、`backup_admin`（备份/恢复/定时/远程/加密）、`portforward_admin`（端口转发）、`mesh_admin`（虚拟组网）。域工具、`waf` / `host_defense` 精细策略工具与插件工具均按工具组收纳，默认不出现在 `/mcp` 的 `tools/list` 中，经 `expand_tools` 展开后由 `call_tool` 调用；旧版按名直调工具已全部移除，外部客户端与内置 AI 运维使用同一套入口。

**内置运维能力**：内置运维 Agent 的长期记忆（`memory_save / memory_search / memory_forget`）、知识库（`kb_search / kb_read`）、只读子代理与后台任务（`subagent / subagent_list / await / cancel`）、主机命令（`host_exec`）、外部 MCP 管理（`extmcp_list / import / remove / sync`）同样注册在 `/mcp` 注册表里：tools/list 直接可见，`expand_tools(group="all")` 可展开，`call_tool` 可中转，**由无会话实现承接**（不创建面板会话/消息行；子代理与后台命令记在进程内任务表，`await` / `cancel` 用 `cmd:<id>` / `sub:<id>` 目标）。会话专用的 `todo_write`（任务清单）、`ask_user`（结构化提问）和 `ops_context`（运维事实）不对外暴露。外部 `host_exec` 与内置「执行前确认」共用 AI 设置里的主机命令开关（默认关闭，未开启时调用被拒）；省略 `hostId` 时默认在面板内置「本机」执行。

**工具展开**：插件启用后，其 `RegisterMCPToolWithOptions` 声明的工具自动归入 `plugin:<插件ID>` 组，不出现在 `/mcp` 的 `tools/list` 中；核心工具（文件/通知/概览等基础工具与元工具）始终在 `tools/list`，可直接按名调用，**不需要也不要调用 `expand_tools`**。域工具与其他功能组、插件组都按需展开：

1. `expand_tools({})` 无参只列出现已启用的插件组（`plugin:<ID>` + 组内工具数）；没有插件组时返回空清单并说明核心工具已直接可见；
2. `expand_tools({ "group": "plugin:<插件ID>" })` 取得该组工具的名称、说明、输入 schema 与动作风险（`group: "core"` / `"all"` 仅保留作兼容，不再主动提示）；
3. `call_tool({ "name": "<插件工具名>", "arguments": { ... } })` 调用经 `expand_tools` 展开的插件工具；核心工具直接调用，不经 `call_tool` 中转。

initialize instructions 只在存在插件组时附带展开提示；纯核心工具场景不会提示模型调用 `expand_tools`。

收纳只影响工具清单可见性，不改变权限：API Key 的 `read / write / admin` 作用域、危险动作开关（见下）、审计都按被调用的目标工具执行。插件停用/卸载后组自动消失；外接客户端按工具名直调仍兼容，内置 AI 运维仍强制插件工具走 `expand_tools` + `call_tool`（直调会被引导）。例如内置「Agent浏览器」插件提供的工具在 `plugin:browser` 组中，先展开再调用 `browser_admin`。

组说明取自插件 `Meta.MCPToolsSummary`（外部插件 `plugin.yaml` 的 `mcpToolsSummary`），只描述真正注册成 MCP 工具的能力，不复用插件描述——避免模型照着「含前端页的完整能力」去调用不存在的工具。工具名统一 `<插件ID>_<工具名>`，插件内部重复写前缀会自动去重。

**插件继承官方 MCP**：插件可在 `OnInit` 通过 `ctx.RegisterInheritedMCP(...)` 声明 HTTP/SSE 型远程 MCP（如 Cloudflare 官方 `https://mcp.cloudflare.com/mcp`：`search`、`docs`、`whoami`、`dns_records`、`d1_studio`、`workers_diagram` 为只读，`execute` 可执行任意 API 调用按处置类门控）。面板自动拉取工具清单，以 `<插件ID>_<声明ID>_<远端工具名>` 并入该插件收纳组；AI 运维与外部 `/mcp` 客户端同样经 `expand_tools` / `call_tool` 使用。URL、Token 与开关由插件自己的设置表单维护（运维 Agent 可用 `plugin_manage` 的 `get_config/set_config` 读写），不进入设置页「外部 MCP」。未显式列入 `ReadOnlyTools` 的远端工具默认按处置类门控；工具数超过 `MaxTools`（默认 100）直接拒绝同步，防止 `?codemode=false` 灌入数千工具。工具快照只缓存清单与端点摘要，不保存 Token。Cloudflare 插件默认开启，可在插件设置关闭。

API Key 分 `read / write / admin` 三档：read 只能查询；write 可执行普通变更；admin 才能执行删除、恢复、防火墙 apply 等危险动作。未设置作用域或值非法的 Key 一律按最小权限 read 处理。插件仍可通过 `RegisterMCPToolWithOptions` 声明 `Mutating` 与分动作风险。

**自动处置**：外部 MCP 独立于[内置自动处置](OPS_AGENT.md)授权，没有单独的 Key 开关，也不需要（也不接受）`confirm=true`：
- 普通处置类动作（域工具的非危险 action、文件写入、`memory_save`、`cancel`、`extmcp_import/remove/sync` 等）由 write / admin 作用域 Key 直接执行；
- 危险动作（删除/恢复/防火墙 apply 等 `Destructive` 动作，含插件声明为 destructive 的工具）只有 admin 作用域 Key **且** AI 设置里开启「允许自动执行危险动作」开关（默认关闭）时才放行，否则直接拒绝并提示到 AI 设置开启；
- 作用域边界不受开关影响（write 不能执行危险动作，read 只能读）；每次调用照常落审计（`mcp.tool.call` / `mcp.tool.denied`）。
