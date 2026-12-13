# 主机端口映射与端口转发功能最终方案

> 版本：v1.0（2026-11-30）
> 状态：研发评审基线
> 关联模块：`zjagent`、`firewall`、主机管理前端、事件总线、备份恢复、MCP

## 1. 评审结论与修订摘要

评审意见认为原草案可以作为研发基线，同时提出 5 项必须补齐的设计盲区。本版全部采纳，修订如下：

| 评审意见 | 采纳情况 | 落点 |
|---|---|---|
| 补齐「本机」主机对象，避免单机用户不可用 | 采纳。Phase 1 增加面板进程内 `LocalBackend`，与 Agent 共用同一套 `portforward.Manager` | 第 5、7、14 节 |
| `source_cidrs` 下沉 nftables，修复 IPv4/IPv6 双栈放行偏差 | 采纳。`pf_allow` 生成带 `meta nfproto`、`ip saddr`、`ip6 saddr` 的规则；用户态再做一层防御校验 | 第 9 节 |
| UDP 会话淘汰与目标热更新语义不完整 | 采纳。改为「未回包 10s / 已回包 90s」两阶段会话；目标变更清空 UDP 会话，TCP 提供断开存量连接开关 | 第 8 节 |
| 端口冲突检测避免跨主机误判 | 采纳。取消面板侧 Docker API 跨主机查询，以 Agent 侧 `bind()` 结果为唯一权威；`EADDRINUSE` 时解析 `ss` 回显占用进程 | 第 10 节 |
| 接入事件总线、备份恢复和高危暴露预警 | 采纳。新增 `portfwd.*` 事件；备份恢复后强制全量 revision 同步；高危组合二次确认 | 第 10、11 节 |

原草案第 14 节 7 个待讨论问题，本版已形成明确决策，见第 16 节。

## 2. 背景与目标

ZJPanel 是单容器、host 网络部署，容器内同时运行面板、nginx、nftables 防火墙，远程主机由 `zjagent` 出站反连管理。现有能力边界：

| 能力 | 负责方 | 与本文关系 |
|---|---|---|
| 站点 80/443 反向代理 | nginx | 不做替代 |
| Docker `-p` 端口发布 | Docker | 不重复实现 |
| 主机防火墙放行 | `inet zjpanel` | 端口转发需要自动放行监听端口 |
| 主机端口映射/转发 | `zjagent` / 面板本机进程 | 本文主体 |

### 2.1 目标

1. 支持 `监听地址:端口 → 目标地址:端口`，协议支持 TCP、UDP、`both`。
2. 支持本机回环 `127.0.0.1`、局域网地址、Docker 容器 IP。
3. 覆盖「本机」对象：面板所在主机不装 Agent 也能使用。
4. 覆盖远程主机：由 `zjagent` 执行，断线/重启可恢复。
5. 与防火墙联动：只放行监听端口，支持内核态来源 CIDR 过滤。
6. 可观测：状态、错误、连接数、流量、事件。
7. 明确「无目标机器控制权」时只能做出站代理或 HTTP 反代，不能替对方开监听端口。

### 2.2 非目标

1. 不做 VPN、跨公网组网、NAT 穿透。
2. 不替代 Docker 端口发布，不修改已有容器的 `-p`。
3. 不做七层 HTTP 路由改写；HTTP 反代继续由 nginx 承担。
4. 第一版不做透明源 IP；保留 PROXY protocol 与后续 nftables 高级引擎。
5. 第一版目标地址限定为 IP，不支持域名。

## 3. 能力边界

### 3.1 场景 A：有目标主机控制权

包括两种情况：

- 远程主机已安装 `zjagent`；
- 面板所在「本机」对象，由面板进程直接实例化 `portforward.Manager`，等价于内置 Agent。

```text
客户端
  │ 访问 目标主机:8080
  ▼
┌────────────── 目标主机 ─────────────────────────────┐
│  zjagent / 面板本机进程                             │
│   ├─ TCP/UDP listener :8080                        │
│   ├─ 转发会话                                       │
│   └─ dial 127.0.0.1:3000 / 10.0.0.8:443 / 容器 IP   │
│                                                     │
│  nftables：pf_allow 只放行监听端口                  │
└─────────────────────────────────────────────────────┘
        ▲ 远程主机走 Agent 出站 WSS；本机走进程内直调
        │
   面板：配置、校验、状态、审计
```

用户态转发的关键优势：目标只监听 `127.0.0.1` 时仍可用，不涉及 nftables DNAT 到回环地址的 `route_localnet`、hairpin 问题。

### 3.2 场景 B：只有目标 socket / HTTP，没有目标机器控制权

| 对方给的东西 | 能做什么 | 不能做什么 |
|---|---|---|
| 可访问的 TCP/UDP socket（IP:端口） | 在自有主机监听，主动 dial 对方 socket；这是出口代理 | 不能在对方机器新增监听端口 |
| HTTP/HTTPS URL | nginx 七层反向代理，支持 Web/API/WebSocket | 不能转发 SSH、MySQL、RDP 等任意 TCP/UDP |
| 已建立的双向 socket / 长连接 | 可作一条隧道的数据通道 | 不能自动扩展成多客户端监听 |
| 只有 HTTP 出站访问 | 可访问 API，或基于 WebSocket 做中继 | 不能凭空创建对方入站端口 |
| Unix domain socket 文件 | 远程不可直接访问 | 除非对方暴露成 TCP/HTTP |
| Docker/容器运行时 socket | 等价于机器控制，可用容器端口映射 | 不属于「只给 socket 不给控制」 |

结论：

- **主机端口映射必须有目标侧执行体**：远程用 Agent，本机用面板进程；
- **没有控制权只能做出站代理 / HTTP 反代**；
- 没有对方机器上的进程或已安装的 tunnel client，无法在对方开新端口。

### 3.3 场景 C：反向隧道（不在本期）

对方能主动出站但不能入站时，可在对方运行轻量 connector，连到中继服务器，再由服务器暴露端口。仍需对方机器运行程序，不属于零控制；本期不做。

## 4. 方案对比与最终选型

| 方案 | 回环目标 | 无目标控制权 | TCP/UDP | 真实源 IP | 额外依赖 | 复杂度 | 结论 |
|---|---|---|---|---|---|---|---|
| **Agent / 本机进程内置 Go 转发器** | 原生支持 | 出口代理支持；目标开端口不支持 | 支持 | 默认不保留，可选 PROXY | 无 | 中 | **最终主方案** |
| nginx `stream` | 原生支持 | 出口代理支持 | 支持 | 默认不保留 | 已有 nginx | 低-中 | 仅作 L7/快速备选 |
| nftables DNAT | 需 `route_localnet`、hairpin | 需目标侧 root/Agent | 支持 | 保留 | 已有 nft | 高 | 不作第一版 |
| `socat` + systemd | 支持 | 出口代理支持 | TCP 为主，UDP 弱 | 不保留 | 需装包 | 低但脆弱 | 不产品化 |
| gost / HAProxy / frp | 支持 | 需目标侧客户端 | 支持 | 部分 | 外部二进制 | 中 | 不引入新依赖 |

**最终选型：**

1. 远程主机：`zjagent` 内置用户态 L4 转发器。
2. 本机对象：面板进程内复用同一个 `backend/internal/portforward` 包，通过 `LocalBackend` 直调。
3. HTTP 场景：继续用 nginx 反代，不塞进端口转发模块。
4. nftables DNAT：只作为未来「透明源 IP / 线速」高级引擎，不阻塞本期。

## 5. 总体架构

```text
┌──────────────────────────── 面板进程 ───────────────────────────┐
│ Host 页面 / REST / MCP                                           │
│   └─ PortForwardService                                          │
│       ├─ LocalBackend  ──> portforward.Manager（本机 host 网络）  │
│       ├─ AgentBackend  ──> WSS cmd ──> zjagent.Manager            │
│       ├─ SQLite：port_forwards                                   │
│       ├─ 事件总线：portfwd.*                                      │
│       └─ 备份恢复钩子：ResyncAll                                  │
└──────────────────────────────────────────────────────────────────┘

portforward.Manager（本机 / Agent 共用）
  ├─ 期望配置 & revision
  ├─ TCP listener / UDP listener
  ├─ 目标 dial、会话表、流量统计
  └─ AllowSyncer：刷新 nftables pf_allow 子链
```

### 5.1 本机与远程的统一抽象

```go
type Backend interface {
    Apply(ctx context.Context, revision int64, specs []Spec, force bool) (Status, error)
    Status(ctx context.Context) (Status, error)
}
```

- `LocalBackend`：直接调用面板进程内的 `Manager`，状态落 `/data/portfwd_state.json`。
- `AgentBackend`：走现有 Agent `cmd` 通道，状态落 `/var/lib/zjagent/portfwd_state.json`。
- 两者共用 `Manager` 的校验、监听、转发、状态结构；只有通信层不同。

本机模式的限制要明确：面板容器重启会造成本机监听短暂中断；远程 Agent 不受面板重启影响。UI 对本机映射显示这一提示。

## 6. 数据模型

新增表 `port_forwards`：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uint | 主键 |
| `host_id` | uint | 所属主机，索引 |
| `name` | string | 展示名称 |
| `enabled` | bool | 是否启用 |
| `listen_addr` | string | `0.0.0.0`、`::` 或指定 IP |
| `listen_port` | int | 1–65535 |
| `protocol` | string | `tcp` / `udp` / `both` |
| `target_addr` | string | 第一版仅 IP |
| `target_port` | int | 1–65535 |
| `source_cidrs` | text | 可选，逗号/换行分隔；复用 `firewall.SplitSources` |
| `max_conns` | int | 0 = 不限制；UDP 表示最大会话数 |
| `proxy_protocol` | string | `none` / `v1` / `v2`，仅 TCP |
| `drop_existing_on_target_change` | bool | TCP 目标变更时是否断开存量连接，默认 false |
| `revision` | int64 | 面板侧配置版本，每次变更 +1 |
| `created_at` / `updated_at` | time | 审计与排序 |

约束：

- 应用层按展开后的 `(host_id, listen_addr, listen_port, 实际协议 tcp/udp)` 去重；`both` 必须与已有 `tcp`/`udp` 映射互斥。DB 唯一键只作粗约束，保存时以展开后的监听键为准。
- `source_cidrs` 与 `listen_addr` 地址族必须匹配：`0.0.0.0` 只接受 IPv4 来源；`::` 可接受 IPv4/IPv6 双栈来源；具体 IP 按其地址族校验。
- `target_addr` 第一版只接受 IP；拒绝 `169.254.0.0/16` 等链路本地/云元数据地址，除非高级开关明确放行。

## 7. API、RPC 与 revision

### 7.1 面板 REST

```text
GET    /api/hosts/:id/forwards
POST   /api/hosts/:id/forwards
PUT    /api/hosts/:id/forwards/:fid
DELETE /api/hosts/:id/forwards/:fid
POST   /api/hosts/:id/forwards/:fid/toggle
POST   /api/hosts/:id/forwards/sync
```

- 新增/修改请求可带 `riskAck=true`，用于高危暴露确认。
- 保存后返回「已保存，等待应用」，不同步等待远程 Agent。
- `sync` 用于排障和备份恢复后的强制全量同步。

### 7.2 Agent RPC

沿用现有 `cmd` 通道：

```json
{
  "kind": "portfwd_apply",
  "params": {
    "revision": 12,
    "force": false,
    "forwards": [
      {
        "id": 3,
        "name": "web",
        "enabled": true,
        "listenAddr": "0.0.0.0",
        "listenPort": 8080,
        "protocol": "tcp",
        "targetAddr": "127.0.0.1",
        "targetPort": 3000,
        "sourceCidrs": "",
        "maxConns": 0,
        "proxyProtocol": "none",
        "dropExistingOnTargetChange": false
      }
    ]
  }
}
```

```json
{ "kind": "portfwd_status", "params": {} }
```

Agent 返回：

```json
{
  "revision": 12,
  "appliedRevision": 12,
  "status": "active",
  "listeners": [
    {
      "key": "tcp/0.0.0.0:8080",
      "mappingId": 3,
      "state": "listening",
      "error": "",
      "activeConns": 2,
      "bytesIn": 123456,
      "bytesOut": 987654
    },
    {
      "key": "udp/0.0.0.0:5353",
      "mappingId": 4,
      "state": "failed",
      "error": "UDP 端口 5353 已被 dnsmasq(pid 1234) 占用"
    }
  ]
}
```

### 7.3 revision 语义

- 面板每个主机维护单调递增 `revision`；每次期望配置变化 +1。
- Agent 拒绝 `revision < appliedRevision` 的请求；只有 `force=true` 时才允许覆盖更小 revision。
- 重复下发同一 revision 是幂等操作。
- `both` 的每条协议 listener 单独状态；整体状态可以是 `active` / `partial` / `failed` / `disabled`，前端不能只显示一个模糊的“失败”。

### 7.4 断线、重启与备份恢复

- Agent 断线：面板保留期望配置，状态 `agent_offline`；重连后优先下发最新 revision。
- Agent 重启：从 `portfwd_state.json` 恢复；绑定失败则 `failed`，面板可见。
- 备份恢复：数据库回滚后，Agent 可能仍运行旧映射。恢复流程结束后调用 `PortForwardService.ResyncAll()`：
  1. 对每台在线主机先 `portfwd_status` 读取 `appliedRevision`；
  2. 取 `max(数据库 revision, Agent appliedRevision) + 1` 作为新 revision 保存；
  3. 以 `force=true` 下发全量期望列表；
  4. 离线主机标记 `sync_required`，重连后执行同样流程。
- 这样既不接受陈旧 revision，也不会因为数据库回滚把 Agent 的新配置误覆盖。

## 8. 转发器实现

### 8.1 包结构

```text
backend/internal/portforward/
  model.go        // Spec、Status、校验、协议展开
  manager.go      // 期望列表、revision、apply、状态持久化
  tcp.go          // TCP listener / 连接处理
  udp.go          // UDP listener / 两阶段会话
  stats.go        // 原子计数
  firewall.go     // AllowSyncer 接口与 pf_allow 规则生成
backend/cmd/zjagent/portfwd.go   // Agent RPC 薄封装
```

本机模式由面板 `boot.Run` 初始化 `LocalBackend`；远程由 Agent 初始化 `Manager`。

### 8.2 TCP

- 每个映射一个 `net.TCPListener`；开启 `SO_REUSEADDR`，**不开启 `SO_REUSEPORT`**，避免静默共享端口。
- `Accept` 后启动 goroutine，`dial` 目标带 5s 超时；失败关闭客户端并记事件。
- 双向 `io.Copy`；一侧 EOF 后对另一侧 `CloseWrite`，保留半关闭。
- 设置 `TCP_NODELAY`、keepalive；可选空闲超时。
- `maxConns` 用信号量限制；超限关闭新连接并上报。
- 目标热更新：
  - 同监听 key 只改 `targetAddr/targetPort` 时，原子更新目标指针，不重建 listener；
  - `dropExistingOnTargetChange=true` 时，遍历并关闭该映射的存量连接；默认 false，存量连接继续旧目标，新连接走新目标。
- `proxy_protocol` 可选 v1/v2；dial 成功后先发送 PROXY 头，再转发数据。目标必须支持，默认关闭。

### 8.3 UDP：两阶段会话

- 每个映射一个 `net.UDPConn` listener。
- 以客户端 `RemoteAddr` 为 key 维护会话；每个会话独立上游 `DialUDP` socket，保证上游能按源端口区分客户端。
- **两阶段超时**：
  - 新建会话为 `pending`，TTL 10s；
  - 收到上游首个回包后升级为 `active`，TTL 90s；
  - 每次双向流量刷新对应 TTL。
- 满载淘汰顺序：
  1. 先清理过期会话；
  2. 仍满时优先淘汰最老的 `pending` 会话；
  3. 没有 pending 可淘汰则拒绝新会话并上报 `portfwd.session_limit`。
- 额外保护：`maxConns > 0` 时 `pending` 数量不超过 `maxConns` 的 20%；`maxConns = 0` 时 `pending` 上限默认 1024；按客户端 IP 做新建速率限制，防止伪造源端口泛洪在 10s 内占满配额。
- 目标变更：**清空该映射全部 UDP 会话**，旧上游 socket 关闭，新包按新目标重建。
- 定时清理 goroutine 每 30s 扫描一次。

### 8.4 监听地址与双栈

- `0.0.0.0`：仅 IPv4。
- `::`：IPv6/双栈；Linux 上显式设置 `IPV6_V6ONLY=0`，避免系统 `bindv6only=1` 时 IPv4 不可用。
- 具体 IP：按地址族监听。
- 第一版不提供「仅 IPv6」开关；需要时后续加 `ipv6_only` 字段。

### 8.5 应用语义

以 **listener 为最小原子单位**，而不是整批全有或全无：

1. 校验全部 spec；语法错误直接返回，不碰现有监听。
2. 计算 diff：新增 / 删除 / 同 key 目标变化 / 需要重建的地址或协议变化。
3. 新增 listener 先 bind；失败的 listener 不影响其他 listener，失败的映射保留旧实例或标记 `failed`。
4. 同 key 目标变化走热更新，不重建 listener。
5. 地址/协议变化需要重建的，先停旧再起新；新起失败则尝试恢复旧监听，并返回该 listener 的 `failed`。
6. 删除映射：关闭 listener，再按 grace 关闭活跃连接。
7. 保存 state 并返回逐 listener 状态。

这样 `both` 出现「TCP 成功、UDP 端口冲突」时，前端能明确显示 `partial` 和具体失败的协议，而不是整体失败。

### 8.6 状态持久化

- 本机：`/data/portfwd_state.json`；Agent：`/var/lib/zjagent/portfwd_state.json`，0600。
- 内容：`revision`、`appliedRevision`、`specs`、`status`、`listeners[]`、`lastError`、`updatedAt`。
- Agent/面板启动时加载并重新 apply；绑定失败保留 `failed` 状态。
- 面板 DB 是期望配置的唯一事实来源；本地状态只是运行态缓存。

## 9. 防火墙联动：pf_allow 子链

### 9.1 结构

在现有 `inet zjpanel` 内新增 `pf_allow` 子链，放在封禁规则之后：

```nft
chain input {
    type filter hook input priority filter; policy drop;

    iifname "lo" accept
    ip saddr @ban_v4 drop
    ip6 saddr @ban_v6 drop
    jump pf_allow
    # 用户白名单规则...
}

chain pf_allow {
    # 由 PortForwardManager 维护
}
```

原则：

- 只放行**监听端口**，不放行目标端口。
- 封禁规则在 `jump pf_allow` 之前，黑名单优先级不被绕过。
- 端口转发变更只 flush/refill `pf_allow`，不重建整张表，不触发 180s deadman。
- 升级自旧防火墙时若表存在但 `pf_allow` 链/跳转缺失，局部刷新会先补 `add chain`/`add rule jump`，不重建整表。
- 防火墙整体重生成时先建空 `pf_allow` 链；应用成功后执行体立即按当前**真实 listening** 的映射重刷该链（本机面板与 `zjagent` 都挂了钩子），避免重建后放行丢失，也避免把 bind 失败端口误放行。
- 防火墙页必须显式列出这些入口端口（带来源与「公网全开」标记）：白名单只作用于普通主机端口，不能让人误以为端口转发也受白名单约束。
- `KernelHash` 漂移基线排除 `pf_allow`，或为它单独记 hash；否则每次新增映射都会被误判为规则漂移。

### 9.2 内核态来源过滤与地址族

`pf_allow` 规则由 `Spec` 生成，必须显式带 `meta nfproto`，不能只写裸 `tcp dport`：

```nft
# 0.0.0.0:8080 TCP，无来源限制：只放行 IPv4
meta nfproto ipv4 tcp dport 8080 accept

# 0.0.0.0:8080 TCP，限制 IPv4 来源
meta nfproto ipv4 ip saddr { 203.0.113.0/24, 198.51.100.7 } tcp dport 8080 accept

# :: 双栈，无来源限制
meta nfproto ipv4 tcp dport 8080 accept
meta nfproto ipv6 tcp dport 8080 accept

# :: 双栈，限制 IPv6 来源
meta nfproto ipv6 ip6 saddr { 2400:cb00::/32 } tcp dport 8080 accept
```

- `0.0.0.0` 只生成 `meta nfproto ipv4` 规则，避免意外放行 IPv6。
- `::` 双栈生成 IPv4 + IPv6 两条规则。
- 来源列表混用地址族时，按监听地址族生成；不匹配的地址在保存阶段拒绝。
- 来源 CIDR 在内核态就已经丢弃非法流量，避免攻击者先与用户态 listener 完成握手或灌 UDP 包消耗资源。
- 用户态仍保留一层来源校验，作为防火墙关闭时的兜底。

### 9.3 防火墙关闭时

`Enabled=false` 时 `input` 是 `policy accept`，`pf_allow` 无需放行；但用户态仍执行 `source_cidrs` 校验，保证来源限制不因防火墙关闭而失效。

## 10. 端口冲突、安全与高危暴露

### 10.1 冲突检测

- 取消面板侧跨主机 Docker API 查询；面板只知道自己宿主机的容器，无法感知远端 Agent 主机。
- **唯一权威是目标侧的 `bind()` 结果**：本机在面板进程 bind，远程在 Agent bind。
- `EADDRINUSE` 时解析 `ss -tulpn`（IPv4/IPv6、TCP/UDP）提取占用进程名与 PID，返回给前端：
  `UDP 端口 5353 已被 dnsmasq(pid 1234) 占用`
- 不做 compose/nginx 静态文件端口扫描；未启动服务的静态配置冲突由运行时 bind 兜底。
- 保留端口策略仍保留：面板 9000、ACME 9100、nginx 80/443、SSH 22 默认不作为监听端口；确需使用走高级选项 + 二次确认。
- 重复映射键 `(host_id, listen_addr, listen_port, protocol)` 在面板保存阶段拒绝。

### 10.2 高危暴露预警

以下条件同时满足时，前端红色警告 + 后端要求 `riskAck=true`，并写审计：

- 监听地址为 `0.0.0.0` 或 `::`；
- `source_cidrs` 为空（不限制来源）；
- 目标端口属于敏感端口：`22`、`2375`、`2376`、`3306`、`5432`、`6379`、`9000`、`9200`、`11211`、`27017`、`5672`、`6443`。

提示语必须直说风险：例如「该映射会把内网 MySQL 暴露到公网，且没有来源限制」。不静默放行，也不默认阻断管理员明确确认的操作。

### 10.3 其他安全约束

- 只有已认证面板能下发；沿用 Agent token 与审计。
- 审计记录：操作者、主机、监听→目标、协议、结果、riskAck。
- 限制单主机映射数、单映射连接数、UDP 会话数与 pending 数。
- 目标为链路本地/云元数据地址默认拒绝；后续支持域名时，每次 dial 实时解析并校验解析结果，避免缓存过期 IP 和 SSRF。
- PROXY protocol 只对明确支持的目标开启，避免把普通服务打挂。

## 11. 可观测性、事件总线与备份恢复

### 11.1 状态字段

每条 listener 返回：

- `state`：`pending` / `listening` / `failed` / `disabled`
- `lastError`
- `activeConns`
- `bytesIn` / `bytesOut`
- `lastStartedAt`
- 占用冲突时的 `processName` / `pid`

### 11.2 事件总线

接入现有事件总线，新增事件：

| 事件 | 触发 |
|---|---|
| `portfwd.apply_failed` | 整批或单 listener 应用失败 |
| `portfwd.listener_conflict` | bind 返回 EADDRINUSE，含进程信息 |
| `portfwd.target_unreachable` | TCP dial 失败或 UDP 上游不可达 |
| `portfwd.session_limit` | TCP 连接数/UDP 会话数超限 |
| `portfwd.sync_required` | 备份恢复后离线主机待同步 |

`notifywebhook` 与 AI 运维智能体可直接订阅；AI 巡检能识别异常端口转发。

### 11.3 备份恢复

备份恢复完成后触发 `ResyncAll()`，流程见 7.4。离线主机在列表上显示「配置已恢复，等待 Agent 同步」，不允许显示为已生效。

## 12. 前端交互

主机详情新增「端口转发」Tab：

```text
┌ 端口转发 ───────────────────────────────────────────────────┐
│ [+ 新增映射]  [全部同步]                                    │
│                                                              │
│ 监听             目标               协议   状态       操作    │
│ 0.0.0.0:8080     127.0.0.1:3000     TCP    运行中     编辑/停 │
│ 0.0.0.0:5353     10.0.0.8:53        UDP    运行中     编辑/停 │
│ 0.0.0.0:3307     172.17.0.5:3306    TCP    TCP 运行 / UDP 失败 │
└──────────────────────────────────────────────────────────────┘
```

新增弹窗字段：

- 名称
- 监听地址（`0.0.0.0` 默认 / `::` / 指定 IP）
- 监听端口
- 协议（TCP / UDP / 两者）
- 目标地址 + 目标端口
- 来源 CIDR（可选）
- 最大连接数（可选）
- PROXY protocol（TCP 可选）
- 目标变更时断开存量连接（TCP 开关，默认关）

关键提示：

- 目标只监听 `127.0.0.1` 时填 `127.0.0.1`，不要填公网 IP。
- 目标看到的源 IP 是执行体地址，不是真实客户端；需要真实 IP 请确认目标支持 PROXY protocol。
- 监听端口会自动加入防火墙放行；删除映射会移除放行。
- 本机映射在面板容器重启时会短暂中断；远程 Agent 不受影响。
- 高危组合必须二次确认，确认内容写入审计。

## 13. 兼容与发布

- 新增 `portfwdMinAgentVersion`；低于该版本的远程 Agent 显示「不支持端口转发，请升级」，不静默失败。
- 面板升级但远程 Agent 未升级：配置可保存，状态 `agent_too_old`。
- 本机模式不依赖 Agent 版本，只需面板版本支持。
- Agent 自动升级沿用现有机制；状态文件在 `/var/lib/zjagent`，升级不丢。
- 数据库只新增表，不改现有表；旧面板回滚时忽略新表。
- MCP 暴露：
  - `list_port_forwards`：只读；
  - `create_port_forward` / `toggle_port_forward` / `delete_port_forward`：变更类，标记 `Mutating`，复用现有三级防御（仅观察 / 确认 / 自动）与审计，不另建审批流。

## 14. 实施阶段

### Phase 1（MVP）

- TCP 转发 + IPv4/IPv6 + `both` 双协议状态拆解；
- 本机 `LocalBackend` 与远程 `AgentBackend` 双适配器；
- 面板 CRUD、revision、审计、运行时 bind 冲突检测；
- `pf_allow` 子链、内核态 `source_cidrs`、`meta nfproto`；
- 主机页列表、启停、错误展示；
- 基础事件 `apply_failed` / `listener_conflict`。

### Phase 2

- UDP + 两阶段会话 + 目标变更清空会话；
- TCP 目标变更断开存量连接开关；
- PROXY protocol v1/v2；
- 流量统计、连接数/会话数限流；
- 事件总线完整接入、AI 巡检可识别；
- 高危暴露预警与 `riskAck`。

### Phase 3（按需）

- 无 Agent 的「出口代理」产品形态：面板主机监听 → 对方公网 IP:端口，复用同一转发器；
- HTTP 反代入口（复用 nginx）；
- nftables 透明源 IP 快通道（仅当真实源 IP/线速成为硬需求）；
- 域名目标：每次 dial 实时解析，拒绝云元数据地址。

## 15. 验收标准

| 编号 | 场景 | 期望 |
|---|---|---|
| 1 | 远程主机 `0.0.0.0:8080 → 127.0.0.1:3000` TCP | 可访问；目标只监听回环也成功 |
| 2 | 本机对象同样映射，不装 Agent | 可访问；面板重启后自动恢复 |
| 3 | 停用映射 | 监听端口立即不可连；重新启用恢复 |
| 4 | Agent 重启 / 面板重启 | 已启用映射自动恢复；状态正确 |
| 5 | `both` 中 TCP 成功、UDP 端口被占 | 状态 `partial`，分别显示 TCP 运行、UDP 失败原因 |
| 6 | 防火墙开启且默认拒绝 | 监听端口可访问；目标端口不被额外暴露 |
| 7 | `0.0.0.0` + 来源 CIDR | 内核态只放行指定 IPv4；IPv6 不被误放行 |
| 8 | `::` + 双栈来源 | IPv4/IPv6 规则分别正确 |
| 9 | UDP 映射 | 正常收发；伪造源泛洪不长期占满会话 |
| 10 | UDP 目标变更 | 旧会话清空，新包走新目标 |
| 11 | TCP 目标变更，开关关闭 | 存量连接继续旧目标，新连接走新目标 |
| 12 | TCP 目标变更，开关开启 | 存量连接被断开，新连接走新目标 |
| 13 | 端口被进程占用 | 保存失败或 `failed`，返回进程名/PID |
| 14 | 备份恢复后 Agent 仍运行旧配置 | 自动全量同步，revision 不回退 |
| 15 | 高危组合（0.0.0.0 + 无来源 + 3306） | 强警告，未 `riskAck` 拒绝，确认后审计 |
| 16 | 只给 HTTP URL、无 Agent | 只能建 nginx 反代，不能建主机映射；提示明确 |
| 17 | 只给 TCP socket、无 Agent | 可建出口代理，不能在对方主机监听 |
| 18 | Agent 版本过低 | `agent_too_old`，不产生半生效状态 |

## 16. 待讨论问题的最终决策

| 问题 | 决策 | 理由 |
|---|---|---|
| 真实源 IP | 用户态转发 + 可选 PROXY v1/v2 为主；nftables DNAT 留作后续高级引擎 | 覆盖大多数场景，零内核副作用；不阻塞主线 |
| UDP 会话语义 | 每客户端独立上游 socket + 10s pending / 90s active 两阶段 | 上游可区分客户端；抵御单包泛洪占满配额 |
| 防火墙自动放行 | 管理员保存即授权；高危公网暴露二次确认 | 日常操作不繁琐，只拦真正高风险组合 |
| 端口冲突动态性 | 放弃静态扫描 compose/nginx，运行时 `bind()` 为唯一权威 | 跨主机静态解析不准确；失败保留旧监听并报进程信息 |
| 本机模式 | Phase 1 纳入，面板进程内复用 `portforward` 包 | 单机用户是主要场景；只需一层 Backend 抽象 |
| 域名目标 | Phase 1 严格 IP；后续每次 dial 实时解析并校验元数据地址 | 避免缓存过期 IP 与 SSRF |
| MCP 暴露 | 只读 + 变更类工具，复用现有三级防御与审计 | 不另建审批流，保持 AI 运维一致体验 |

## 17. 附录：核心接口草案

命名可在编码时调整，语义以本文为准。

```go
type Protocol string // tcp | udp | both

type Spec struct {
    ID                         uint
    Name                       string
    Enabled                    bool
    ListenAddr                 string
    ListenPort                 int
    Protocol                   Protocol
    TargetAddr                 string
    TargetPort                 int
    SourceCIDRs                []string
    MaxConns                   int
    ProxyProtocol              string // none | v1 | v2
    DropExistingOnTargetChange bool
}

type ListenerStatus struct {
    Key         string // tcp/0.0.0.0:8080
    MappingID   uint
    State       string // pending | listening | failed | disabled
    Error       string
    ProcessName string
    PID         int
    ActiveConns int
    BytesIn     uint64
    BytesOut    uint64
}

type Status struct {
    Revision         int64
    AppliedRevision  int64
    Status           string // active | partial | failed | disabled | agent_offline | agent_too_old
    LastError        string
    Listeners        []ListenerStatus
}

type Backend interface {
    Apply(ctx context.Context, revision int64, specs []Spec, force bool) (Status, error)
    Status(ctx context.Context) (Status, error)
}

type AllowRule struct {
    NfProto string   // ipv4 | ipv6
    Proto   string   // tcp | udp
    Port    int
    Sources []string // 空 = 不限制
}

type AllowSyncer interface {
    SyncPortForwardAllows(ctx context.Context, rules []AllowRule) error
}
```

`Manager` 负责 `Spec` 校验、listener 生命周期、状态持久化，并通过 `AllowSyncer` 刷新 `pf_allow`。本机与 Agent 只在 `Backend` 通信层不同，核心转发逻辑完全共用。
