# 主机间文件传输设计

> 目标：在面板里把 A 主机的一个绝对路径文件传到 B 主机指定位置。目标机可以都在 NAT/家用路由器后面，不开入站端口，也不在面板落整份文件。

## 1. 边界

- P0 只传输**单个普通文件**；目录、断点续传、直连 P2P 留到后续。
- 源/目标都必须是在线 Agent，且 Agent 的 `caps` 含 `transfer`（旧 Agent 先自动/手动升级）。
- 内置「本机」伪主机不运行 Agent，不参与传输。
- 面板中转会占用面板带宽；两端 Agent 各算一份 SHA256，面板负责比对。

## 2. 数据面

```
源 Agent ──POST /api/agent/transfer/source──┐
                                           ├─ 面板 io.Pipe（不落盘）─> 目标 Agent
目标 Agent <──GET /api/agent/transfer/sink──┘
```

- 源 Agent 打开文件，`Content-Length=size`，边读边算 SHA256，POST 到面板。
- 目标 Agent 从面板 GET，写目标目录下 `.zjagent-<id>-*.part`，边写边算 SHA256；`Sync` 后上报 `staged`。
- 面板的 `TransferSource` 把请求体写进 `io.PipeWriter`，`TransferSink` 从 `io.PipeReader` 读到响应；任一端断开，pipe 以错误关闭，另一端立即失败。
- 面板不设整体读写超时；会话有 24h 总上限与 10min 无进度看门狗。Nginx 反代面板时需关闭请求/响应缓冲（见文档末尾）。

## 3. 控制面与鉴权

- 业务 API（登录保护）：`POST/GET /api/host-transfers`、`GET /api/host-transfers/:id`、`POST /api/host-transfers/:id/cancel`。
- Agent 数据面（无 session/cookie）：`X-Transfer-Ticket` 一次性 ticket，10 分钟过期，绑定 `transferId/hostId/role`；不把长期 host token 放进 URL。
- Agent 控制 WS 只新增文本消息 `type=transfer`：
  ```json
  {"type":"transfer","transfer":{"id":"12","role":"source","phase":"done","bytes":5242880,"sha256":"..."}}
  ```
  以及目标端 `phase:"staged"|"committed"|"error"`。
- 新指令：`transfer_source`、`transfer_sink`、`transfer_commit`、`transfer_abort`。前两者同步返回 `{size,mode,name}` / `{path}` 后启动异步 HTTP 流；不占用 `Exec` 30s 等待窗口。

## 4. 任务流程

1. 校验主机、在线、`transfer` caps、源/目标路径、不同主机、单文件上限（`ZJPANEL_TRANSFER_MAX_MB`，默认 10240）。
2. 建 `host_transfers` 行（queued），创建 `io.Pipe` 与两张 ticket 的会话。
3. 下发 `transfer_source`：源 Agent stat 文件、返回 size/mode/name 并启动 POST；面板更新 size/started_at。
4. 下发 `transfer_sink`：目标 Agent 解析目标目录（目录则追加源文件名）、检查覆盖、创建临时文件并启动 GET；返回最终路径。
5. 两个 HTTP 请求在面板 pipe 对接；面板每秒更新 `transferred` 并通过面板 WS topic `host-transfer` 广播进度。
6. 源 `done` 与目标 `staged` 都到达后比较字节数与 SHA256：
   - 一致 → `transfer_commit` → 目标 rename 临时文件到最终路径 → success；
   - 不一致 → `transfer_abort` → 删临时文件 → failed。
7. 取消/失败/面板重启：关闭 pipe、取消 context、尽力下发 abort；重启时把所有 queued/running/verifying 任务标记 failed。

## 5. 安全与可靠性

- 路径必须绝对；Agent 配置 `fileRoots` 非空时做根目录约束（`filepath.Rel` + 尽量 `EvalSymlinks`），默认空 = 允许任意绝对路径（面板管理员可信）。
- 目标端临时文件与最终文件同目录，rename 原子生效；覆盖默认关闭，开启后仍先写临时文件再替换。
- 源/目标/面板三层都校验大小上限；Hash 不一致绝不 commit。
- 面板内存只保留活跃会话；任务元数据落 SQLite，页面刷新/WS 断线用 `GET /:id` 补状态。
- 升级/卸载/删除主机前若 `ActiveForHost` 为真则拒绝，避免把传输打断。

### 5.1 平台边界

- macOS 的 TCC 会对「桌面/文稿/下载」等受保护目录限制即使是 root 的 LaunchDaemon；传这些目录需要在「系统设置 → 隐私与安全性 → 完全磁盘访问权限」里授权 Agent，否则会返回权限错误。
- Windows 未签名 exe 可能被 SmartScreen/杀毒软件拦截；服务安装后由 SCM 自动重启，长期分发建议代码签名。
- 面板中转占用面板带宽；P0 不落盘、不支持断点续传/目录；失败需重新发起。

## 6. 前端

- 主机列表头部「跨主机传输」打开 `HostTransfer.vue`：源/目标在线主机选择、绝对路径输入、覆盖开关、进度/速度/SHA 状态、取消、最近 20 条历史。
- 订阅 `wsTopic('host-transfer')` 实时进度，同时每 1.5s 拉 `GET /api/host-transfers/:id` 兜底。
- 主机概览 Agent 卡片显示 `osName/osVersion/kernel/deviceModel/cpuModel/cores`；非 Linux 的防御/防火墙/端口转发 Tab 显示不支持并禁用。

## 7. 部署注意

若面板通过 nginx 反代，需要为面板 location 增加：

```nginx
client_max_body_size 0;
proxy_request_buffering off;
proxy_buffering off;
proxy_read_timeout 3600s;
proxy_send_timeout 3600s;
```

否则大文件会被 nginx 缓冲到磁盘或按默认 512m 截断。Agent 直连 9000 时无此限制。

## 8. 验证

- Windows 本机两端 Agent（不同 `--config/--state-dir`）传 5MB 文件：源/目标 SHA256 一致，临时文件无残留。
- 目标已存在 + 未勾选覆盖：目标端拒绝，源端不产生半文件。
- 覆盖勾选后可重复传输。
- 取消：目标临时文件清理，任务状态 canceled。
- `/api/agent/bin/os/windows/amd64` 下载 PE 的 SHA 与 `X-Agent-SHA256` 一致；旧 `/api/agent/bin/:arch` 仍返回 Linux。