# WAF 防护链路、启用与验收

## 先区分三种能力

| 能力 | 何时执行 | 开关和结果 |
|---|---|---|
| 实时防护 `internal/edgewaf` | Nginx access 阶段，业务 upstream 收到请求之前 | 默认关闭。观察仅记录；拦截可返回 403、413、429。判定不可用时拦截路径返回 503，观察和关闭路径继续通过这一层 |
| 来源/地区封禁和全局 CC `internal/security` | Nginx 原生 `geo`、`limit_req` | 「系统设置」下独立管理。封禁观察保留列表但不执行来源/地区拒绝；全局 CC 保持原先独立语义，不随封禁观察开关改变 |
| 访问日志检测 `internal/waf` 与态势分析 `internal/security` | 请求完成后 | libinjection、规则、扫描/爆破、EWMA、RPS、状态码及 L4 指标。命中只反映已发生的访问，批量封禁只能影响后续请求 |

**观察指该层不主动拒绝，不是对所有防护层强制放行。** 关闭 `autoBan` 只阻止日志规则、扫描和爆破新增自动封禁，不会移除已有封禁，不控制实时策略。已有站点不会因为升级而自动启用实时检查。命中、发出拒绝指令、Nginx 确认拒绝、后续 IP 封禁是不同结果。

## 精确检测边界

实时防护不使用通用负向打分规则，只拦截可确定的高置信攻击：

- 请求级：危险方法（TRACE/TRACK/CONNECT）、路径穿越（解码后的 `..` 段、反斜杠、空字节）、敏感文件/目录探测（`.env`、`.git`、`wp-config.php`、`/etc/passwd`、`WEB-INF/web.xml` 等）、畸形 JSON 请求体。
- 参数级：只检查 URL 查询参数和 `application/x-www-form-urlencoded` 表单；使用 libinjection 与强特征判断 SQL 注入、XSS，使用确定性特征判断命令注入、文件包含和 WebShell 探测。命中参数级规则时记录具体参数名，可对其做精确例外。
- 不检查 JSON、`text/*`、multipart 自由文本的内容；聊天内容、代码片段、文章正文不参与 SQL/XSS 等内容规则，避免通用规则误杀正常业务。
- 上传策略独立于内容规则：multipart 解析、文件数量、单文件大小和扩展名限制由防护配置控制；扩展名检查不替代内容查毒。
- 组合访问规则、IP 组、地区、ASN、UTC 时段、UA 分类与实时 CC 独立生效；规则包不再加载 OWASP CRS 或任意 SecLang。

## 从一个站点开始

1. 在「安全概览」确认实时防护状态。在「系统设置」核对 CDN 回源网段和真实 IP 请求头。默认仅信任 Cloudflare 的回源网段和 `CF-Connecting-IP`；自建反代应只填写实际可信地址。实时检查使用 Nginx 的 `$remote_addr`，不要把未经还原的共享节点当成单个访客。日志自动封禁另有 CDN 地址保护。
2. 在「实时防护」选择检测模式：关闭、观察或拦截，变更自动保存并发布。默认策略为关闭；未单独配置的站点继承默认策略。按 Nginx `$server_name` 而非客户端 Host 选站，别名随主站；路径按 `$uri` 最长前缀匹配，同前缀时具体 HTTP 方法优先。
3. 为大文件和流式接口设置合适的正文上限。关闭时不读取正文；启用时由 Nginx 缓冲正文，按策略限制交给独立进程。JSON 正文只做语法校验，不扫描自由文本内容。策略正文上限 1–16384 KiB，不能替代 Nginx 自身的请求限制。仅检查入站请求，不检查响应和升级后的 WebSocket 帧。
4. 误报可在防护日志中标记并自动生成参数级例外：例外同时限定站点、方法、精确路径、检测规则 ID 和单个参数，不跳过整个 URL；没有参数名的路径或请求级命中只标记误报，不自动生成参数例外。例外随策略自动保存生效。
5. 切到拦截后检查运行版本、事件回执及业务错误率。需要回退时在「实时防护」切换模式或载入历史版本；首次启用前的状态可通过将默认策略设为关闭恢复。保存日志设置与发布实时策略是不同操作。

## 运行与发布

- 官方单容器使用 Alpine Nginx 和 `nginx-mod-http-lua`。`/app/waf/nginx` 在启动、测试和重载时统一装载模块，不改用户挂载的 `nginx.conf`。`deploy/entrypoint.sh` 单独守护 `/app/zjpanel waf-worker`，默认套接字 `/run/zjp-waf/worker.sock`，不开放网络服务。独立安装需自行提供相同模块、脚本、可访问套接字的 Nginx worker 身份及 `ZJPANEL_WAF_SOCKET`。未配置时保留原日志和原生策略。
- Nginx 仍负责 TLS、反代和静态服务。`access.lua` 仅向本机判定进程提交请求元数据、请求头和受限正文；由精确检测引擎和组合访问规则判断，面板 HTTP 服务不是代理。面板进程重载期间已启动的 Nginx 和判定进程可继续工作；**整个容器重启不是零停机**。不要将持久化的 `/etc/nginx` 与 `/data` 分开回退。
- `conf.d/zjp-edge.conf` 包含站点、路径分流及仅限本机的版本探针。`zjp-security/server.inc` 经通配 include 接入 `edge-waf.inc`；面板自身站点使用不含 Edge WAF 的 `server-panel.inc`。只覆盖接入上述配置的业务 server；自管的原始配置须检查 include、`server_name`、自定义 Lua 阶段和提前结束请求的指令。健康探针验证运行代次与判定进程，不能证明每个自定义 location 均已接入。CDN 已缓存的响应不经过此处。
- 提交必须带草稿基准版本，过期返回 409。面板先保存未发布版本并预热，再在 Nginx 配置锁内替换文件、执行 `nginx -t` 和 reload，探针连续确认目标版本并再次确认判定快照，最后标记已发布。失败恢复文件；已重载则再加载原配置。面板启动及容器冷启动分别处理未完成的发布，以上次已提交版本重建，不将候选自动升级为已批准版本。运行中旧、新 Nginx worker 分别使用各自的版本号。
- `waf/edge.db` 是独立 SQLite WAL 库，保存策略历史、分钟计数和事件。判定进程启动后预热最后一个已发布版本。管理进程每 15 秒检查一次，连续两次异常通知一次，恢复后通知一次；健康轮询不会覆盖草稿。报告异常时同时检查运行版本、判定服务、事件写入状态和磁盘空间。

## 规则号、访问规则和 CC

- 精确检测规则号：`910100` 危险请求方法、`910110` 路径穿越、`910120` 敏感文件探测、`910200` SQL 注入、`910210` XSS、`910220` 命令注入、`910230` 文件包含、`910240` WebShell 探测。事件记录规则号和参数名，误报例外只能引用这些规则。
- 组合规则支持分组和启停，按优先级数字升序、同优先级按声明顺序。站点、方法、前缀、IP 组、地区、ASN、UTC 时段和 User-Agent 条件同时满足才匹配。地区和 ASN 分别需要数据目录 `geoip/GeoLite2-Country.mmdb`、`geoip/GeoLite2-ASN.mmdb`。Bot 分类只表示客户端自报特征，不能作为身份认证。记录动作不免除后续检查。
- 实时 CC 按站点、路径策略和来源 IP 使用令牌桶。自适应只收紧管理员设定的限额。可记录、返回 429、交互验证或临时封禁。交互页仅用于接受 HTML 的 GET，其他需要验证的请求返回 429；验证状态绑定站点、地址、UA 和时间窗口，不免除精确检测。临时封禁、速率桶及验证状态仅在当前进程和策略版本有效，不触发 reload。

## 事件与运行边界

- `observe` 是仅记录，`requested` 是已请求拒绝但无匹配回执，只有 `receipt.lua` 在 Nginx log 阶段回传相符的事件 ID 和状态码才能更新为 `blocked`。后端应用自行返回的 4xx、全局 CC、Nginx 自身错误或判定进程离线的 503 不会被推断为实时防护成功拦截。报告按站点、近 1/7/30 天统计；事件列表最近 300 条，保留期可设 1–365 天。
- 实时事件不保存完整请求、查询串、Cookie、UA 或正文；保留来源 IP、站点、路径、参数名、规则、处理结果及人工备注。日志侧新的 SQLite 和滚动 `waf/hits.jsonl` 记录移除查询值、UA、命中片段；历史原文件、Nginx 自身日志及备份不会被自动改写。路径和备注仍可能含业务信息，按敏感数据管理。
- 判定进程限并发，事件和回执各有 4096 个排队槽。写入事务失败保留当前批次重试；持续故障会显示待处理数和故障状态。排队超时、进程异常退出、回执丢失仍可能导致统计缺失，不能作为无损审计系统。请求地图 UI 与两个安全订阅分开，安全消费落后时对日志扫描施加背压；原日志被删除、轮转或进程停止期间不保证补齐。
- 日志检测与扫描、爆破共用 `security/policy.json` 的 `autoBan`。按 IP 每秒合并下发，`waf/disposition.json` 保留待处理请求和累犯状态。失败退避 2–60 秒，重试沿用原到期时间并复核规则；成功后才记阶梯（默认 10/60/1440 分钟，24 小时重置）。`configured` 仅配置、`submitted` 未核验、`applied` 表示配置加载已核验，均不是当次 HTTP 拒绝回执。

## 接口与验收

管理 API 需面板登录。`/api/waf/edge` 下：`GET /view`、`GET /health`、`GET /versions/:id`、`POST /preview`、`PUT /policy`、`GET /events`、`PUT /events/:id/review`、`GET /report`。发布与误报操作记录审计。原 `/api/waf` 日志规则接口和 `/api/security` 安全中心接口继续独立工作。

```sh
go test -C backend -count=1 -cover ./internal/edgewaf ./internal/waf ./internal/security ./internal/logmap ./internal/nginx
go test -C backend -run '^$' -bench 'Benchmark(Evaluate|ParallelEvaluate|LogParsing)$' -benchmem ./internal/edgewaf ./internal/logmap
npm --prefix frontend run test:ui -- waf.spec.ts
sh scripts/test-waf.sh
# 可选：固定四个并发连接，在隔离容器内持续回归一小时
WAF_SOAK_SECONDS=3600 sh scripts/test-waf.sh
```

联测构建 `waf-runtime`（也可设 `WAF_TEST_IMAGE` 使用已核对脚本的本地同版本镜像）。只挂载测试二进制，不映射端口、不挂载面板数据，`--network none`。硬性断言：拒绝请求到达上游 **0 次**，允许请求原样到达 **1 次**，正常并发请求 **0 误拒绝、0 丢失、0 重复**；检查数和拒绝回执严格对账，旧草稿不得覆盖新策略，发布失败、异常中断和判定进程重启后均核对实际行为。记录发布耗时、启用/关闭各 100 次的 P50/P95/P99、并发吞吐、测试进程 CPU 和峰值 RSS。CPU/RSS 包含客户端、判定器和测试上游，不包含独立 Nginx 进程。它们不是生产容量承诺；上线前应在目标机器按实际正文大小、业务流量和延迟预算另行验收。
