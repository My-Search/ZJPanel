# ZJPanel MCP 运维能力增强方案（v1.2）

> 状态：P0 已实施（v1.2.0）
> 日期：2026-12-02
> 代码基线：v1.1.1（commit 36567ab，2026-12-01）
> 目标版本：v1.2.0
> 关联模块：`backend/internal/mcp`、`backend/internal/opsagent`、`backend/internal/http`、`backend/internal/{site,compose,cert,agent,backup,waf,docker,sftp,plugin}`、`backend/sdk/plugin`、`frontend/src/views/McpPage.vue`

## 1. 摘要

当前 MCP 的综合能力约 **B-（5.8/10）**：只读感知强，应急处置够用，但“建设/变更/闭环”弱。典型断点：

- 不能创建应用、不能给应用添加网站；
- 不能新建/修改/删除证书任务；
- 不能添加主机、安装/升级 Agent；
- 不能修改主机防火墙配置；
- 不能恢复备份；
- 不能安装/启停插件、不能改 WAF/安全策略。

本方案的目标不是“把 155 个 HTTP 路由全部暴露”，而是用**域级 action 工具 + 分动作风险门控 + 异步任务 + Key 作用域 + 全量审计**，让 Agent 能独立完成 5 条日常运维主链：

1. 新主机接入（加主机 → 装 Agent → 基线检查）；
2. 应用上线（导入 compose → 加网站 → 配 SSL → 申请证书 → 建备份）；
3. 故障处置（看状态 → 查日志 → 重启/维护 → 通知）；
4. 安全处置（看态势 → 封 IP → 改防火墙/WAF → 通知）；
5. 备份恢复（列备份 → 恢复 → 查任务 → 提醒重启）。

预期评级：P0 完成后 **B+（7.5/10）**，P1 完成后 **A-（8.5/10）**。

## 2. 现状差距（基于当前代码）

### 2.1 工具面

- 核心工具 40 个，内置插件工具 6 个，共 46 个（插件全启用时）。
- 核心只读 23 个；核心处置类 14 个；未标处置但有副作用的 3 个（`panel_notify`、`nginx_test_reload`、`backup_create`）。
- 创建类只有 3 个工具入口：`create_proxy_site`、`create_port_forward`、`backup_create`；删除类只有 `delete_port_forward`（不含 `container_action` 里的 remove 子动作）。
- 后端 250+ 条路由声明，业务动作约 155 个，MCP 覆盖约 30%。

### 2.2 分域覆盖

| 域 | MCP / UI 动作 | 现状 |
|---|---|---|
| 站点 | 3 / 10 | 只能列表、建纯代理站、启停/维护 |
| 应用 | 2 / 17 | 只能列表、up/down/restart |
| 容器 | 3 / 8 | 列表、日志、启停重启删除 |
| 证书 | 2 / 25 | 只能列任务、跑已有任务 |
| 主机 | 7 / 18 | 读为主，不能接入/装 Agent/改防火墙 |
| 主机防火墙 | 1 / 9 | 只能看状态 + 封禁 IP |
| 端口转发 | 4 / 6 | 增删启停，缺编辑/同步 |
| 安全/WAF | 4/9、2/7 | 安全只能封 IP；WAF 只读 |
| 备份 | 5 / 20 | 能建不能恢复/删除/远端配置 |
| 文件 | 3 / 12 | 读/写/改，不能列目录/删/上传/权限 |
| 插件/设置/更新 | 0 / 9+ | 生命周期、设置、更新应用全缺 |
| 数据库插件 | 1 / 24 | 只读 1 个工具（列连接）；现已扩为 `dbadmin_query` 的 connections/databases/tables/schema/query 五个只读动作，写操作仍不开放 |

### 2.3 工程质量与治理

- `compose_action` 同步执行，最长 5 分钟；MCP 无 job 查询；Agent 侧结果 8000 字截断，尾部错误可能丢失。
- 列表类工具无分页；无 `structuredContent`；`tools/list` 无 annotations。
- 插件工具无法声明 `Mutating`（SDK 只有 `RegisterMCPTool`），`cronjobs_run`、`trigger_webhook` 在“仅观察”模式也能执行。
- 建站、启停、容器操作、跑证书、compose 等处置工具不写集中 AuditLog。
- 对外 `/mcp` 是单 Key 全量授权，无 scope、无确认；`tools/list` 看不出哪些工具危险。P2 可升级为 `dryRun` + `confirmToken` 两步确认，本期先要求 `confirm=true` + admin scope + 审计。
- 工具数 40 + 6 插件 + 11 内建 = 57；外部 MCP 工具一多就会撞模型 96 工具上限。

## 3. 目标与非目标

### 3.1 目标

1. **主机全生命周期**：添加、测试、Agent 安装/升级/卸载、删除、基线检查、防御策略。
2. **应用/站点/证书上线**：compose 导入、加网站、站点 CRUD、静态站、SSL、证书任务 CRUD、DNS 凭据。
3. **故障处置**：容器 stats/logs、compose 异步 job、nginx test/reload/restart、维护模式。
4. **备份恢复**：创建、状态、计划、恢复、删除、远端上传/下载。
5. **安全策略**：安全策略、国家封禁、WAF 开关/规则、主机防火墙整包 apply。
6. **可治理**：分动作风险、Key 作用域、全量审计、脱敏、异步 job、分页、工具注解。

### 3.2 非目标（本期不做）

- 不做浏览器/截图/点击式 GUI 自动化。
- 不做通用 HTTP 透传工具（会把所有路由变成无门控入口）。
- 不单独开放本机 shell 工具入口：`host_exec` 由设置项统一开关（含内置本机），默认关闭。
- 不做容器创建/构建（只做镜像拉取、启动/停止/重启/删除）。
- 不做数据库写 SQL 的默认开放（P2，且需 admin + confirm）。
- 不回显任何私钥、Token、密码、备份加密密钥。

## 4. 设计原则

1. **业务动作，不做路由镜像**：工具按“运维意图”组织，不按 URL 组织。
2. **读/写/危险三级分离**：read 永远安全；write 可确认；destructive 必须 admin + 二次确认。
3. **长任务一律 job 化**：调用立即返回 `jobId`，用 `job` action 轮询，不在 MCP 调用里同步等 5 分钟。
4. **结果可消费**：紧凑 JSON、明确 `ok/error/hint`、列表分页、错误不截断。
5. **默认安全**：新 Key 默认 `read`；观察模式只读；危险动作默认关闭；全量审计。
6. **单一入口**：旧版按名直调工具全部删除，不保留并行兼容入口；外部客户端与内置 Agent 统一使用域级 action 工具 + 工具组。
7. **工具数可控**：域级 action 工具替代“一动作一工具”，给外部 MCP 留出 96 上限空间。

## 5. 方案对比

| 维度 | A. 逐个补工具 | B. 域级 action 工具（推荐） |
|---|---|---|
| 工具数量 | 40 + 30~40 = 70~80，外部工具一多就超限 | 6~8 个域工具 + 少量专用工具，稳定在 30~40 |
| 语义一致性 | 每个工具一套参数，命名容易漂移 | 同一域统一 `action`，参数和返回一致 |
| 风险门控 | 工具级 `Mutating` 够用 | 需要支持“同一工具内分动作风险” |
| 兼容性 | 新增为主，旧工具不动 | 一次性替换旧工具并删除旧直调入口 |
| 实现成本 | 低，2~3 周可出 MVP | 中，需要改 Tool 契约与门控，4~6 周 |
| 长期可维护 | 工具越加越乱 | 域内扩展只加 action，不膨胀工具表 |

**推荐 B**。理由：不是只补一次缺口，而是要给后续 P1/P2 留扩展空间；否则工具数很快撞上限，且风险标注无法细化。

## 6. 工具面设计

### 6.1 通用约定

- 域工具统一入参：`action`（必填）+ 该域参数；handler 按 action 校验必填项。
- 风险标记：`R`=read，`W`=write，`D`=destructive，`L`=long-running，`A`=需要 admin scope。
- 所有域工具返回：
  ```json
  {"ok": true, "action": "...", "data": {...}, "hint": "..."}
  ```
  失败返回：
  ```json
  {"ok": false, "action": "...", "error": {"code": "...", "message": "...", "hint": "..."}}
  ```
- 列表 action 支持 `limit`（默认 50，最大 200）、`offset`、`q`。
- 长任务返回 `{ok, jobId, kind, hint}`；由该域 `job` action 或 `job_admin.get` 查询。

### 6.2 P0：应用与站点

#### `app_admin`（应用 / compose）

| action | 风险 | 说明 | 关键参数 |
|---|---|---|---|
| `list` | R | 列出项目（含 imported/disabled/exists） | `includeHidden` |
| `scan` | R | 扫描 compose 根目录并同步 DB | — |
| `parse` | R | 解析目录里的 compose 服务与声明 | `dir` |
| `hidden` | R | 已删除项目列表 | — |
| `import` | W | 导入 compose 项目并创建首个网站 | `dir`, `service`, `port`, `domain`, `ssl` |
| `add_site` | W | 给已有应用添加网站（同一底层 Import） | 同上 |
| `import_decl` | W | 按 zjpanel.json 恢复站点 | `dir` |
| `sync_decl` | W | 按声明同步站点 | `projectId` |
| `write_decl` | W | 立即写出 zjpanel.json | `projectId` |
| `refresh` | W | 重解析服务并修正 upstream | `projectId` |
| `set_disabled` | W | 标记停用/恢复正常 | `projectId`, `disabled` |
| `action` | W/L | up/down/restart，异步 job | `projectId`, `op` |
| `job` | R | 查询 compose 任务输出 | `projectId`, `since` |
| `delete` | D | 解除面板关联并删除关联网站/声明 | `projectId` |
| `restore` | W | 从“已删除”恢复项目记录 | `projectId` |

说明：

- `import`/`add_site` 复用 `Compose.Import(dir, service, port, domain, ssl)`；导入后写 `zjpanel.json`、建站、reload nginx。
- `action` 改走 `Compose.StartAction`（异步 + WS/job），不再用同步 `Action`。
- `delete` 不删目录/容器/compose 文件，只解除关联；可通过 `restore` 恢复，但关联网站已删。

#### `site_admin`（站点 / nginx）

| action | 风险 | 说明 | 关键参数 |
|---|---|---|---|
| `list` | R | 站点列表（含探测状态） | — |
| `get` | R | 单站详情 | `id` |
| `create` | W | 新建 proxy/static 站，支持 SSL | `type`, `domain`, `upstream`/`root`, `ssl`, `sslCertPath`, `sslKeyPath`, `sslCertInfoId`, `remark`, `maintenanceHtml`, `composeProjectId` |
| `update` | W | 修改站点 | `id` + 上述字段 |
| `delete` | D | 删除站点与 nginx 配置 | `id` |
| `set_state` | W | enable/disable/maintenance | `id`, `state` |
| `conf_get` | R | 读取站点 conf | `id` |
| `conf_save` | W/D | 保存 conf（test→reload→失败回滚） | `id`, `content` |
| `set_advanced` | W | 高级配置开关 | `id`, `advanced` |
| `maintenance_template_get` | R | 全局维护页模板 | — |
| `maintenance_template_save` | W | 保存全局维护页模板 | `content` |
| `nginx_test` | R | nginx -t | — |
| `nginx_reload` | W | reload | — |
| `nginx_restart` | D | restart | — |

说明：

- `create` 必须支持 `proxy|static`；`ssl` 支持三种来源：关闭、手动 cert/key 路径、证书仓库 `sslCertInfoId`。
- `conf_save` 视为 destructive（可能整体改站），必须 admin + confirm。
- 删除站点前先列出其 `composeProjectId`，若是应用站点，提示会同时影响应用声明。

### 6.3 P0：证书

#### `cert_admin`

| action | 风险 | 说明 | 关键参数 |
|---|---|---|---|
| `list` | R | 任务列表 + 最近证书状态 | — |
| `get` | R | 单任务详情 | `taskId` |
| `save` | W | 新建/更新任务 | `id?`, `name`, `domains`, `challenge`, `acmeAccountId`, `dnsCredentialId`, `renewDays`, `cronSpec`, `enabled`, `deployTargets` |
| `delete` | D | 删除任务 | `taskId` |
| `run` | W/L | 立即执行（异步） | `taskId`, `force` → `runId` |
| `run_get` | R | 查询 run 状态/日志 | `runId` |
| `runs` | R | 运行历史 | `taskId?`, `limit` |
| `accounts_list` | R | ACME 账户 | — |
| `account_save` | W/A | 新建/更新账户 | `id?`, `email`, `type`, `dirURL`, `keyPEM` |
| `account_delete` | D/A | 删除账户 | `id` |
| `credentials_list` | R | DNS 凭据（脱敏） | — |
| `credential_save` | W/A | 新建/更新 DNS 凭据 | `id?`, `name`, `provider`, `config` |
| `credential_delete` | D/A | 删除 DNS 凭据 | `id` |
| `targets` | R | 部署目标类型 | — |
| `cert_info` | R | 当前证书信息 | `taskId` |

说明：

- `challenge` 取值 `http-01|dns-01`；`dns-01` 必须有 `dnsCredentialId`。
- `credential_save` 的 `config` 字段按 provider 动态校验；MCP 返回里绝不回显 secret。
- `run` 用 `StartTaskRun`；`run_get` 返回 status、日志尾部、证书到期时间。

### 6.4 P0：主机与 Agent

#### `host_admin`

| action | 风险 | 说明 | 关键参数 |
|---|---|---|---|
| `list` | R | 主机 + Agent 状态 | — |
| `get` | R | 单主机详情 | `id` |
| `save` | W/A | 新建/更新主机，可立即装 Agent | `id?`, `name`, `host`, `port`, `username`, `authType`, `password`, `privateKey`, `passphrase`, `group`, `tags`, `install`, `panelUrl` |
| `delete` | D/A | 删除主机（Agent 在线则拒绝） | `id` |
| `test` | R | SSH 连通性测试 | `id` |
| `claim` | W | 认领命令安装的主机 | `id`, `name` |
| `agent_install` | W/A/L | 通过 SSH 注入 Agent | `id`, `panelUrl` |
| `agent_uninstall` | D/A | 卸载 Agent | `id` |
| `agent_upgrade` | W/A/L | 升级 Agent | `id` |
| `metrics` | R | 实时指标 | `id` |
| `events` | R | Agent 事件 | `id`, `limit` |
| `commands` | R | 指令历史 | `id` |
| `checks` | R | 基线检查历史 | `id`, `kind` |
| `check` | R | 执行一次基线检查 | `id`, `kind` |
| `defense_policy_get` | R | 防御策略 | — |
| `defense_policy_save` | W/A | 保存防御策略 | `policy` |

说明：

- `save` 涉及密码/私钥，归 admin；日志只记录“已设置”布尔，不记录值。
- `delete` 必须先卸载 Agent；MCP 返回明确提示，不自动强删。
- `agent_install`/`upgrade` 可能超过 60 秒，建议 job 化（P0 可先同步 + 120 秒超时，P1 改 job）。

### 6.5 P0：主机防火墙

#### `firewall_admin`

| action | 风险 | 说明 | 关键参数 |
|---|---|---|---|
| `status` | R | 当前状态 + 封禁列表 | `hostId` |
| `config_get` | R | 期望配置 | `hostId` |
| `state_get` | R | Agent/内核状态 | `hostId` |
| `revisions` | R | 历史版本 | `hostId`, `limit` |
| `proxy_ports` | R | 反代端口占用 | `hostId` |
| `apply` | W/A | 整包应用配置（保存+下发） | `hostId`, `enabled`, `ports`, `rules` |
| `confirm` | W | 取消 180s 自动回滚 | `hostId`, `revision` |
| `rollback` | D | 回滚上一版 | `hostId` |
| `takeover` | W/A | 接管 ufw/firewalld | `hostId`, `force` |
| `panic` | D/A | 应急停用防火墙 | `hostId` |
| `ban` | W | 临时封禁 IP | `hostId`, `ip`, `seconds` |
| `unban` | W | 解封 | `hostId`, `ip` |

说明：

- `apply` 后必须提示“180 秒内未 confirm 会自动回滚”；SOP 要求 Agent 先 `status` 验证面板连通，再 `confirm`。
- `apply` 的 `rules` 结构复用 `agent.FirewallApplyRequest`，不另造一套。
- `panic` 是最高危动作，必须 admin + confirm，且通知。

### 6.6 P0：备份

#### `backup_admin`

| action | 风险 | 说明 | 关键参数 |
|---|---|---|---|
| `items` | R | 可备份项 | — |
| `list` | R | 本地备份包 | — |
| `status` | R | 任务状态（可指定 jobId） | `jobId?` |
| `jobs` | R | 历史任务 | `limit` |
| `create` | W/L | 生成备份包 | `items` |
| `schedule_get` | R | 定时备份配置 | — |
| `schedule_save` | W | 保存定时配置 | `enabled`, `cron`, `keep`, `upload` |
| `restore` | D/A/L | 恢复本地备份包 | `name`, `items` |
| `delete` | D | 删除本地包 | `name` |
| `remote_get` | R | 远端配置（脱敏） | — |
| `remote_save` | W/A | 保存远端配置 | `kind`, `config` |
| `remote_test` | W/A | 测试远端 | `kind`, `config` |
| `upload_remote` | W/L | 上传到远端 | `name` |
| `download_remote` | W/L | 从远端下载 | `name` |
| `crypt_get` | R | 加密配置（脱敏） | — |
| `crypt_save` | W/A | 保存加密配置 | `enabled`, `password` |

说明：

- `restore` 会重启/重载面板相关服务，必须 admin + 二次确认；完成后 `panel_notify` 提醒“需重启面板/容器”。
- `restore` 只接受本地已有备份包名，不允许 MCP 直接上传二进制；上传仍走 UI。
- 恢复任务用 `StartRestore` 异步 job；需要补 `JobByID` 查询（当前只有 LatestJob/JobSummaries）。

### 6.7 P0：端口转发

#### `portforward_admin`

| action | 风险 | 说明 | 关键参数 |
|---|---|---|---|
| `list` | R | 列表 + 运行状态 | `hostId?` |
| `create` | W | 新建并下发 | `hostId`, `name`, `listenAddr`, `listenPort`, `protocol`, `targetAddr`, `targetPort`, `sourceCidrs`, `maxConns`, `proxyProtocol`, `dropExistingOnTargetChange`, `riskAck`, `allowReservedPort` |
| `update` | W | 修改并下发 | `hostId`, `id` + 上述字段 |
| `toggle` | W | 启停 | `hostId`, `id` |
| `delete` | D | 删除并下发 | `hostId`, `id` |
| `sync` | W | 强制对账 | `hostId` |

### 6.8 P1：容器 / 安全 / WAF / Nginx / 文件 / 插件 / 通知

- `docker_admin`：`info`(R)、`containers`(R)、`stats`(R)、`inspect`(R)、`logs`(R)、`action`(W)、`images`(R)、`image_pull`(W/L)、`image_delete`(D)、`networks`(R)、`network_delete`(D)、`volumes`(R)、`volume_delete`(D)。
- `security_admin`：`overview`(R)、`events`(R)、`policy_get`(R)、`policy_save`(W)、`block_ip`(W)、`unblock_ip`(W)、`block_country`(W)、`unblock_country`(W)、`dryrun`(R)。
- `waf_admin`：`view`(R)、`hits`(R)、`stats`(R)、`settings_get`(R)、`settings_save`(W)、`rule_save`(W)、`rule_delete`(D)、`test`(R)。
- `nginx_admin`：`tree`(R)、`file_get`(R)、`file_save`(W/D)、`test`(R)、`reload`(W)、`restart`(D)、`status`(R)。
- `file_admin`：`list`(R)、`read`(R)、`write`(W)、`edit`(W)、`mkdir`(W)、`touch`(W)、`rename`(W)、`chmod`(W)、`delete`(D)、`compress`(W)、`decompress`(W)、`upload`(W)、`download`(R)。
- `plugin_admin`：`list`(R)、`install_github`(W/A)、`enable`(W)、`disable`(W)、`uninstall`(D)、`settings_get`(R)、`settings_save`(W/A)。
- `notify_admin`：`send`(W)、`list`(R)、`unread`(R)、`read`(W)、`settings_get`(R)、`settings_save`(W)、`test`(W)。
- `panel_admin`：`info`(R)、`update_check`(R)、`settings_get`(R)、`settings_save`(W/A)、`audit_list`(R)。`update_apply` 暂不开放（会中断面板与会话）。

说明：`file_admin.download` 只返回 ≤2MB 的 base64 或服务器落盘路径；`upload` 接收 ≤2MB 的 base64，超出走 UI。`plugin_admin` 只支持 GitHub 安装，zip 上传仍走 UI。

### 6.9 P2

- `db_admin`：**已落地为插件侧只读工具** `dbadmin_query`（action：connections/databases/tables/schema/query）。
  只读语句校验（单条、白名单首关键字、写关键字扫描、Redis/Mongo 命令白名单、拦 `$out`/`$merge`），
  结果最多 200 行并在截断时置 `truncated`。写 SQL、改行、Redis/Mongo 写在 admin + confirm 下才考虑再开。
- `cron_admin`：`list/save/delete/run`。
- `webhook_admin`：`list/save/delete/run/logs`（通知外发由面板「通知设置」中的 Webhook 等渠道承担，并通过 `panel_notify` 触发）。

## 7. 关键机制

### 7.1 Tool 契约扩展

在 `backend/internal/mcp/server.go` 扩展：

```go
type ActionSpec struct {
    Mutating    bool
    Destructive bool
    LongRunning bool
    Scope       string // read | write | admin
    Desc        string
}

type Tool struct {
    Name        string
    Description string
    InputSchema map[string]any
    Handler     func(args map[string]any) (string, error)
    RichHandler func(args map[string]any) (*ToolResult, error)
    Owner       string
    Category    string
    Actions     map[string]ActionSpec
    Mutating    bool // 单动作工具
}
```

注册域工具时自动生成 `inputSchema`：

```json
{
  "type": "object",
  "properties": {
    "action": {"type": "string", "enum": ["list", "create", "delete"]},
    "id": {"type": "integer"},
    "domain": {"type": "string"}
  },
  "required": ["action"]
}
```

每个 action 的必填项由 handler 校验，错误返回 `missing: ["domain"]`，不要把 `oneOf` 塞进 schema（部分模型网关不支持）。

### 7.2 分动作门控矩阵

| 场景 | read | write | destructive |
|---|---|---|---|
| 内置 Agent · observe | 允许 | 拒绝 | 拒绝 |
| 内置 Agent · confirm | 允许 | 挂起等确认 | 拒绝 |
| 内置 Agent · auto | 允许 | 允许 | 默认拒绝；`allowDestructive=true` 时二次确认 |
| `/mcp` Key · read | 允许 | 拒绝 | 拒绝 |
| `/mcp` Key · write | 允许 | 允许 | 拒绝 |
| `/mcp` Key · admin | 允许 | 允许 | 需 `confirm=true` + 审计 |

实现要点：

- `opsagent/tools.go` 的 `buildToolset` 不再“整工具剔除”，改为“有 read action 的域工具保留，dispatch 时按 action 判断”。
- `needsConfirm` 改为 `needsConfirm(mode, tool, action)`。
- `dispatchRich` 在调用前做第二次门控，防止模型绕过。
- 新增会话配置 `AllowDestructive`（默认 false），工作台可开关并提示风险。

### 7.3 API Key 作用域

- `model.ApiKey` 增加 `Scope string`（`read|write|admin`）。
- 迁移：存量 Key 空值按 `admin` 处理，避免升级后旧客户端失效；新建 Key 默认 `read`，创建时可选。
- `/mcp` 鉴权后把 scope 放进 request context；`mcp.Server` 读取并校验 action scope。
- `tools/list` 的 annotations 按工具整体给：`readOnlyHint`、`destructiveHint`、`idempotentHint`；域工具混合动作时保守标记 `readOnlyHint=false`。
- UI：`McpPage.vue` 增加 scope 列、创建时选择、工具目录按 category 分组、单工具试调用（带参数表单/JSON）。

### 7.4 审计与脱敏

- 所有 `/mcp` 调用：`mcp.tool.call` / `mcp.tool.denied`，记录 `keyId/keyName, tool, action, scope, args(redacted), durationMs, isError`。
- 所有 Agent 工具调用：`opsagent.tool.call`，记录 `sessionId, tool, action, mode, args(redacted), durationMs, isError`。
- 高危动作保留领域审计：`host.firewall.apply`、`backup.restore`、`host.agent.uninstall` 等。
- 脱敏规则：`password/passphrase/privateKey/token/secret/apiKey/authorization` 一律 `***`；`content` 只记字节数与 sha256 前 8 位；`config` 只记 key 列表。
- 参数截断 2KB；错误信息也脱敏。

### 7.5 结果、分页与异步任务

- 列表统一 `limit/offset/q`；返回 `meta.total`。
- 长任务统一返回 `jobId`：
  - compose：`StartAction` + `LatestJob`，`app_admin.job`；
  - cert：`StartTaskRun` + `run_get`；
  - backup：`StartBuild/StartRestore/StartUpload`；补 `JobByID`，`backup_admin.status(jobId)`；
  - docker pull：P1 引入 job，或同步 + 120 秒超时；
  - host agent install/upgrade：P0 同步 + 120 秒；P1 改 job。
- Agent 侧结果超过 8k 时，返回摘要 + `nextOffset`，不再盲目截断；错误字段必须完整保留。
- 保持 text JSON 兼容；MCP 2025-06-18 客户端可额外返回 `structuredContent`（P2）。

### 7.6 插件 SDK

- `sdk.Context` 新增：
  ```go
  RegisterMCPToolWithOptions(name, description string, schema map[string]any,
      opts MCPToolOptions, handler func(args map[string]any) (string, error))
  ```
  `MCPToolOptions{Mutating, Destructive, LongRunning, Category, Actions}`。
- 旧 `RegisterMCPTool` 默认按 `Mutating=true` 处理（未知工具按处置类，宁可误拦不可漏放）；插件作者应迁移到 `RegisterMCPToolWithOptions`，把只读工具显式标为 `Mutating=false`。内置插件升级：
  - `cronjobs_run`、`webhooks_trigger_webhook` 标 `Mutating=true`；
  - `send_notification` 标 `Mutating=true`（有副作用）；
  - `list_*` 保持只读。
- 插件工具同样进入分动作门控与审计。
- `Meta` 新增 `MCPToolsSummary`：**收纳组说明只取该字段**，不再复用 `Description`。
  插件描述覆盖的是「含前端页的完整能力」，直接当组说明下发给模型会诱导它调用并不存在的工具
  （例如 dbadmin 描述写了库表浏览/DDL/行编辑，但 MCP 侧只开放只读子集）。
  外部插件在 `plugin.yaml` 用 `mcpToolsSummary` 声明。
- 插件 MCP 工具名统一为 `<插件ID>_<工具名>`；插件内部若已自带前缀（如 `cronjobs_list`）会被去重，
  避免出现 `cronjobs_cronjobs_list` 这种双前缀。

### 7.7 工具数

- 域工具、waf / host_defense 精细策略工具与插件工具均按工具组收纳，默认不出现在 `tools/list`；内置 Agent 初始工具表只保留常驻核心工具。
- Agent 默认工具面目标 ≤ 60；外部 MCP 工具超过 40 时给出明确警告，超过 96 拒绝注入并提示精简。
- `tools/list` 只保留常驻核心工具与元工具，外部客户端与内置 Agent 使用同一套工具组入口。

## 8. 代码落点

| 模块 | 改动 |
|---|---|
| `internal/mcp/server.go` | Tool 元数据、actions、annotations、scope context、audit hook |
| `internal/http/routes_mcp.go` | 域工具注册、Key scope 校验、审计接线 |
| `internal/model/model.go` | `ApiKey.Scope` |
| `internal/opsagent/tools.go` | 分动作门控、`ToolList` 分类 |
| `internal/opsagent/prompt.go` | 新工具名、SOP、长任务轮询规则、destructive 规则 |
| `internal/opsagent/inspect.go` | 巡检项改用新工具，新增 `apps` 巡检 |
| `internal/site` | 复用现有 CRUD，无需大改 |
| `internal/compose` | `action` 改异步；补 job 查询；保持 Import/Decl |
| `internal/cert` | 把 handler 里的任务 save/delete 抽到 service |
| `internal/http/routes_hosts.go` | 把 add/save/delete/install 抽到 service/`hostops` |
| `internal/agent` | 复用 Firewall 方法，补 Apply 参数校验 |
| `internal/backup` | 补 `JobByID`；restore 走 StartRestore |
| `internal/waf` | 补规则 upsert 的 service 方法（当前在 handler） |
| `internal/plugin` + `sdk/plugin` | 新注册方法、settings 保存抽 service |
| `frontend/src/views/McpPage.vue` | scope、分类、试调用 |
| `README.md` | 工具清单、Key scope、能力边界 |

## 9. 兼容与迁移

1. 旧版按名直调工具全部删除，`/mcp` 只保留域级 action 工具（工具组）+ 常驻核心工具。
2. 存量 API Key 视为 `admin`；新 Key 默认 `read`，UI 明示。
3. 旧插件 `RegisterMCPTool` 默认按 `Mutating=true` 处理；内置插件按新方法重注册。
4. 旧会话的防御模式不变；`AllowDestructive` 默认 false，危险动作需显式开启。
5. 发布节奏：`v1.2.0-alpha1`（契约）→ `alpha2`（app/site/cert）→ `beta`（host/firewall/backup）→ `v1.2.0`（P1）。

### 旧工具迁移映射（旧工具已删除，仅作能力对照）

| 旧工具 | 新入口 |
|---|---|
| `list_sites` / `create_proxy_site` / `toggle_site` | `site_admin.list` / `create` / `set_state` |
| `nginx_test_reload` | `site_admin.nginx_test` / `reload` |
| `compose_projects` / `compose_action` | `app_admin.list` / `action` |
| `list_cert_tasks` / `run_cert_task` | `cert_admin.list` / `run` |
| `host_list` / `host_metrics` / `host_events` / `host_check` | `host_admin.list` / `metrics` / `events` / `check` |
| `host_firewall_status` / `host_ban_ip` / `host_unban_ip` | `firewall_admin.status` / `ban` / `unban` |
| `list_port_forwards` / `create_port_forward` / `toggle_port_forward` / `delete_port_forward` | `portforward_admin.*` |
| `security_overview` / `security_events` / `security_block_ip` / `security_unblock_ip` | `firewall_admin.security_overview` / `security_events` / `security_block` / `security_unblock` |
| `waf_stats` / `waf_recent_hits` | `firewall_admin.waf_stats` / `waf_hits`（精细策略见 `waf` 组） |
| `backup_items` / `backup_list` / `backup_create` / `backup_status` / `backup_schedule` | `backup_admin.*` |
| `list_containers` / `container_action` / `container_recent_logs` | `app_admin.container_list` / `container_action` / `container_logs` |
| `panel_notify` / `update_check` | 保留为常驻核心工具（无域级替代） |

## 10. 验收标准

### 10.1 功能场景（必须全走 MCP，不打开 UI）

1. **新主机接入**：`host_admin.save(install=true)` → `host_admin.list` 在线 → `host_admin.check`。
2. **应用上线**：`app_admin.scan` → `import` → `add_site` → `site_admin.update(ssl)` → `cert_admin.save` → `cert_admin.run` → `run_get` → `site_admin.conf_get` → `backup_admin.create`。
3. **故障处置**：`docker_admin.logs` → `app_admin.action` → `app_admin.job` → `site_admin.set_state(maintenance)` → `notify_admin.send`。
4. **安全处置**：`security_admin.overview` → `firewall_admin.ban` → `waf_admin.settings_save` → `notify_admin.send`。
5. **备份恢复**：`backup_admin.list` → `restore`（confirm）→ `status(jobId)` → `notify_admin.send` 提醒重启。

### 10.2 治理与质量

- `read` Key 调 write/destructive 必须 403；`write` Key 调 destructive 必须 403；`admin` 调 destructive 必须 `confirm=true`。
- observe 模式只能调 read action，write/destructive 会被拒绝；confirm 模式挂起并可拒绝；auto 模式 destructive 默认拒绝。
- 每次调用有 AuditLog；密码/私钥/Token 不出现在日志与工具结果。
- 插件 `cronjobs_run`/`trigger_webhook` 在 observe 模式被拦截。
- 工具数 ≤ 60；`tools/list` 带 annotations。
- 长任务不阻塞 MCP 调用；job 可轮询；错误尾部不丢。
- 单测覆盖：action 校验、门控矩阵、scope、审计脱敏、分页；集成覆盖 5 条主链。

## 11. 实施顺序与工作量（粗估）

| 阶段 | 内容 | 工作量 |
|---|---|---|
| Phase 0 | Tool 契约、分动作门控、Key scope、审计、结果规范 | 3~5 人日 |
| Phase 1 (P0) | app/site/cert/host/firewall/backup/portforward + 旧直调工具删除 | 8~12 人日 |
| Phase 2 (P1) | docker/security/WAF/nginx/file/plugin/notify/panel | 8~10 人日 |
| Phase 3 (P2) | db/cron/webhook、统一 job、requestId 幂等、MCP 调试台 | 5~8 人日 |

总计约 4~6 周。建议每阶段独立发版，避免一次性大改。

若需要更快见效，可先做 **P0-lite**：只上 `app_admin`、`site_admin`、`cert_admin`、`host_admin` 四个域（约 6~8 人日），防火墙/备份先沿用现有工具，Phase 1.5 再补齐。这样能先打通“主机接入 + 应用上线 + 证书”三条最常用的链路。

## 12. 风险与对策

| 风险 | 对策 |
|---|---|
| HTTP handler 逻辑抽 service 时行为漂移 | 先抽 service，HTTP 改薄，跑现有测试 + 手测 |
| 域工具 action 太多，模型选错 | action enum + 每 action 描述 + 必填校验 + 错误提示可用 action |
| destructive 误操作 | admin scope + confirm + allowDestructive + 审计 + 可回滚动作优先 |
| 工具数/外部工具超限 | 域工具与插件统一按组收纳；外部工具上限 40/96 双阈值 |
| 测试覆盖低（63 文件仅 4 测试） | 新增门控/审计/scope 单测，5 条主链集成测试 |
| 旧客户端依赖旧工具 | 直接删除旧直调工具，客户端迁移到域级 action 工具 |
| Key 升级后旧客户端失效 | 存量 Key 按 admin 处理 |

## 13. 需要评审拍板的点

1. 是否接受“域级 action 工具”替代逐个工具（推荐接受，长期工具数可控）。
2. `auto` 模式下 destructive 是否强制 `allowDestructive` + 二次确认（推荐强制）。
3. 新建 API Key 默认 `read` 还是 `write`（推荐 `read`）。
4. P0 是否包含备份恢复与主机防火墙 apply（推荐包含，否则“正常运维”不完整）。
5. 本期是否开放本机 shell（推荐不开放；用结构化工具覆盖，后续单独评估）。

## 附录 A：`app_admin` schema 示例

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["list", "scan", "parse", "hidden", "import", "add_site",
               "import_decl", "sync_decl", "write_decl", "refresh",
               "set_disabled", "action", "job", "delete", "restore"]
    },
    "dir": {"type": "string", "description": "应用目录（容器内路径）"},
    "projectId": {"type": "integer"},
    "service": {"type": "string"},
    "port": {"type": "string"},
    "domain": {"type": "string"},
    "ssl": {"type": "boolean"},
    "disabled": {"type": "boolean"},
    "op": {"type": "string", "enum": ["up", "down", "restart"], "description": "action=action 时的 compose 操作"},
    "since": {"type": "integer", "description": "job 日志起始行号"}
  },
  "required": ["action"]
}
```

> 说明：域工具的统一动作参数是 `action`；当某个 action 自身还需要“子动作”时，用 `op`（如 `action=action, op=up`），避免与 `action` 重名。其他域同理用 `op` 或 `state`，在实现时统一。

## 附录 B：SOP 提示词要点

- 变更前先 read：`app_admin.list`/`site_admin.get`/`cert_admin.list`/`host_admin.list`/`firewall_admin.status`。
- 长任务：拿到 `jobId` 后轮询，不要重复提交；失败先看 job 尾部日志。
- destructive：先说明影响范围、回退方式，再调用；恢复备份后必须 `notify_admin.send` 提醒重启。
- 不猜 ID：先 list 再操作；ID 不存在时返回明确错误，不反复重试。
- 证书：`dns-01` 先确认 DNS 凭据；`http-01` 确认 80/9100 可达。
- 防火墙：`apply` 后 180 秒内 `confirm`，否则自动回滚；先验证面板连通。
