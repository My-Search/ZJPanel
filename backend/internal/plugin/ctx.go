package plugin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/robfig/cron/v3"
	"golang.org/x/crypto/ssh"

	"zjpanel/backend/internal/cert/dns"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/inheritedmcp"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/notify"
	"zjpanel/backend/internal/panelself"
	"zjpanel/backend/internal/terminal"
	sdk "zjpanel/backend/sdk/plugin"
)

// ---- Context 实现（传给插件的运行时上下文）----

type ctxImpl struct {
	mgr             *Manager
	id              string
	rt              *runtime
	settingsMu      sync.Mutex
	pending         settingValues
	replaceSettings bool
}

func (c *ctxImpl) Logf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if c.rt != nil {
		c.rt.logs.add(msg)
	}
	slog.Info("[plugin:" + c.id + "] " + msg)
}

func (c *ctxImpl) DataDir() string {
	d := filepath.Join(c.mgr.cfg.DataDir, "plugins-data", c.id)
	_ = os.MkdirAll(d, 0o755)
	return d
}

// Locale 让插件 HTTP 处理器拿到与主面板一致的协商语言。
func (c *ctxImpl) Locale(r *http.Request) string {
	if r == nil {
		return string(i18n.Fallback)
	}
	explicit := r.Header.Get("X-ZJPanel-Locale")
	if explicit == "" {
		explicit = r.URL.Query().Get("locale")
	}
	return string(i18n.Negotiate(explicit, r.Header.Get("Accept-Language")))
}

func (c *ctxImpl) RegisterRoute(method, path string, h http.HandlerFunc) {
	if method == "" {
		method = "*"
	}
	c.rt.declare(func() error {
		c.rt.routes = append(c.rt.routes, routeEntry{Method: method, Path: path, Handler: h})
		return nil
	})
	c.Logf("注册路由 %s %s", method, path)
}

// RegisterPublicRoute 免鉴权公开路由：由 HTTP 层经 DispatchPublicRoute 派发，安全性由插件自校验。
func (c *ctxImpl) RegisterPublicRoute(method, path string, h http.HandlerFunc) {
	if method == "" {
		method = "*"
	}
	c.rt.declare(func() error {
		c.rt.publicRoutes = append(c.rt.publicRoutes, routeEntry{Method: method, Path: path, Handler: h})
		return nil
	})
	c.Logf("注册公开路由 %s %s", method, path)
}

func (c *ctxImpl) RegisterCron(spec string, fn func()) {
	c.rt.declare(func() error {
		if _, err := cron.ParseStandard(spec); err != nil {
			return err
		}
		id := c.mgr.addCron(spec, func() {
			if c.rt.active.Load() {
				fn()
			}
		})
		c.rt.remove = append(c.rt.remove, func() { c.mgr.rmCron(id) })
		return nil
	})
	c.Logf("注册定时任务 %s", spec)
}

func (c *ctxImpl) RegisterMCPTool(name, description string, inputSchema map[string]any, handler func(args map[string]any) (string, error)) {
	// 旧接口无法声明风险：默认按处置类处理，避免未知插件工具在观察模式绕过。
	c.RegisterMCPToolWithOptions(name, description, inputSchema, sdk.MCPToolOptions{Mutating: true}, handler)
}

func (c *ctxImpl) RegisterMCPToolWithOptions(name, description string, inputSchema map[string]any, opts sdk.MCPToolOptions, handler func(args map[string]any) (string, error)) {
	// 工具名统一为 <插件ID>_<工具名>；插件内部习惯重复写前缀（如 cronjobs 插件里
	// 叫 cronjobs_list），这里吃掉重复段，避免出现 cronjobs_cronjobs_list。
	full := c.id + "_" + strings.TrimPrefix(name, c.id+"_")
	actions := map[string]mcp.ActionSpec{}
	for k, v := range opts.Actions {
		actions[k] = mcp.ActionSpec{
			Mutating: v.Mutating, Destructive: v.Destructive, LongRunning: v.LongRunning, Scope: v.Scope, Desc: v.Desc,
		}
	}
	// 插件工具统一归入 plugin:<插件ID> 收纳组：启用即注册组、停用即随
	// UnregisterByOwner 整体消失。组只是 tools/list 的可见性边界，不改变调用权限。
	// 组说明只取 MCPToolsSummary：插件 Description 描述的是含前端页的完整能力，
	// 直接复用会让模型以为有对应工具可调（实际只注册了其中一部分）。
	group, groupLabel, groupSummary := "plugin:"+c.id, c.id, ""
	if c.rt != nil {
		if c.rt.p != nil {
			meta := c.rt.p.Meta()
			if meta.Name != "" {
				groupLabel = meta.Name
			}
			groupSummary = meta.MCPToolsSummary
		}
		if c.rt.manifest != nil {
			if c.rt.manifest.Name != "" {
				groupLabel = c.rt.manifest.Name
			}
			if groupSummary == "" {
				groupSummary = c.rt.manifest.MCPToolsSummary
			}
		}
	}
	c.rt.declare(func() error {
		if err := c.mgr.mcp.Register(&mcp.Tool{
			Name: full, Description: description, InputSchema: inputSchema, Owner: c.id,
			Handler: func(args map[string]any) (string, error) {
				if !c.rt.active.Load() {
					return "", errors.New("plugin stopped")
				}
				return handler(args)
			},
			Mutating: opts.Mutating, Category: opts.Category, Actions: actions,
			Group: group, GroupLabel: groupLabel, GroupSummary: groupSummary,
		}); err != nil {
			return err
		}
		if trimmed := strings.TrimPrefix(name, c.id+"_"); trimmed != name {
			c.mgr.mcp.RegisterAlias(c.id+"_"+name, mcp.AliasSpec{Target: full})
		}
		return nil
	})
	c.Logf("注册 MCP 工具 %s", full)
}

// RegisterMCPToolAlias 声明旧工具名兼容入口（详见 sdk.Context 同名方法注释）。
func (c *ctxImpl) RegisterMCPToolAlias(oldName, newName string, defaults map[string]any) {
	if oldName == "" || newName == "" {
		return
	}
	c.rt.declare(func() error {
		target := c.mgr.mcp.Get(newName)
		if target == nil || target.Owner != c.id {
			return fmt.Errorf("MCP alias: %s", newName)
		}
		if existing := c.mgr.mcp.Get(oldName); existing != nil && existing != target {
			return fmt.Errorf("MCP alias: %s", oldName)
		}
		c.mgr.mcp.RegisterAlias(oldName, mcp.AliasSpec{Target: newName, Defaults: defaults})
		return nil
	})
	c.Logf("注册 MCP 工具别名 %s → %s", oldName, newName)
}

// RegisterInheritedMCP 声明由插件继承的远程 MCP Server（详见 sdk.Context 同名方法注释）。
// 凭据只进入运行时内存；工具在插件启用后自动拉取并归入 plugin:<插件ID> 收纳组。
func (c *ctxImpl) RegisterInheritedMCP(def sdk.InheritedMCP) error {
	if c.rt == nil || c.rt.imcp == nil {
		return fmt.Errorf("继承 MCP 运行时未就绪")
	}
	var checkURL func(*url.URL) error
	if c.rt.bundle != nil {
		checkURL = func(u *url.URL) error {
			if !c.rt.active.Load() {
				return errors.New("plugin stopped")
			}
			return c.rt.scope.checkURL(u)
		}
		u, err := url.Parse(def.URL)
		if err != nil || c.rt.scope.checkURL(u) != nil {
			return errors.New("permissions: MCP domain")
		}
	}
	return c.rt.imcp.Add(inheritedmcp.Def{
		CheckURL:      checkURL,
		ID:            def.ID,
		Name:          def.Name,
		Transport:     def.Transport,
		URL:           def.URL,
		AuthMode:      def.AuthMode,
		Token:         def.Token,
		AuthHeader:    def.AuthHeader,
		Headers:       def.Headers,
		TimeoutSec:    def.TimeoutSec,
		Proxy:         def.Proxy,
		AllowPrivate:  def.AllowPrivate,
		ReadOnlyTools: def.ReadOnlyTools,
		MaxTools:      def.MaxTools,
	})
}

// Notify 发送统一通知（Source 记为插件 ID；服务未注入时为空操作）。
func (c *ctxImpl) Notify(nType, level, title, body string) {
	if c.mgr.notify == nil {
		return
	}
	c.mgr.notify.Send(c.id, notify.Input{Type: nType, Level: level, Title: title, Body: body})
}

// SSHExec 在主机页中的主机执行命令（非交互 exec 通道）。
// 选路与终端/文件管理一致：目标主机 Agent 在线且支持 exec 时优先走 Agent 通道
// （不依赖 SSH 凭据，改密码/换密钥不影响），否则回退 SSH 已保存的凭证。
// 命令用登录 shell 包裹（bash 优先，缺失回退 sh），保证 PATH 与手动开终端一致；
// 超时即中断远端命令并回收部分输出（Agent 通道会回收整棵进程树）。
func (c *ctxImpl) SSHExec(hostID uint, command string, timeoutSec int) (string, int, error) {
	if !c.allowHost(hostID) {
		return "", -1, errors.New("permissions: host")
	}
	if timeoutSec <= 0 {
		timeoutSec = 3600
	}
	if host, ok := c.agentTarget(hostID); ok {
		var buf bytes.Buffer
		code, err := c.agentExecRun(context.Background(), host, command, timeoutSec, func(b []byte) { _, _ = buf.Write(b) })
		return buf.String(), code, err
	}
	client, err := terminal.DialHostByID(c.mgr.db, c.mgr.box, hostID)
	if err != nil {
		return "", -1, err
	}
	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return "", -1, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	wrapped := loginShellWrap(command)
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := sess.CombinedOutput(wrapped)
		done <- result{out: out, err: err}
	}()
	select {
	case r := <-done:
		_ = sess.Close()
		_ = client.Close()
		if r.err == nil {
			return string(r.out), 0, nil
		}
		var ee *ssh.ExitError
		if errors.As(r.err, &ee) {
			return string(r.out), ee.ExitStatus(), r.err
		}
		return string(r.out), -1, r.err
	case <-time.After(time.Duration(timeoutSec) * time.Second):
		_ = sess.Close()
		_ = client.Close() // 断开底层连接，解除输出读取阻塞
		timeoutErr := fmt.Errorf("%w（>%ds）", sdk.ErrExecTimeout, timeoutSec)
		select {
		case r := <-done:
			return string(r.out), -1, timeoutErr
		case <-time.After(5 * time.Second):
			return "", -1, timeoutErr
		}
	}
}

// loginShellWrap 用登录 shell 包裹命令（bash 优先，缺失回退 sh），保证 PATH 与手动开终端一致。
func loginShellWrap(command string) string {
	q := posixQuote(command)
	return "if command -v bash >/dev/null 2>&1; then exec bash -lc " + q + "; else exec sh -lc " + q + "; fi"
}

// posixQuote 用单引号把参数包成 shell 的一个整体（参数里的单引号按 shell 规则转义）。
func posixQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// remoteExecGraceSec 停止远端执行时留给脚本收尾的时间（秒）：
// 先 SIGTERM 让脚本的 trap（清锁、停容器等）跑完，超时再 SIGKILL。
const remoteExecGraceSec = 6

// remoteExecPidFile 为一次远端执行生成唯一的 pid 文件路径。
func remoteExecPidFile() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("/tmp/zjpanel-exec-%d.pid", os.Getpid())
	}
	return "/tmp/zjpanel-exec-" + hex.EncodeToString(b) + ".pid"
}

// wrapRemoteExec 把命令包成可寻址的远端执行单元：先把自己的 pid 写进 pidfile，
// 再以登录 shell 执行（环境与手动开终端一致），结束后清掉 pidfile。
//
// 为什么要 pid 文件：SSH 会话断开并不会可靠地终止远端命令（无 PTY 时尤其明显），
// 只断连接会让部署继续在服务器上跑、互斥锁一直不释放。pid 文件是取消时找回整棵进程树的唯一线索。
// 写文件失败不影响命令本身（只是停止能力退化为只杀首进程）。
func wrapRemoteExec(command, pidfile string) string {
	const body = `printf '%s\n' "$$" > "$ZJ_EXEC_PID" 2>/dev/null || :
if command -v bash >/dev/null 2>&1; then bash -lc "$ZJ_EXEC_CMD"; else sh -lc "$ZJ_EXEC_CMD"; fi
rc=$?
rm -f "$ZJ_EXEC_PID" 2>/dev/null || :
exit "$rc"`
	return "env ZJ_EXEC_CMD=" + posixQuote(command) + " ZJ_EXEC_PID=" + posixQuote(pidfile) + " sh -c " + posixQuote(body)
}

// killRemoteExec 生成回收脚本：从 pidfile 取根 pid，按 ps 的 pid/ppid 关系收集全部后代
// （不依赖进程组归属，包装层没有 setsid 也能用），先 TERM、最多等 graceSec 秒，
// 仍有存活就 KILL，最后删掉 pidfile。
func killRemoteExec(pidfile string, graceSec int) string {
	q := posixQuote(pidfile)
	return `p=$(cat ` + q + ` 2>/dev/null) || :
case "$p" in ''|*[!0-9]*) exit 0;; esac
tree=$(ps -eo pid=,ppid= 2>/dev/null || ps ax -o pid=,ppid= 2>/dev/null || ps -o pid=,ppid= 2>/dev/null) || tree=
all="$p"
if [ -n "$tree" ]; then
  kids=$(printf '%s\n' "$tree" | awk -v root="$p" '$1 ~ /^[0-9]+$/ && $2 ~ /^[0-9]+$/ { k[$2] = k[$2] " " $1 } END { n = 1; q[1] = root; while (i < n) { i++; c = split(k[q[i]], a, " "); for (j = 1; j <= c; j++) { if (a[j] == "") continue; n++; q[n] = a[j]; print a[j] } } }')
  [ -n "$kids" ] && all="$p $kids"
fi
kill -TERM $all 2>/dev/null || :
i=0
while [ "$i" -lt ` + strconv.Itoa(graceSec) + ` ]; do
  alive=0
  for x in $all; do kill -0 "$x" 2>/dev/null && alive=1; done
  [ "$alive" -eq 0 ] && break
  sleep 1
  i=$((i + 1))
done
kill -KILL $all 2>/dev/null || :
sleep 1
rm -f ` + q + ` 2>/dev/null || :
exit 0`
}

// terminateRemoteExec 在取消/超时时真正结束远端命令：用同一连接另开一条会话执行回收脚本，
// 先 TERM 再 KILL，并等它返回后才放行（调用方随后关闭原会话）。
// 连接已断等无法回收的情况退化为直接关闭会话；结果仍按「已停止」处理。
func (c *ctxImpl) terminateRemoteExec(client *ssh.Client, pidfile string) {
	sess, err := client.NewSession()
	if err != nil {
		c.Logf("远端命令回收失败（无法创建 SSH 会话）: %v", err)
		return
	}
	done := make(chan struct{})
	go func() {
		_ = sess.Run(killRemoteExec(pidfile, remoteExecGraceSec))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Duration(remoteExecGraceSec+4) * time.Second):
		c.Logf("远端命令回收超时（>%ds），强制关闭连接", remoteExecGraceSec+4)
	}
	_ = sess.Close()
}

// sinkWriter 把远端输出块交给回调（sink 内部加锁由调用方负责）。
type sinkWriter struct{ sink func([]byte) }

func (w sinkWriter) Write(p []byte) (int, error) {
	w.sink(p)
	return len(p), nil
}

// SSHExecStream 同 SSHExec，但输出边到边回调，供插件实时展示执行日志。
// 与 CombinedOutput 的“全部收齐再返回”不同，这里 Stdout/Stderr 直接接到 sink；
// timeoutSec<=0 表示不设超时；超时后关闭会话/连接，sink 可能仍收到少量迟到数据
// （调用方按 run 状态丢弃即可）。
func (c *ctxImpl) SSHExecStream(hostID uint, command string, timeoutSec int, sink func([]byte)) (int, error) {
	return c.SSHExecStreamCtx(context.Background(), hostID, command, timeoutSec, sink)
}

// SSHExecStreamCtx 同 SSHExecStream，但 ctx 取消时立即中断远端命令（面板「停止执行」）。
// 中断不再只是断开 SSH：先按 pid 文件把远端整棵进程树 TERM（留给脚本 trap 收尾），
// 6 秒内没退再 KILL，确认收尾后才关闭会话并返回包装 ErrExecStopped 的错误。
// 这样调用方（如 webhooks 的「打断」）不会被还在跑的旧部署撞锁。
func (c *ctxImpl) SSHExecStreamCtx(ctx context.Context, hostID uint, command string, timeoutSec int, sink func([]byte)) (int, error) {
	if !c.allowHost(hostID) {
		return -1, errors.New("permissions: host")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if host, ok := c.agentTarget(hostID); ok {
		return c.agentExecRun(ctx, host, command, timeoutSec, sink)
	}
	client, err := terminal.DialHostByID(c.mgr.db, c.mgr.box, hostID)
	if err != nil {
		return -1, err
	}
	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return -1, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	w := sinkWriter{sink: sink}
	sess.Stdout = w
	sess.Stderr = w
	pidfile := remoteExecPidFile()
	if err := sess.Start(wrapRemoteExec(command, pidfile)); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return -1, fmt.Errorf("启动远端命令失败: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	// 超时通道：timeoutSec<=0 时永不触发。
	var timeoutC <-chan time.Time
	if timeoutSec > 0 {
		t := time.NewTimer(time.Duration(timeoutSec) * time.Second)
		defer t.Stop()
		timeoutC = t.C
	}
	select {
	case err := <-done:
		_ = sess.Close()
		_ = client.Close()
		if err == nil {
			return 0, nil
		}
		var ee *ssh.ExitError
		if errors.As(err, &ee) {
			return ee.ExitStatus(), err
		}
		return -1, err
	case <-timeoutC:
		c.terminateRemoteExec(client, pidfile)
		_ = sess.Close()
		_ = client.Close() // 断开底层连接，解除输出读取阻塞
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		return -1, fmt.Errorf("%w（>%ds）", sdk.ErrExecTimeout, timeoutSec)
	case <-ctx.Done():
		c.terminateRemoteExec(client, pidfile)
		_ = sess.Close()
		_ = client.Close() // 断开底层连接，解除输出读取阻塞
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		return -1, fmt.Errorf("%w（%v）", sdk.ErrExecStopped, ctx.Err())
	}
}

func (c *ctxImpl) SubscribeEvent(topic string, fn func(payload map[string]any)) {
	c.rt.declare(func() error {
		if allowed := c.rt.scope.Events; allowed != nil && !slices.Contains(allowed, topic) {
			c.rt.logs.add("permissions: event denied")
			return nil
		}
		unsub := c.mgr.bus.Subscribe(topic, func(data map[string]any) {
			if c.rt.active.Load() {
				fn(data)
			}
		})
		c.rt.remove = append(c.rt.remove, unsub)
		c.Logf("订阅事件 %s", topic)
		return nil
	})
}

// HostPath 把容器内路径换算成宿主机路径（详见 sdk.Context.HostPath 注释）。
func (c *ctxImpl) HostPath(p string) string { return panelself.HostPath(p) }

// SetMenuBadge 更新侧栏菜单角标（纯运行时状态；插件停用后随 runtime 一起消失）。
func (c *ctxImpl) SetMenuBadge(count int) {
	c.mgr.setMenuBadge(c.rt, count)
}

// RegisterDNSProvider 插件 DNS 提供商 → cert 注册表（Present/CleanUp 与 lego challenge.Provider 同签名）。
func (c *ctxImpl) RegisterDNSProvider(name, title string, fields []sdk.FieldDef, factory func(cfg map[string]string) (sdk.DNSProvider, error)) {
	c.rt.declare(func() error {
		if _, err := c.mgr.dns.Get(name); err == nil {
			return fmt.Errorf("dns: %s", name)
		}
		c.mgr.dns.Register(&certdns.ProviderDef{
			Name: name, Title: title, Fields: convertFields(fields), Owner: c.id,
			Factory: func(cfg map[string]string) (challenge.Provider, error) {
				if !c.rt.active.Load() {
					return nil, errors.New("plugin stopped")
				}
				p, err := factory(cfg)
				if err != nil {
					return nil, err
				}
				return p, nil // sdk.DNSProvider 与 challenge.Provider 方法集一致
			},
		})
		return nil
	})
	c.Logf("注册 DNS 提供商 %s", name)
}

// RegisterDeployTarget 插件部署目标 → cert 注册表。
func (c *ctxImpl) RegisterDeployTarget(typ, title string, fields []sdk.FieldDef, runner func(args sdk.DeployArgs) (string, error)) {
	c.rt.declare(func() error {
		if _, err := c.mgr.tgt.Get(typ); err == nil {
			return fmt.Errorf("tgt: %s", typ)
		}
		c.mgr.tgt.Register(&targets.TargetDef{
			Type: typ, Title: title, Fields: convertFields(fields), Owner: c.id,
			Runner: func(args targets.DeployArgs) (string, error) {
				if !c.rt.active.Load() {
					return "", errors.New("plugin stopped")
				}
				return runner(sdk.DeployArgs{
					TaskID: args.TaskID, Domains: args.Domains,
					CertPEM: args.CertPEM, KeyPEM: args.KeyPEM,
					NotAfter: args.NotAfter.Format("2006-01-02"),
					Config:   args.Config,
				})
			},
		})
		return nil
	})
	c.Logf("注册部署目标 %s", typ)
}

func convertFields(in []sdk.FieldDef) []certdns.FieldDef {
	out := make([]certdns.FieldDef, 0, len(in))
	for _, f := range in {
		out = append(out, certdns.FieldDef{Key: f.Key, Title: f.Title, Type: f.Type, Default: f.Default, Help: f.Help, Required: f.Required})
	}
	return out
}

var _ = time.Now
