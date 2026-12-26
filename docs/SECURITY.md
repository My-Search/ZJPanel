> 本文是 README 的详细附录：加密存储、会话绑定、MCP Key、主机间传输与 Agent 浏览器等安全细节。

# 安全说明（详解）

- 面板为单管理员模型，登录会话 HttpOnly Cookie；登录限速（8 次/分钟，按真实 IP 与用户名双维度计数）
- 仅信任 `ZJPANEL_TRUSTED_PROXIES` 配置的反代 CIDR 解析 `X-Forwarded-For`（默认仅回环；直连伪造该头不影响限速与审计 IP）；面板直接暴露公网时建议设为 `none`
- WAF/安全中心默认信任 Cloudflare 官方回源网段并读取 `CF-Connecting-IP` 还原真实客户端 IP（仅来自这些网段的请求头有效）；CDN/反代节点地址永远不会被自动封禁。可在「WAF → 策略与规则 → 真实 IP 还原」调整网段与请求头；nginx 未编译 `http_realip_module` 时页面会明确告警
- WAF 自动封禁与扫描/爆破自动封禁共用安全策略 `autoBan` 一个开关；关闭时所有检测只记录，不再出现两处配置状态不一致
- SSH 密码/私钥、ACME 账户私钥、DNS 凭证均 AES-256-GCM 加密落库，v2 密文带 AAD 字段绑定（密文不可跨字段互换），启动时自动从旧格式无感升级；主密钥默认 `data/secret.key`，可用 `ZJPANEL_SECRET_KEY`（`openssl rand -hex 32`）改为环境注入实现密钥与数据分离
- 会话与登录时的密码哈希绑定：修改密码后其他设备全部下线，带外篡改用户表哈希所签发的会话在哈希还原后立即失效
- MCP API Key 仅存哈希；API Key 只能访问 `/mcp`，不能访问面板 UI 与 WS；v1.2 起按 `read / write / admin` 作用域收敛（旧 Key 未设置按 admin 兼容）；危险动作与内置运维 Agent「自动处置」同口径：admin Key 且 AI 设置开启「允许自动执行危险动作」才放行（默认关闭），不再有 `confirm=true` 绕过；外部 MCP 同时暴露内置运维能力（记忆/知识库/只读子代理/host_exec/外部 MCP 管理，仅会话专用的 todo_write、ask_user 除外），`host_exec` 受同一「允许 Agent 在主机上执行任意命令」总开关约束；全部 MCP 调用写 `mcp.tool.call` 审计（参数脱敏），请按需签发并妥善保管
- 插件继承 MCP（如 Cloudflare 官方 MCP）：Token 由插件设置（密文）读取后只在内存使用；工具快照只存清单与端点/头名摘要，不含 Token；未显式声明为只读的远端工具按处置类处理，`read` Key 不可调用；远端工具数超上限时拒绝同步
- 主机间文件传输：面板中转流式转发（不落盘、不开入站端口）；数据面用 10 分钟一次性 ticket（`X-Transfer-Ticket` 头，绑定传输/主机/角色），源/目标 Agent 各算 SHA256，目标写同目录临时文件、校验一致后原子 rename；单文件上限 `ZJPANEL_TRANSFER_MAX_MB`（默认 10240）；Agent 可选 `fileRoots` 限制可读写根目录。反代到面板自身的站点 conf 由面板自动注入 `proxy_request_buffering off` / `proxy_buffering off` / `client_max_body_size 0`（普通站点不受影响），避免 nginx 把上传请求体缓冲到 `client_body_temp_path` 占用容器磁盘、以及被全局 512m 截成 413；Agent 数据面不设响应头超时（源端上传要等整条流结束才回 200，60s 会把大文件误判为失败）。路径选择走只读目录浏览：面板本机 `GET /api/fs/browse`、Agent 主机 `GET /api/hosts/:id/fs/browse`（Agent 指令 `fs_list`，能力位 `browse`，与 `fileRoots` 同一约束），实现共用 `internal/fsbrowse`
- Agent浏览器：Chromium 运行在面板容器内（root 容器下必须 `--no-sandbox`，无头容器常规约束），仅监听本机随机 CDP 端口、不暴露入站调试口；导航 URL 仅允许 http/https/about:blank，拒绝 `file://` 等可读本机文件的 scheme；`eval` 标记为 destructive，外部 MCP 需 admin Key 且 AI 设置开启「允许自动执行危险动作」，内置 Agent 走会话级确认门控。浏览器使用独立 profile，启动时不携带人工面板会话 Cookie；插件停用/设置变更/空闲超时都会关闭进程
- 全部变更操作记录审计日志（设置 → 审计）
