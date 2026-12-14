# 站点探测（sitecheck）设计

> 目标：把「站点探测」从轻量探活提升到主流面板（nginx-ui sitecheck）的可靠性口径：
> 探测策略可配、失败确认/恢复、错误分类、单站立即检测、历史可用率与 WS 实时刷新。

## 1. 默认口径

| 项 | 默认 | 说明 |
|---|---|---|
| 总开关 | 开 | 设置 → 站点探测 |
| 并发 | 5（1–20） | 每轮同时探测的站点数 |
| 全局间隔 | 60s（30–3600） | 单站 `intervalSec=0` 时跟随 |
| 单站超时 | 10s（1–60） | 单站可覆盖 |
| 方法/路径 | `GET /` | 单站可改为 `HEAD`/自定义路径 |
| 期望状态码 | `[200]` | 单站可改成数组 |
| 跟随重定向 | 开，最多 3 次 | 单站可关 |
| 告警状态码 | `[502,503,504]` | 仅这些状态码触发告警 |
| 网络错误告警 | 开 | 连接失败/超时/TLS 等 |
| 连续失败阈值 | 2 | 达到才发 down |
| 恢复通知 | 开 | 恢复发 `sitecheck.up` |
| 证书提醒 | 30/15/7/3/1 天 | 跨档才提醒，续期自动复位 |

## 2. 探测链路

### 2.1 默认：本机回环 + 正确 SNI

- 请求 URL 的 Host 仍是站点域名：`https://example.com/`。
- `DialContext` 只把 `example.com:80/443` 改拨到 `127.0.0.1:80/443`，因此：
  - HTTPS 的 SNI 是 `example.com`，nginx 会选中正确 vhost 与证书；
  - HTTP 的 `Host` 头也是 `example.com`；
  - 不依赖外部 DNS，也不把探测流量算到真实客户端。
- 同站点的 `http → https` 重定向继续走回环；跨域名重定向按目标真实地址访问。

### 2.2 自定义目标：公网拨测

单站 `targetUrl` 非空时完全按该 URL 访问（正常 DNS/出口），用于验证 DNS、防火墙、
公网入口与证书链；`path` 会追加到目标路径后。

### 2.3 结果判定

- 传输失败 → `error`，`errorType` 分类：`tls|dns|connection_refused|timeout|network|request`。
- 状态码不在期望集合 → `offline`，`errorType=status_code`。
- 期望/排除文本不匹配 → `offline`，`errorType=content`。
- 其余 → `online`。
- `certDays` 取自实际 TLS 握手证书，未取到为 `-1`。
- 内容断言失败（含返回 200 的错误页）与请求构造失败不属于「告警状态码」范畴，
  只要开启告警就直接计入失败，避免断言形同虚设。

## 3. 数据模型

| 表 | 作用 |
|---|---|
| `site_check_configs` | 每站一行；缺失行按默认口径解释，不要求先建行 |
| `site_check_states` | 连续失败数、是否已通知、上次通知时间、证书提醒档位；重启不重复告警 |
| `site_check_samples` | 每次探测一行；保留 30 天，每小时清理，供可用率/延迟走势 |

`sites` 表仍保留最近一次结果摘要（`check_status/code/latency_ms/cert_days/error_type/error/checked_at`），
列表接口优先用内存缓存，进程重启后回退到摘要，不会整页「检测中」。

## 4. 调度与落库

- 调度循环每 15s 检查一次「到期」站点；单站按自己的间隔判断，启动时强制全量一轮。
- 一轮探测用信号量限制并发；探测结果先收集，再在**单个 SQLite 事务**里写：
  - `sites` 摘要（`UpdateColumns`，不刷 `updated_at`）；
  - `site_check_samples`；
  - `site_check_states`（upsert）。
- 事务提交成功后才发布事件与 WS，避免「告警了但状态没落库」导致重启重复告警。
- 手动测试只更新摘要与样本，不推进失败计数，避免吞掉待确认的故障。

## 5. 告警状态机

```
online/失败不在告警策略内 → 连续失败清零，已通知的故障保留到真正 online
失败且在告警策略内     → failures++；达到阈值且未通知 → down
故障持续且已通知       → 不再重复通知，直到真正恢复
online                 → 若有已通知故障且开启恢复通知 → up；全部清零
站点停用 / 维护中        → 不累计、不通知，但保留已通知标记（恢复监控后不重复告警）
```

应用是否停用不参与告警判断：停用只是面板状态标记（「一切安好」按容器是否全部停止写入），
网站掉线/恢复仍严格按状态变化通知。

- `down` 事件载荷：`domain/code/error/errorType/failureCount`。
- `up` 事件载荷：`domain/code/notifyRecovery=true`；内置通知订阅后发 info 站内信。
- `cert_expiring` 事件：`domain/daysLeft/bucket`；跨档才发。
- 通知服务对证书/备份等事件保留 5 分钟标题去重；站点 down/up 由状态机保证每次状态变化只发一次，不再额外去重（否则「异常→恢复→再异常」的真实抖动会被吞掉）。
- 保存单站配置不清空告警状态：只改探测间隔/路径等不应让已通知的故障再发一次。

## 6. API

| 方法 | 路径 | 作用 |
|---|---|---|
| GET/PUT | `/api/sites/check-settings` | 全局开关/并发/间隔 |
| GET/PUT | `/api/sites/:id/check` | 单站配置 + 实际生效口径 + 告警状态 |
| POST | `/api/sites/:id/check/test` | 用未保存配置试跑，不落库 |
| POST | `/api/sites/:id/check/now` | 按已保存配置立即探测并落库，不告警 |
| GET | `/api/sites/:id/checks?hours=24` | 历史样本（1–720h） |

`GET /api/sites` 每行额外下发 `checkEnabled/checkIntervalSec`，`check` 内含
`certDaysLeft/errorType`；自定义 Header 只出现在单站配置接口，不进列表/MCP。

## 7. UI

- **全部网站 → 探测**：状态本地化、错误 tooltip、延迟与证书天数；点击打开单站弹窗。
- **单站弹窗**：配置（间隔/超时/方法/路径/目标/断言/Header/告警）+ 测试/立即检测 +
  历史（24h/7d/30d 可用率、平均延迟、延迟走势）。
- **设置 → 站点探测**：全局开关/并发/默认间隔。
- **仪表盘 / 应用站点列表**：同样本地化状态、错误 tooltip 与证书天数；停用/维护站显示对应状态。
- **WS**：每轮探测后广播 `sitecheck` 主题，全部网站页实时合并，无需轮询。

## 8. 不做（与 nginx-ui 的差异）

- gRPC/grpcs、客户端证书、自定义 DNS/源 IP、插件探针（站点是 nginx vhost，不是服务探针）。
- favicon/title、ClickURL、多节点同步、external_notify 记录（通知复用现有站内信/邮件/webhook 插件）。
- 外部探针节点：当前只由面板所在节点探测；需要公网视角时用单站 `targetUrl`。

## 9. 测试

- 探测判定：状态码、内容断言、错误分类。
- 告警：阈值、恢复、非告警失败不清除已通知状态、持续异常不重复通知、手动探测不改状态。
- 配置：JSON 列往返（expectedStatus/headers/alertStatusCodes）、非法值拒绝。
- 目标构造：HTTPS 回环保留域名（SNI）、自定义目标走公网。