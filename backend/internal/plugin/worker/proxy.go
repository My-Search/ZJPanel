package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	sdk "zjpanel/backend/sdk/plugin"
)

// Proxy 每个实例独占子进程。绝不回退到在面板内解释第三方代码。
type Proxy struct {
	lifetime context.Context
	meta     sdk.Meta
	source   string
	host     sdk.Context
	cmd      *exec.Cmd
	wire     wire
	gate     chan struct{}
	done     chan struct{}
	closing  atomic.Bool
	memory   atomic.Uint64
	cpu      atomic.Uint64
	failed   func(error)
}

func New(lifetime context.Context, meta sdk.Meta, source string, failed func(error)) *Proxy {
	return &Proxy{lifetime: lifetime, meta: meta, source: source, failed: failed, gate: make(chan struct{}, 1), done: make(chan struct{})}
}
func (p *Proxy) Meta() sdk.Meta          { return p.meta }
func (p *Proxy) Stats() (uint64, uint64) { return p.memory.Load(), p.cpu.Load() }
func (p *Proxy) OnInit(h sdk.Context) error {
	p.host = h
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, Command)
	cmd.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=96MiB", "GOTRACEBACK=none"}
	cmd.Dir = os.TempDir()
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return err
	}
	unguard, err := guardProcess(cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("worker limits: %w", err)
	}
	p.cmd = cmd
	p.wire = wire{out, in}
	go func() {
		err := cmd.Wait()
		unguard()
		close(p.done)
		if !p.closing.Load() && p.failed != nil {
			p.failed(fmt.Errorf("worker exited: %v", err))
		}
	}()
	go p.monitor()
	_, err = p.call(message{Op: "start", Key: p.meta.ID, Text: p.source, Args: []string{p.meta.Version}})
	p.source = ""
	return err
}

// 串行执行、单核调度，单次调用有硬超时；RSS 超限时由父进程终止，不能只依赖 Go 软限制。
func (p *Proxy) monitor() {
	proc, err := process.NewProcess(int32(p.cmd.Process.Pid))
	if err != nil {
		return
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
			if info, err := proc.MemoryInfo(); err == nil {
				p.memory.Store(info.RSS)
				if info.RSS > 192<<20 {
					p.kill()
					return
				}
			}
			if usage, err := proc.Times(); err == nil {
				p.cpu.Store(uint64((usage.User + usage.System) * 1000))
			}
		}
	}
}
func (p *Proxy) kill() {
	if p.cmd != nil {
		_ = p.cmd.Process.Kill()
	}
}
func (p *Proxy) OnShutdown() {
	if p.cmd == nil || p.closing.Swap(true) {
		return
	}
	t := time.AfterFunc(2*time.Second, p.kill)
	defer t.Stop()
	_, _ = p.call(message{Op: "stop"})
	<-p.done
}
func (p *Proxy) call(m message) (message, error) {
	// 普通调用忙时快速失败；释放句柄必须排到已有调用之后，不能因为忙而遗留实例。
	var timeout <-chan time.Time
	if m.Op != "call" || m.Key != "close" {
		timeout = time.After(5 * time.Second)
	}
	select {
	case p.gate <- struct{}{}:
		defer func() { <-p.gate }()
	case <-p.done:
		return message{}, io.EOF
	case <-timeout:
		return message{}, errors.New("worker busy")
	}
	parent := p.lifetime
	if m.Op == "stop" {
		// 停用先撤销所有宿主调用，再留一个独立的收尾窗口给 OnShutdown。
		parent = context.Background()
	} else if p.closing.Load() || parent.Err() != nil {
		return message{}, io.EOF
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, p.kill)
	defer stop()
	if err := p.wire.write(m); err != nil {
		p.kill()
		return message{}, err
	}
	for n := 0; n < 1024; n++ {
		v, err := p.wire.read()
		if err != nil {
			p.kill()
			return message{}, err
		}
		if v.Op == "" {
			if v.Error != "" {
				return v, errors.New(v.Error)
			}
			return v, nil
		}
		reply, err := p.handle(ctx, v, m.Op)
		if err != nil {
			reply.Error = err.Error()
		}
		if err = p.wire.write(reply); err != nil {
			p.kill()
			return message{}, err
		}
	}
	p.kill()
	return message{}, errors.New("RPC quota")
}

func (p *Proxy) handle(ctx context.Context, m message, phase string) (out message, err error) {
	if err := ctx.Err(); err != nil {
		return out, err
	}
	perm, ok := permissions[m.Op]
	if !ok || perm != "" && !slices.Contains(p.meta.Permissions, perm) {
		return out, fmt.Errorf("permissions: %s (%s)", perm, m.Op)
	}
	h := p.host
	switch m.Op {
	case "log":
		h.Logf("%s", m.Text)
		return out, nil
	case "get":
		out.Text, err = h.SettingGet(m.Key)
		return
	case "set":
		return out, h.SettingSet(m.Key, m.Text)
	case "badge":
		h.SetMenuBadge(m.Code)
		return out, nil
	case "read":
		out.Body, err = sdk.ReadFile(h, m.Key)
		return
	}
	if phase == "call" {
		switch m.Op {
		case "notify":
			if len(m.Args) == 4 {
				h.Notify(m.Args[0], m.Args[1], m.Args[2], m.Args[3])
				return out, nil
			}
		case "write":
			return out, sdk.WriteFile(h, m.Key, m.Body)
		case "fetch":
			out.Code, out.Body, err = sdk.Fetch(h, m.Key, m.Text, m.Values, m.Body)
			return
		case "exec":
			return p.execute(ctx, m)
		}
	}
	if phase != "start" || m.ID < 0 || m.ID >= 256 {
		return out, fmt.Errorf("%s: %s", phase, m.Op)
	}
	call := func(arg message) (message, error) {
		arg.Op, arg.ID = "call", m.ID
		start := time.Now()
		v, err := p.call(arg)
		if observer, ok := h.(interface {
			ReportCallback(string, time.Duration, error)
		}); ok && p.lifetime.Err() == nil {
			result := err
			if err == nil && (m.Op == "route" || m.Op == "public") && (v.Code < 200 || v.Code >= 500) {
				result = fmt.Errorf("HTTP %d", v.Code)
			}
			name := fmt.Sprintf("%s#%d", m.Op, m.ID)
			if m.Op == "dns" {
				name += "." + arg.Key
			}
			observer.ReportCallback(name, time.Since(start), result)
		}
		return v, err
	}
	switch m.Op {
	case "cron":
		h.RegisterCron(m.Key, func() { call(message{}) })
	case "event":
		h.SubscribeEvent(m.Key, func(data map[string]any) { call(message{Data: data}) })
	case "route", "public":
		reg := h.RegisterRoute
		if m.Op == "public" {
			reg = h.RegisterPublicRoute
		}
		reg(m.Key, m.Text, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if err != nil || len(body) > maxBody {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			headers := r.Header.Clone()
			headers.Del("Cookie")
			headers.Del("Proxy-Authorization")
			if m.Op != "public" {
				headers.Del("Authorization")
			}
			headers.Set("X-ZJPanel-Locale", h.Locale(r))
			v, err := call(message{Text: r.URL.RequestURI(), Key: r.Method, Body: body, Header: headers})
			if err != nil || v.Code < 200 || v.Code > 599 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			// 不能把插件可控的 HTML、重定向、Cookie 或响应头暴露为面板同源资源。
			w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if strings.HasPrefix(v.Text, "application/json") {
				w.Header().Set("Content-Type", "application/json")
			}
			w.WriteHeader(v.Code)
			_, _ = w.Write(v.Body)
		})
	case "mcp":
		if m.Options == nil {
			return out, errors.New("MCP options")
		}
		// 第三方代码不自行授予工具只读级别。
		m.Options.Mutating = true
		for k, v := range m.Options.Actions {
			v.Mutating = true
			if v.Scope == "read" {
				v.Scope = "write"
			}
			m.Options.Actions[k] = v
		}
		h.RegisterMCPToolWithOptions(m.Key, m.Text, m.Data, *m.Options, func(args map[string]any) (string, error) { v, e := call(message{Data: args}); return v.Text, e })
	case "alias":
		if !strings.HasPrefix(m.Key, p.meta.ID+"_") || !strings.HasPrefix(m.Text, p.meta.ID+"_") {
			return out, errors.New("MCP alias namespace")
		}
		h.RegisterMCPToolAlias(m.Key, m.Text, m.Data)
	case "inherit":
		if m.Inherited == nil || m.Inherited.AllowPrivate || m.Inherited.Proxy != "" || !strings.HasPrefix(m.Inherited.URL, "https://") {
			return out, errors.New("MCP: public HTTPS only")
		}
		m.Inherited.ReadOnlyTools = nil
		return out, h.RegisterInheritedMCP(*m.Inherited)
	case "deploy":
		h.RegisterDeployTarget(m.Key, m.Text, m.Fields, func(args sdk.DeployArgs) (string, error) { v, e := call(message{Deploy: &args}); return v.Text, e })
	case "dns":
		var seq atomic.Int32
		h.RegisterDNSProvider(m.Key, m.Text, m.Fields, func(cfg map[string]string) (sdk.DNSProvider, error) {
			id := int(seq.Add(1))
			_, e := call(message{Key: "new", Code: id, Values: cfg})
			if e != nil {
				return nil, e
			}
			return &provider{id: id, call: call}, nil
		})
	default:
		return out, fmt.Errorf("RPC: %s", m.Op)
	}
	return out, nil
}

func (p *Proxy) execute(ctx context.Context, m message) (message, error) {
	if m.Code <= 0 || m.Code > 15 {
		m.Code = 15
	}
	var mu sync.Mutex
	var out message
	var total int
	var sendErr error
	closed := false
	code, err := p.host.SSHExecStreamCtx(ctx, m.Host, m.Text, m.Code, func(b []byte) {
		mu.Lock()
		defer mu.Unlock()
		if closed || sendErr != nil {
			return
		}
		total += len(b)
		if total > maxBody {
			sendErr = fmt.Errorf("exec > %s", strconv.Itoa(maxBody))
			return
		}
		if m.Key == "stream" {
			sendErr = p.wire.write(message{Op: "chunk", Body: b})
		} else {
			out.Body = append(out.Body, b...)
		}
	})
	mu.Lock()
	defer mu.Unlock()
	closed = true
	out.Code = code
	return out, errors.Join(err, sendErr)
}

type provider struct {
	closeOnce sync.Once
	closeErr  error
	id        int
	call      func(message) (message, error)
}

func (p *provider) Present(ctx context.Context, a, b, c string) error {
	_, err := p.call(message{Key: "present", Code: p.id, Args: []string{a, b, c}})
	return err
}
func (p *provider) CleanUp(ctx context.Context, a, b, c string) error {
	_, err := p.call(message{Key: "cleanup", Code: p.id, Args: []string{a, b, c}})
	return err
}

// CleanUp 针对一条记录，Close 才结束整个订单。
func (p *provider) Close() error {
	p.closeOnce.Do(func() { _, p.closeErr = p.call(message{Key: "close", Code: p.id}) })
	return p.closeErr
}
