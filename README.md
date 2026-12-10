# ZJPanel

Go + Vue3 + TypeScript 服务器管理面板：**nginx 管理 + SSH 终端 + 主机 Agent + Agent浏览器 + Docker 容器管理 + MCP + 证书自动化（certd 式管线）+ 插件化扩展**，单容器 Docker 部署。

## 界面语言

面板把语言偏好持久化在 `settings` 表（`ui.locale`），默认“手动”：

- **首次访问**且尚无偏好时，用当时的浏览器语言写入一次；之后访问不再自动覆盖；
- **手动模式（默认）**：面板 UI、API 回应、站内信/邮件/webhook、任务日志与后端事件固定使用该语言；
- **自动模式**：每次打开面板跟随浏览器语言，并把当前语言写回偏好；后台任务沿用最近一次访问语言；
- 设置 → 常规 → 界面语言 可切换 简体中文 / English / 自动。`?lang=` 仅作调试覆盖，不写偏好。

手动语言由后端强制（不依赖每个请求的语言头），面板重启后、首个请求前产生的通知也不会掉回英文。已生成的历史通知/审计 detail 保持原语言，不重译；新增语言只需在前后端 locale 注册表与 catalog 中加一项。

## 面板时区

面板把时区偏好持久化在 `settings` 表（`ui.timezone`，IANA 名称，如 `Asia/Shanghai`）：

- **首次访问**且尚无偏好时，用当时的浏览器时区写入一次；之后访问不再自动覆盖；
- 设置 → 常规 → 面板时区 可手动修改（可搜索全部 IANA 时区，展示当前 UTC 偏移）；
- 修改后立即生效：定时巡检、定时备份、证书任务与每日到期巡检、每日更新检查、每日清理、「定时任务」插件都按该时区解释 cron 表达式并重排；
- 页面上所有时间（审计日志、事件、任务时间、图表、AI 会话导出的时间等）统一按该时区显示，多人不同地区看到的是同一个时间。

未设置时沿用服务器/容器本地时区（镜像默认 `TZ=Asia/Shanghai`）；二进制部署不依赖宿主机 tzdata（已内嵌 IANA 时区库）。

## 界面预览

**仪表盘** —— CPU / 内存 / 网络 / 磁盘实时监控，请求地图（GeoIP 实时流向），站点状态总览

![仪表盘](docs/images/dashboard.png)

**应用** —— docker-compose 应用一键导入，网站 / SSL / 容器统一管理

![应用](docs/images/apps.png)

## 功能一览

| 模块 | 说明 |
|---|---|
| **网站** | sites-available/enabled 模式（nginx-ui 同款），反代/静态站点，conf 生成 + 高级模式 raw 编辑；保存先 `nginx -t` 再 reload，失败自动回滚 |
| **维护页** | 全局模板 + 站点级覆盖；开启维护生成 `sites-enabled/<域名>_maintenance.conf`，请求代理到面板渲染器 |
| **默认页** | 404 / 50x / 首页 HTML 可视化编辑（Nginx → html 目录） |
| **Compose 导入** | 「应用 → 通过 docker-compose.yml 文件导入」文件夹选择向导（宿主机目录默认映射 `/opt:/opt`，容器内路径=宿主机路径），解析服务与发布端口导入为反代站点；同目录的多份 `docker-compose.<name>.yml` 视为该应用的一级/二级文件：一级固定名优先（目录里只有变体时按名排序第一个提升为一级），二级在项目卡片里默认收起、点开展开，up/down/restart 只作用于所选文件；二级与一级共用目录下的 `zjpanel.json`（顶层 `file` 记一级、`sites[].file` 记二级站点归属）；站点声明写入目录下 `zjpanel.json`，面板变化自动写回，迁移时扫目录即恢复；「添加网站」弹窗另有「关联已有网站」页签：把面板里尚无应用归属的已有网站一键挂到本项目（只补归属并写回声明，不改反代目标/SSL/维护状态），按反代端口（compose 发布端口 / 运行中容器端口）与静态目录判定疑似项，疑似网站置顶标注并默认勾选；「更多 → 删除」二次确认后删除关联网站并把项目从面板列表移除（容器与目录不动，`zjpanel.json` 保留，下次经导入向导「按声明恢复」即可重新管理）；「更多 → 标记停用/恢复正常」声明应用运维状态，停用应用的关联网站掉线不告警、不计入安全中心（探测仍按常规频率）；「一切安好？」二次确认后现场复检全部网站，把网站全 down 的应用置停用、有站点可用的应用置正常，并回显变更清单与方向 |
| **主机** | 一台机器一个对象：SSH 主机管理与终端合并；SSH 添加时可选「立即安装 Agent」，也可用面板生成的一行命令安装；Agent 出站反连（首帧 hello 认证 + 长期 token），15s 心跳上报负载/内存/磁盘/连接/SSH 会话/端口；详情页概览/防御/防火墙/端口转发/事件/终端/设置七个 Tab，Agent 版本落后可见并支持一键升级与卸载（ack 成功才删记录；升级后会盯 Agent 是否真的以新版本回连，没生效就写一条主机事件说明原因，Windows 由 Agent 自身的 `upgrade-helper` 子进程停服/替换/改 SCM binPath/启动，失败回滚旧版本），并支持**换绑**：旧机器卸载/报废后，同一条记录（名称/分组/组网 IP/隧道开关/端口转发规则/防火墙策略/事件历史）可交给另一台机器，生成命令时作废旧 token、清空旧 SSH 凭据与机器信息、断开旧连接，新机器回连自动认领并恢复隧道与转发（防火墙策略需在新机器「立即应用」；内置本机不支持）；面板内置 Agent 更新时主机回连会**自动升级**（默认开，`ZJPANEL_AGENT_AUTOUPDATE=0` 关闭；与手动升级共用冷却通道，10 分钟起、连续失败指数退避封顶 1 小时）；内置「本机」伪主机不在主机列表展示（容器内 Shell 走「终端」页的「本地终端」，本机防火墙/端口转发入口随之隐藏，记录本身保留供插件/AI 使用）。防御页含 SSH/账号/持久化/暴露面/Webshell 五类只读基线检查（结果按主机落库，刷新/切换主机不丢；Agent 在线时每 6 小时自动检查），以及**前置云防火墙**：单一总开关（开启后公网入站默认拒绝，仅白名单端口可达），端口规则的来源支持多个 IPv4/IPv6 地址或 CIDR（一行粘贴 Cloudflare 等 CDN 的全部网段即可），IPv4/IPv6 动态封禁集合（`ban_v4`/`ban_v6`，TTL 到期自动解封），独立表 `inet zjpanel` 不触碰系统已有规则；回环、Docker 网桥/容器网段、私网（RFC1918/CGNAT/IPv6 ULA）结构性天然放行，FORWARD 链 `priority -5` 抢在 Docker 之前按 DNAT 前原始端口拦截；规则增删改即下发，1.5s 探活后自动确认，180s 未确认自动回滚到上一版；host 网络容器需 `cap_add: NET_ADMIN` 且镜像内置 nftables；**端口转发**在防火墙 Tab 旁独立管理：TCP/UDP 用户态 L4 转发（目标支持 `127.0.0.1`、来源 CIDR 下沉内核 `pf_allow` 子链、PROXY v1/v2、连接上限、目标热更新、TCP 半关闭），本机映射由面板进程监听、远程由 `zjagent` 执行，变更按主机 revision 全量下发，Agent 回连/重启与备份恢复后自动对账；**三层隧道**（按主机开关，组网页「三层隧道」列表控制）：开启后 Agent 建 TUN 网卡（Linux `/dev/net/tun`、Windows Wintun 驱动随 Agent 内嵌分发、macOS `utun`）并注入 `10.10.0.0/24` 路由，IP 包经面板按目的地址查表转发，因此宿主机可直接 `ping 10.10.0.x` 并跑任意 IP 协议，不必为每个端口建转发规则；隧道状态（连通/建立中/异常）、网卡名与收发字节在组网页与拓扑上展示，期望状态随 welcome 下发，Agent 或面板重启后自动恢复；内置「本机」不参与隧道（容器内不建 TUN）；终端 Tab 内嵌单会话终端，自带文件上传/下载/在线编辑与底部资源条（文件面板走 SFTP，仅对有 SSH 凭据的非 Windows 主机提供；Windows 主机与 Agent 终端不显示该面板）；Agent 支持三平台：Linux（systemd，保留全部防火墙/防御/审计/端口转发能力）、Windows（原生服务，`sc failure` 自动重启）、macOS（LaunchDaemon）；Windows/macOS 提供指标、富系统信息（系统名/版本/内核/机型/CPU/核数）、主机间文件传输、文件内容读写（fs_read/fs_write）、端口转发（Windows 自动写防火墙入站规则）与自动升级，交互终端全平台可用（Windows ConPTY、macOS/Linux PTY，无 SSH 凭据的主机也能开）；防火墙/防御托管仍仅 Linux。所有平台 Agent 二进制在构建期压缩嵌入面板（`internal/agentbin`），运行时不从 GitHub 下载。**跨主机文件传输**：面板中转的 HTTP 流式传输，不落盘、不开放入站端口，源/目标 Agent 各自计算 SHA256，目标写临时文件校验后原子替换；支持单文件与**目录递归传输**（源端预扫描精确字节数，自描述帧流复用同一通道；符号链接/设备等非常规文件跳过，条目上限 20 万）、目录目标、覆盖开关、取消与历史记录，源/目标路径可在对应主机上**点选浏览**（Agent `fs_list` 只读列目录，受 `fileRoots` 约束；旧 Agent 无 `browse` 能力位时仍可手填），入口在主机列表「跨主机传输」。概览每 5 秒自动刷新，在线状态以 60 秒内心跳为准 |
| **组网** | 主机虚拟组网与跨主机端口转发可视化：每台主机分配 `10.10.0.0/24` 内的虚拟 IP，**两条数据面**：①默认零特权——虚拟 IP 仅作目标标识与拓扑展示，跨主机规则复用 `port_forwards` 表（`dst_host_id`/`dst_addr`/`relay`），入口主机监听公网端口后，字节流经**面板中继**送达目标主机 Agent，由它拨本地端口（默认 `127.0.0.1`）——两端都出站连面板，目标机无需任何公网入站，支持 TCP 与 UDP（一条 WS 一条流，UDP 按客户端会话分连接并保留数据报边界），中继准入以面板数据为准（不信任 Agent 上报的目标），ticket 一次性 10 分钟；②**三层隧道**（按主机开关，默认关）——Agent 建 TUN 网卡并注入路由，宿主机可直接 `ping 10.10.0.x` 并跑任意 IP 协议，见「主机」行；组网视图并入「主机」页（列表头「虚拟组网」按钮切换右侧详情区，不占独立菜单）：可视化拓扑画布（SVG 自动环形布局、可拖拽、转发弧线与端口标签联动规则表、隧道连通着色；隧道开关直接在节点卡片上，从节点右缘圆点拖到另一台主机即新建一条「本机为入口」的转发，弧线箭头表示流向、标签写明两端端口，双击标签进入编辑）；新建主机默认加入虚拟组网（创建即分配组网地址并置为开启，Agent 首次回连自动建隧道，不需要的可在节点卡片上关掉）+ 规则表 + 新建弹窗 + 隧道开关列表；单机端口转发 Tab 中跨主机规则标注「跨主机」并置为只读，点「在组网中管理」跳到主机页组网视图。设计见 `docs/design-mesh.md` |
| **Docker** | 容器/镜像/网络/卷管理，日志跟随、exec 终端（底部资源条：CPU/内存/网络上下行/进程数，按需 3s 采样）、镜像拉取（WS 进度） |
| **证书** | certd 式管线：申请（HTTP-01/DNS-01，lego 多 DNS 提供商）→ 部署目标（本机 nginx / SSH 上传 / 本地脚本，可插件扩展）→ cron 自动续期；证书仓库 + 运行历史实时日志 |
| **请求地图** | access log 增量解析 + GeoLite2 城市级聚合（城市/国家/坐标），ECharts 世界地图 + 城市散点 + 流向线，WS 实时刷新；地区屏蔽/开放规则默认只影响展示与统计，勾选「同时真实拦截」后同步为 nginx geo 真实 444/403（画矩形/多边形时按 world.json 国界求交换算成国家集合，GeoIP 只有国家级精度；白名单始终放行；未生效时界面明确提示「拦截未生效」） |
| **WAF（安全中心）** | 1s 级 access log 聚合（RPS/4xx/5xx/Top 源）+ 五类攻击判定（扫描/CC/爆破/站点失血/地区突变）+ 内核层 L4（连接数/SYN_RECV/带宽/accept 队列溢出，覆盖日志看不见的流量型攻击）；IP 与国家封禁（GeoIP 展开 CIDR 写入 nginx 原生 geo）、CC 限速、白名单、观察模式、封禁前 5 分钟 dry-run、规则自动封禁与严重事件通知；每秒落一份精简快照，面板被打到失联后可回放；本机回环/白名单来源与「停用应用」关联网站不计入判定。左侧菜单由「安全」改名「WAF」，并与「WAF 规则」合并为同一个 WAF 页（安全态势 / 策略与规则 / 攻击日志三个标签） |
| **WAF 规则引擎** | 对 access log 的 URI/查询串/UA/Referer 做内容级检测（参考 SamWaf 的检测思路）：libinjection 词法判定 SQLi/XSS（多轮 URL 解码 + HTML 实体还原 + 第二信号压制误报）、命令执行、路径穿越、webshell、扫描器 UA、敏感路径、自定义正则（按路径/查询串/UA/Referer 分范围）；命中证据（解码后载荷片段）落盘 `data/waf/hits.jsonl`，按 IP 累犯阶梯封禁（默认 10/60/1440 分钟、24 小时清零），封禁批量下发 nginx（一次策略保存 + 一次 reload）；默认观察模式，可在「WAF」页「策略与规则」标签一键切拦截、逐条规则开关/切动作 |
| **监控** | CPU/内存/负载/网络实时（WS）+ 磁盘用量；历史采样 30 天 |
| **数据库** | 内置「数据库管理」插件：MySQL/MariaDB、PostgreSQL、SQLite、SQL Server、Oracle、Redis、MongoDB；连接管理（凭据加密）、库表/键/集合浏览、结构与 DDL、分页数据与行级编辑、SQL 与命令控制台、SQL 文件导入 |
| **Cloudflare** | 内置「Cloudflare 管理」插件：插件设置填 API Token（推荐，兼容 Global API Key + 邮箱，可选 Account ID / 自定义 API 端点）后管理域名：域名列表（多账号切换 + 搜索）、DNS 记录增删改查（类型/TTL/橙云代理/MX 优先级/备注，按类型与关键字筛选，相对名自动补全为 FQDN，A/AAAA/CNAME 之外拒绝开代理）、账号下已部署的 Workers 只读视图（脚本列表、workers.dev 默认域名、按域名扫描的路由绑定）；同时提供 `cloudflare_list_zones / list_dns_records / create_dns_record / update_dns_record / delete_dns_record / list_workers` 六个 MCP 工具供 AI 运维智能体调用 |
| **Agent浏览器** | 内置「Agent浏览器」插件：面板容器自带无头 Chromium（Dockerfile 安装 chromium 与中文字体，镜像体积相应增大），由插件直接管理浏览器进程，**不需要外接 Chrome/Edge 扩展**。插件页实时查看标签页、画面、页面快照与操作时间线，可手动启停；AI 运维智能体通过插件 MCP 工具 `browser_admin` 操作同一浏览器：`status / tabs / open / close / navigate / back / forward / reload / snapshot / click / type / press / hover / scroll / select / wait / eval / logs / clear_logs / screenshot / stop`。首次动作懒启动，空闲超时自动回收；`snapshot` 给页面文本与 `data-zjp-ref` 元素引用，页面变化后需重新快照；`screenshot` 把 JPEG 落到面板数据目录并返回本机路径（可再用 `read_file` 查看）。URL 仅允许 http/https/about:blank，`eval` 为 admin 级危险动作需 `confirm=true`。插件设置可指定可执行文件、空闲回收/动作超时、标签页上限与额外启动参数；标签页会被页面自身 `target=_blank` 新开的窗口自动收录 |
| **MCP** | 面板唯一 `/mcp` 端点（Streamable HTTP + API Key），核心工具与插件声明的工具聚合统一对外；**插件工具默认按 `plugin:<插件ID>` 组收纳**，不出现在 `tools/list`，需先 `expand_tools` 取定义再用 `call_tool` 调用（插件停用即组消失）；内置通用插件管理工具 `plugin_manage`（list / get_config / set_config / enable / disable / install_github / uninstall，password 只回掩码，写入后重启插件生效） |
| **AI 运维智能体** | 顶栏「管理 Agent」多会话工作台：会话在服务器后台运行（页面刷新/关闭不中断，面板重启标记中断可续聊）；**运行中可排队发送**（消息落库排队、刷新/切后台不丢，当前任务结束后由后端逐条自动发送，也可单条「立即发送」打断当前任务优先下发）；**流式会话渲染**（SSE 流式调用 → WS delta 帧打字机输出，markdown 按块增量渲染/完成后语法高亮，思考模型的推理过程折叠卡展示，工具调用按回合折叠成「已工作 N 秒」摘要条，底部锚定式自动滚动）；工具层直接复用 MCP 工具注册表（含 **read_file / write_file / edit_file**：默认读面板本机，带 `hostId` 时优先走该主机在线 Agent 的 `fs_read`/`fs_write`（Windows 盘符与 Linux `/` 路径都支持），Agent 离线或版本过旧回退 SFTP；read_file 支持文本分页与图片路径/URL，图片按长边 1800px、1.6MB 预算高清压缩后以 MCP image 块回传；edit_file 按 old_string 精确替换（多处匹配需 replace_all）；三个工具成功结果统一为紧凑 JSON，write_file / edit_file 标记处置类走确认门控），**会话可 @ 引用资源**（应用/网站/主机/主机文件或目录；主机文件浏览器支持逐层进入、面包屑跳转、勾选文件/文件夹后统一确认，可跨目录多选（Windows 从盘符、Linux/macOS 从 / 根开始，在线 Agent 走 fs_list 解析主机侧路径），发送时由服务端解析成资源事实注入模型上下文，引用随消息/排队持久化），**会话消息可粘贴或选择图片/文件随文字一起发送**（图片上传即压缩落盘，普通文件原样保存且文本内容随消息内联给模型，二进制文件只提示元数据；消息/排队持久化附件引用，刷新/切后台不丢；LLM 以多模态 content 数组回传图片）；**支持 ask_user 结构化提问**（1-4 题、每题 2-4 选项、多选与自定义输入，回答后同一工具调用继续）与 **只读子代理 subagent**（默认后台异步、可批量派发；独立子会话与工具轨迹，父时间线单行卡片可点击查看详情，运行中/完成状态胶囊居中显示在输入框上方；完成后以通知消息唤醒父会话并附报告，父会话有子代理运行时保持运行中；**统一后台任务**：host_exec 默认前台阻塞等待 180 秒，超时自动转后台继续运行并返回 cmd:<id>，工作台输入框上方实时显示运行中命令、可展开尾部输出或手动终止；await 可混合等待后台命令与子代理（targets=["cmd:12","sub:34"]，省略=全部运行中任务），cancel 终止；本轮结束时仍有后台任务会插入系统提醒，模型必须 await 或 cancel 后才能收尾；subagent_list 查看子代理状态；子代理不能变更配置/文件、不能发通知/提问/嵌套）；**会话可下载为 Markdown**（后端导出全量消息，不受当前加载页数限制），三级防御模式（仅观察→执行前确认→自动处置，默认仅观察，处置类操作全程审计）为**会话级设置**：工作台创建会话时选择、空闲时可切换；定时巡检任务各自指定；事件自动创建的会话用设置页的默认模式；可订阅系统事件（站点宕机/证书失败/备份结束/SSH 爆破/Web 扫描、爆破、CC、L4、面板登录爆破等细分安全事件）自动建会话分析与处置；**定时巡检**（crontab 触发，8 类巡检项：安全态势/主机防御基线/证书到期/站点可用性/应用状态/容器/资源水位/备份，支持自定义巡检指令，输出巡检报告+摘要通知）；**上下文自动压缩**（估算超窗口 75% 或模型报上下文超限时，把早期对话压成摘要注入上下文，原始记录保留不丢，LLM 请求带指数退避重试 ≤10 次，工作台实时显示上下文用量，模型窗口默认 300k 可配）；持久长期记忆（跨会话）；**外部 MCP**（设置 → 运维Agent → 外部 MCP）可接入第三方 MCP Server（如 GitHub）：支持 Streamable HTTP、旧版 HTTP+SSE 与 stdio 三种传输，可直接粘贴 Claude/Cursor/VS Code 的 MCP JSON 导入，工具以 `ext_` 前缀全量注入新会话（不设数量上限）；支持只读清单与三级模式门控、Token/敏感 Header/敏感 Env 加密不回显、后台自动会话默认禁用处置类外部工具；运维 Agent 自带 `extmcp_list/import/remove/sync` 工具，可在会话中查看、添加、删除、同步 MCP（stdio 总开关需管理员显式开启）；**运维知识库**（设置 → 运维Agent → 知识库，人工维护操作规范/手册，Agent 经 kb_search / kb_read 工具查阅，勾选「常驻」的条目每次会话自动注入系统提示词，注入总量有上限保护）；**消息级操作**（每条消息 hover：复制文本 / 以此为切点分叉成新会话（复制该点之前的消息、工具轨迹与图片附件，原会话不动）/ 回退到此处——截断该点之后的消息、排队项与任务清单，并把该点之后所有 write_file、edit_file 的完整调用参数导出成可复制的 markdown 清单贴在回退点下方（清单不进模型上下文），用户复制给模型即可按参数还原文件）；**可选思考强度**（OpenAI 兼容 `reasoning_effort`）：设置页可增删候选强度（预设 none/minimal/low/medium/high/xhigh/max，可添加网关自定义值）并配置默认强度——默认「模型默认」不发送 reasoning_effort，由模型/网关自身决定，默认值被移除时自动回落到更高档、没有更高再回落更低档；会话级可选择思考强度（含模型默认），新会话默认取配置值，运行中锁定、空闲可切换）；可选开启经 SSH 在主机执行任意命令（默认关） |
| **插件** | 内置/外部插件同一 SDK：菜单页、HTTP 路由、cron、事件订阅、MCP 工具、证书 DNS 提供商与部署目标注册；zip 上传安装，Yaegi 解释执行 |
| **备份与恢复** | 云端为主存储：打包（数据库/证书/安全策略/插件数据/Nginx 配置/Compose 应用目录整目录）→ 可选 age 加密（密码加密落库，可用 age 命令行离线恢复）→ 自动上传云盘（WebDAV / Google Drive / OneDrive，云端默认保留最近 2 份，可在远程存储配置中调整，0 = 不清理；每次上传成功后清理更旧包）→ 按本地保留份数清理旧包（本地 0 份 = 同步完立即删本地）；创建/上传/下载/恢复均为后台任务，WS 实时进度 + 断线快照补帧；定时备份支持 cron 频率，结果经事件总线推站内信/webhook；恢复直接覆盖原位（完成后需重启面板/重载 nginx） |
| **更新** | 面板一键更新：检查先只拉小体积版本清单并快速出结论，逐版本日志走独立接口异步加载（分页瘦身），检查结果清单短缓存供一键更新复用；更新是**后台任务 + 落盘状态机**（阶段/目标/失败原因可轮询，重启后由启动结算），容器部署走镜像式（先 `docker pull` → compose 固定具体版本 tag → 启动自愈清理本地旧镜像，重建失败回滚 compose，down/up 不回退），本地直跑走二进制式（`ZJPANEL_GH_MIRROR` 加速）；另有 `update.sh`（宿主机执行，同步容器镜像） |

## 快速部署（Linux 服务器）

```bash
mkdir -p /opt/zjpanel && cd /opt/zjpanel
# 下载（或复制仓库中的）deploy/docker-compose.yml 与 deploy/update.sh
cp docker-compose.yml update.sh ./
docker compose up -d
```

访问 `http://服务器IP:9000` → 首次进入创建管理员账号。

镜像来自 GitHub Container Registry：`ghcr.io/my-search/zjpanel`（由 GitHub Actions 在推送 `v*` tag 时自动构建 amd64/arm64 并发布 Release）。

**应用目录映射**：默认 `/opt:/opt`（宿主机 ↔ 容器，路径一致）。把 docker-compose 应用放到宿主机 `/opt` 下的任意目录，在面板「应用 → 通过 docker-compose.yml 文件导入」中即可选择导入；如需导入其他宿主机目录，在 `docker-compose.yml` 的 volumes 中追加一行 `- /srv/apps:/srv/apps` 后执行 `./update.sh` 重建。

目录结构（均在部署目录下，容器重建不丢）：

```
/opt/zjpanel/
├── docker-compose.yml / update.sh
├── data/          # SQLite、证书、插件、geoip、维护页模板
├── nginx/conf/    # nginx 配置（sites-available/enabled、nginx.conf）
├── nginx/logs/    # 访问/错误日志（请求地图数据源）
├── nginx/html/    # 默认页 + 静态站点目录
└── compose/       # docker-compose 项目目录（在此放你的 compose 项目）
```

> **host 网络说明**：容器使用 `network_mode: host`（Linux），nginx 直接监听宿主机 80/443，面板 9000；反向代理 compose 服务直接 `127.0.0.1:<发布端口>`。

## 升级

```bash
./update.sh            # 最新版（ghcr.io/my-search/zjpanel:latest）
./update.sh v1.2.3     # 指定版本
```

或在面板「设置 → 检查更新」中一键更新，按环境自动走两条路径：

- **容器部署**（检测到 docker.sock 且自身为 compose 容器）：先 `docker pull` 新版本镜像（**失败则不动任何部署文件，旧版本继续运行**）→ 把本目录 `docker-compose.yml` 的 image 固定为新版本 tag（留 `.bak`）→ 清理本地同名旧镜像（含 `:latest` 缓存）→ 用一次性容器 `compose up -d` 重建（失败自动回滚 compose 并提示原因）。`docker compose down/up` 后不再回退；重建期间站点/面板短暂中断约数秒。此外面板**每次启动都会自愈**：即使你是通过二进制热更或 `update.sh` 升级上来的，新进程启动后也会自动把 compose 固定到当前版本并清理本地旧缓存，杜绝回退。compose 路径按 `ZJPANEL_DEPLOY_DIR` → compose 标签 → `/opt/zjpanel` 默认路径依次查找（默认 `/opt:/opt` 挂载下容器内可见）。
- **本地直跑**（非容器）：从 GitHub Release 下载当前平台二进制，校验后原地替换并以 exec 重启（PID 不变，站点不中断）；下载缓慢时可用 `ZJPANEL_GH_MIRROR`（如 `https://ghfast.top`）加速。

一键更新是**后台任务 + 可观测状态**（状态落盘 `数据目录/update-state.json`，跨重启保留）：`POST /api/update/apply` 立即返回，页面轮询公开的 `GET /api/update/status` 显示真实阶段（拉取镜像 / 重建容器 / 下载 / 替换 / 重启），失败立即显示原因，成功自动刷新。注意：面板进程重启会重置登录会话（内存会话），更新完成后需要重新登录一次。

版本清单读取 GitHub Release（`api.github.com/repos/My-Search/ZJPanel/releases/latest`），推 `v*` tag 即发布新版本。**检查更新分两步**：先只拉 14KB 版本清单返回「有无更新」，再异步拉取**当前版本到最新版本之间每个 Release 的更新日志**（GitHub 列表每页 30 条，GitHub 正文按 Markdown 渲染、按版本折叠），无需跳转 Release 页面；检查结果清单缓存 2 分钟，一键更新直接复用，避免再等一次 GitHub 往返。自定义源也可在清单 JSON 里用可选的 `changelog` 数组（`[{version,date,notes,url}]`，新版本在前）提供逐版本日志，或用 `notes` 只说明最新版。

## 本地开发

```bash
# 后端（Windows 本机无 nginx/docker 时自动 dev 模式：写配置跳过 test/reload、Docker 显示不可用）
cd backend && go run ./cmd/zjpanel          # 端口 9000，数据在 ./dev-data

# 前端（dev 代理到 9000）
cd frontend && npm run dev                  # 端口 5173

# 构建产物（前端 dist 直接输出到 backend embed 目录）
cd frontend && npm run build
cd backend && go build -o zjpanel ./cmd/zjpanel
```

## MCP 接入

面板「MCP」页生成 API Key，客户端配置：

```json
{ "mcpServers": { "zjpanel": { "url": "http://面板IP:9000/mcp", "headers": { "X-Api-Key": "<key>" } } } }
```

v1.2 起核心能力收敛为 7 个域级工具，统一用 `action` 参数选择动作：`app_admin`（compose 应用/给应用加网站/启停/删除恢复）、`site_admin`（站点/nginx conf/维护页）、`cert_admin`（证书任务/ACME/DNS 凭证）、`host_admin`（主机接入/Agent 安装升级/指标/基线）、`firewall_admin`（主机 nftables/安全中心/WAF）、`backup_admin`（备份/恢复/定时/远程/加密）、`portforward_admin`（端口转发）。旧工具仍保留在 `/mcp` 兼容，但标记 legacy；内置 AI 运维默认只注入域工具 + 文件/通知/概览等基础工具。

**插件工具默认收纳**：插件启用后，其 `RegisterMCPToolWithOptions` 声明的工具自动归入 `plugin:<插件ID>` 组，不出现在 `/mcp` 的 `tools/list` 中。调用方需要时：

1. `expand_tools({ "group": "plugin:<插件ID>" })` 取得该插件全部工具的名称、说明与参数 schema（每次只能展开一个组）；
2. `call_tool({ "name": "<插件ID>_<工具名>", "arguments": { ... } })` 调用。

收纳只影响工具清单可见性，不改变权限：API Key 的 `read / write / admin` 作用域、危险动作 `confirm=true`、审计都按被调用的目标工具执行。插件停用/卸载后组自动消失；外接客户端按工具名直调仍兼容，内置 AI 运维则强制走 `expand_tools` + `call_tool`。例如内置「Agent浏览器」插件提供的工具在 `plugin:browser` 组中，先展开该组再调用 `browser_admin`。

组说明取自插件 `Meta.MCPToolsSummary`（外部插件 `plugin.yaml` 的 `mcpToolsSummary`），只描述真正注册成 MCP 工具的能力，不复用插件描述——避免模型照着「含前端页的完整能力」去调用不存在的工具。工具名统一 `<插件ID>_<工具名>`，插件内部重复写前缀会自动去重。

**插件继承官方 MCP**：插件可在 `OnInit` 通过 `ctx.RegisterInheritedMCP(...)` 声明 HTTP/SSE 型远程 MCP（如 Cloudflare 官方 `https://mcp.cloudflare.com/mcp`，Code Mode 仅 `search`/`execute` 两个工具）。面板自动拉取工具清单，以 `<插件ID>_<声明ID>_<远端工具名>` 并入该插件收纳组；AI 运维与外部 `/mcp` 客户端同样经 `expand_tools` / `call_tool` 使用。URL、Token 与开关由插件自己的设置表单维护（运维 Agent 可用 `plugin_manage` 的 `get_config/set_config` 读写），不进入设置页「外部 MCP」。未显式列入 `ReadOnlyTools` 的远端工具默认按处置类门控；工具数超过 `MaxTools`（默认 100）直接拒绝同步，防止 `?codemode=false` 灌入数千工具。工具快照只缓存清单与端点摘要，不保存 Token。Cloudflare 插件默认开启，可在插件设置关闭。

API Key 分 `read / write / admin` 三档：read 只能查询；write 可执行普通变更；admin 才能执行删除、恢复、防火墙 apply 等危险动作（危险动作还需显式 `confirm=true`）。旧 Key 未设置作用域时按 admin 兼容；建议新 Key 默认 read，按需升级。插件仍可通过 `RegisterMCPToolWithOptions` 声明 `Mutating` 与分动作风险。

## 插件开发

外部插件 = `plugin.yaml + main.go`（可含 `dist/` 前端页），打进 zip 在「插件」页安装，也可直接填 GitHub 仓库地址（`owner/repo` 或仓库/Release 的 zip 直链）在线拉取（仓库需公开、插件文件在根目录）：

```yaml
# plugin.yaml
id: my-plugin
name: 我的插件
version: 0.1.0
menu:
  - title: 我的页面
    path: /
i18n:
  en-US:
    name: My Plugin
    description: My first ZJPanel plugin
    menu:
      "/": My Page
```

```go
// main.go（Yaegi 解释执行，可用全部标准库）
package main

import sdk "zjpanel/backend/sdk/plugin"

type P struct{ ctx sdk.Context }

func New() sdk.Plugin { return &P{} }

func (p *P) Meta() sdk.Meta {
	return sdk.Meta{ID: "my-plugin", Name: "我的插件", Version: "0.1.0",
		Menu: []sdk.Menu{{Title: "我的页面", Path: "/"}}}
}
func (p *P) OnInit(ctx sdk.Context) error {
	p.ctx = ctx
	ctx.RegisterMCPTool("hello", "打个招呼",
		map[string]any{"type": "object", "properties": map[string]any{
			"name": map[string]any{"type": "string"}}},
		func(args map[string]any) (string, error) { return "hello " + args["name"].(string), nil })
	ctx.SubscribeEvent("sitecheck.down", func(payload map[string]any) { /* 告警 */ })
	return nil
}
func (p *P) OnShutdown() {}
```

参考实现：`backend/plugins/notifywebhook/`（Webhook 通知：事件订阅 + MCP 工具 + 声明式设置）；`backend/plugins/cloudflare/`（第三方 API 代理型插件：凭证设置 + 域名/DNS 管理页 + 六个精选 MCP 工具，并在设置开启时继承 Cloudflare 官方 MCP 的 search/execute；前端页在 `plugin-assets/cloudflare/dist/`）；`backend/plugins/browser/`（编译内置插件：直接用 chromedp 驱动镜像内置无头 Chromium，提供 `browser_admin` MCP 工具与插件页，不依赖外部浏览器）。

### 插件国际化

- 插件名称、描述、菜单、设置项的英文覆盖：`plugin.yaml` 的 `i18n` 块，或 `sdk.Meta.I18n`（字段同构，`menu` 按 `path`、`settings` 按设置 `key` 覆盖）。缺省字段回落默认中文。
- 插件页（`dist/index.html`）在 `<head>` 加共享运行时，并按 `i18n/<locale>.json` 维护页面文案：
  ```html
  <script src="/plugin-shared/zjp-i18n.js" data-catalog="./i18n"></script>
  <span data-i18n="myPlugin.title">我的页面</span>
  ```
  动态字符串用 `ZJPI18n.t('myPlugin.saved', { name })`，初始化函数可包进 `ZJPI18n.ready.then(init)`；日期/数字用 `ZJPI18n.fmtDateTime/fmtNumber`。
- 插件 API 错误：`ctx.Locale(r)` 取当前请求语言（`X-ZJPanel-Locale` > `Accept-Language` > `en-US`），插件自行返回对应文案；内置插件统一用 `internal/i18n` 的错误码目录。
- MCP 工具名/参数名是稳定协议，不翻译；工具描述可在 `internal/i18n/catalog/en-US/mcp_tools_*.json` 里加 `mcp.tool.<完整工具名>.description` 英文覆盖。

## 证书自动续期原理（certd 式）

每个任务按 cron 每日触发；`SkipWhenSucceed`：距到期 > 续期窗口（默认 20 天）直接跳过复用上次结果；临近到期自动重新申请并**并行**执行全部部署目标（写入本机 nginx 证书目录并 reload / SFTP 上传到远程主机并执行后置命令 / 自定义脚本），全过程按节点记录日志并在 UI 实时展示。HTTP-01 由 nginx 将 `/.well-known/acme-challenge` 转发到面板挑战端口（9100）；DNS-01 经 lego 支持 Cloudflare/阿里/腾讯/华为等，也可由插件注册新提供商。

## 目录结构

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
│   └── plugins/            # 内置插件：notifywebhook / webhooks / dbadmin / cronjobs / cloudflare / browser
└── frontend/               # Vue3 + TS + Ant Design Vue
```

## 安全说明

- 面板为单管理员模型，登录会话 HttpOnly Cookie；登录限速（8 次/分钟，按真实 IP 与用户名双维度计数）
- 仅信任 `ZJPANEL_TRUSTED_PROXIES` 配置的反代 CIDR 解析 `X-Forwarded-For`（默认仅回环；直连伪造该头不影响限速与审计 IP）；面板直接暴露公网时建议设为 `none`
- WAF/安全中心默认信任 Cloudflare 官方回源网段并读取 `CF-Connecting-IP` 还原真实客户端 IP（仅来自这些网段的请求头有效）；CDN/反代节点地址永远不会被自动封禁。可在「WAF → 策略与规则 → 真实 IP 还原」调整网段与请求头；nginx 未编译 `http_realip_module` 时页面会明确告警
- WAF 自动封禁与扫描/爆破自动封禁共用安全策略 `autoBan` 一个开关；关闭时所有检测只记录，不再出现两处配置状态不一致
- SSH 密码/私钥、ACME 账户私钥、DNS 凭证均 AES-256-GCM 加密落库，v2 密文带 AAD 字段绑定（密文不可跨字段互换），启动时自动从旧格式无感升级；主密钥默认 `data/secret.key`，可用 `ZJPANEL_SECRET_KEY`（`openssl rand -hex 32`）改为环境注入实现密钥与数据分离
- 会话与登录时的密码哈希绑定：修改密码后其他设备全部下线，带外篡改用户表哈希所签发的会话在哈希还原后立即失效
- MCP API Key 仅存哈希；API Key 只能访问 `/mcp`，不能访问面板 UI 与 WS；v1.2 起按 `read / write / admin` 作用域收敛（旧 Key 未设置按 admin 兼容），危险动作还需 `confirm=true`；全部 MCP 调用写 `mcp.tool.call` 审计（参数脱敏），请按需签发并妥善保管
- 插件继承 MCP（如 Cloudflare 官方 MCP）：Token 由插件设置（密文）读取后只在内存使用；工具快照只存清单与端点/头名摘要，不含 Token；未显式声明为只读的远端工具按处置类处理，`read` Key 不可调用；远端工具数超上限时拒绝同步
- 主机间文件传输：面板中转流式转发（不落盘、不开入站端口）；数据面用 10 分钟一次性 ticket（`X-Transfer-Ticket` 头，绑定传输/主机/角色），源/目标 Agent 各算 SHA256，目标写同目录临时文件、校验一致后原子 rename；单文件上限 `ZJPANEL_TRANSFER_MAX_MB`（默认 10240）；Agent 可选 `fileRoots` 限制可读写根目录。反代到面板自身的站点 conf 由面板自动注入 `proxy_request_buffering off` / `proxy_buffering off` / `client_max_body_size 0`（普通站点不受影响），避免 nginx 把上传请求体缓冲到 `client_body_temp_path` 占用容器磁盘、以及被全局 512m 截成 413；Agent 数据面不设响应头超时（源端上传要等整条流结束才回 200，60s 会把大文件误判为失败）。路径选择走只读目录浏览：面板本机 `GET /api/fs/browse`、Agent 主机 `GET /api/hosts/:id/fs/browse`（Agent 指令 `fs_list`，能力位 `browse`，与 `fileRoots` 同一约束），实现共用 `internal/fsbrowse`
- Agent浏览器：Chromium 运行在面板容器内（root 容器下必须 `--no-sandbox`，无头容器常规约束），仅监听本机随机 CDP 端口、不暴露入站调试口；导航 URL 仅允许 http/https/about:blank，拒绝 `file://` 等可读本机文件的 scheme；`eval` 标记为 destructive，外部 MCP 需 admin Key + `confirm=true`，内置 Agent 走会话级确认门控。浏览器使用独立 profile，启动时不携带人工面板会话 Cookie；插件停用/设置变更/空闲超时都会关闭进程
- 全部变更操作记录审计日志（设置 → 审计）

## 工程约定（修改代码前必读）

本节收录**跨模块硬约束**。这些约定原先只写在各目录的 `AGENTS.md` 里，而三处 `AGENTS.md` 均被 `.gitignore` 排除（不入库、无版本备份），因此在此固化一份入库版本。**改代码前请以本节为准。**

### 构建工具链版本

| 用途 | 版本 | 依据 |
|---|---|---|
| Go 编译（CI 与镜像） | **1.27** | `Dockerfile` 的 `golang:1.27-alpine`、`.github/workflows/release.yml` 的 `go-version` |
| Go 最低语言版本 | 1.26.0 | `backend/go.mod` 的 `go` 指令，**仅表示语言特性下限，不是构建版本** |
| Node | **22** | `Dockerfile` 的 `node:22-alpine`、CI `setup-node` |

`backend/go.mod` 的 `go 1.26.0` 常被误读成"构建要用 1.26"。**构建与 CI 一律用 1.27**，与镜像保持一致。

### 唯一装配点

后端所有组件在 `backend/internal/boot/run.go` 统一装配。**新增服务/路由必须在此注册**，不要在其他包内自行构造依赖。前端构建产物通过 `go:embed all:dist` 打进二进制（`backend/internal/http/static.go`），**运行时不存在外部静态目录**。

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
