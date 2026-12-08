# 主机间文件传输设计

> 目标：在面板里把 A 主机的一个绝对路径文件传到 B 主机指定位置。目标机可以都在 NAT/家用路由器后面，不开入站端口，也不在面板落整份文件。

## 1. 边界

- 支持**单个普通文件**与**目录（递归）**；断点续传、直连 P2P 留到后续。
- 目录传输要求源与目标 Agent 的 `caps` 都含 `transferdir`（旧 Agent 只有 `transfer`，面板会在建任务时就拒绝）。
- 源/目标都必须是在线 Agent，且 Agent 的 `caps` 含 `transfer`（旧 Agent 先自动/手动升级）。
- 内置「本机」伪主机不运行 Agent，不参与传输。
- 面板中转会占用面板带宽；两端 Agent 各算一份 SHA256，面板负责比对。
- 目录传输的符号链接与非常规文件（设备/FIFO）跳过并计入 `skipped`；条目上限 20 万。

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

### 2.1 目录的帧流（`transferdir`）

目录复用同一条 HTTP 通道，内容换成自描述帧，面板仍只做字节中转、不解析：

```
{"path":"a/b.txt","size":123,"mode":420}\n<123 字节内容>
{"path":"a","dir":true,"mode":493}\n
{"end":true}\n
```

- `path` 一律 `/` 分隔，空 path 表示源目录自身（只带根权限）。
- 源端先 `WalkDir` 预扫描（`scanTransferDir`），得到精确总字节数与帧列表，再按序写出；
  预扫描与实际写出共用同一份已序列化帧头，保证 `Content-Length` 与实际字节严格一致。
- 目标端边收边写暂存目录 `.zjagent-<id>-*.part`（`os.MkdirTemp`，与最终目录同父级），
  收到 `end` 帧后上报 `staged`；commit 时 `os.Rename` 原子生效，覆盖时先 `RemoveAll` 旧目录。
- 相对路径经 `safeRelPath` 规范化，挡掉绝对路径、`..` 穿越、Windows 盘符与 NUL 字节。
- 扫描后源文件被改动（大小不符）直接失败，不把截断内容当成成功。

## 3. 控制面与鉴权

- 业务 API（登录保护）：`POST/GET /api/host-transfers`、`GET /api/host-transfers/:id`、`POST /api/host-transfers/:id/cancel`。
- Agent 数据面（无 session/cookie）：`X-Transfer-Ticket` 一次性 ticket，10 分钟过期，绑定 `transferId/hostId/role`；不把长期 host token 放进 URL。
- Agent 控制 WS 只新增文本消息 `type=transfer`：
  ```json
  {"type":"transfer","transfer":{"id":"12","role":"source","phase":"done","bytes":5242880,"sha256":"..."}}
  ```
  以及目标端 `phase:"staged"|"committed"|"error"`。
- 新指令：`transfer_source`、`transfer_sink`、`transfer_commit`、`transfer_abort`。前两者同步返回 `{size,mode,name,isDir}` / `{path,isDir}` 后启动异步 HTTP 流；不占用 `Exec` 30s 等待窗口。
- 目录判定以源 Agent `stat` 结果为准；`sourceIsDir` 只是前端/MCP 的提前声明，用于在建任务时拦掉旧 Agent，避免大目录白跑一趟。
- 路径选择：`fs_list` 只读列目录（能力位 `browse`，全平台），面板经 `GET /api/hosts/:id/fs/browse` 转发，返回 `{path,parent,roots,sep,entries,truncated}`；`roots` 是 Windows 盘符或 Agent `fileRoots`，与传输路径校验同一约束。面板本机路径选择走 `GET /api/fs/browse`，两边共用 `internal/fsbrowse`。运维 Agent 的资源选择器也复用同一实现：在线 Agent 走 `fs_list mode=resolve`（能力位 `fsresolve`，返回目录/文件自身/不存在前缀补全），Windows 从盘符、Linux/macOS 从 `/` 开始；旧 Agent 回退纯目录浏览或 SFTP。旧 Agent 无 `browse` 能力位时前端只允许手填。

## 4. 任务流程

1. 校验主机、在线、`transfer` caps、源/目标路径、不同主机、单文件/目录上限（`ZJPANEL_TRANSFER_MAX_MB`，默认 10240）；声明为目录时再校验两端 `transferdir`。
2. 建 `host_transfers` 行（queued，`is_dir` 记录类型），创建 `io.Pipe` 与两张 ticket 的会话。
3. 下发 `transfer_source`：源 Agent stat 路径、返回 size/mode/name/isDir 并启动 POST（目录走帧流）；面板更新 size/started_at/is_dir。
4. 下发 `transfer_sink`：目标 Agent 解析目标路径（目录则追加源名称）、检查覆盖、创建临时文件/暂存目录并启动 GET；返回最终路径。
5. 两个 HTTP 请求在面板 pipe 对接；面板每秒更新 `transferred` 并通过面板 WS topic `host-transfer` 广播进度。
6. 源 `done` 与目标 `staged` 都到达后比较字节数与 SHA256：
   - 一致 → `transfer_commit` → 目标 rename 临时文件/暂存目录到最终路径 → success；
   - 不一致 → `transfer_abort` → 删临时文件/暂存目录 → failed。
7. 取消/失败/面板重启：关闭 pipe、取消 context、尽力下发 abort；重启时把所有 queued/running/verifying 任务标记 failed。

## 5. 安全与可靠性

- 路径必须绝对；Agent 配置 `fileRoots` 非空时做根目录约束（`filepath.Rel` + 尽量 `EvalSymlinks`），默认空 = 允许任意绝对路径（面板管理员可信）。
- 目标端临时文件/暂存目录与最终路径同父级，rename 原子生效；覆盖默认关闭，开启后仍先写临时文件/暂存目录再替换。
- 源/目标/面板三层都校验大小上限；Hash 不一致绝不 commit。
- 面板内存只保留活跃会话；任务元数据落 SQLite，页面刷新/WS 断线用 `GET /:id` 补状态。
- 升级/卸载/删除主机前若 `ActiveForHost` 为真则拒绝，避免把传输打断。

### 5.1 平台边界

- macOS 的 TCC 会对「桌面/文稿/下载」等受保护目录限制即使是 root 的 LaunchDaemon；传这些目录需要在「系统设置 → 隐私与安全性 → 完全磁盘访问权限」里授权 Agent，否则会返回权限错误。
- Windows 未签名 exe 可能被 SmartScreen/杀毒软件拦截；服务安装后由 SCM 自动重启，长期分发建议代码签名。
- 面板中转占用面板带宽；不落盘、不支持断点续传；目录传输失败需整棵重新发起。
- 「不落盘」的前提是面板前面的 nginx 关掉了请求缓冲，见 §7.1。默认 `proxy_request_buffering on`
  会把整个上传体先写进 `client_body_temp_path`（容器可写层 = 宿主机磁盘），等于传输时占用一份等量空间。

## 6. 前端

- 主机列表头部「跨主机传输」打开 `HostTransfer.vue`：源/目标在线主机选择、绝对路径输入、覆盖开关、进度/速度/SHA 状态、取消、最近 20 条历史。
- 路径选择器 `FileBrowserModal.vue` 有两种模式：`file`（只能选文件，未选中时「确定」禁用并给出提示）与 `any`（选中文件用文件路径，未选文件用当前目录）。传输弹窗两端都用 `any`，源端选目录即递归传输，并显示「目录传输」标签与两端能力不足的告警。
- 订阅 `wsTopic('host-transfer')` 实时进度，同时每 1.5s 拉 `GET /api/host-transfers/:id` 兜底。
- 主机概览 Agent 卡片显示 `osName/osVersion/kernel/deviceModel/cpuModel/cores`；非 Linux 的防御/防火墙/端口转发 Tab 显示不支持并禁用。

## 7. 部署注意

### 7.1 反代到面板的站点（自动处理）

面板自己生成的站点 conf 会判断反代目标是否为面板自身（回环地址 + 面板端口，`site.isPanelUpstream`）。
命中时自动注入流式数据面指令：

```nginx
proxy_request_buffering off;
proxy_buffering off;
client_max_body_size 0;
proxy_read_timeout 3600s;
proxy_send_timeout 3600s;
```

原因：nginx 默认 `proxy_request_buffering on` 会把整个上传请求体先落到 `client_body_temp_path`
（Alpine 镜像里是 `/var/lib/nginx/tmp/client_body`，compose 未挂载 → 落在容器可写层 = 宿主机磁盘）。
传 100 MiB 文件就白占 100 MiB，磁盘紧张时传输直接失败。全局 `client_max_body_size 512m`
还会把更大的文件截成 413。

普通业务站点不注入这些指令，保持默认缓冲与 512m 兜底。

模板升级后，面板启动时会用 `site.RefreshPanelProxyConfs()` 对账一次（只处理非高级模式站点），
自动重写旧的 conf 并 reload，不需要手工重新保存站点。

### 7.2 手工维护的 conf

若你绕过面板手写了反代到面板的站点，需自己补上上面那段指令，否则仍会被缓冲到磁盘。

### 7.3 Agent 侧超时

Agent 的数据面上传/下载共用 `panelStreamHTTPClient`（`ResponseHeaderTimeout = 0`）。
不能用默认的 60s 响应头超时：源端是「先把整个文件推给面板，面板收完才回 200」，
响应头必然在传输结束后才到，任何超过一分钟的大文件都会在源端被判失败
（面板侧表现为 `io: read/write on closed pipe`，日志里正好 1m0s 断开）。

## 8. 验证

- Windows 本机两端 Agent（不同 `--config/--state-dir`）传 5MB 文件：源/目标 SHA256 一致，临时文件无残留。
- 传一个含多级子目录、空文件与中文文件名的目录：目标目录结构与内容一致，暂存目录无残留。
- 源是目录但目标 Agent 版本不支持 `transferdir`：建任务即报错，不产生任何半成品。
- 目标已存在 + 未勾选覆盖：目标端拒绝，源端不产生半文件。
- 覆盖勾选后可重复传输。
- 取消：目标临时文件清理，任务状态 canceled。
- `/api/agent/bin/os/windows/amd64` 下载 PE 的 SHA 与 `X-Agent-SHA256` 一致；旧 `/api/agent/bin/:arch` 仍返回 Linux。