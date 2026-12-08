# 主机虚拟组网与跨主机端口转发（design-mesh）

> 状态：v1 实现完成
> 关联：`docs/design-port-forward.md`（单机端口转发）、`docs/design-host-transfer.md`（面板中转范式）

## 1. 问题

单机端口转发的目标是**入口主机自身可达的 IP**（`portforward/model.go` 的 `TargetAddr`）。
因此：

- 位于 NAT 之后、没有公网入站端口的主机（如家庭宽带下的 Windows 桌面）无法被反向访问；
- 「把美西服务器的 8080 转发到我本机的 3000」这类跨主机需求无法表达，只能手工在目标机上开反向隧道。

## 2. 两条数据面（重要）

组网有两种用法，共用同一套虚拟 IP 分配，但数据面完全不同：

### 2.1 端口转发（默认，零特权）

不建 TUN、不注入路由，`10.10.0.0/24` 只是**面板内的逻辑地址**，用于「跨主机转发的目标标识」
与拓扑展示。宿主机 `ping 10.10.0.3` **不通**。

数据面是 `relay` 包：两端 Agent 出站连面板，面板做字节透传。

### 2.2 三层隧道（按主机开启，可 ping）

开启某台主机的隧道后，Agent 会：

1. 创建 TUN 网卡（Linux `/dev/net/tun`、Windows Wintun、macOS `utun`）；
2. 配置地址 `10.10.0.x/24` 与路由 `10.10.0.0/24 dev <tun>`；
3. 开一条长连 WSS 到 `/api/agent/relay`（首帧 `role=tunnel`）；
4. 双向转发原始 IP 包。

此时宿主机可以 `ping 10.10.0.3`，也能直接跑任意 IP 协议（ICMP/TCP/UDP/…），
不再需要为每个端口建转发规则。

面板侧只做**按目的地址查表转发**：读 IPv4 头 dst → 查组网地址表 → 写到目标主机的隧道。
IP 包头自带源/目的，天然多路复用，**不需要流多路复用**（这是与 `relay` 包最大的结构差异）。

转发前还要校验源地址等于发送主机的 `mesh_ip`：隧道连接由 token 认证主机身份，包里的
源地址也必须属于该主机，否则丢弃并计数。每个目标主机有一条有界发送队列，
目标变慢时只丢发往该主机的包（`drops` 增长），不会阻塞源主机的读循环。

这张表是**内存索引**（`mesh.Service.meshIndex`）而非逐包查库：隧道按包速转发，
1000 包/秒就是 1000 次 SQLite 查询，会直接成为瓶颈。索引只收「已开启隧道」的主机，
并在开关隧道、新分配地址、删除主机、备份恢复、启动补齐地址后失效重建。

### 2.3 共同限制

不做 NAT 穿透打洞。主机间流量**始终经面板中转**，因此带宽受面板出口限制。

## 3. 拓扑

```
客户端 ──▶ 入口主机 Agent :8080 ──WSS(出站)──▶ 面板中继 ◀──WSS(出站)── 目标主机 Agent ──▶ 127.0.0.1:3000
```

- 入口主机按规则在本机监听 `0.0.0.0:8080`（沿用既有 portforward listener，防火墙放行同前）；
- 每 accept 一条客户端连接，入口 Agent 向面板开一条中继 WS；
- 面板给目标主机 Agent 下发 `relay_accept` 指令（带一次性 ticket）；
- 目标 Agent 凭 ticket 回连面板，面板把两条 WS 对接；
- 目标 Agent 拨 `DstAddr:DstPort`（默认 `127.0.0.1`），完成字节透传。

两端都不需要额外公网入站端口；面板只做透传，不落盘、不解析业务协议。

**目标是内置「本机」时**（原型主场景：远程入口 → 本机服务）：本机没有 Agent 连接，
面板进程自己拨 `DstAddr:DstPort` 并直接与入口 Agent 的 WS 对接，不下发 `relay_accept`。
**入口是内置「本机」时**：本机监听端口后由面板中继服务代为连接目标 Agent
（`relay.Service.DialTarget`），不走直连——`10.10.0.x` 在宿主机上本就不可达。

## 4. 连接模型

**一条 WebSocket = 一条流。**

| 协议 | 连接粒度 | 消息语义 |
|------|----------|----------|
| TCP | 每客户端连接一条 relay WS | 二进制消息 = 一段字节，顺序拼接 |
| UDP | 每客户端会话（源地址+端口）一条 relay WS | 一条二进制消息 = 一个数据报，天然保留边界 |

TCP 用 `websocket.NetConn` 适配成 `net.Conn`；UDP 用自实现的 `udpPacketConn` 适配成 `net.PacketConn`。
两者都实现了 `portforward.ConnDialer`，数据面代码对「直连 / 中继」无感。

选择「一连接一 WS」而不是在控制 WS 上做多路复用，原因是：

- 直接复用 WebSocket 的消息边界与流控，不需要自研分帧/背压；
- 改动面最小，`portforward` 数据面语义不变；
- 代价是每条流一次 TLS 握手，后续可加连接池优化。

### 4.1 延迟展示（控制面 RTT）

- 面板每 10s 向每条 Agent 控制 WS 下发 `tick`，带面板侧发送时间戳 `seq`（字符串传输，避免 JSON float64 精度丢失）；
- 新 Agent 收到带 `seq` 的 `tick` 立即回 `pong` 并原样带回 `seq`，面板用本地时钟反算 RTT，因此不受两端时钟差影响；
- 45s 内没有新的 `pong` 视为未测量，避免网络半开时旧值冒充实时延迟；旧 Agent 不回 `pong`，界面显示 `—`；
- 节点卡片显示「该主机 ↔ 面板」RTT；跨主机转发弧线与规则表显示 `入口 RTT + 目标 RTT` 的估算值（经面板中转的往返），仅两端都有有效测量时计算；
- 该指标是控制面链路估算，不含 TCP 三次握手、目标机本地拨号与业务处理耗时；不引入额外的数据面 ping 探测。

## 5. 数据模型

跨主机规则就是 `port_forwards` 表的一个变体（不新建表，复用 CRUD / revision 对账 / 审计 / MCP 工具）：

| 列 | 含义 |
|----|------|
| `dst_host_id` | 目标主机 ID；`0` 表示原来的单机规则 |
| `dst_addr` | 目标主机上的拨号地址，默认 `127.0.0.1` |
| `relay` | 是否跨主机中继 |
| `target_addr` | 跨主机时存目标主机的 `mesh_ip`（展示与旧客户端兼容） |

`ssh_hosts.mesh_ip` 存逻辑地址，分配规则：`10.10.0.1` 保留给面板，主机从 `.2` 起；
`mesh.Service` 内加锁保证唯一，启动迁移 `migrateMeshIPs` 为存量主机补齐。

## 6. 中继准入

`GET /api/agent/relay` 用 `X-Agent-Token`（长期 host token）鉴权，首帧 JSON 区分角色：

- `role=entry`：必须声明 `specId`；面板用 `mesh.AuthorizeEntry` 反查规则，
  **以面板数据为准**（目标地址、端口、协议），不信任 Agent 上报，防止借中继访问任意目标；
- `role=target`：必须带 `ticket` + `streamId`，ticket 一次性、配对窗口 10s、配对后立即删除；
  连接 token 反查出的 hostId 还必须等于规则的目标主机，防止他机凭 ticket 认领。

并发上限 2048 条流（等待配对 + 正在转发的总量）；配对超时 10s；目标离线直接拒绝。
bootstrap token 只用于安装/首次领长期 token，不允许进入中继、隧道等数据面。

## 7. Agent 能力位

新增 `relay` 能力位（Linux / Windows）。目标主机缺少该位时：

- 创建规则会被拒绝，返回「Agent 缺少 relay 能力，请先升级」；
- 已存在的规则在列表中显示 `目标离线 / Agent 过旧`。

能力位是唯一门禁：入口主机缺 `relay` 时创建规则直接报错，目标主机缺 `relay` 时报「目标不可用」，
不做版本号硬判断（Agent 版本字符串在开发构建下不可靠）。

## 8. 与单机端口转发的关系

- 单机规则：`targetAddr` 自由填写，由入口主机直接 `net.Dial`（原行为，未改动）；
- 跨主机规则：入口主机监听 + 面板中继，目标端不需要任何监听器；
- 组网视图不占独立菜单：它并入「主机」页，由列表头「虚拟组网」按钮切换右侧详情区
  （`/hosts#mesh` 可直接定位）。单机端口转发 Tab 中，跨主机规则标注「跨主机」并置为只读，
  点「在组网中管理」跳到该视图，避免两个入口语义打架。

### 8.1 组网视图的操作方式

界面只有两块：拓扑画布 + 规则表，**不再单独列一层隧道开关列表**。

- **隧道开关在节点卡片上**：每台主机（内置本机除外）的卡片带一个开关，
  状态圆点/文案与开关同一行，流量与丢弃数在下一行。
- **拖线建转发**：节点右缘的圆形把手拖到另一台主机上松手，即「把手所在主机（入口）→ 落点主机（目标）」，
  直接打开新建弹窗并预填两端；两点之间已有同向规则时改为打开编辑，不重复建。
  拖拽过程中实时画带箭头的连线，悬停在合法目标上会吸附到该节点中心并高亮卡片。
- **流向**：拓扑上的转发弧线统一带箭头（入口 → 目标），中间标签写明
  `入口主机 TCP :监听端口 → 目标主机 目标地址:端口`，双击标签/弧线进入编辑。
- **新建主机默认加入组网**：创建（SSH 录入或命令安装）时即分配组网地址并把期望态置为开启，
  Agent 首次回连由 welcome 自动建隧道；不需要的主机在节点卡片上关掉开关即可（期望态落库，重启仍关）。
  仅新主机如此，已存在的主机保持原状。

## 9. 已知限制

1. 带宽受面板出口限制，大流量场景（如视频流）不适合（端口转发与隧道都经面板）。
2. UDP 每会话一条 WS，高并发短会话场景开销明显。
3. 隧道仅支持 IPv4（组网网段是 IPv4）；IPv6 留后续。
4. 隧道未开启时 `10.10.0.x` 不可 `ping`，只用于规则寻址与拓扑展示。
5. macOS Agent 暂无 `relay` 能力位（与 `portfwd` 一致），但支持 `tunnel`。
6. 内置「本机」不参与隧道：面板容器内不建 TUN（避免容器额外特权），也不占用组网地址
   （启动时会把历史版本可能分配过的地址回收）。
7. 隧道 TUN 读取用非阻塞 fd + `poll` 等就绪，而非固定睡眠轮询：TUN 字符设备不被
   Go netpoller 接管，但内核本身支持 poll/epoll，数据到达立即返回；`poll` 超时只用于
   响应取消。Windows Wintun 走自身事件，不在此列。
8. Windows 首次开隧道会安装 Wintun 驱动，企业环境若有驱动白名单策略会失败（会明确报错）。
9. 面板侧隧道发送是每目标有界队列：目标拥塞时丢包并累加 `drops`，不会反压源主机；
   瞬时高 pps 下的丢包属于保护行为，不是链路错误。

## 10. 代码位置

| 关注点 | 位置 |
|--------|------|
| 中继协议与配对（端口转发） | `backend/internal/relay/` |
| 三层隧道数据面（面板路由 + Agent 收发） | `backend/internal/meshtun/` |
| TUN 设备三平台实现 | `backend/internal/tun/`（`tun_linux.go` / `tun_windows.go` / `tun_darwin.go`） |
| Agent 侧隧道编排与状态上报 | `backend/cmd/zjagent/tunnel.go` |
| Wintun 驱动内嵌与释放 | `backend/cmd/zjagent/wintun_windows.go` + `backend/cmd/zjagent/wintun/` |
| 虚拟 IP / 概览 / 规则 CRUD / 隧道开关 | `backend/internal/mesh/` |
| 控制面 RTT（tick/pong 采集、45s 过期） | `backend/internal/agent/agent.go` + `backend/cmd/zjagent/main.go` |
| 拨号抽象 | `backend/internal/portforward/dialer.go` |
| 跨主机规则校验 | `backend/internal/portforward/panel/service.go` |
| Agent 侧接入（端口转发中继） | `backend/cmd/zjagent/relay.go` |
| HTTP | `backend/internal/http/routes_mesh.go` |
| 装配 | `backend/internal/boot/mesh.go` |
| 前端 | `frontend/src/views/MeshPage.vue`（作为组件嵌入 `HostsPage.vue`）、`components/MeshTopology.vue`、`components/MeshForwardModal.vue`、`utils/rtt.ts` |

## 11. 三平台 TUN 实现差异

| 平台 | 设备 | 包格式 | 配置方式 | 权限 |
|------|------|--------|----------|------|
| Linux | `/dev/net/tun` + `TUNSETIFF`（`IFF_TUN` + `IFF_NO_PI`） | 裸 IP 包 | `ip addr/route` | root（CAP_NET_ADMIN） |
| Windows | Wintun 驱动（签名 DLL） | 裸 IP 包 | `netsh interface ipv4` | LocalSystem |
| macOS | `utun` control socket（`AF_SYSTEM`） | 前后各 4 字节地址族头 | `ifconfig` / `route` | root |

**Wintun 分发**：预编译 `wintun.dll` 压缩内嵌进 Agent 二进制（`go:embed`），
启动隧道前释放到 exe 同目录。许可为 WireGuard LLC 的 Prebuilt Binaries License，
允许随调用其 API 的软件分发（§3d），要求保留许可文本 —— `wintun-LICENSE.txt` 一并释放。

**Linux/macOS 的读取方式**：TUN 是字符设备，Go 的 netpoller 不支持（`read: not pollable`），
因此 fd 设为非阻塞 + `unix.Read/unix.Write`，遇 `EAGAIN` 短暂轮询。
轮询必须能被取消（`Device.ReadPacket(ctx)`），否则关隧道/断线时读 goroutine
会卡在「无包可读」的循环里，导致 `RunAgent` 永不返回、隧道不再重连。

**只跑 IPv4**：建卡时关闭该网卡的 IPv6（Linux `disable_ipv6`、Windows
`netsh interface ipv6 set interface admin=disable`），Agent 侧也跳过非 IPv4 帧。
否则内核会自动发 IPv6 路由器通告/邻居请求，这些帧经隧道到面板只会被判非法包丢弃，
在 UI 上表现为「有丢包但 ping 通」，误导排查。
