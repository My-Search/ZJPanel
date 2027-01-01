# ZJPanel

[English](README.md) · **简体中文**

[![Release](https://img.shields.io/github/v/release/My-Search/ZJPanel?sort=semver)](https://github.com/My-Search/ZJPanel/releases)
[![Go 1.27](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![Vue 3](https://img.shields.io/badge/Vue-3-42B883?logo=vuedotjs&logoColor=white)](https://vuejs.org)
[![Docker ready](https://img.shields.io/badge/Docker-ready-2496ED?logo=docker&logoColor=white)](https://github.com/My-Search/ZJPanel/pkgs/container/zjpanel)

Go + Vue 3 编写的自托管服务器面板：**nginx 站点管理、SSL 自动化、SSH 终端、主机 Agent、容器管理、WAF、虚拟组网与 AI 运维智能体**。后端单二进制内嵌前端产物，一个容器即可部署。

> 面板自己就是管理员：nginx 配置、证书、docker-compose 应用、主机防火墙、文件传输与跨主机端口转发全部由它直接管理，没有额外的 sidecar，也不需要单独安装面板侧的 Agent。

## 界面预览

**仪表盘** —— CPU / 内存 / 网络 / 磁盘实时监控、GeoIP 请求地图、站点状态总览

![仪表盘](docs/images/dashboard.png)

**应用** —— docker-compose 项目一键导入，站点 / SSL / 容器统一管理

![应用](docs/images/apps.png)

## 核心特性

- **单容器、贴着宿主机干活。** 以 `network_mode: host` 运行，直接管理宿主机 nginx、docker 与 nftables；容器内路径等于宿主机路径（`/opt:/opt`），导入的 compose 项目开箱即用。
- **Agent 式主机管理。** 单个 `zjagent` 二进制（Linux systemd / Windows 服务 / macOS LaunchDaemon）**出站**反连面板，被管主机不需要任何入站端口；交互终端、指标、防火墙、端口转发、文件传输与自动升级一应俱全。
- **真拦截，不只是看板。** WAF 内容级规则引擎、自动 IP/国家封禁直接写进 nginx 原生 `geo`、内核层 L4 检测，以及声明式主机防火墙（`inet zjpanel`）与 dead-man 自动回滚。
- **certd 式证书流水线。** ACME（HTTP-01 / DNS-01，lego 多服务商）+ 可插拔部署目标（本机 nginx / SSH 上传 / 自定义脚本）+ cron 自动续期。
- **会动手的 AI 运维。** 会话在服务端运行的多会话工作台，复用 MCP 工具注册表，支持子代理、定时巡检与长期记忆；处置类动作走「仅观察 → 执行前确认 → 自动处置」三级门控。
- **天生可扩展。** 内置与外部插件共享 Go SDK，可提供菜单、HTTP 路由、cron、事件、MCP 工具、DNS 服务商与证书部署目标。外部插件经授权后由独立进程解释执行。

## 功能总览

| 模块 | 能力 |
|---|---|
| **网站** | `sites-available/enabled` 工作流，反代/静态预设 + 高级 raw 编辑；保存先 `nginx -t` 再 reload，失败自动回滚；未匹配任何站点域名的请求由 catch-all `conf.d/default.conf` 拦截（80 返回 444、443 直接拒绝 TLS 握手），不回落到第一个站点 |
| **维护页 / 默认页** | 全局 + 站点级维护模式，404 / 50x / 首页模板可视化编辑 |
| **应用** | 从磁盘导入 `docker-compose.yml`、多套变体项目、启停重建、关联已有站点、按发布端口自动生成反代 |
| **主机** | 每台机器一个对象：SSH + Agent、指标、终端、防御基线、防火墙、端口转发、事件；Agent 一键升级与换绑 |
| **虚拟组网** | `10.10.0.0/24` 逻辑覆盖网，拖拽创建经面板中继的跨主机端口转发；可选三层 TUN 隧道，宿主机可直接 `ping 10.10.0.x` |
| **跨主机传输** | 面板中转流式传输（不落盘、不开入站端口），两端 SHA256 校验，支持单文件与目录递归传输、路径点选 |
| **Docker** | 容器 / 镜像 / 网络 / 卷管理，日志跟随、exec 终端、镜像拉取进度 |
| **证书** | certd 式管线：申请 → 部署 → cron 续期；证书仓库与运行日志实时展示 |
| **请求地图** | access log 增量解析 + GeoLite2 城市级聚合 + 实时地图；可选真实拦截指定地区/国家 |
| **[WAF 实时防护](docs/design-waf.md)** | Nginx 在回源前通过独立判定进程执行高置信精确检测：危险方法、路径穿越、敏感文件、查询/表单 SQL 注入与 XSS、命令注入、文件包含、WebShell 和畸形 JSON；不扫描 JSON 正文，避免误杀聊天、代码和文章内容。支持 CC、访问规则、参数级例外和版本回退。默认关闭，建议先观察；只有 Nginx 回执确认才计为拒绝 |
| **WAF 日志与封禁** | 日志聚合、libinjection 辅助检测、扫描 / 爆破 / 地区突变与 L4 指标；脱敏命中、累犯阶梯封禁、IP 与国家封禁预演、全局 CC 限速。日志分析只能影响后续请求 |
| **监控** | 主机概览实时指标（CPU / 内存 / 磁盘 / 网络）+ 趋势监控（每 15 秒落一行，默认看最近 15 分钟）；进程列表（htop 风格，按 CPU / 内存 / 网速 / 磁盘速度排序、可搜索）在主机详情的「进程」页，含每进程上下行网速（Linux inet_diag / Windows ETW / macOS nettop）与磁盘读写速度 |
| **数据库** | 内置插件：MySQL/MariaDB、PostgreSQL、SQLite、SQL Server、Oracle、Redis、MongoDB —— 库表浏览、DDL、行级编辑、SQL 控制台 |
| **Cloudflare** | 内置插件：域名、DNS 记录、Workers 只读视图 + 六个 MCP 工具；可选继承 Cloudflare 官方 MCP |
| **Agent浏览器** | 面板容器自带无头 Chromium，AI 通过 `browser_admin` 驱动，无需外部浏览器或扩展 |
| **MCP** | 唯一 `/mcp` 端点（Streamable HTTP + API Key）；核心工具与内置运维能力（记忆/知识库/只读子代理/`host_exec`/外部 MCP 管理，仅会话专用的 `todo_write`/`ask_user`/`ops_context` 除外）直接列出，插件工具收纳在 `plugin:<id>` 组，经 `expand_tools` / `call_tool` 调用；危险动作需 admin Key 并开启外部 MCP 危险动作开关 |
| **AI 运维智能体** | 服务端会话、流式输出、排队发送、`@` 资源引用、图片/文件附件、子代理、定时巡检、上下文压缩、历史消息双向翻页、消息分叉与回退、外部 MCP；审批卡绑定具体调用（callId + messageId），工具批次先登记后分派，中断恢复按证据结算、不重放操作 |
| **插件** | 按包授权、沙箱页面、版本兼容检查、升级回滚、运行诊断、开发工具与可选签名目录 |
| **备份与恢复** | 打包 SQLite 一致性快照、证书、策略、插件数据、nginx 配置和 Compose 应用（排除面板自身）→ age 加密 → WebDAV / Google Drive / OneDrive；保留份数与后台恢复。数据库校验通过后在重启时生效，其他文件原位恢复 |
| **更新** | 面板一键更新（容器走镜像式，直跑走二进制替换）带落盘状态机；宿主机另有 `update.sh` |

逐模块的完整说明见 `docs/` 参考文档集：**[docs/FEATURES.md](docs/FEATURES.md)**（模块细则）、**[docs/MCP.md](docs/MCP.md)**、**[docs/PLUGINS.md](docs/PLUGINS.md)**、**[docs/SECURITY.md](docs/SECURITY.md)**、**[docs/OPERATIONS.md](docs/OPERATIONS.md)**、**[docs/CONVENTIONS.md](docs/CONVENTIONS.md)**（工程约束）。

## 快速部署

**前置条件**

- Linux 主机，Docker Engine 24+ 与 Docker Compose v2
- `root`（或 `docker` 组用户）—— 面板要管理宿主机 nginx、docker 与防火墙
- 端口可用：`80`、`443`、`9000`（面板）、`9100`（ACME HTTP-01）、`2022`（保留端口）
- 镜像同时发布 `linux/amd64` 与 `linux/arm64`

**安装前先限制管理端口的访问来源。** 首个管理员直接在网页创建，不需要初始化码。启动前请在防火墙或安全组中把面板端口（默认 `9000`）限制为可信管理网络，并检查 IPv4 和 IPv6 规则。远程管理请通过 VPN 或 HTTPS 反代，不要将原始 HTTP 端口暴露到公网。

**安装 —— 无需手动下载文件**

```bash
mkdir -p /opt/zjpanel && cd /opt/zjpanel

curl -fsSLO https://raw.githubusercontent.com/My-Search/ZJPanel/main/deploy/docker-compose.yml
curl -fsSLO https://raw.githubusercontent.com/My-Search/ZJPanel/main/deploy/update.sh
chmod +x update.sh

docker compose up -d
```

在受保护的管理网络内访问 `http://服务器IP:9000`，首次进入创建管理员账号。

说明：

- **固定版本**：把 URL 中的 `main` 换成 tag，如 `.../ZJPanel/v1.13.0/deploy/docker-compose.yml`。
- **GitHub 访问慢**：给两个 URL 加镜像前缀，如 `https://ghfast.top/https://raw.githubusercontent.com/...`。
- **已克隆仓库**：把 `deploy/docker-compose.yml` 与 `deploy/update.sh` 复制到同一目录，执行 `docker compose up -d`。
- 旧版 Docker 用 `docker-compose up -d` 亦可（`update.sh` 两者都兼容）。

**安装生成的目录**（容器重建不丢数据）：

```
/opt/zjpanel/
├── docker-compose.yml / update.sh
├── data/          # SQLite、证书、插件、GeoIP、维护页模板
├── nginx/conf/    # nginx.conf、sites-available、sites-enabled
├── nginx/logs/    # 访问/错误日志（请求地图数据源）
├── nginx/html/    # 默认页与静态站点目录
└── compose/       # 可选：你的 compose 项目
```

容器挂载 `/opt:/opt`，宿主机 `/opt` 下任意位置的 compose 项目都可在面板「应用 → 通过 docker-compose.yml 文件导入」中选择。要导入其他目录，在 compose 的 volumes 里追加一行（如 `- /srv/apps:/srv/apps`）后执行 `./update.sh`。

> **host 网络说明**：nginx 直接监听宿主机 `80/443`，面板监听 `9000`；反代 compose 服务用 `127.0.0.1:<发布端口>`。

## 配置项

全部通过 `docker-compose.yml` 中的环境变量配置：

| 变量 | 默认值 | 作用 |
|---|---|---|
| `ZJPANEL_PORT` | `9000` | 面板 HTTP 端口 |
| `ZJPANEL_DATA` | `/data` | 数据目录（SQLite、证书、插件、GeoIP） |
| `ZJPANEL_NGINX_PREFIX` / `_LOGS` / `_HTML` | `/etc/nginx`、`/var/log/nginx`、`/usr/share/nginx/html` | 面板管理的 nginx 路径 |
| `ZJPANEL_COMPOSE_ROOT` | `/opt` | 应用导入向导扫描的根目录 |
| `ZJPANEL_CHALLENGE_PORT` | `9100` | ACME HTTP-01 本地挑战端口 |
| `ZJPANEL_SECRET_KEY` | _(文件 `data/secret.key`)_ | 密文主密钥（`openssl rand -hex 32`），让密钥与数据目录分离 |
| `ZJPANEL_TRUSTED_PROXIES` | `127.0.0.1/8,::1/128` | 允许提供 `X-Forwarded-For` 的 CIDR；面板直接暴露公网时可设 `none` |
| `ZJPANEL_DEPLOY_DIR` | `/opt/zjpanel` | 面板内一键更新使用的 compose 目录 |
| `ZJPANEL_UPDATE_URL` | GitHub 最新 Release API | 版本清单来源 |
| `ZJPANEL_GH_MIRROR` | _(空)_ | 二进制模式更新的下载加速 |
| `ZJPANEL_AGENT_AUTOUPDATE` | `1` | 面板升级后自动升级 Agent，`0` 关闭 |
| `ZJPANEL_TRANSFER_MAX_MB` | `10240` | 主机间传输单文件上限 |

## 升级

```bash
cd /opt/zjpanel
./update.sh            # 最新版 ghcr.io/my-search/zjpanel:latest
./update.sh v1.13.0    # 指定版本
```

也可在面板「设置 → 检查更新」一键更新：

- **容器部署** —— 先拉新镜像（失败则不动任何部署文件），把 compose 固定到该版本（保留 `.bak`），清理本地旧 tag 后重建容器；重建失败自动回滚 compose。重建期间站点短暂中断。
- **本地直跑**（非容器）—— 校验后原地替换二进制并 exec 重启，站点不中断。
- 面板每次启动都会自愈 compose 的镜像固定，手动或脚本升级不会被静默回退到旧版本。

更新是后台任务 + 落盘状态机（`data/update-state.json`），页面显示真实阶段，重启后可继续查询。会话是内存态，更新后需重新登录一次。

机制细节（镜像固定、状态机阶段、二进制模式、版本清单）：**[docs/OPERATIONS.md](docs/OPERATIONS.md)**。

## 界面语言与时区

- **界面语言** 存于设置 `ui.locale`，模式为**手动**（默认）与**自动**；首次访问按浏览器语言落种子。设置 → 常规 → 界面语言 可切换 简体中文 / English。
- **时区** 存 IANA 名称（`ui.timezone`），首次访问按浏览器时区落种子。它决定 cron 表达式的解释（巡检、备份、证书任务、清理、插件定时任务）以及所有时间戳、图表与导出的显示。

优先级与边界行为：**[docs/OPERATIONS.md](docs/OPERATIONS.md)**。

## MCP 接入

在面板「MCP」页生成 API Key：

```json
{ "mcpServers": { "zjpanel": { "url": "http://面板IP:9000/mcp", "headers": { "X-Api-Key": "<key>" } } } }
```

核心能力收敛为按 `action` 参数选择动作的域级工具：`app_admin`、`site_admin`、`cert_admin`、`host_admin`、`firewall_admin`、`backup_admin`、`portforward_admin`。内置运维 Agent 的内置工具也一并对外暴露（`memory_save/search/forget`、`kb_search/kb_read`、`subagent`、`subagent_list`、`await`、`cancel`、`host_exec`、`extmcp_list/import/remove/sync`），由无会话实现承接；会话专用的 `todo_write`、`ask_user`、`ops_context` 不对外。Key 分 `read` / `write` / `admin` 三档，全部调用写审计。

插件工具默认收纳为 `plugin:<插件ID>` 组，不出现在 `tools/list`；核心工具始终在 `tools/list`。外部 MCP 客户端可一次展开全部工具定义：

1. `expand_tools({ "group": "all" })`（或 `group: "core"` / `group: "plugin:browser"` 展开单组；无参列出组清单）
2. `call_tool({ "name": "browser_admin", "arguments": { ... } })` 调用（核心工具也可直接按名调用）

外部 MCP 独立授权：没有单独的 Key `auto` 开关，也不再接受 `confirm=true` 绕过。普通处置由 write / admin Key 直接执行；危险动作（删除/恢复/防火墙 apply 等）需 admin Key **且** AI 设置开启「允许自动执行危险动作」（默认关闭，关闭时直接拒绝并提示），作用域边界不放宽。`host_exec` 需开启主机命令开关（默认关闭）。**内置自动处置**不受这两个开关限制，已有自动事件和巡检也可直接执行命令、危险动作和已启用的第三方写工具。详见[运维台账与验收](docs/OPS_AGENT.md)。

完整工具契约、Key 作用域与继承官方 MCP 规则：**[docs/MCP.md](docs/MCP.md)**。

## 插件开发

内置插件编译进面板。外部插件由 `plugin.yaml`、`main.go` 和可选的 `dist/index.html` 组成，在独立子进程中运行。可从 ZIP、公开 GitHub 仓库或管理员配置的签名目录安装。

```sh
zjpanel plugin create my-plugin
zjpanel plugin validate my-plugin
zjpanel plugin test my-plugin
zjpanel plugin build my-plugin my-plugin.zip
```

`zjpanel plugin dev my-plugin` 启动本机预览。`validate`、`test` 和 `dev` 都会在临时环境中执行插件代码，仅对可信源码使用。

**安装不会执行代码或授予权限。** 在「插件」页核对来源、权限和内容摘要，授权后单独启用。没有摘要授权的旧外部插件也需要审核。升级时重新确认新版本的权限。完整示例、运行限制、前端 SDK 和自托管目录见 **[插件开发与部署](docs/PLUGINS.md)**。

## 本地开发

```bash
# 后端 —— 端口 9000，数据在 ./dev-data（Windows/macOS 无 nginx/docker 时自动 dev 模式）
cd backend && go run ./cmd/zjpanel

# 前端 —— 端口 5173，/api 与 /mcp 代理到 :9000
cd frontend && npm run dev

# 生产构建顺序不能反：先前端，再 Go（dist 被 embed）
cd frontend && npm run build
cd backend && go build -o zjpanel ./cmd/zjpanel
```

构建全平台主机 Agent（构建期嵌入面板）：

```bash
bash scripts/build-agents.sh <version> [--dev]
```

## 安全说明

- 单管理员模型，登录会话为 HttpOnly Cookie；登录限速按真实 IP 与用户名双维度计数。
- SSH 凭据、ACME 账户私钥、DNS 凭证均 AES-256-GCM 加密落库；`ZJPANEL_SECRET_KEY` 可让主密钥与数据目录分离。
- 会话与密码哈希绑定 —— 改密后其他设备全部下线。
- MCP Key 只存哈希，且无法访问面板 UI 或 WebSocket；插件继承的远端 MCP Token 只在内存中使用。
- 主机间传输使用一次性 ticket 并经面板中转 —— 不开入站端口，不落盘。
- 提示：面板直接暴露公网时建议设置 `ZJPANEL_TRUSTED_PROXIES=none`。
- 全部变更操作写入审计日志（设置 → 审计）。

完整安全说明：**[docs/SECURITY.md](docs/SECURITY.md)**。

## 目录结构

```
ZJPanel/
├── backend/        # Go 单体：面板 API + Yaegi 插件子进程 + zjagent
├── frontend/       # Vue 3 + TypeScript SPA，构建产物 embed 进二进制
├── deploy/         # docker-compose.yml、update.sh、entrypoint.sh、nginx 默认配置
├── plugin-assets/  # 内置插件的前端产物
├── docs/           # 设计文档、功能详解、工程约定
├── Dockerfile      # 三阶段：前端 → Go embed → alpine（nginx + docker cli）
└── .github/        # CI：release.yml（v* tag）、verify.yml
```

## 参与开发

先读 **[docs/CONVENTIONS.md](docs/CONVENTIONS.md)** —— 它是跨模块硬约束的入库版事实来源（工具链版本、唯一装配点、embed 规则、端口契约、发布流程）。设计文档见 `docs/design-*.md`。

- 提 PR 前跑 `cd backend && go test ./...` 与 `cd frontend && npm run build`。
- 三方组件声明见 [docs/THIRD_PARTY_NOTICES.md](docs/THIRD_PARTY_NOTICES.md)。