# ZJPanel 插件开发与部署

内置插件编译进面板，直接调用 Go SDK；外部插件以源码分发，每个运行实例由同一个 `zjpanel` 可执行文件启动独立的 `plugin-worker` 进程。外部代码在子进程中由 Yaegi 解释，宿主通过 RPC 提供获批的能力。两者共享 SDK 接口，不共享系统权限或 Go 依赖环境。

## 1. 从零运行一个插件

在空的工作目录里，用与目标面板同版本的 `zjpanel` 执行：

```sh
zjpanel plugin create my-plugin
zjpanel plugin validate my-plugin
zjpanel plugin test my-plugin
zjpanel plugin dev my-plugin
```

最后一条命令在 `127.0.0.1:9317` 启动开发预览。使用终端输出的完整地址（含随机路径），修改源码后刷新**外层页面**即可重载。Ctrl+C 退出，再执行 `zjpanel plugin build my-plugin my-plugin.zip`。`create`、`build`、`keygen` 不会覆盖已有目录、ZIP 或密钥文件（每次发版请使用带版本号的新 ZIP 文件名）；`catalog` 会在已有索引上按插件 ID 增量合并并原子替换索引文件。

- `validate` 在临时数据库中实际启动插件，检查清单、导入、构造函数、元数据、初始化和注册项。`test` 还执行停用、重新启用和卸载。**两者都会执行代码**；只对自己信任的源码使用。它们不是 `go test`，不执行 `_test.go`。
- `dev` 使用临时目录和独立数据库，不读取生产面板的主机、配置或凭据。每次成功重载都使用新环境。没有生产面板的其他插件、定时调度或主机选择器；有依赖的插件应在有对应依赖的测试面板联调。
- `build` 只做静态检查，打包根目录的 `plugin.yaml`、非测试 Go 文件和 `dist/` 下的非隐藏前端产物。不要把密钥、开发配置或非发布资源放进 `dist/`。

### 可直接使用的示例

下面三个文件可以替换脚手架生成的同名文件。仓库的 `TestExternalPluginFromGuide` 直接提取这些代码块，打包、授权、启用，验证页面、HTTP 和 MCP，再停用、重新启用和卸载。

```yaml
# plugin.yaml
id: my-plugin
name: 我的插件
version: 0.1.0
apiVersion: 1
permissions: [ui, http.route, mcp.register]
menu:
  - title: 我的页面
    path: /
i18n:
  en-US:
    name: My Plugin
    menu:
      "/": My Page
```

```go
// main.go
package main

import (
    "net/http"
    sdk "zjpanel/backend/sdk/plugin"
)

type P struct{}

func New() sdk.Plugin { return &P{} }
func (p *P) Meta() sdk.Meta { return sdk.Meta{ID: "my-plugin", Version: "0.1.0"} }
func (p *P) OnInit(ctx sdk.Context) error {
    ctx.RegisterRoute("GET", "/hello", func(w http.ResponseWriter, r *http.Request) {
        w.Write([]byte("hello " + r.URL.Query().Get("name")))
    })
    ctx.RegisterMCPToolWithOptions("hello", "打个招呼",
        map[string]any{"type": "object", "properties": map[string]any{
            "name": map[string]any{"type": "string"}}},
        sdk.MCPToolOptions{Category: "demo", Mutating: false},
        func(args map[string]any) (string, error) {
            name, _ := args["name"].(string)
            return "hello " + name, nil
        })
    return nil
}
func (p *P) OnShutdown() {}
```

```html
<!doctype html>
<!-- dist/index.html -->
<main class="zjp-card" id="output"></main>
<script>
ZJP.ready.then(async () => {
  const output = document.getElementById('output')
  try { output.textContent = await ZJP.request('/hello?name=world') }
  catch (err) { output.textContent = err.message }
})
</script>
```

启用后打开「我的页面」，应显示 `hello world`。HTTP 路由挂载在 `/api/plugin/my-plugin/hello`；MCP 工具名为 `my-plugin_hello`，位于 `plugin:my-plugin` 组。工具名、参数名和路径是协议的一部分，不随界面语言翻译。

## 2. 安装、授权与生命周期

1. 在「插件」中选择 ZIP、GitHub 公开仓库（`owner/repo`、归档或 Release ZIP 直链）或已配置的签名目录。清单位于包根或 GitHub 归档的一层外目录。ZIP 最多 32 MiB、500 个条目，单文件最多 32 MiB，总解压量最多 64 MiB；禁止符号链接和重复路径。
2. 检查 ID、版本、依赖、权限、签名状态和 SHA-256 内容摘要。预览和安装不执行插件代码。安装后仍要在管理页**审核并授权**，再单独**启用**。MCP 的 `plugin_manage` 不能代替管理员授权。旧安装没有绑定摘要，也需要重新审核。
3. 授权绑定整个包的摘要。「权限与恢复」可在声明的能力内进一步限制主机、域名和事件。直接修改已安装文件不会改变正在运行的快照，重启时摘要不符将拒绝加载。请通过升级流程发布改动。撤销授权会停用插件并保留设置和数据；卸载删除安装目录、设置、版本快照和诊断记录，保留 `plugins-data/<id>/` 下的数据。
4. 在 `OnInit` 中声明路由、事件、cron、MCP、DNS 和证书部署目标。初始化或挂载失败时，宿主回收已注册的资源并调用 `OnShutdown`。清理函数必须能处理部分初始化。停用会移除菜单、回调和注册项，停止外部进程。启用会创建全新实例。
5. 内置定时任务和 Webhooks 手动停用后不再接受新任务，已排队但尚未启动的 Webhook 标为跳过。已经启动的命令继续运行；页面显示「等待任务结束」，结束前不能再次启用。这不是面板进程退出后的续跑保证。
6. 外部进程异常退出时，宿主先关闭整条依赖链的入口，再从叶子开始回收实例，保留每个插件的启用意愿。默认在 1、2、4 秒后重试，最多 3 次；短时间再次退出仍累计，稳定运行 1 分钟后重置。可在「权限与恢复」关闭自动重启。重试耗尽后手动启用；上游恢复后，依赖版本全部满足且仍希望启用的下游自动恢复。不会重放失败调用。手动停用、撤销、卸载、面板关闭都会取消待执行的重试。
7. 「运行诊断」展示启动时间、进程 RSS、累计 CPU 时间和最近 100 条内存日志。每个外部回调分别统计调用、失败、连续失败、耗时、最近成功和失败时间、失败类别；同一入口恢复成功才清除其异常状态。进程存活不等于业务正常。每个插件持久保留最近 100 条结构化状态变化，不记录调用参数或返回体。不要在 `Logf`、错误消息或诊断输出中写入凭据。

## 3. 清单、设置与升级

外部插件的元数据以清单为准；`New` 必须是 `func New() sdk.Plugin`，`Meta()` 的 `ID` 和 `Version` 必须与清单完全一致。ID 使用 2–64 个小写英文字母、数字、`_` 或 `-`，首字符为字母或数字；不能用 `core`、`builtin` 或内置插件的 ID。`apiVersion` 当前为 `1`，省略时按 `1` 处理。版本使用语义版本号。

可选清单字段示例（添加到 `plugin.yaml`，依赖和版本按实际情况修改）：

```yaml
icon: "rocket"           # 可选：kebab-case 图标名，显示在插件卡片（未填时取 menu.icon）
repository: "owner/repo" # 可选：GitHub 仓库，用于检查 Release 更新
compatibility:
  panel: ">=1.0.0 <2.0.0"
dependencies:
  another-plugin: ">=1.2.0"
settings:
  - {key: title, title: 标题, type: text, default: 示例}
  - {key: enabled, title: 启用, type: switch, default: "true"}
  - {key: mode, title: 模式, type: select, options: [simple, full]}
  - {key: credential, title: 凭据, type: password}
renameSettings:
  credential: oldCredential
```

- 版本约束支持精确版本、`=`、`<`、`<=`、`>`、`>=`、`*`，多个条件用空格连接，必须全部满足。开发构建的版本如果不是语义版本号，不会通过有限范围检查。依赖指其他正在运行的插件，不是 Go 模块；不会自动下载。面板启动时按依赖顺序加载，不能停用仍被运行实例依赖的插件。
- 设置类型为 `text`、`textarea`、`switch`、`select`、`password`。值都是字符串。默认值供面板表单展示，代码首次 `SettingGet` 时应处理值尚未保存的情况。密码不能声明非空默认值；管理 API 返回 `********`，原样提交保留原值，提交空串清除。类型和加密标记与值分开存储，普通文本可使用 `v2:` 前缀。旧设置在读取或生成升级快照时迁移。
- 停用时保存设置不会启动插件。运行时保存会让新实例先用候选值初始化；失败则不提交新设置，并尝试用旧设置恢复运行。内置任务仍忙时，保存会明确报错而不是中断命令。
- 使用同一 ID、更高版本的 ZIP、GitHub 包或目录条目升级。**授权并升级**同时批准这个新摘要。运行中先用候选版本初始化和挂载，失败时恢复旧目录、配置和实例；中断后按数据库已提交的摘要恢复目录。
- 卡片支持声明 `icon`（与菜单 `menu.icon` 同一图标池，如 `rocket`、`cloud`、`database`、`global` 等，未声明时回落到首个菜单图标或默认图标）。描述超过三行会收起，可点击「展开全文」查看。
- **检查更新与卡片更新**：插件页点击「检查更新」会从签名目录（`ZJPANEL_PLUGIN_CATALOG_URL`）和已记录的 GitHub 来源（安装时的仓库/Release 地址，或清单 `repository`）查询更高版本。发现新版本后卡片上会出现「更新」按钮，点击后进入与手动升级相同的审核弹窗，确认摘要与权限后升级；新增权限会在弹窗顶部单独标黄提醒。
- **插件自动更新**：默认开启，可在「设置 → 常规 → 插件更新」关闭。后台启动 2 分钟后及每 6 小时检查一次（同时受 `plugin.auto_update` 开关控制）。自动更新只处理**已授权、无包损坏、未排空且权限未增加**的外部插件；任何新增权限的版本都会跳过并写入该插件日志，留给管理员在插件页手动审核。内置插件随面板版本升级，不参与插件自动更新。
- **停用升级不执行代码**。页面显示「待首次启用验证」。首次初始化或挂载失败会还原原包和升级前的完整设置，保持停用；依赖尚未就绪或尚未授权不触发回退。连续升级未验证的包不会覆盖最初恢复点。升级后、首次启用前编辑的设置属于候选版本。
- 在「版本历史」查看每次切换前的版本、摘要、权限、来源、时间和验证状态。管理员确认目标包后可按快照回退，运行中的实例会重新验证，停用时仍不启动。回退不会放宽当前资源范围，也不会覆盖自动恢复偏好。历史文件按摘要复用，保存在 `plugins/.history-<id>/`；设置快照保存在数据库中，密码保持加密。备份时请同时保留数据库、密钥和插件目录。
- `renameSettings` 的方向是**新键 → 旧键**，只在升级时迁移。密码按新键重新加密，拒绝把已加密字段降级为明文或覆盖已有目标值。此事务不回滚私有文件、远程系统或已完成的外部操作，不要在初始化时执行不可逆操作。

## 4. 外部插件的能力边界

`SettingGet`、`SettingSet` 只访问本插件的设置，`Logf` 记录日志。其余能力必须在 `permissions` 中声明。宿主逐次检查 RPC；只在代码中自行填写 `Meta().Permissions` 不能获得权限。

| 权限 | 能力及限制 |
| --- | --- |
| `ui` | 菜单、沙箱页面和 `SetMenuBadge`。角标可在初始化时预置，`<=0` 清除，停用后重置。 |
| `http.route` | `RegisterRoute`，访问需面板登录态。不会转发面板 Cookie 和 Authorization。 |
| `http.public` | `RegisterPublicRoute`，前缀 `/api/pub/plugin/<id>/`，不要求登录，回调鉴权由插件负责。 |
| `events` / `cron` | `SubscribeEvent` 接收订阅的事件及内容；`RegisterCron` 使用标准五字段表达式或标准别名。 |
| `mcp.register` | `RegisterMCPToolWithOptions` 注册带显式风险声明的工具；第三方工具按可修改状态的操作处理。 |
| `mcp.inherit` | 继承公网 HTTPS MCP 服务，不接受自定义代理或私网放行。 |
| `cert.dns` / `cert.deploy` | 提供 DNS 挑战服务或证书部署目标。一次申请的多个域名共用同一 DNS 实例；`CleanUp` 只清理单条记录，结束时宿主释放实例。提供商可能收到 DNS 凭据，部署目标会收到证书和私钥。 |
| `notify.send` | `Notify` 发送面板通知；外部插件须在 `notifyTypes` 声明可能发出的类型（见下文）。 |
| `fs.private` | `ctx.ReadFile(name)` / `ctx.WriteFile(name, data)`，只接受私有目录内的相对路径。 |
| `network.http` | `ctx.Fetch(method, url, headers, body)`，只允许公网 HTTPS，不跟随重定向。 |
| `host.select` | 页面请求用户选择主机，只返回被选中的 `id` 和 `name`，不包含命令执行权限。 |
| `host.exec` | 以保存的远程主机账户执行命令，单次最多 15 秒。与主机选择器共用管理员配置的主机范围，用户在选择器中的一次选择不等同于执行授权。 |

### 通知类型声明

插件只负责发出「某件事发生了」，不配置任何渠道。面板统一负责渠道配置与投递：站内信始终记录；邮件、企业微信群机器人、钉钉群机器人、飞书群机器人和自定义 Webhook（支持多个平行目标）按「渠道 × 类型」订阅外发。管理员在「通知设置」中配置渠道并决定订阅，插件不需要也不应该保存 SMTP 或机器人地址。

外部插件在 `plugin.yaml`（内置插件在 `Meta()`）中声明可能发出的通知类型，并同时申请 `notify.send` 权限：

```yaml
permissions: [notify.send]
notifyTypes:
  - key: job_failed
    title: Webhook 执行失败
    description: Webhook 触发后任务失败或超时时通知
    level: error        # info | warn | error，默认 info
    default: true       # 管理员未设置时是否默认启用外发渠道
```

- `key` 只能使用小写字母、数字、下划线和短横线；运行时插件调用 `ctx.Notify` 可只传声明 key（宿主自动加 `<插件ID>.` 前缀，如 `webhooks.job_failed`），也可直接传完整类型名。内置插件沿用面板核心类型（如 `cron.failed`）时可直接使用核心类型名。
- `default` 决定管理员未显式设置时是否向邮件/企业微信/钉钉/飞书/自定义 Webhook 投递；站内信始终记录。管理员显式开启或关闭后，其选择优先于声明默认值，并会在插件升级后保留。
- 声明在安装/授权时即可查看，不需要先运行插件；类型标题与描述可通过清单 `i18n` 覆盖（`notifyTypes.<key>.title` / `.description`）。
- 未声明的类型仍可发送以兼容旧插件，但外发渠道默认关闭，设置页会以「历史类型」补充展示。

`OnInit` 主要用于注册、读取配置和准备内存状态。外部插件写文件、网络请求、通知和主机执行只能在运行期回调中发起。HTTP 请求体、私有文件读写和受控 HTTP 数据上限为 2 MiB；外部插件的 API 响应只以文本或 JSON 返回，不透传任意响应头、Cookie 或重定向。

### 资源范围

「权限与恢复」中，不额外限制表示沿用原能力边界（旧授权默认值）；选择「仅允许下列资源」但列表为空表示全部禁止。主机按 ID 检查，事件按完整主题匹配，HTTPS 域名不填协议、端口和路径，不支持通配符，不自动包含子域名。域名范围同时约束 `ctx.Fetch` 和继承 MCP 的实际请求（包括 SSE 消息端点）。不在范围内的事件不会订阅，声明未获准域名的继承 MCP 会导致初始化失败。

改变范围会重载运行中的插件，旧页面和注册项失效；重载失败仍保留新限制，需修正配置后重新启用。只改恢复开关不重载。范围随升级和回退保留。主机命令仍具有该远程账户的权限，域名范围只约束宿主提供的网络接口，不限制远程主机自身的网络。

### 源码与资源限制

- 根目录可放多个 `package main` 文件，合并后求值；不要使用冲突的导入别名、点导入、匿名导入、`init`、`main` 或 `go` 语句。格式化合并后的源码不超过 2 MiB。不读取本地 Go 源码、`internal` 包或任意第三方依赖。
- 可导入 SDK，以及 `strings`、`strconv`、`bytes`、`errors`、`math`、`sort`、`encoding/hex`、`encoding/base64`、`net/url`、`regexp` 等。`fmt`、`net/http`、`io`、`time`、`context`、`encoding/json` 仅开放部分符号，精确列表见 [worker/loader.go](../backend/internal/plugin/worker/loader.go)。不能使用宿主的 `DataDir`、`HostPath` 或 `http.Client` 直接访问系统。
- 每个 worker 串行处理入口，排队超时 5 秒，单次调用超时 30 秒；`GOMAXPROCS=1`，Go 内存软目标 96 MiB，父进程采样 RSS 超过 192 MiB 时终止。超时、崩溃或超限不会回退到面板进程内执行。
- Linux amd64/arm64 还启用 `no_new_privs`、所有线程的 seccomp 系统调用白名单和 256 MiB 数据段上限；内核策略无法安装时拒绝启动。Windows 用 Job Object 限制单进程和 256 MiB 提交内存，并在父进程退出时清理。Windows Job Object **不是** Linux 文件和网络系统调用过滤器；其他平台也不能假定有相同内核隔离。进程限制不能替代来源审核。

## 5. 页面 SDK 与国际化

外部页面使用 `dist/index.html`，子路径默认回退到它，也可提供 `dist/details.html` 等独立 HTML。页面在不带 `allow-same-origin` 的 iframe 中运行，宿主注入 `window.ZJP`。使用内联脚本、样式及 data URI 图片和字体；不要加载 CDN、单独的 JS/CSS 文件或直接请求面板 API。用 `textContent` 渲染不可信的 API 数据。

- `await ZJP.ready` 返回 `{locale, path}`。同一插件的多个菜单使用不同的 `path`，如 `/` 和 `/details?tab=api`。`ZJP.navigate('/details')` 在本插件内导航。
- `ZJP.request('/hello', 'GET')`、`ZJP.request('/save', 'POST', body)` 走本实例的私有 API，支持 `GET/POST/PUT/PATCH/DELETE`。旧页面不能用原来的桥接端口调用重启后的新实例。路径以 `/` 开头，不允许 `..` 路径段，查询参数可单独编码。
- `ZJP.message(text)`、`await ZJP.confirm(text)`、`await ZJP.selectHost()`、`await ZJP.selectFile()` 分别显示消息、询问确认、请求用户选择主机和本地文件。文件不自动上传。
- `ZJP.t({'zh-CN': {ok: '确定'}, 'en-US': {ok: 'OK'}}, 'ok')` 按当前语言取词；`ZJP.date(value)` 格式化日期。`ZJP.on('theme.changed', fn)` 返回取消监听函数。`html[data-theme]`、`--zjp-primary`、`--zjp-bg`、`--zjp-fg`、`--zjp-border`、`.zjp-card`、`button.primary` 及表格和表单基础样式随主题更新。
- 清单 `i18n` 按语言覆盖 `name`、`description`、`mcpToolsSummary`，菜单按路径、设置按键覆盖。API 用 `ctx.Locale(r)` 获取请求语言。

**内置插件**仍使用同源页面，可引用 `/plugin-shared/zjp-i18n.js` 和 `ZJPI18n`。参考 [cloudflare](../backend/plugins/cloudflare/)（继承 MCP、事件与设置）、[browser](../backend/plugins/browser/)（编译期依赖）、[cronjobs](../backend/plugins/cronjobs/) 和 [webhooks](../backend/plugins/webhooks/)（任务排空）。这些实现不是可直接打包的外部插件。

## 6. 自托管签名目录

无需公共市场即可通过 ZIP 安装。若需统一分发，在可信的离线发布环境中生成 Ed25519 密钥并构建：

```sh
zjpanel plugin keygen signing.key
zjpanel plugin build my-plugin my-plugin-0.1.0.zip signing.key
zjpanel plugin catalog signing.key index.json my-plugin-0.1.0.zip
```

把 `signing.key` 保存在发布环境，**不要**放入插件、目录服务或面板。只分发 `index.json` 和同级 ZIP。目录每个 ID 只有一个最新版本。**单独发版**某个插件时，只需构建它自己的新版本 ZIP 并再次执行 `zjpanel plugin catalog signing.key index.json my-plugin-0.2.0.zip`：命令会先验证已有索引的签名（必须用同一把 `signing.key`，换钥会被拒绝），再只替换或追加该插件 ID 的条目，目录中其它插件保持不变，最后用临时文件原子替换 `index.json`。发布新版本时把新 ZIP 和更新后的 `index.json` 一起上传即可。为面板配置以下环境变量并重启：

| 变量 | 值 |
| --- | --- |
| `ZJPANEL_PLUGIN_CATALOG_KEY` | `keygen` 输出的 Base64 公钥。单独验证带 `plugin.sig` 的 ZIP 也需要它。 |
| `ZJPANEL_PLUGIN_CATALOG_URL` | 公网 HTTPS 索引地址，或面板进程可读的索引绝对路径，如 `/catalog/index.json`。Docker 离线部署时将整个目录只读挂载。 |

面板先验签索引，再校验 ZIP 的 SHA-256、ID 和版本；包内有 `plugin.sig` 时还会验证解包后的内容摘要。内容摘要不包含签名文件本身，不等同于 ZIP 字节摘要。未签名 ZIP 可以手动审核安装，签名无效的包不能按未签名包降级接受。目录验签不替代手动安装时的授权，也不会自动安装新插件；自动更新只会升级管理员**已经授权过**且未新增权限的外部插件。项目不默认连接公共目录。
