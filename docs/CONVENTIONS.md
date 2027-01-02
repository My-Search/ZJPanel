# ZJPanel 工程约定（修改代码前必读）

> 本文是 README 的详细附录。这些约定原先只写在各目录的 `AGENTS.md` 里，而三处 `AGENTS.md` 均被 `.gitignore` 排除（不入库、无版本备份），因此在此固化一份入库版本。**改代码前请以本文为准。**

### 构建工具链版本

| 用途 | 版本 | 依据 |
|---|---|---|
| Go 编译（CI 与镜像） | **1.27** | `Dockerfile` 的 `golang:1.27-alpine`、`.github/workflows/release.yml` 的 `go-version` |
| Go 最低语言版本 | 1.26.0 | `backend/go.mod` 的 `go` 指令，**仅表示语言特性下限，不是构建版本** |
| Node | **22** | `Dockerfile` 的 `node:22-alpine`、CI `setup-node` |

`backend/go.mod` 的 `go 1.26.0` 常被误读成"构建要用 1.26"。**构建与 CI 一律用 1.27**，与镜像保持一致。

### 唯一装配点

后端所有组件在 `backend/internal/boot/run.go` 统一装配。**新增服务/路由必须在此注册**，不要在其他包内自行构造依赖。前端构建产物通过 `go:embed all:dist` 打进二进制（`backend/internal/http/static.go`），**运行时不存在外部静态目录**。

### 启动外部命令一律走 `pkg.Command`

后端非测试代码**不得直接 `exec.Command` / `exec.CommandContext`**，统一用 `pkg.Command` / `pkg.CommandContext`（`backend/internal/pkg/proc.go`）。

- 原因：Windows 上面板与 Agent 常以无控制台进程运行（Explorer 启动的 GUI 进程、Windows 服务）。此时直接 `exec.Command` 拉起 `cmd` / `sh` / `docker` / `netstat` 这类控制台程序，会新建一个**可见**控制台窗口，命令结束即消失——用户看到桌面反复闪黑框（默认终端为 Windows Terminal 时表现为闪一下终端窗口）。`pkg.Command` 在 Windows 下统一设置 `SysProcAttr.HideWindow`。
- 需要进程组回收（停止执行、超时杀整棵树）时继续调用 `pkg.SetProcessGroup(cmd)`；它会在同一处 `SysProcAttr` 上追加 `CREATE_NEW_PROCESS_GROUP`，不会覆盖隐藏窗口。
- 确需平台特有能力（如 Windows 的 `DETACHED_PROCESS`）时，在 `pkg.Command` 的返回值上追加 `SysProcAttr` 标志，不要绕过它另起 `exec.Command`。
- 防回归由 `backend/internal/pkg/execguard_test.go` 的 `TestNoDirectExecCommand` 扫描守门。

### 前端构建产物（embed）机制

- `backend/internal/http/dist/` 只入库占位文件（`index.html` + 6 个图标 + `site.webmanifest`）；`assets/`、`map/`、`favicon.svg`、`icons.svg` 均被 `.gitignore` 排除。
- **`//go:embed all:dist` 在"dist 有 index.html 但无 assets"时仍 `go build` 成功（静默通过）**，产物会白屏。因此**任何"先 `go build` 后构建前端"的流程都会产出可编译但白屏的二进制**。
- 正确顺序：先 `cd frontend && npm run build`（产物直接输出到 `backend/internal/http/dist`），再 `cd backend && go build`。
- `frontend/public/map/world.json`（1,010,239 字节 / 217 features）**已入库**，由 `COPY frontend/ ./` 带入镜像，**构建期不联网**。`Dockerfile` 不再从 CDN 下载它 —— 曾经的下载步骤会用网络结果覆盖这份已验证的文件，且 `curl` 无 `-f` 时 404 会静默写入错误页。
- 地图数据的完整性判据**只有一份实现**：`frontend/scripts/assert-map.mjs`（`npm run map:check`，判 `features >= 200`）。`Dockerfile`（镜像构建）、`verify.yml`、`release.yml` 的 `docker` 与 `binaries` job 都调用它。**任何地方都不要改回 `|| echo '{"features":[]}'` 之类的兜底**：兜底会把「文件缺失/被 `.dockerignore` 排除」变成「构建成功 + 地图空白」的静默失败。

### 前端类型检查是"有意宽松"，不要"修复"

`Dockerfile` 里前端构建使用 `npx vue-tsc -b || true && npx vite build`，**类型错误不阻断镜像构建，这是有意为之**。

- 不要把它改成硬失败，也不要"顺手修掉那个 `|| true`"。
- 类型错误的拦截位置在 CI 的 `verify.yml`（`npm run build` 硬门禁），不在镜像构建。
- 同理 `frontend/package.json` 的 `build` 脚本是 `vue-tsc -b && vite build`（**硬失败**），与 Dockerfile 的宽松写法**并存且语义不同**，这是设计，不是不一致。

### 前端依赖管理：改依赖必须同时更新 lockfile

镜像构建、CI、本地安装统一使用 **`npm ci`**（不是 `npm install`）。

`npm ci` 与 `npm install` 的关键区别：**`npm ci` 在 `package.json` 与 `package-lock.json` 不一致时会直接失败**，不会自动重算依赖树。

- 这是**有意的纪律收紧**：保证每次构建的依赖树完全可复现。
- **⇒ 修改 `frontend/package.json`（增删依赖、改版本范围）后，必须在同一次提交里更新 `frontend/package-lock.json`**（本地跑一次 `npm install` 让 npm 重写 lockfile），否则镜像构建与 CI 都会红。
- `frontend/package-lock.json` 是 tracked 文件，且**不能被 `.dockerignore` 排除**（否则 `npm ci` 在容器内找不到 lockfile 会失败）。
- `Dockerfile` 的 `COPY frontend/package.json frontend/package-lock.json ./` **不使用通配符** —— lockfile 必须精确存在，不能靠 `package-lock.json*` 之类的模糊匹配蒙过去。

### 端口契约

| 端口 | 用途 | 依据 |
|---|---|---|
| 80 / 443 | nginx 站点（容器内） | `deploy/entrypoint.sh` |
| 9000 | 面板自身 HTTP 服务（容器内；`ZJPANEL_PORT`） | `deploy/docker-compose.yml` |
| 9100 | **ACME HTTP-01 本地挑战端口**（nginx 把 `/.well-known/acme-challenge` 转发到此） | `pkg/config.go` 的 `ZJPANEL_CHALLENGE_PORT` 默认值 |
| 2022 | **保留端口**（端口转发的 `reserved` 列表，禁止被占用） | `portforward/panel/service.go` |

**保留端口共 5 个（80 / 443 / 9000 / 9100 / 2022）**：端口转发功能禁止占用它们（`portforward/panel/service.go` 的 `reserved := map[int]bool{80, 443, 9000, 9100, 2022}`，见 `routes_mcp.go` 的 `allowReservedPort` 说明）。**新增监听端口前请确认不在该列表内。**

`frontend/vite.config.ts` 的 dev 代理（`/api`、`/mcp`、`/_maintenance`、`/plugin-assets`、`/plugin-shared`）全部指向 `http://localhost:9000`。**本地起前端联调前，先确认 9000 上是当前实例** —— 若被旧的 `go run` 进程占着，代理会把流量静默转给它，页面能开、接口不报错，但行为与当前源码不符。

### 部署形态

- **单容器**：`deploy/docker-compose.yml` 使用 `host` 网络并挂载 `/opt:/opt`（面板需管理宿主机的 nginx 配置与站点文件）。
- 镜像内包含 nginx（需 `http_realip_module`，缺失时构建失败）、docker cli、nftables、chromium。
- **无入站额外端口**，除 80 / 443 / 9000 / 9100 / 2022 之外不要新增监听（2022 是端口转发功能的保留端口，占用会被拒绝）。

### 发布流程

1. 合入 `main`，等 `Verify` 工作流全绿（前端构建 + 产物断言 + `go vet` + `go test`）。
2. **`Release` 工作流只由 `v*` tag 触发，不会自动跑 `Verify`** —— 两者是独立事件。「CI 绿」不等于「已验过」。
3. `release.yml` 里 `docker`（推镜像）与 `binaries`（出二进制）是并行 job，各自有地图数据门禁（`docker` 在 `build-push` 之前先跑同一个校验脚本）；**两者验的是不同产物**，`binaries` 绿不代表镜像里的 `dist` 是真的。
4. 打 tag 前确认该 commit 的 `Verify` 已绿。
5. 发版前清理历史镜像：**先 `docker tag <当前tag> zjpanel-rollback:prev`，再删历史 tag**。顺序反了会失去回滚能力。

### 界面语言（新装实例的行为）

新装实例首次登录时，前端会以当前浏览器语言写入一次 `manual` 偏好（`MainLayout.vue` 的 `syncLocalePreference`），**此后该实例不再跟随浏览器语言变化**。这是有意设计（避免用户换设备登录时界面突然切换），不是缺陷。需要「跟随浏览器」请在设置页把语言选项显式改为「自动」。

### 行号与编码（Windows 开发环境）

在中文 Windows 上用 `Get-Content` 读取 UTF-8 文件时，若不加 `-Encoding utf8`，含中文的行可能被 GBK 误读吞并换行，**行号整体偏移且偏移量不固定**。

- 引用行号请用能打印行号的方式（编辑器、`read_file`、`findstr /n`）。
- 不要用「±N 修正」去对齐别人的行号。

### 目录结构

```
ZJPanel/
├── Dockerfile              # 三阶段：前端 → Go embed → alpine(nginx+docker cli)
├── deploy/
│   ├── docker-compose.yml  # 单容器部署（host 网络）
│   ├── update.sh           # 宿主机升级脚本
│   ├── entrypoint.sh       # 初始化 nginx → 启动面板
│   └── nginx-defaults/     # 默认 nginx.conf / 默认站点 / 默认页
├── backend/
│   ├── cmd/zjpanel/
│   ├── cmd/zjagent/        # 主机 Agent（单二进制；Linux systemd / Windows 服务 / macOS launchd）
│   ├── internal/agentbin/  # 全平台 Agent 压缩包 go:embed（构建期生成，运行时零 GitHub 依赖）
│   ├── internal/agentproto/# 面板与 Agent 共享协议类型（避免 Agent 打进 GORM/WS）
│   ├── sdk/plugin/         # 插件 SDK（稳定接口）
│   ├── internal/           # boot/nginx/site/compose/cert/terminal/docker/metrics/logmap/security/waf/
│   │                       # agent(含 transfer)/mcp/extmcp/inheritedmcp/opsagent/llm/cleanup/plugin/update/portforward/relay/mesh/firewall/http
│   └── plugins/            # 内置插件：webhooks / dbadmin / cronjobs / cloudflare / browser
└── frontend/               # Vue3 + TS + Ant Design Vue
```

