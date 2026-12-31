package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/debug"

	sdk "zjpanel/backend/sdk/plugin"
)

// 子进程中没有宿主对象，所有回调只用数字句柄跨进程引用。
type child struct {
	wire         wire
	p            sdk.Plugin
	callbacks    []func(message) (message, error)
	initializing bool
	initErr      error
}

func Run() error {
	runtime.GOMAXPROCS(1)
	debug.SetMemoryLimit(96 << 20)
	c := &child{wire: wire{os.Stdin, os.Stdout}}
	for {
		m, err := c.wire.read()
		if err != nil {
			return err
		}
		result, err := c.invoke(m)
		if err != nil {
			result.Error = err.Error()
		}
		if err := c.wire.write(result); err != nil {
			return err
		}
		if m.Op == "stop" {
			return nil
		}
	}
}

func (c *child) invoke(m message) (out message, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: panic: %v", m.Op, r)
		}
	}()
	switch m.Op {
	case "start":
		if err = confine(); err != nil {
			return out, err
		}
		debug.SetMaxThreads(32)
		c.p, err = load(m.Text)
		if err != nil {
			return out, err
		}
		meta := c.p.Meta()
		if meta.ID != m.Key || meta.Version != m.Args[0] {
			return out, fmt.Errorf("Meta: %s@%s != %s@%s", meta.ID, meta.Version, m.Key, m.Args[0])
		}
		c.initializing = true
		defer func() { c.initializing = false }()
		if err = c.p.OnInit(c); err != nil {
			return out, err
		}
		return out, c.initErr
	case "stop":
		if c.p != nil {
			c.p.OnShutdown()
		}
		return out, nil
	case "call":
		if m.ID >= 0 && m.ID < len(c.callbacks) {
			return c.callbacks[m.ID](m)
		}
	}
	return out, fmt.Errorf("RPC: %s/%d", m.Op, m.ID)
}
func (c *child) send(m message) (message, error) {
	if err := c.wire.write(m); err != nil {
		return message{}, err
	}
	v, err := c.wire.read()
	if err == nil && v.Error != "" {
		err = errors.New(v.Error)
	}
	return v, err
}
func (c *child) declare(m message, fn func(message) (message, error)) error {
	if fn != nil {
		if !c.initializing {
			return errors.New("registration outside OnInit")
		}
		m.ID = len(c.callbacks)
		c.callbacks = append(c.callbacks, fn)
	}
	_, err := c.send(m)
	if c.initializing && err != nil && c.initErr == nil {
		c.initErr = err
	}
	return err
}
func (c *child) Logf(f string, args ...any) {
	_, _ = c.send(message{Op: "log", Text: fmt.Sprintf(f, args...)})
}
func (c *child) DataDir() string          { return "." }
func (c *child) HostPath(p string) string { return p }
func (c *child) Locale(r *http.Request) string {
	if r == nil {
		return "en-US"
	}
	return r.Header.Get("X-ZJPanel-Locale")
}
func (c *child) SettingGet(k string) (string, error) {
	v, err := c.send(message{Op: "get", Key: k})
	return v.Text, err
}
func (c *child) SettingSet(k, v string) error {
	_, err := c.send(message{Op: "set", Key: k, Text: v})
	return err
}
func (c *child) ReadFile(k string) ([]byte, error) {
	v, err := c.send(message{Op: "read", Key: k})
	return v.Body, err
}
func (c *child) WriteFile(k string, b []byte) error {
	_, err := c.send(message{Op: "write", Key: k, Body: b})
	return err
}
func (c *child) Fetch(method, url string, h map[string]string, b []byte) (int, []byte, error) {
	v, err := c.send(message{Op: "fetch", Key: method, Text: url, Values: h, Body: b})
	return v.Code, v.Body, err
}
func (c *child) Notify(kind, level, title, body string) {
	_ = c.declare(message{Op: "notify", Args: []string{kind, level, title, body}}, nil)
}
func (c *child) SetMenuBadge(n int) { _ = c.declare(message{Op: "badge", Code: n}, nil) }
func (c *child) RegisterRoute(method, path string, h http.HandlerFunc) {
	c.route("route", method, path, h)
}
func (c *child) RegisterPublicRoute(method, path string, h http.HandlerFunc) {
	c.route("public", method, path, h)
}
func (c *child) route(op, method, path string, h http.HandlerFunc) {
	_ = c.declare(message{Op: op, Key: method, Text: path}, func(m message) (message, error) {
		r := httptest.NewRequest(m.Key, m.Text, bytes.NewReader(m.Body))
		r.Header = m.Header
		w := httptest.NewRecorder()
		h(w, r)
		return message{Body: w.Body.Bytes(), Code: w.Code, Text: w.Header().Get("Content-Type")}, nil
	})
}
func (c *child) RegisterCron(spec string, fn func()) {
	_ = c.declare(message{Op: "cron", Key: spec}, func(message) (message, error) { fn(); return message{}, nil })
}
func (c *child) SubscribeEvent(topic string, fn func(map[string]any)) {
	_ = c.declare(message{Op: "event", Key: topic}, func(m message) (message, error) { fn(m.Data); return message{}, nil })
}
func (c *child) RegisterMCPTool(name, desc string, schema map[string]any, fn func(map[string]any) (string, error)) {
	c.RegisterMCPToolWithOptions(name, desc, schema, sdk.MCPToolOptions{Mutating: true}, fn)
}
func (c *child) RegisterMCPToolWithOptions(name, desc string, schema map[string]any, opts sdk.MCPToolOptions, fn func(map[string]any) (string, error)) {
	_ = c.declare(message{Op: "mcp", Key: name, Text: desc, Data: schema, Options: &opts}, func(m message) (message, error) { s, err := fn(m.Data); return message{Text: s}, err })
}
func (c *child) RegisterMCPToolAlias(old, name string, args map[string]any) {
	_ = c.declare(message{Op: "alias", Key: old, Text: name, Data: args}, nil)
}
func (c *child) RegisterInheritedMCP(def sdk.InheritedMCP) error {
	return c.declare(message{Op: "inherit", Inherited: &def}, nil)
}
func (c *child) RegisterDNSProvider(name, title string, fields []sdk.FieldDef, factory func(map[string]string) (sdk.DNSProvider, error)) {
	providers := map[int]sdk.DNSProvider{}
	_ = c.declare(message{Op: "dns", Key: name, Text: title, Fields: fields}, func(m message) (message, error) {
		if m.Key == "new" {
			p, err := factory(m.Values)
			if err == nil {
				providers[m.Code] = p
			}
			return message{}, err
		}
		if m.Key == "close" {
			delete(providers, m.Code)
			return message{}, nil
		}
		p := providers[m.Code]
		if p == nil {
			return message{}, errors.New("DNS provider expired")
		}
		fn := p.Present
		if m.Key == "cleanup" {
			fn = p.CleanUp
		}
		return message{}, fn(context.Background(), m.Args[0], m.Args[1], m.Args[2])
	})
}
func (c *child) RegisterDeployTarget(name, title string, fields []sdk.FieldDef, fn func(sdk.DeployArgs) (string, error)) {
	_ = c.declare(message{Op: "deploy", Key: name, Text: title, Fields: fields}, func(m message) (message, error) { v, err := fn(*m.Deploy); return message{Text: v}, err })
}
func (c *child) SSHExec(id uint, cmd string, sec int) (string, int, error) {
	v, err := c.send(message{Op: "exec", Host: id, Text: cmd, Code: sec})
	return string(v.Body), v.Code, err
}
func (c *child) SSHExecStream(id uint, cmd string, sec int, sink func([]byte)) (int, error) {
	return c.SSHExecStreamCtx(context.Background(), id, cmd, sec, sink)
}
func (c *child) SSHExecStreamCtx(ctx context.Context, id uint, cmd string, sec int, sink func([]byte)) (int, error) {
	if ctx != nil && ctx.Err() != nil {
		return -1, ctx.Err()
	}
	if err := c.wire.write(message{Op: "exec", Host: id, Text: cmd, Code: sec, Key: "stream"}); err != nil {
		return -1, err
	}
	for {
		v, err := c.wire.read()
		if err != nil {
			return -1, err
		}
		if v.Op == "chunk" {
			if sink != nil {
				sink(v.Body)
			}
			continue
		}
		if v.Error != "" {
			return v.Code, errors.New(v.Error)
		}
		return v.Code, nil
	}
}
