# 主机管理 Agent 设计（P0 技术方案）

> 目标：把「一台能 SSH 登进去的机器」升级为「一台能持续管理、持续防护的机器」。
> 定位：SSH 是引导通道（bootstrap），Agent 是常驻控制面，主机页是操作台，MCP 是对外接口。

## 1. 边界

**做**：主机清单统一、Agent 安装/更新/卸载、心跳与基础指标、主机防御动作（SSH 加固、账号与持久化检查、端口暴露、封禁）、事件统一、MCP 工具。

**不做**：通用监控（历史曲线/告警阈值/图表缩放）、通用远程执行、eBPF 级 EDR。跨平台边界（2026-12 更新）：原始 P0 只支持 Linux + systemd；现在 Windows/macOS Agent 提供「指标 + 富系统信息 + 文件传输 + 安装/卸载/自动升级」，Linux 保留全部防火墙/防御/审计/端口转发特权能力，非 Linux 不做 nftables/pf 语义的伪装。

## 2. 总体架构

```
浏览器 ──HTTP/WS──> 面板（控制面：策略、审批、审计、UI）
                     │  ▲
                     │  │ 反向 WebSocket（Agent 出站，无需入站端口）
                     ▼  │
                  Agent（宿主侧：采集 + 本地判定 + 受限执行）
                     │
                     ├─ /var/log/auth.log | /var/log/secure | journald
                     ├─ nftables（封禁）
                     ├─ /proc、ss、systemd
                     └─ 本地 spool（断网自治 + 补传）
```

三条硬原则：

1. **检测在 Agent，策略在面板**。断网时 Agent 按最后一份策略继续工作，事件落本地队列，恢复后补传。面板永远不做实时判定。
2. **控制通道与交互式终端分离**。PTY 只服务人，Agent 通道只服务机器。
3. **Agent 只暴露结构化动作白名单**，永不提供通用 exec。

## 3. Agent 设计（主流形态）

单静态二进制 `zjagent`，子命令式：

| 子命令 | 作用 |
|---|---|
| `install`（默认） | 探测环境 → 落盘 → 装 unit → 启动 → 回连确认 |
| `run` | 前台运行（调试 / 非 systemd 环境） |
| `uninstall [--purge]` | 停 unit、删 unit、删目录，可选清空 spool/配置 |
| `version` | 打印版本与协议版本 |
| `doctor` | 自检：权限、systemd、nftables、日志源、出网、时钟偏移 |
| `update` | 手动触发面板下发式更新（等价于面板按钮的本地版） |

运行参数：

- unit：`zjagent.service`，`Restart=always`，`RestartSec=5`，`LimitNOFILE=65535`
- 配置 `/etc/zjagent/agent.yaml`（0600）：面板地址列表、采集周期、spool 上限、日志级别
- token `/etc/zjagent/token`（0600，单独文件，便于轮换）
- 状态/spool `/var/lib/zjagent/`
- 版本双槽：`/usr/local/lib/zjagent/versions/<ver>/zjagent`，`/usr/local/bin/zjagent` 为 symlink，升级只切 symlink（原子、可秒回滚）
- 资源目标：常态 CPU < 1%、RSS < 50MB；采集周期默认 10s，指标聚合后上报 30s

通信协议（JSON over WSS，Agent 出站）：

```
agent → panel  hello   {agentId, version, protocol, os, arch, kernel, hostname, bootAt, clockSkew}
panel → agent  welcome {hostId, policyVersion, policy, serverTime}
agent → panel  heartbeat {ts, load, mem, disk, conns, sshSessions, failRate}
agent → panel  eventBatch [{seq, layer, kind, severity, ip, detail, ts, count}]
panel → agent  cmd     {id, kind, params, deadline}
agent → panel  cmdResult {id, status, output, error, startedAt, finishedAt}
agent → panel  metric  {ts, series...}
```

- 指令幂等：`cmd.id` 全局唯一，Agent 本地持久化已执行 ID（保留 24h），重复下发直接回放结果。
- 事件补传：`eventBatch` 带单调 `seq`，面板按 `seq` 去重，Agent 收到 ack 才推进游标。
- spool 上限默认 200MB，超限按 LRU 丢最旧事件并把丢弃数量作为指标上报（不静默丢）。
- 本地熔断：连续 3 次高危指令失败或凭据失效 → 进入只读模式（只上报，不执行），需面板重新授权。

## 4. 安装幂等与更新机制（对应需求 1）

**幂等**：安装脚本是「收敛」而非「一次性执行」。

```
探测（OS/arch/libc/systemd/root/curl|wget/出网/时钟）
  → 已装且版本一致且配置一致  → 直接回连确认，退出 0
  → 已装且版本不同            → 走升级路径（双槽切换）
  → 未装                      → 下载 + 校验 sha256 + 安装 + 启动
  → 任一步失败                → 明确报错退出，不留半装状态（失败回滚）
```

非 root 且 sudo 需要密码时，**执行前就报错退出**，不做“装一半”。

**更新感知**（三层，主次明确）：

1. **握手协商（主）**：Agent 每次重连上报 `version` + `protocol`，面板比对 → 标记「落后 N 个版本 / 协议不兼容」。离线机器也能在面板看到“该升级”。
   - **回连自动升级**（已落地，`autoupdate.go`；`ZJPANEL_AGENT_AUTOUPDATE=0` 可关）：面板内置 Agent 比上报版本新时立即下发 `upgrade`，无感跟进面板版本。守卫条件：仅 linux + 已内置架构（amd64/arm64）；面板自身是预发布（`-rc`/dev）不下发，目标是 dev 构建时可升到正式版；Agent 未上报版本（`""`）不动。
   - **冷却与退避**：与手动升级共用 `kind=upgrade` 记录作冷却通道——最近 10 分钟已有升级指令则不重复下发（升级失败时 Agent 保持旧版本重连，没有冷却会形成「每次重连都下载一遍」）；连续失败按 10m→20m→40m 指数退避、封顶 1h（内存态，面板重启清零），冷却查询出错保守跳过本轮。
2. **面板下发（执行）**：`upgrade` 指令携带目标版本 + 下载地址（`/api/agent/bin/<arch>`，token 鉴权）+ sha256；Agent 下载校验 → 驻留新槽 → 切 symlink → 重启 → 新进程自检通过并回报；失败由 systemd 拉起旧槽（`previous` symlink 保留）。

   **Windows 的替换链路（2026-12 修正）**：运行中的 exe 不能被覆盖，所以不能像 Linux 那样直接换 symlink。做法是把新二进制先落到状态目录的暂存区，
   再由**它自己的 `upgrade-helper` 子命令**（独立进程，`DETACHED_PROCESS` 派生，服务被停掉也不会被连带杀掉）完成：
   停服务 → 等真正 `Stopped`（最多 60s）→ 写临时文件再改名覆盖 → `ChangeServiceConfig` 改 binPath → 回读校验 → 启动 → 等 `Running`。
   任一步失败都回滚 binPath 并尝试拉起旧服务，同时把结果写 `upgrade-result.json`。
   上一版用 PowerShell 做这件事，`exec.Command(...).Start()` 的错误被 `_ =` 吞掉：脚本没跑起来也会回「即将重启」，
   面板只能看到「还是旧版本」而没有任何原因 —— 这是本次修正的根因。PowerShell 现在只作为「派生进程都失败」时的兜底，
   并且同样带等待停稳 / 回读校验 / 结果落盘。

   **结果闭环**：辅助进程写盘的结果随下次 `hello` 的 `upgradeResult` 上报，面板转成主机事件（成功/失败+原因）；
   手动升级后另外在面板侧盯 3 分钟：Agent 没有以新版本回连就以「升级未生效」告警，并提示重跑安装命令，
   不再把「回执收到了」当成「升级成功了」。
3. **Agent 定时自检（兜底）**：每 1h ±10min 抖动检查一次（可关），只上报不自动执行。

**面板展示**：

- 主机列表：`v0.3.2 · 面板 v0.4.0 · 落后`，落后项单独高亮。
- 主机详情：Agent 版本、协议版本、上次升级时间、升级结果。
- 操作：单台「升级」、批量「升级选中」、`升级失败自动回滚` 开关（默认开）。
- 灰度：批量升级默认分批（每批 ≤ 10% 或 ≤ 5 台），单台失败即暂停后续。

## 5. 认证与连接（对应需求 3）

- **两级 token**：`bootstrap token`（面板生成，30 分钟有效、单次使用、绑定创建时的 IP 可选）→ 换取 `host token`（长期、按 host 存储、可轮换、可吊销、记录最后使用时间）。
- 存储：复用 `pkg.SecretBox` 的 ctx 加密，不明文落库。
- **多地址回退**：面板地址列表支持「主域名 → 备用 IP → 备用端口」，Agent 依次尝试；失败原因分类回显（DNS / TLS / 超时 / 401 / 协议不兼容）。
- **TLS**：优先域名证书；IP 直连时用面板证书指纹固定（注入时下发，Agent 校验，防中间人）。
- 面板侧独立 `agent.Registry`（`hostID → conn`），心跳 45s 无消息判离线，指令排队 + 超时（默认 30s）+ 重试（3 次）。

## 6. 终端与主机合并（对应需求 2）

**决策：合并。** 理由：一台机器只应有一个「对象」，凭据、Agent、终端、防御都挂在它身上，避免两套主机清单。

进入主机列表的两条路径：

| 路径 | 流程 |
|---|---|
| **SSH 添加** | 填 host/port/user/凭据 → 测试连接 → 勾选「立即安装 Agent」（默认勾选）→ 注入并回连确认 |
| **命令安装** | 面板生成一行命令（含 bootstrap token + 面板地址）→ 目标机执行 → Agent 回连 → 首次 hello 即自动认领（无需人工操作；`POST /:id/claim` 仍保留供改名用） |

终端能力的落位：

- 每台主机详情内 **「终端」Tab**，复用现有 PTY + WS 实现（`terminal.Session` 不动）。
- 内置伪主机 **「本机」**（`local`）：永远在线、不可卸载、隐藏 SSH/Agent 相关 Tab，承接原「容器内 Shell」能力。
- 「临时连接」（不保存凭据的 ad-hoc SSH）放在主机页顶部入口，不占左侧菜单。
- 路由：`/terminal` 保留并重定向到 `/hosts?connect=adhoc`，旧深链不失效。

左侧菜单最终：`仪表盘 / 应用 / Nginx / 主机 / 证书 / 监控 / WAF / MCP / 插件 / 设置`（去掉「终端」，「安全」→「WAF」）。

## 7. 主机页信息架构（对应需求 4）

左侧列表（master）：状态点（在线 / 离线 / 待认领 / 未装 Agent / 有告警）、分组、搜索、按告警数排序。

右侧详情（detail）Tabs：

1. **概览**：健康分、负载/内存/磁盘、监听端口数、SSH 会话、最近事件、Agent 版本。
2. **防御**：检查项列表（SSH 加固 / 账号异常 / 持久化点 / 端口暴露 / webshell），每项显示「上次检查时间 / 风险数 / 是否可自动修复」。
3. **进程·端口·连接**：三张表，支持按进程名/端口过滤。
4. **事件**：该主机时间线（与 WAF 事件同源，带 layer 标签）。
5. **终端**。
6. **设置**：策略覆盖、升级、换绑、卸载、删除记录。

防御动作统一四段式：**检查（dry-run）→ 结果预览（含影响面）→ 应用 → 结果/回滚**。四项检查共用同一套交互组件，不做四种花样。

## 8. 卸载（对应需求 6）

原则：**只有确认卸载成功才删记录。**

| 路径 | 流程 | 面板状态 |
|---|---|---|
| 面板下发 | `uninstall` 指令 → Agent 停 unit/删文件 → 回报 `uninstalled` → 面板删除记录 | 已卸载（自动删） |
| 本机命令 | `zjagent uninstall --purge` → 尽力先上报 `uninstalling` → 本地清理 | 心跳超时后标「疑似已卸载」，用户手动确认删除 |
| 离线强制 | 面板「强制移除记录」 | 标「未确认移除」，记录保留 30 天，不假装成功 |

### 8.1 换绑主机（同一条记录交给另一台机器）

场景：旧机器报废/重装系统/迁移，但希望保留这台主机的「身份」——名称、分组、标签、
组网 IP、隧道开关、端口转发规则、防火墙策略、事件历史，不删记录重建。

流程：设置 Tab「换绑到其它主机」→ 填新机器访问面板的地址 → 生成三平台命令
（内部是 `POST /api/hosts/:id/agent/rebind`）→ 在新机器执行。

生成命令的同时完成：

| 分类 | 处理 |
|---|---|
| 保留 | 名称/分组/标签、组网地址（`mesh_ip`）、隧道期望态（`tunnel_enabled`）、端口转发规则、防火墙策略与历史版本、主机事件 |
| 清空 | SSH 地址/端口/用户名/三种凭据（它们属于旧机器）、Agent 身份/版本/协议/能力位/机名/系统信息/最后在线/远端 IP、Claimed |
| 吊销 | 旧长期 token（`token_hash`）与旧 bootstrap token，旧 Agent 控制连接立即断开；组网隧道连接也立刻关闭（`meshtun.CloseHost`） |
| 状态 | `agent_status=pending`、隧道 `pending`（等新机器 hello 重建）、清零隧道收发字节；删 `HostCheck` 巡检结果、清空该主机排队中的 `agent_commands`（都属于旧机器的运行时状态） |

实现要点：

- `agent.Service.ResetBinding` 先摘连接注册表再关连接，并等待旧连接的 `done` 通道
  退出读循环后再返回——否则旧连接手里刚读到的心跳可能在路由清空字段之后又把
  `agent_status` 写回 online，留下「已换绑但显示在线」的假象。
- 关闭旧连接用 `CloseNow` 而不是带 close 帧的优雅关闭：旧机器可能已经卸载/断电，
  等对端回 close 帧会白等几秒。
- 新机器用换绑命令里的 bootstrap token 首帧 hello 认证 → 自动认领（同命令安装），
  welcome 按保留的期望态自动建隧道，端口转发 revision 对账自动下发。
- **防火墙策略只保留配置，不会静默应用到新机器**：新机器首次连接时内核里没有任何
  `inet zjpanel` 规则，防火墙 Tab 会显示「未应用」并提示「立即应用」。不做自动应用是因为开启默认拒绝需要一次连通性确认（deadman 倒计时），无人值守时自动应用会被回滚。
- 限制：内置「本机」不能换绑；有进行中的跨主机文件传输时拒绝（避免两端角色错位）；
  换绑后旧机器的 SSH 凭据已清空，若还想用 SSH 终端需重新填写。

## 9. 封禁中心（全局实体）

WAF（HTTP，nginx `geo`）与主机（全端口/SSH，nftables）都要封 IP，**必须单一数据源**：

```
Ban { value(IP/CIDR), scope(http|host|both), source(waf|host|manual|ai),
      reason, until, createdBy, createdAt, hits }
```

- WAF 页与主机页都是它的视图：WAF 页只看 `scope ∈ {http, both}`，主机页只看 `host/both`。
- `both` 触发两个执行器（渲染 nginx + agent 下发），任一失败要显式提示「部分生效」。
- 解封也从这一个入口走，避免“WAF 解了主机还封着”。

## 10. MCP 工具

命名 `host_*`，与 HTTP API 共用同一个 service 方法与同一套 audit，不为 MCP 开旁路。

| 工具 | 权限 |
|---|---|
| `host_list` / `host_get` / `host_metrics` / `host_ports` / `host_events` / `host_processes` / `host_ssh_sessions` / `host_check_list` | 只读 |
| `host_check_run`（dry-run 检查） | 只读副作用（不改系统） |
| `host_install_agent` / `host_uninstall_agent` / `host_upgrade_agent` | 写，AI 默认不给 |
| `host_block_ip` / `host_apply_sshd` / `host_lock_user` / `host_scan_webshell` | 写，必须人在环 |

## 11. 数据模型

```go
// Host 合并原 SshHost（保留表名，增量加字段）
Host { ID, Name, Addr, Port, Username, AuthType, PasswordEnc, PrivateKeyEnc, PassphraseEnc,
       Group, Tags, AgentID, AgentStatus, AgentVersion, Protocol, LastSeen, OSArch, CreatedAt }

HostAgent { HostID, AgentID(uuid), TokenEnc, Version, Protocol, Status(pending|online|offline|uninstalled|pending_claim),
            RemoteIP, BootAt, LastSeen, UpdatedAt }

AgentCommand { ID(uuid), HostID, Kind, Params(json), Status(queued|sent|ok|failed|timeout),
               Attempts, Output, Error, CreatedAt, AckedAt }

HostCheck { ID, HostID, Kind, Status, Findings(json), Risk, AppliedAt, RollbackRef }

Event { ...现有字段, HostID, Layer(l7|l4|host) }   // 与 security.Event 同构
```

## 12. 接口清单

主机：`GET/POST /api/hosts`、`PUT/DELETE /api/hosts/:id`、`POST /api/hosts/:id/test`

Agent：`POST /api/hosts/:id/agent/install|uninstall|upgrade`、`GET /api/hosts/:id/agent/doctor`

防御：`POST /api/hosts/:id/check/:kind`（ssh/accounts/persistence/exposure/webshell，只读）、`POST /api/hosts/:id/apply`、`POST /api/hosts/:id/rollback`（规划）

主机层封禁：`GET /api/hosts/:id/firewall`、`POST /api/hosts/:id/bans`（body: ip/seconds）、`DELETE /api/hosts/:id/bans/:ip`

数据：`GET /api/hosts/:id/metrics|events|commands`

Agent 侧：`GET /api/agent/time|install.sh|bin/:arch`、`WS /api/agent/ws`、`POST /api/agent/register`

## 13. 分期

- **P0（3~4 天）**：Host 模型合并 + bootstrap（SSH 注入 / 命令安装）+ Agent 握手/心跳/指标 + 版本展示与升级 + 卸载三路径 + 主机页列表与详情 + 菜单调整（终端并入、安全改 WAF）。
- **P1（4~5 天）**：SSH 加固、账号/持久化检查、端口暴露、事件接入、封禁中心重构、nftables 执行器。
- **P2（3~4 天）**：MCP 只读工具、批量注入、灰度升级、主机列表分组与告警排序。
- **P3**：webshell 扫描、进程/连接异常、暴露面体检、AI 编排。

## 14. 风险

1. **面板是单点**：所有 host token 在面板库。必须做 Agent 本地熔断 + 高危动作二次确认 + 面板自身 2FA。
2. **注入脚本的信任问题**：面板必须能展示「将执行的完整脚本 + sha256」，用户能审阅才敢点。
3. **时钟偏移**：日志判定依赖时间，`doctor` 检查偏移 > 30s 直接告警。
4. **升级翻车**：双槽 + 自动回滚 + 分批，禁止一次性全量。
5. **凭据**：建议提供「仅注入时临时使用，不长期保存」选项，并审计凭据使用。

## 15. 实施状态（P0，2026-11-26）

### 已落地

| 模块 | 实现 | 代码位置 |
|---|---|---|
| 数据模型 | `SshHost` 扩展 group/tags/local/agentId/agentStatus/agentVersion/agentProto/agentLastSeen/remoteIp/osArch/tokenHash/claimed；新增 `AgentCommand`；AutoMigrate | `backend/internal/model/model.go`、`boot/db.go` |
| 控制面 | 两级 token（bootstrap 内存 30min / host token sha256 落库）、连接注册表、心跳、指标与事件环形缓存、指令队列（DB 持久化 + 30s 超时 + 重连补发）、卸载 ack | `backend/internal/agent/agent.go` |
| 安装 | 脚本由面板生成：幂等收敛、root/systemd/架构检测、sha256 校验、双槽目录 + symlink、systemd unit；SSH 注入前先 `uname -m` 探测 arch | `backend/internal/agent/install.go`、`http/routes_hosts.go` |
| Agent 端 | `zjagent` 单二进制：run/install/uninstall/upgrade/doctor/version；15s 心跳；采集负载/内存/磁盘/CPU/连接/SSH 会话/端口；SSH 基线只读审计；双槽升级自替换；断网 spool | `backend/cmd/zjagent/`（`sys_unix.go`/`sys_other.go` 分平台） |
| API | hosts CRUD、test/claim、agent install/uninstall/upgrade、metrics/events/commands、check/ssh；Agent 侧 `time`/`install.sh`/`bin/:arch`/`ws`/`register` | `backend/internal/http/routes_hosts.go` |
| MCP | `host_admin`（主机列表/指标/事件/基线/Agent 管理）、`firewall_admin`（主机防火墙状态与封禁/解封）、`host_defense`（主动防御精细策略）（检查类只读；封禁类写操作走 Agent 既有通道并留审计） | `backend/internal/http/routes_mcp.go`、`mcp_ops_host.go`、`mcp_host_defense.go` |
| 前端 | 新增主机页（左列表右详情，Tab：概览/防御/事件/终端/设置；两种添加入口；安装输出弹窗；升级/卸载/删除）；终端页支持 `?host=`/`?local=1` 与「装 Agent」；菜单去终端、加主机、安全→WAF | `frontend/src/views/HostsPage.vue`、`TerminalPage.vue`、`SideMenu.vue`、`router/index.ts` |
| 终端内嵌 | 「主机 → 终端」默认按需开启单会话；连接前、连接后均可选择「打开完整终端」。SSH 和 Agent 均支持按当前会话接续，URL 只传主机 ID。完整终端保留多标签、文件管理和本地 Shell，可返回主机；没有远程主机时也能从主机页空态进入。 | `frontend/src/components/HostTerminal.vue`、`frontend/src/views/TerminalPage.vue` |
| 分发 | Dockerfile 构建 `zjagent` 并按 TARGETARCH 落到 `/app/agent/zjagent-linux-*`；`BinaryPath` 兼容 `AppDir/agent`、`DataDir/agent` | `Dockerfile`、`internal/agent/install.go` |

### 验证记录

- `go build ./...`、`npm run build`、`go test ./internal/agent/ ./cmd/zjagent/` 全部通过。
- 端到端（Windows 本机）：`/api/agent/register` 生成 bootstrap token → `zjagent run` 出站连 `/api/agent/ws` → 首帧 `hello` 认证 → `welcome` 下发长期 token（日志「已换取长期 token」）→ 面板主机状态 `online`、`agentProto=1`、`osArch=windows/amd64`、`lastSeen` 更新。
- 指令闭环：`POST /api/hosts/:id/check/ssh` 下发 `ssh_audit` → Agent 回 `cmdResult` → 事件流出现「指令完成：ssh_audit」，失败原因（Windows 无 `/etc/ssh/sshd_config`）如实回传。
- 在线态：`Online` 同时要求连接存在且 45s 内有 hello/heartbeat；概览每 5s 轮询指标与主机列表，下线事件推送后立即刷新，避免半开连接导致「永远在线、数字不动」。服务端每 10s 向 Agent 下发 `tick`，Agent 读超时 30s，面板重启/连接半开时能快速发现并重连；`connect` 退出时会取消心跳 goroutine，避免卡在等待心跳导致永远不重连。

### 与文档的偏差（有意）

1. **认证走首帧 hello，不走 query token**：避免 token 落入 nginx/面板访问日志；`?token=` 仍兼容（脚本自检）。
2. **不新建 Host 表**：直接扩展 `SshHost`，一台机器一个对象，避免双清单迁移。
3. 二进制下载路径为 `/api/agent/bin/:arch`（单平台维度），非 `{os}/{arch}`。
4. 「版本落后」用 `agentVersion != buildinfo.Version` 判定，够用且不引入 semver 依赖；灰度/分批升级未做。
5. 终端页路由 `/terminal` 保留（主机页以 `?host=` 调用），旧深链不失效；菜单入口已收进「主机」。

### 后续（P1+，2026-11-27 已补第一版）

v1.0.29 起 defense 后续能力落地，仍坚持「检查只读、动作带 TTL、独立表不碰系统规则」：

| 能力 | 实现 | 代码位置 |
|---|---|---|
| 账号基线 | passwd 中非 root 的 UID 0、空密码、shadow 权限、sudoers NOPASSWD、authorized_keys 权限过宽 | `backend/cmd/zjagent/defense.go` |
| 持久化点 | /etc/crontab、cron.d、用户 crontab、profile.d、rc.local、ld.so.preload、systemd 单元（近 7 天变更 + ExecStart 可疑命令） | 同上 |
| 暴露面 | 0.0.0.0 监听端口、21/23/2375/3306/5432/6379/9200/11211/27017/5900 高危端口、nftables/ufw/firewalld/iptables 生效状态 | 同上 |
| Webshell | /var/www、nginx 默认目录、/home、/opt 下 php/jsp/asp 特征扫描（eval/assert/命令执行/base64/ProcessStartInfo），20s、3 万文件上限 | 同上 |
| 主机层封禁 | 独立表 `inet zjpanel` + timeout set + input drop；仅 IPv4、TTL 60s~7d、到期自动解封；不修改用户既有防火墙规则 | `defense.go`、`routes_hosts.go` |
| 检查结果持久化 | `HostCheck` 表按主机 + 类型保存最近一次结果（成功/失败都保存）；页面进入防御 Tab 或刷新时读取，后台每 6 小时对在线主机串行跑五类检查 | `model.go`、`agent/audit.go` |
| 前端 | 防御页五张检查卡 + 结果表（按类型过滤）+ 防火墙状态 + 封禁/解封列表；检查失败显示原因与时间，不再回退「未检查」 | `frontend/src/views/HostsPage.vue` |
| 接口 | `POST /api/hosts/:id/check/{ssh\|accounts\|persistence\|exposure\|webshell}`、`GET /api/hosts/:id/checks`、`GET /api/hosts/:id/firewall`、`POST/DELETE /api/hosts/:id/bans[/:ip]` | `routes_hosts.go` |

尚未做：封禁中心 `Ban{scope}` 与 WAF 共用数据源、sshd 配置自动加固/回滚、批量安装与灰度升级、`host_ports/processes` MCP 工具。Webshell 为特征匹配（非沙箱/静态解析），只用于发现线索，需人工复核。

### 主动防御（2026-11-28）

内嵌轻量 fail2ban：**检测在 Agent、策略在面板**（硬原则落地），AI 运维作为强化层。攻击面全覆盖：主机层（zjagent 检测）、web 层（安全中心/WAF 已有检测，本次上总线）、面板自身（登录限速）。

| 能力 | 实现 | 代码位置 |
|---|---|---|
| 检测器框架 | `sourceDef` 注册表：日志行流 + 行处理；SSH 爆破是首个实例，后续 MySQL/Redis 等注册新 `sourceDef` 即可 | `backend/cmd/zjagent/detect.go` |
| SSH 检测 | journald（`-u ssh -u sshd -f`）优先，回退 tail `auth.log`/`secure`（inode/size 轮转重开）；失败正则含 `Failed password`/`Invalid user`/`Too many authentication failures`/`maximum authentication attempts exceeded`；每 IP 滑动窗口计数 | 同上 |
| 聚合与升级 | 同窗口只报一次；双倍阈值升级 critical 再报一次（`lastSev`）；达阈值后 30 分钟内成功登录 → `ssh_breakin`（疑似爆破成功） | 同上 |
| 本地自动封禁 | 阈值触发即 `banIP`（独立表 `inet zjpanel`，TTL 到期解封）；断网按最后策略继续检测与封禁 | `detect.go` + `defense.go` |
| 白名单保护 | `ipProtected`：回环/未指定地址 + 面板地址（含 DNS 解析缓存，按地址键控失效）+ 私网段（`banPrivate` 默认关）+ 策略白名单；`banIP` 统一校验，手动 API 与 AI 处置两条路径都被保护 | `defense.go` |
| 策略下发 | 全局一份存 Setting `agent.defense`；`GET/PUT /api/hosts/defense-policy`；Agent 上线（`onHello`）即推送 + 保存时推全部在线主机；Agent 持久化 `/var/lib/zjagent/defense.json`，老版本 Agent 收到 `defense_policy` 回「未知指令」无害，回连自动升级后具备能力 | `internal/agent/policy.go`、`routes_hosts.go`、`zjagent/main.go exec()` |
| 事件上总线 | Agent `event` 消息 → 面板 `onEvent` → 环形缓存 + WS 广播 + **`bus.Publish("host.security")`**；安全中心五类判定 emit → **`bus.Publish("security.attack")`**；面板登录限速触发 → `PublishAttack("面板登录爆破")` | `agent/agent.go onEvent`、`security/security.go emit`、`http/auth.go` |
| AI 强化处置 | opsagent 事件目录细分 `host.security`/`security.attack` 下的具体 kind（SSH 爆破/爆破成功、扫描/爆破/CC/L4/面板登录爆破/站点失血/地区突变），配置按细分 Key 门控，旧大类键加载时自动展开；攻击类事件会话默认防御模式单独取 `AgentConfig.AttackMode`（默认 auto，与普通事件 DefenseMode 分离）；会话绑定事件主机；提示词附处置指引（查封禁/基线排查/延长封禁/通报） | `opsagent/prompt.go`、`service.go handleEvent` |
| 断网补传 | 检测事件断线写 `/var/lib/zjagent/events.jsonl`（≤200 条裁剪最旧一半，与既有 `flushSpool` 补传语义一致）——首次有了写入方 | `detect.go emitEvent/appendSpool` |
| 前端 | 防御 Tab「主动防御（SSH 爆破）」卡片：启用/自动封禁/封私网/统计窗口/失败阈值/封禁时长/白名单，保存即下发并显示生效主机数；设置页 AI 事件目录自动多出两个主题 + 「攻击事件防御模式」 | `HostsPage.vue`、`SettingsAiTab.vue` |

事件 kinds：`ssh_bruteforce`（warning/critical，action=banned/alert）、`ssh_breakin`（critical）。bus 载荷含 hostId/kind/severity/ip/user/count/action/detail，`eventKey` 按 ip 去重（同 IP 10 分钟一个会话）。

### 主机防火墙托管

“前置”指在 Linux 主机上过滤公网入站，转发链先于 Docker 默认过滤链执行，不是云厂商的上游安全组。面板保存期望配置，执行器把整套规则写入独立表 `inet zjpanel`。普通应用不改 ufw/firewalld。**管理入口与核验**可修改默认管理保护、确认方式、站点和超时；规则增删改和版本恢复都先预览，取消不下发。

| 能力 | 实现 | 代码位置 |
|---|---|---|
| 规则模型 | `Policy{Enabled,ConfirmTimeoutSec,Settings}` + `Rule{Proto,PortSpec,SourceCIDR,Comment,Enabled,Order}`；协议为 `tcp/udp/both`。单端口或端口段，可粘贴多个 IPv4/IPv6 地址或 CIDR；空端口必须限定来源。每个协议仅合并不限来源且重叠的端口区间，保留原规则供逐条计数 | `backend/internal/firewall/firewall.go` |
| nft 生成 | 先 `nft -c` 校验再单事务替换。启用时 `input` 与 `forward`（`priority -5`）都 `policy drop`；保留回环、已有连接、基础 ICMP/ICMPv6、DHCP、内部接口与私网基线 | 同上 |
| 管理入口 | 默认保护 TCP 22、探测到的 SSH 端口，以及 `local` 或 `onPanelHost` 主机上的面板配置端口（不含代理或其他重映射端口）。只有 `local` 在面板进程执行；同机 Agent 仍走 RPC。SSH 和面板各支持默认放行、`sources`、`internal`；共用端口时策略必须一致。普通白名单不能扩大受限管理端口的来源，独立转发不受此限制 | `internal/firewall/management.go`、`internal/agent/firewall_changes.go` |
| 协议约束 | `inet_service` 集合只存端口数字，**必须显式 `meta l4proto tcp|udp`**；端口白名单与容器映射（`meta l4proto <proto> ct status dnat ct original proto-dst @allow_<proto>`）都带协议条件，来源全端口规则同样按协议生成 | 同上 `dnatMatch` / `sourceRuleLines` |
| 容器映射 | 按 conntrack DNAT **前原始目标端口**匹配，覆盖 Docker 发布端口；独立 `pf_allow` 子链只放行真实监听的端口转发端口，由 portforward 模块局部刷新，不参与整表重建 | `internal/firewall/runner/nft.go`、`internal/portforward` |
| 应用与确认 | 应用后进 `pending_confirm`，只有面板持锁核验「版本 + 规则哈希 + 启用状态 + `protocolScoped` + `nftAvailable` + 内核 dump 无漂移 + 未超时」才转 `active`；`AppliedRevision` 与期望 `Revision` 分离，回滚后不清除真实生效版本 | `internal/firewall/runner/runner.go`、`internal/agent/firewall.go` |
| 确认方式 | 启用时默认由发起操作的页面约 1.5 秒后开始自动核验，成功即结束倒计时。可勾选手动确认；自定义管理入口、变更管理策略或恢复启用中的版本都必须手动确认，请先用新连接验证 SSH、面板与实际业务。停用直接确认，动态封禁保留 | `internal/agent/firewall_changes.go`、`HostFirewall.vue` |
| 业务核验 | 可选已启用探测且显式配置非回环目标 URL 的站点 ID，不接受临时 URL。面板用独立连接池按站点配置检查，失败保留待确认状态，可重试或回滚；结果、HTTP 状态码和时间写入版本。成功只代表从面板经该路径的检查通过 | `internal/sitecheck/fresh.go` |
| deadman | 确认窗口默认 180 秒，可设 60–1800 秒。超时或重启发现 pending 时恢复上一份**已确认**快照并标记 `rolled_back`；没有已确认版本则只保留动态封禁。回滚后重刷 `pf_allow`，本地 CLI `zjagent firewall panic` 应急停用 | `internal/firewall/runner/runner.go`、`backend/cmd/zjagent/firewall.go` |
| 开机自恢复 | Agent 启动先于连接面板恢复已确认规则；未确认变更先回滚，避免重启后裸奔或带半套规则 | 同上 |
| 旧快照迁移 | 升级后恢复已确认快照时，只对旧生成器的两条通用 FORWARD 规则做协议收紧（`UpgradeProtocolMatches`），不按当前环境重新探测 SSH/网卡，保留当时的端口、接口与来源；`PreviousHash` 衔接数据库旧哈希与执行器新哈希 | `internal/firewall/firewall.go`、`runner.go` |
| 能力位 | Linux Agent 启用、确认需 `firewall_v2`；更旧的版本可停用或回滚。自定义管理策略要求明确上报 `firewall_v3`，不能按 OS 猜测。升级后读取旧快照不补造命中数，重新应用后开始计数 | `cmd/zjagent/platform.go`、`internal/agent/firewall.go` |
| 实际策略 | 以与内核结构一致的 pending / active 快照为准，回滚后显示 `AppliedRevision`。另读 `pf_allow` 和本机 TCP/UDP 套接字。普通白名单计数合并 INPUT 和 FORWARD，重叠规则可重复计数；数值变化不算漂移，重建表后归零。绑定、匹配包数都不代表公网可达 | `internal/firewall/runner/effective.go` |
| 历史恢复 | 列表显示最近 100 个版本，可与当前期望或其他历史版本比较。只接受本机记录下已确认版本的 `restoreRevision`；在主机锁内核对 `baseRevision`，从数据库读取快照，按当前环境重新生成新版本，记录 `restoredFrom` 和审计，不覆盖原记录 | `internal/agent/firewall_changes.go` |
| 接管 | 显式动作停用并禁用 ufw/firewalld，原状态备份到 `/var/lib/zjagent/firewall.*.bak`；检测到 nftables/iptables 默认拒绝时要求「知晓风险继续」 | `cmd/zjagent/firewall.go` |
| 接口 | `GET /api/hosts/:id/firewall/state\|config\|check-sites\|revisions\|revisions/:revision`、`POST .../apply\|confirm\|rollback\|takeover\|panic`。恢复走 `apply`，手动确认传 `{revision, manual:true}` | `backend/internal/http/routes_host_firewall.go` |
| 前端 | 主机详情「防火墙」Tab：实际策略与期望配置分开；预览影响及管理入口，设置核验，显示冲突、漂移、待确认与回滚倒计时，查看历史和恢复 | `frontend/src/components/HostFirewall.vue`、`frontend/src/components/firewall/` |

已知边界：只管主机入站和 DNAT 发布端口，不管云安全组、上游 NAT 或出站。回环直通；其余流量依次处理动态封禁、独立转发 `pf_allow`（仅 INPUT）、连接状态和基础通信、公网口防伪造、内网与容器基线、管理限制、普通白名单、默认拒绝。管理端口要收紧来源应修改管理策略，而非只增加一条普通来源规则。实际管理入口若经过反代或端口重映射，还需单独核对对外端口。

**隔离验证**：默认单测不写内核。以下从仓库根目录运行，需带 nftables、iproute2、util-linux 和 IPv6 的 Linux，以及允许创建用户与网络命名空间的环境。不要在生产网络空间直接打开测试开关。`TestFirewallIsolatedNetwork` 还会另建网关、客户端、应用三个网络空间，用真实 TCP/UDP、IPv4/IPv6 和 DNAT 验证收发、计数及手动/超时回滚，不依赖 Docker 服务。

```sh
set -eu
out=$(mktemp -d)
go -C backend test -c -o "$out/runner.test" ./internal/firewall/runner
go -C backend test -c -o "$out/agent.test" ./cmd/zjagent
unshare --user --map-root-user --net -- env ZJ_TEST_NFT=1 ZJ_TEST_FW_NETNS=1 \
  "$out/runner.test" -test.v -test.run 'IsolatedNetwork|RealNft'
unshare --user --map-root-user --net -- env ZJ_TEST_NFT=1 \
  "$out/agent.test" -test.v -test.run '^(TestFirewallManagedLifecycle|TestMultiSourceDrift|TestBanAndUnban|TestLegacyBanTableUpgrade)$'
```

前端：`node --test frontend/tests/unit/firewall.test.ts` 验证策略计算，`npm --prefix frontend run test:ui -- firewall.spec.ts` 在本地生产构建上用模拟接口验证变更与确认流程。



### 更早遗留（P1+）

- 封禁中心 `Ban{scope}` 重构，WAF 与主机共用数据源。
- 批量安装、灰度升级、`host_ports/processes` 等 MCP 工具。
- 已知限制：Agent 指标采集依赖 `/proc`，Windows 仅用于协议联调，指标为 0。

### 多平台 Agent 与主机间文件传输（2026-12）

跨平台边界与实现：

| 能力 | Linux | Windows | macOS |
|---|---|---|---|
| 反连/心跳/指标 | `/proc` 原生采集 | gopsutil（CPU/内存/磁盘/连接/监听端口） | gopsutil（组件同 Windows） |
| 富系统信息 | `/etc/os-release` + DMI | 注册表 ProductName/DisplayVersion/Build/UBR + BIOS 厂商机型；Build≥22000 纠正 Windows 11 名称 | `sw_vers` + `sysctl hw.model` |
| 常驻 | systemd | 原生 SCM 服务（`x/sys/windows/svc`，`sc failure` 自动恢复） | LaunchDaemon（`com.zjpanel.zjagent`） |
| 安装 | `install.sh` + systemd | `install.ps1` + New-Service/`icacls` | `install.sh` + launchd |
| 自动升级 | 版本目录 + symlink + `systemctl restart` | 版本目录 + detached PowerShell 改 `sc binPath` + 重启 | 版本目录 + symlink + `launchctl kickstart -k` |
| 防火墙/防御/审计/端口转发 | 全量 | 不支持（面板按 caps 隐藏/禁用） | 不支持（面板按 caps 隐藏/禁用） |
| 文件传输 | 支持 | 支持 | 支持 |

Agent `hello` 新增 `osName/osVersion/kernel/deviceModel/cpuModel/cores/caps`；面板落 `os_*`、`kernel`、`device_model`、`cpu_model`、`cores`、`agent_caps`，并在 `onHello` 用面板观测到的 `ClientIP` 补 `remote_ip`。旧 Linux Agent 无 caps 时按 legacy 能力兜底（不含 transfer），回连自动升级后具备传输能力。

**文件传输协议**：控制面仍走反向 WS（只传 `type=transfer` 的完成/校验消息与 `transfer_commit` 指令）；数据面是两次 HTTP 请求：源 Agent `POST /api/agent/transfer/source`，目标 Agent `GET /api/agent/transfer/sink`，面板用 `io.Pipe` 对接，不落盘。一次性 ticket 放 `X-Transfer-Ticket` 头（10 分钟、绑定 transferId/hostId/role）。源/目标各自计算 SHA256，面板比对一致后下发 commit，目标把同目录临时文件 rename 到最终路径；字节不一致、校验失败、取消、面板重启都会 fail 并清理临时文件。单文件上限 `ZJPANEL_TRANSFER_MAX_MB`（默认 10240）。完整设计见 `docs/design-host-transfer.md`。

**分发**：`scripts/build-agents.sh` 交叉编译 5 个平台并 `gzip -9 -n` 到 `backend/internal/agentbin/bin`；Dockerfile 的 `agents` 阶段与 Release 在构建面板前执行，`agentbin` 用 `go:embed` 内置，运行时 `/api/agent/bin/os/:goos/:arch` 直接解压下发，旧 `/api/agent/bin/:arch` 固定 Linux 兼容老 Agent。面板自身更新仍走 `ZJPANEL_UPDATE_URL`，与 Agent 分发无关。

验证：Windows 本机两端 Agent 控制台进程，5MB 文件 A→B 传输成功且 SHA256 一致；覆盖开关/目标已存在拒绝/embedded PE 下载 SHA 校验通过；`go test ./...` 与前端 `npm run build` 通过。

### 非交互命令执行（exec，2026-12）

背景：`host_exec` 原先只有 SSH 一条实现，Agent 托管主机（`authType=none`）直接被拒。但 Agent 本身就是面板在该机上的常驻进程，执行命令不该再依赖 SSH 凭据。

**协议**（控制 WS 数据面，不进 `agent_commands` 队列；队列是「一次请求一次 ack」的短指令模型，没有流式输出/中途取消）：

| 帧 | 方向 | 字段 |
|---|---|---|
| `exec_start` | 面板 → Agent | `id`、`command`、`shell?`、`cwd?` |
| `exec_cancel` | 面板 → Agent | `id` |
| `exec_output` | Agent → 面板 | `id`、`data`（base64，单帧 ≤32KB） |
| `exec_exit` | Agent → 面板 | `id`、`code`、`error?` |

**为什么不用交互 shell（PTY）**：PTY 会带提示符、回显、颜色与换行转换，退出码也不可靠，直接喂给模型就是脏数据；且 PTY 会话没有「一条命令开一次、跑完即完」的生命周期。

**实现要点**

- 能力位 `exec`（Linux/Windows/macOS 全平台）；旧 Agent 无该能力位时面板明确提示升级，不静默回退（旧 Agent 会静默忽略 `exec_start`，命令永远等不到结果）。
- 平台外壳在 `internal/shellexec`：Unix 默认 `sh -lc`（`-l` 让 PATH 与登录一致），Windows 默认 `cmd /d /s /c`；`shell` 可显式指定 bash / powershell；不支持的外壳明确报错，不静默降级。
- 进程以独立会话/进程组启动：取消按整棵树终止（Unix `kill -pgid`，Windows `taskkill /T`），只杀首进程会留下孤儿。
- 连接断开时 Agent 侧 `closeAllExecs` 立即终止本连接上的所有命令；面板侧 `closeExecsForConn` 把所有执行流回调成失败，避免 `ops_agent_jobs` 永远停在 running。
- 面板 `internal/agent` 的 `ExecStream` 实现 `commandProcess` 接口，因此 `host_exec` 的前台等待/超时转后台/`await`/`cancel`/输出截尾全部复用原有实现，无需另写一套后台逻辑。
- 三条通道按主机自动选路（`opsagent.startHostProcess`）：内置本机 → 面板进程内 `os/exec`；Agent 在线且有 `exec` → Agent；否则有 SSH 凭据 → SSH。

