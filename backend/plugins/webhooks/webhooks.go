// Package webhooks 内置插件：Webhooks 服务（参考 adnanh/webhook 能力集）。
// 能力：Hook 管理（CRUD + 密钥自动生成）、GitHub X-Hub-Signature (payload-hash-sha1) 签名校验的
// 免鉴权接收端点（外部 CI 直接 POST）、部署命令执行与运行日志（环形保留）、可选 SMTP 邮件通知、
// send_webhook MCP 工具、绑定主机页中的 SSH 主机远端执行（sshHostId，0=面板本机）。
// API 挂 /api/plugin/webhooks/*（面板登录态），接收端挂 /api/pub/plugin/webhooks/hook/<id>。
package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	stdhash "hash"
	"io"
	"net/http"
	"net/smtp"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/paneltz"
	"zjpanel/backend/internal/pkg"
	sdk "zjpanel/backend/sdk/plugin"
)

const hookFile = "hooks.json"

// 同一 Hook 已有执行在跑时，后来者的处理策略（Hook.OnBusy）。
const (
	busyReplace = "replace" // 打断当前执行，等它退出后再执行新的（默认）
	busySkip    = "skip"    // 跳过本次触发，只留一条跳过记录
	busyQueue   = "queue"   // 排队等待前面的执行结束
)

// maxQueuePerHook 排队上限：超出后按「跳过」处理，避免 Hook 被狂刷时堆积大量过期的部署。
const maxQueuePerHook = 20

// 状态 token：queued（等待执行）与 running 属进行中；其余为终态。
const (
	statusQueued  = "queued"
	statusRunning = "running"
	statusSkipped = "skipped"
	statusStopped = "stopped"
)

func activeStatus(s string) bool { return s == statusRunning || s == statusQueued }

func normalizeBusy(s string) string {
	switch s {
	case busySkip, busyQueue:
		return s
	}
	return busyReplace
}

// errHookBusy 该 Hook 有执行在进行中且策略为「跳过」时返回：调用方据此给出「已跳过」而非报错。
var errHookBusy = errors.New("hook is busy, trigger skipped")

type Hook struct {
	ID          string `json:"id"`                  // URL 路径标识：/api/pub/plugin/webhooks/hook/<id>
	Secret      string `json:"secret"`              // GitHub Webhook Secret（payload-hash-sha1 校验）
	ProjectPath string `json:"projectPath"`         // 工作目录（本机为容器内路径；SSH 时为远端路径）
	DeployCmd   string `json:"deployCmd"`           // 部署命令（bash -c 执行）
	SSHHostID   uint   `json:"sshHostId,omitempty"` // >0 = 绑定主机页中的 SSH 主机远端执行；0 = 面板本机
	NotifyMail  string `json:"notifyMail"`          // 通知邮箱（空=不发邮件）
	OnBusy      string `json:"onBusy"`              // 已有执行在跑时后来者：replace(默认)/skip/queue
	Enabled     bool   `json:"enabled"`
	CreatedAt   string `json:"createdAt"`
}

type RunLog struct {
	RunID      string `json:"runId,omitempty"`
	HookID     string `json:"hookId"`
	StartAt    string `json:"startAt"`
	ExitCode   int    `json:"exitCode"`
	Status     string `json:"status,omitempty"` // queued | running | success | failed | timeout | stopped | skipped（旧记录为空按退出码判定）
	DurationMs int64  `json:"durationMs,omitempty"`
	Target     string `json:"target,omitempty"` // 执行目标：空=本机；ssh:<主机ID>
	Output     string `json:"output"`
}

// liveRun 一次执行（排队中/进行中/刚结束）：buf 是实时输出缓冲，SSE/轮询从这里读。
// buf/status/stopReason 等均由 Plugin.mu 保护；StartAt/Target 创建后不变（排队结束真正开始时刷新 StartAt）。
type liveRun struct {
	RunID      string
	HookID     string
	StartAt    string
	Target     string
	started    time.Time // 实际开始执行的时刻（排队中为触发时刻，出队时刷新）
	buf        []byte
	status     string // queued → running → 终态
	stopReason string // 被中断时的说明 key（空=手动停止）
	exitCode   int
	durMs      int64
	cancel     context.CancelFunc         // 面板「停止」用；结束后置 nil
	subs       map[chan struct{}]struct{} // 实时订阅者（每连接一个缓冲信号）
	done       chan struct{}              // 执行结束关闭，供同步等待方（MCP）使用
	closed     bool
}

type Plugin struct {
	draining   bool // 与执行准入共用 mu，关闭后不可重新打开
	activeRuns sync.WaitGroup
	ctx        sdk.Context
	mu         sync.Mutex
	hooks      map[string]*Hook
	logs       map[string][]RunLog   // 每 hook 环形保留最近 10 次（已结束）
	runs       map[string]*liveRun   // runId → 执行（含刚结束，供断线重连/历史查看）
	queues     map[string][]*liveRun // hookId → 等待执行（status=queued，同一 Hook 串行）
	runOrder   []string              // run 插入顺序，用于淘汰旧记录
	badgeMu    sync.Mutex            // 串行化菜单角标下发
	badgeSeq   int64                 // 每次状态变化递增（由 p.mu 保护）
	badgeDone  int64                 // 已下发到的序号（由 badgeMu 保护）
	smtp       struct{ server, user, pass, from string }
	executeFn  func(context.Context, context.CancelFunc, Hook, *liveRun) // 真正执行命令（单测可注入）
}

func New() sdk.Plugin {
	p := &Plugin{
		hooks: map[string]*Hook{}, logs: map[string][]RunLog{},
		runs: map[string]*liveRun{}, queues: map[string][]*liveRun{},
	}
	p.executeFn = p.execute
	return p
}

func (p *Plugin) Meta() sdk.Meta {
	return sdk.Meta{
		ID:          "webhooks",
		Name:        "Webhooks 服务",
		Version:     "0.3.6",
		Description: "Webhook 接收端（GitHub 签名校验）+ 部署执行 + 运行日志（执行中实时输出，默认不限时、可手动停止）+ 同一 Hook 并发策略（打断/跳过/排队）+ 邮件通知 + 绑定主机页中的 SSH 主机远端执行；替代独立 webhook 服务",
		MCPToolsSummary: "Webhooks 的 MCP 工具面只有两项：列出全部 Hook（id/项目路径/启停）与手动触发一次部署。" +
			"Hook 增删改、运行日志、SMTP 设置只在面板「Webhooks」页操作。",
		Permissions: []string{"http", "exec"},
		Menu:        []sdk.Menu{{Title: "Webhooks", Icon: "thunderbolt", Path: "/"}},
		Settings: []sdk.SettingDef{
			{Key: "smtp_server", Title: "SMTP 服务器", Type: "text", Help: "如 smtp.gmail.com，留空则不发邮件通知"},
			{Key: "smtp_port", Title: "SMTP 端口", Type: "text", Default: "465", Help: "SSL 端口，默认 465"},
			{Key: "smtp_user", Title: "SMTP 用户（发件人）", Type: "text"},
			{Key: "smtp_pass", Title: "SMTP 密码/授权码", Type: "password"},
		},
	}
}

func (p *Plugin) OnInit(ctx sdk.Context) error {
	p.ctx = ctx
	p.loadHooks()
	p.loadSMTP()

	// 管理面 API（面板登录态）
	ctx.RegisterRoute("GET", "/hooks", p.apiList)
	ctx.RegisterRoute("POST", "/hooks", p.apiSave)
	ctx.RegisterRoute("DELETE", "/hooks/*", p.apiDelete)
	ctx.RegisterRoute("GET", "/logs/*", p.apiLogs)
	ctx.RegisterRoute("GET", "/active", p.apiActive)
	// 注意顺序：/runs/* 是尾通配，会吞掉 /runs/x/stream，流式路由必须先注册。
	ctx.RegisterRoute("GET", "/runs/*/stream", p.apiRunStream)
	ctx.RegisterRoute("POST", "/runs/*/stop", p.apiRunStop)
	ctx.RegisterRoute("GET", "/runs/*", p.apiRunGet)
	ctx.RegisterRoute("POST", "/hooks/*/run", p.apiRun)

	// 公网接收端点（免面板登录，GitHub X-Hub-Signature 校验）
	ctx.RegisterPublicRoute("POST", "/hook/*", p.apiReceive)

	ctx.RegisterMCPToolWithOptions("list", "列出 Webhooks 插件中的全部 Hook（id/项目路径/启停）",
		map[string]any{"type": "object", "properties": map[string]any{}},
		sdk.MCPToolOptions{Category: "webhook", Mutating: false},
		func(args map[string]any) (string, error) { return p.mcpList() })

	// 邮件通知走系统 curl smtps（与旧 webhook-manager.sh 同链路，容器自带 curl）
	ctx.RegisterMCPToolWithOptions("trigger", "手动触发一次 Hook 部署（同一 Hook 已有执行时按该 Hook 的并发策略：打断/跳过/排队）",
		map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Hook ID"}}},
		sdk.MCPToolOptions{Category: "webhook", Mutating: true},
		func(args map[string]any) (string, error) {
			id, _ := args["id"].(string)
			out, err := p.runHook(id)
			if errors.Is(err, errHookBusy) {
				return i18n.T(i18n.LastSeen(), "plugin.webhooks.error.hook_busy_skipped", nil), nil
			}
			return out, err
		})
	// 旧工具名兼容：list_webhooks → list（旧名 webhooks_list_webhooks）
	ctx.RegisterMCPToolAlias("webhooks_list_webhooks", "webhooks_list", nil)
	ctx.RegisterMCPToolAlias("webhooks_trigger_webhook", "webhooks_trigger", nil)
	return nil
}

// BeginDrain 与启动命令在同一把锁下交接。修改配置时若仍有任务，保持原实例继续服务。
func (p *Plugin) BeginDrain(allowRunning bool) (<-chan struct{}, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !allowRunning {
		for _, run := range p.runs {
			if !run.closed {
				return nil, false
			}
		}
	}
	p.draining = true
	for id := range p.queues {
		p.discardQueuedLocked(id, "plugin.admin.error.draining")
	}
	done := make(chan struct{})
	go func() { p.activeRuns.Wait(); close(done) }()
	return done, true
}

func (p *Plugin) OnShutdown() {}

// ---- 存取 ----

func (p *Plugin) hookPath() string { return filepath.Join(p.ctx.DataDir(), hookFile) }

func (p *Plugin) loadHooks() {
	b, err := os.ReadFile(p.hookPath())
	if err != nil {
		return
	}
	_ = json.Unmarshal(b, &p.hooks)
	for _, h := range p.hooks {
		h.OnBusy = normalizeBusy(h.OnBusy) // 旧配置没有该字段：补成默认的「打断」
	}
}

func (p *Plugin) saveHooks() error {
	_ = os.MkdirAll(p.ctx.DataDir(), 0o755)
	b, _ := json.MarshalIndent(p.hooks, "", "  ")
	return os.WriteFile(p.hookPath(), b, 0o600)
}

func (p *Plugin) loadSMTP() {
	p.smtp.server, _ = p.ctx.SettingGet("smtp_server")
	port, _ := p.ctx.SettingGet("smtp_port")
	if port == "" {
		port = "465"
	}
	p.smtp.user, _ = p.ctx.SettingGet("smtp_user")
	p.smtp.pass, _ = p.ctx.SettingGet("smtp_pass")
	p.smtp.from = p.smtp.user
	if p.smtp.server != "" {
		p.smtp.server = p.smtp.server + ":" + port
	}
}

func genSecret() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- 管理面 API ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Plugin) apiList(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	ids := make([]string, 0, len(p.hooks))
	for id := range p.hooks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]*Hook, 0, len(ids))
	for _, id := range ids {
		out = append(out, p.hooks[id])
	}
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (p *Plugin) apiSave(w http.ResponseWriter, r *http.Request) {
	var h Hook
	if err := json.NewDecoder(r.Body).Decode(&h); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	h.ID = strings.TrimSpace(strings.ToLower(h.ID))
	if h.ID == "" || !validID(h.ID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(localeOf(r), "plugin.webhooks.error.hook_id_invalid", nil)})
		return
	}
	if h.ProjectPath == "" || h.DeployCmd == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(localeOf(r), "plugin.webhooks.error.project_path_deploy_required", nil)})
		return
	}
	p.mu.Lock()
	h.OnBusy = normalizeBusy(h.OnBusy)
	if old, ok := p.hooks[h.ID]; ok && h.Secret == "" {
		h.Secret = old.Secret // 编辑时留空则沿用旧密钥
	}
	if h.Secret == "" {
		h.Secret = genSecret()
	}
	if h.CreatedAt == "" {
		h.CreatedAt = time.Now().Format(time.RFC3339)
	}
	p.hooks[h.ID] = &h
	err := p.saveHooks()
	p.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	p.ctx.Logf("hook 已保存: %s", h.ID)
	writeJSON(w, http.StatusOK, ginH("ok", true, "hook", &h))
}

func (p *Plugin) apiDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(pluginPath(r), "/hooks/"), "/")
	p.mu.Lock()
	// 删除 Hook 后排队中的执行不会再被调度，直接定稿为「已跳过」避免永久挂在内存里。
	p.discardQueuedLocked(id, "plugin.webhooks.notify.hook_deleted")
	delete(p.hooks, id)
	delete(p.logs, id)
	err := p.saveHooks()
	p.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ginH("ok", true))
}

func (p *Plugin) apiLogs(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(pluginPath(r), "/logs/"), "/")
	p.mu.Lock()
	out := make([]RunLog, 0, 12)
	// 进行中（含排队中）的执行优先展示（历史环形里只有已结束记录）
	for _, rid := range p.runOrder {
		if run := p.runs[rid]; run != nil && run.HookID == id && activeStatus(run.status) {
			out = append(out, run.meta())
		}
	}
	out = append(out, p.logs[id]...)
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (p *Plugin) apiActive(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	out := make([]RunLog, 0, 4)
	for _, rid := range p.runOrder {
		if run := p.runs[rid]; run != nil && activeStatus(run.status) {
			out = append(out, run.meta()) // 横幅/卡片徽标只需要元信息，避免高输出任务每 2.5s 全量回传
		}
	}
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

// apiRunGet 单次执行快照：前端断线/轮询降级、历史记录查看用。
func (p *Plugin) apiRunGet(w http.ResponseWriter, r *http.Request) {
	runID := strings.Trim(strings.TrimPrefix(pluginPath(r), "/runs/"), "/")
	p.mu.Lock()
	var found *RunLog
	if run, ok := p.runs[runID]; ok {
		rl := run.snapshot()
		found = &rl
	} else {
		for _, ls := range p.logs {
			for _, l := range ls {
				if l.RunID == runID {
					l := l
					found = &l
					break
				}
			}
		}
	}
	p.mu.Unlock()
	if found == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": i18n.T(localeOf(r), "plugin.webhooks.error.run_record_not_found", nil)})
		return
	}
	writeJSON(w, http.StatusOK, *found)
}

// apiRunStop 停止进行中的执行：本机按进程组回收，远端断开 SSH 会话；已结束则返回 ok=false（幂等）。
func (p *Plugin) apiRunStop(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimSuffix(strings.Trim(strings.TrimPrefix(pluginPath(r), "/runs/"), "/"), "/stop")
	ok := p.stopRun(runID)
	p.ctx.Logf("停止执行 run=%s ok=%v", runID, ok)
	writeJSON(w, http.StatusOK, ginH("ok", ok))
}

// apiRunStream SSE 实时输出：连接建立先补发缓冲全量，之后增量推送，结束发 done 事件。
// 事件格式与面板其它 SSE 一致：默认 message 内 {"type":"out","data":{"text":...}}。
func (p *Plugin) apiRunStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": i18n.T(localeOf(r), "plugin.webhooks.error.stream_unsupported", nil)})
		return
	}
	runID := strings.TrimSuffix(strings.Trim(strings.TrimPrefix(pluginPath(r), "/runs/"), "/"), "/stream")
	p.mu.Lock()
	run, ok := p.runs[runID]
	if !ok {
		p.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"error": i18n.T(localeOf(r), "plugin.webhooks.error.run_record_not_found", nil)})
		return
	}
	ch := make(chan struct{}, 1)
	if activeStatus(run.status) {
		run.subs[ch] = struct{}{}
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(run.subs, ch)
		p.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // 走反代时禁缓冲
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	off := 0
	lastStatus := ""
	var pending []byte // 跨事件未凑齐的 UTF-8 半字符
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		p.mu.Lock()
		n := len(run.buf)
		var chunk []byte
		if n > off {
			end := n
			if end-off > 64<<10 { // 单条事件不超过 64KB，避免历史输出很大时一次性灌给浏览器
				end = off + 64<<10
			}
			chunk = append([]byte(nil), run.buf[off:end]...)
			off = end
		}
		more := n > off
		status, exitCode, durMs, startAt := run.status, run.exitCode, run.durMs, run.StartAt
		p.mu.Unlock()

		data := append(pending, chunk...)
		whole, rest := splitUTF8(data)
		pending = rest
		finished := !activeStatus(status)
		if finished && !more {
			whole = data // 收尾且无积压：剩余字节一并送出（不完整字节由 JSON 转义兜底）
			pending = nil
		}
		if len(whole) > 0 {
			if err := writeSSEEvent(w, "out", map[string]any{"text": string(whole)}); err != nil {
				return
			}
			flusher.Flush()
		}
		if more { // 还有积压输出，先发完再等新数据
			continue
		}
		// 排队 → 开始执行的状态变化要告知前端（否则徽标会一直停在「排队中」）。
		if !finished && status != lastStatus {
			lastStatus = status
			if err := writeSSEEvent(w, "status", map[string]any{"status": status, "startAt": startAt}); err != nil {
				return
			}
			flusher.Flush()
		}
		if !finished {
			select {
			case <-ch:
			case <-ping.C:
				if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case <-r.Context().Done():
				return
			}
			continue
		}
		_ = writeSSEEvent(w, "done", map[string]any{
			"status": status, "exitCode": exitCode, "durationMs": durMs,
		})
		flusher.Flush()
		return
	}
}

func writeSSEEvent(w io.Writer, typ string, data any) error {
	b, err := json.Marshal(map[string]any{"type": typ, "data": data})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", b)
	return err
}

// splitUTF8 把末尾不完整的 UTF-8 序列留到下一次拼接，避免跨块截断中文输出。
// 只处理“合法序列被截断”的情况；其它非法字节原样返回（JSON 编码会替换为 U+FFFD），
// 不能简单按“末尾最多 3 字节”回退，否则非法字节会让已发送内容被重复输出。
func splitUTF8(b []byte) (whole, rest []byte) {
	if len(b) == 0 || utf8.Valid(b) {
		return b, nil
	}
	for i := 1; i <= 3 && i <= len(b); i++ {
		size := utf8SeqLen(b[len(b)-i])
		if size == 0 || i >= size {
			continue
		}
		ok := true
		for j := len(b) - i + 1; j < len(b); j++ {
			if !utf8Cont(b[j]) {
				ok = false
				break
			}
		}
		if ok {
			return b[:len(b)-i], b[len(b)-i:]
		}
		return b, nil
	}
	return b, nil
}

func utf8SeqLen(c byte) int {
	switch {
	case c >= 0xC2 && c <= 0xDF:
		return 2
	case c >= 0xE0 && c <= 0xEF:
		return 3
	case c >= 0xF0 && c <= 0xF4:
		return 4
	}
	return 0
}

func utf8Cont(c byte) bool { return c >= 0x80 && c <= 0xBF }

func (p *Plugin) apiRun(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(pluginPath(r), "/hooks/"), "/")
	id = strings.TrimSuffix(id, "/run")
	// wait=1 保留旧的同步语义（旧调用方可直接拿完整输出）；默认立即返回 runId 并后台执行。
	if r.URL.Query().Get("wait") == "1" {
		out, err := p.runHook(id)
		writeJSON(w, http.StatusOK, ginH("output", out, "error", errStr(err)))
		return
	}
	run, err := p.startRun(id)
	if errors.Is(err, errHookBusy) {
		// 策略为「跳过」：本次不执行，但已留跳过记录（日志列表可见）。
		writeJSON(w, http.StatusOK, ginH("ok", true, "skipped", true, "status", statusSkipped, "hookId", id))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ginH("ok", true, "runId", run.RunID, "startAt", run.StartAt, "target", run.Target, "status", p.state(run)))
}

func validID(id string) bool {
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func ginH(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---- 接收端点（免鉴权 + 签名校验）----

// pluginPath 派发层注入的剥离前缀后的子路径（handler 不能用 r.URL.Path，那是完整原始路径）。
func pluginPath(r *http.Request) string {
	if p := r.Header.Get("X-Plugin-Path"); p != "" {
		return p
	}
	return r.URL.Path
}

func localeOf(r *http.Request) i18n.Locale {
	return i18n.Negotiate(r.Header.Get("X-ZJPanel-Locale"), r.Header.Get("Accept-Language"))
}

func webhookErr(key string, params map[string]any) error {
	return errors.New(i18n.T(i18n.LastSeen(), key, params))
}

func (p *Plugin) apiReceive(w http.ResponseWriter, r *http.Request) {
	id := strings.Trim(strings.TrimPrefix(pluginPath(r), "/hook/"), "/")
	p.mu.Lock()
	h, ok := p.hooks[id]
	p.mu.Unlock()
	if !ok || !h.Enabled {
		http.Error(w, i18n.T(localeOf(r), "plugin.webhooks.error.hook_not_found_or_disabled", nil), http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		http.Error(w, i18n.T(localeOf(r), "plugin.webhooks.error.body_read_failed", nil), http.StatusBadRequest)
		return
	}
	// GitHub 风格签名：X-Hub-Signature = sha1=<hex(hmac-sha1(secret, body))>；同时兼容 sha256=
	// 必须配置非空 Secret 且至少携带一个有效签名头，严禁无头放行。
	sig := r.Header.Get("X-Hub-Signature")
	sig256 := r.Header.Get("X-Hub-Signature-256")
	if !verifyWebhookRequest(h.Secret, body, sig, sig256) {
		p.ctx.Logf("hook %s 签名校验失败", id)
		http.Error(w, "signature mismatch", http.StatusForbidden)
		return
	}
	status := "accepted"
	run, err := p.startRun(id)
	switch {
	case errors.Is(err, errHookBusy):
		// 有执行在进行中且策略为「跳过」：已留跳过记录，对 GitHub 仍回 2xx
		status = statusSkipped
	case err != nil:
		p.ctx.Logf("hook %s 触发失败: %v", id, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	default:
		status = p.state(run)
		p.ctx.Logf("hook %s 已触发 run=%s status=%s", id, run.RunID, status)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status, "hook": id})
}

func verifyWebhookRequest(secret string, body []byte, sig1, sig256 string) bool {
	if secret == "" || (sig1 == "" && sig256 == "") {
		return false
	}
	if sig256 != "" && !verifySig(sig256, "sha256=", secret, body) {
		return false
	}
	if sig1 != "" && !verifySig(sig1, "sha1=", secret, body) {
		return false
	}
	return true
}

func verifySig(header, prefix, secret string, body []byte) bool {
	if header == "" || secret == "" || !strings.HasPrefix(header, prefix) {
		return false
	}
	var mac stdhash.Hash
	if prefix == "sha256=" {
		mac = hmac.New(sha256.New, []byte(secret))
	} else {
		mac = hmac.New(sha1.New, []byte(secret))
	}
	mac.Write(body)
	expect := prefix + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expect), []byte(header))
}

// ---- 执行与日志（实时流）----

func genRunID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// meta 只返回运行态元信息，不复制输出缓冲（横幅/日志列表轮询用）。
func (r *liveRun) meta() RunLog {
	return RunLog{
		RunID: r.RunID, HookID: r.HookID, StartAt: r.StartAt, ExitCode: r.exitCode,
		Status: r.status, DurationMs: r.durMs, Target: r.Target,
	}
}

func (r *liveRun) snapshot() RunLog {
	rl := r.meta()
	rl.Output = string(r.buf)
	return rl
}

// startRun 触发一次 Hook，立即返回 run（前端拿 runId 订阅实时输出）。
// 同一 Hook 的执行严格串行：已有执行在跑时按 Hook.OnBusy 处理后来者——
// replace 打断当前（默认）、skip 跳过本次、queue 排队等待。新建的 run 初始为 queued，由 pumpHook 在空闲时启动。
func (p *Plugin) startRun(id string) (*liveRun, error) {
	p.mu.Lock()
	if p.draining {
		p.mu.Unlock()
		return nil, i18n.E("plugin.admin.error.draining", nil)
	}
	h, ok := p.hooks[id]
	if !ok {
		p.mu.Unlock()
		return nil, webhookErr("plugin.webhooks.error.hook_not_found", map[string]any{"id": id})
	}
	hc := *h
	mode := normalizeBusy(hc.OnBusy)

	// 先判满：排队满时无论哪种策略都不再堆积（按跳过处理并留记录）。
	if len(p.queues[id]) >= maxQueuePerHook {
		msg := p.recordSkippedLocked(id, "plugin.webhooks.notify.skipped_queue_full", map[string]any{"max": maxQueuePerHook})
		p.mu.Unlock()
		p.logSkipped(id, msg)
		return nil, errHookBusy
	}
	if mode == busySkip && p.hasPendingLocked(id) {
		msg := p.recordSkippedLocked(id, "plugin.webhooks.notify.skipped_busy", nil)
		p.mu.Unlock()
		p.logSkipped(id, msg)
		return nil, errHookBusy
	}
	if mode == busyReplace {
		p.interruptLocked(id)
	}

	now := paneltz.Now()
	run := &liveRun{
		RunID: genRunID(), HookID: id, StartAt: now.Format("2006-01-02 15:04:05"),
		started: now, status: statusQueued,
		subs: map[chan struct{}]struct{}{},
		done: make(chan struct{}),
	}
	if hc.SSHHostID > 0 {
		run.Target = fmt.Sprintf("ssh:%d", hc.SSHHostID)
	}
	p.runs[run.RunID] = run
	p.runOrder = append(p.runOrder, run.RunID)
	p.queues[id] = append(p.queues[id], run)
	p.trimRunsLocked()
	p.mu.Unlock()
	p.pumpHook(id)
	return run, nil
}

// state 加锁读执行状态（HTTP 响应里用，避免数据竞争）。
func (p *Plugin) state(run *liveRun) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return run.status
}

// pumpHook 在该 Hook 没有执行在跑时启动队首的执行（同一 Hook 串行）。调用方不得持 p.mu。
func (p *Plugin) pumpHook(id string) {
	p.mu.Lock()
	if p.draining || len(p.queues[id]) == 0 {
		p.mu.Unlock()
		return
	}
	for _, run := range p.runs {
		if run.HookID == id && run.status == statusRunning && !run.closed {
			p.mu.Unlock() // 还有执行在跑：等它收尾时再启动下一个
			return
		}
	}
	h, ok := p.hooks[id]
	if !ok { // Hook 已删除：排队中的执行作废
		p.discardQueuedLocked(id, "plugin.webhooks.notify.hook_deleted")
		p.mu.Unlock()
		return
	}
	run := p.queues[id][0]
	p.queues[id] = p.queues[id][1:]
	if run.closed || run.status != statusQueued { // 兜底：已停止的执行不再启动
		p.mu.Unlock()
		return
	}
	hc := *h
	now := paneltz.Now()
	run.status = statusRunning
	run.started = now
	run.StartAt = now.Format("2006-01-02 15:04:05")
	ctx, cancel := context.WithCancel(context.Background())
	run.cancel = cancel
	// 唤醒已在看实时输出的订阅者，前端据此把「排队中」切成「运行中」。
	for ch := range run.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	p.activeRuns.Add(1)
	p.mu.Unlock()
	go func() { defer p.activeRuns.Done(); p.executeFn(ctx, cancel, hc, run) }()
	p.syncMenuBadge()
}

// hasPendingLocked 该 Hook 是否已有执行在进行或排队。需持 p.mu。
func (p *Plugin) hasPendingLocked(id string) bool {
	if len(p.queues[id]) > 0 {
		return true
	}
	for _, run := range p.runs {
		if run.HookID == id && run.status == statusRunning && !run.closed {
			return true
		}
	}
	return false
}

// interruptLocked 「打断」策略：取消正在执行的（由其自身收尾为 stopped），排队中的直接作废。需持 p.mu。
func (p *Plugin) interruptLocked(id string) {
	for _, run := range p.runs {
		if run.HookID != id || run.status != statusRunning || run.closed {
			continue
		}
		run.stopReason = "plugin.webhooks.notify.interrupted"
		if run.cancel != nil {
			run.cancel() // 非阻塞：execute 会在自己的 goroutine 里收尾
		}
	}
	p.discardQueuedLocked(id, "plugin.webhooks.notify.replaced_queued")
}

// discardQueuedLocked 把排队中的执行全部作废为 skipped。需持 p.mu。
func (p *Plugin) discardQueuedLocked(id, reasonKey string) {
	q := p.queues[id]
	p.queues[id] = nil
	for _, run := range q {
		p.appendOutLocked(run, []byte(i18n.T(i18n.LastSeen(), reasonKey, nil)+"\n"))
		p.finishLocked(run, statusSkipped, -1)
	}
}

// recordSkippedLocked 触发按「跳过」策略被忽略时留一条历史记录（不进 runs），返回说明文字。需持 p.mu。
func (p *Plugin) recordSkippedLocked(id, reasonKey string, params map[string]any) string {
	now := paneltz.Now()
	msg := i18n.T(i18n.LastSeen(), reasonKey, params)
	rl := RunLog{
		RunID: genRunID(), HookID: id, StartAt: now.Format("2006-01-02 15:04:05"),
		ExitCode: -1, Status: statusSkipped, Output: msg + "\n",
	}
	p.logs[id] = append([]RunLog{rl}, p.logs[id]...)
	if len(p.logs[id]) > 10 {
		p.logs[id] = p.logs[id][:10]
	}
	return msg
}

// logSkipped 在插件日志里留一行跳过说明（插件未初始化时静默跳过）。
func (p *Plugin) logSkipped(id, msg string) {
	if p.ctx != nil {
		p.ctx.Logf("hook %s 触发已跳过: %s", id, msg)
	}
}

// syncMenuBadge 把「进行中的执行数」同步到侧栏菜单角标（无执行时清除）。
// 插件未初始化 / 测试环境没有运行时上下文时静默跳过。
// 用递增序号丢弃乱序下发：短命令可能在 startRun 的角标还没发出时已结束，
// 若不加序号，迟到的旧值（1）会把已结束的 0 覆盖回去。
func (p *Plugin) syncMenuBadge() {
	if p.ctx == nil {
		return
	}
	p.mu.Lock()
	p.badgeSeq++
	seq := p.badgeSeq
	n := 0
	for _, run := range p.runs {
		if run.status == statusRunning {
			n++
		}
	}
	p.mu.Unlock()
	p.badgeMu.Lock()
	defer p.badgeMu.Unlock()
	if seq <= p.badgeDone {
		return
	}
	p.badgeDone = seq
	p.ctx.SetMenuBadge(n)
}

// stopRun 停止一次执行（面板「停止」）：执行中 → 取消 ctx（本机按进程组回收、远端断 SSH），
// 排队中 → 直接移出队列并定稿为 stopped（尚未启动进程）。返回 false 表示已结束或不存在（幂等）。
func (p *Plugin) stopRun(runID string) bool {
	p.mu.Lock()
	run, ok := p.runs[runID]
	if !ok || run.closed || !activeStatus(run.status) {
		p.mu.Unlock()
		return false
	}
	if run.status == statusQueued {
		p.removeQueuedLocked(run)
		p.appendOutLocked(run, []byte(i18n.T(i18n.LastSeen(), "plugin.webhooks.notify.stopped_from_queue", nil)+"\n"))
		p.finishLocked(run, statusStopped, -1)
		p.mu.Unlock()
		p.syncMenuBadge()
		return true
	}
	cancel := run.cancel
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

// removeQueuedLocked 把 run 从等待队列里摘掉。需持 p.mu。
func (p *Plugin) removeQueuedLocked(run *liveRun) {
	q := p.queues[run.HookID]
	for i, r := range q {
		if r == run {
			p.queues[run.HookID] = append(q[:i:i], q[i+1:]...)
			return
		}
	}
}

// trimRunsLocked 淘汰已结束的旧 run（保留最近 40 条；进行中的永不淘汰）。需持 p.mu。
func (p *Plugin) trimRunsLocked() {
	for len(p.runOrder) > 40 {
		idx := -1
		for i, rid := range p.runOrder {
			if r := p.runs[rid]; r != nil && !activeStatus(r.status) {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		rid := p.runOrder[idx]
		p.runOrder = append(p.runOrder[:idx], p.runOrder[idx+1:]...)
		delete(p.runs, rid)
	}
}

// execute 真正执行命令：输出边到边写入 run.buf（SSE/轮询据此读取）。
// 绑定 SSH 主机（sshHostId>0）→ 远端登录 shell 执行（不设超时，只能由面板「停止」结束）；否则面板本机 bash -c。
func (p *Plugin) execute(ctx context.Context, cancel context.CancelFunc, h Hook, run *liveRun) {
	defer cancel()
	var (
		exitCode int
		err      error
		stopped  bool
	)
	if h.SSHHostID > 0 {
		cmdStr := h.DeployCmd
		if h.ProjectPath != "" {
			cmdStr = "cd " + shellQuote(h.ProjectPath) + " && " + cmdStr
		}
		// timeoutSec=0 → 不设超时；ctx 取消即断开 SSH 会话。
		exitCode, err = p.ctx.SSHExecStreamCtx(ctx, h.SSHHostID, cmdStr, 0, func(b []byte) { p.appendOut(run, b) })
		stopped = errors.Is(err, sdk.ErrExecStopped)
	} else {
		cmd := exec.Command("bash", "-c", h.DeployCmd)
		cmd.Dir = h.ProjectPath
		cmd.Env = append(os.Environ(), "HOME=/root")
		cmd.Stdout = runOutput{p: p, run: run}
		cmd.Stderr = runOutput{p: p, run: run}
		// 独立进程组：停止时按组回收 bash 派生的 npm/docker 等子进程，避免只杀 shell 留下孤儿。
		pkg.SetProcessGroup(cmd)
		if startErr := cmd.Start(); startErr != nil {
			err = startErr
			exitCode = -1
		} else {
			err, _, stopped = pkg.WaitProcess(ctx, cmd, 0)
			exitCode = 0
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					exitCode = ee.ExitCode()
				} else {
					exitCode = -1
				}
			}
		}
	}
	status := "success"
	switch {
	case stopped:
		status, exitCode = "stopped", -1
	case errors.Is(err, sdk.ErrExecTimeout):
		status, exitCode = "timeout", -1
	case exitCode != 0:
		status = "failed"
	}
	// 连接失败/超时/本机无 bash 等“没有输出”的失败，补一条面板侧说明，避免日志空白。
	if err != nil && exitCode <= 0 {
		switch {
		case stopped:
			p.appendOut(run, []byte(i18n.T(i18n.LastSeen(), p.stopNote(run), nil)+"\n"))
		case status == "timeout":
			p.appendOut(run, []byte(i18n.T(i18n.LastSeen(), "plugin.webhooks.notify.timeout", map[string]any{"detail": err.Error()})+"\n"))
		default:
			p.appendOut(run, []byte(i18n.T(i18n.LastSeen(), "plugin.webhooks.notify.exec_failed", map[string]any{"detail": err.Error()})+"\n"))
		}
	}
	rl := p.finishRun(run, status, exitCode)
	p.pumpHook(run.HookID) // 让排队中的下一次执行立即接上
	p.ctx.Logf("hook %s 执行完成 run=%s status=%s exit=%d", run.HookID, run.RunID, status, exitCode)
	if status == "success" {
		p.notify(&h, i18n.T(i18n.LastSeen(), "plugin.webhooks.notify.hook_success", map[string]any{"hookId": run.HookID}), rl)
	} else if status != "stopped" { // 手动停止不告警
		p.notify(&h, i18n.T(i18n.LastSeen(), "plugin.webhooks.notify.hook_failure", map[string]any{
			"hookId": run.HookID, "status": status, "exitCode": exitCode,
		}), rl)
	}
}

// stopNote 被中断时的输出说明：打断策略会先把原因写到 run.stopReason，手动停止则为空。
func (p *Plugin) stopNote(run *liveRun) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if run.stopReason != "" {
		return run.stopReason
	}
	return "plugin.webhooks.notify.stopped_by_user"
}

// runOutput 承接本机命令的 stdout/stderr，写入实时缓冲（exec 内部会并发调用，appendOut 加锁）。
type runOutput struct {
	p   *Plugin
	run *liveRun
}

func (w runOutput) Write(b []byte) (int, error) {
	w.p.appendOut(w.run, b)
	return len(b), nil
}

func (p *Plugin) appendOut(run *liveRun, b []byte) {
	p.mu.Lock()
	p.appendOutLocked(run, b)
	p.mu.Unlock()
}

// appendOutLocked 同 appendOut，调用方需持 p.mu。
func (p *Plugin) appendOutLocked(run *liveRun, b []byte) {
	if len(b) == 0 || run.closed { // 超时后远端可能仍回吐尾部数据，结束后一律丢弃
		return
	}
	run.buf = append(run.buf, b...)
	for ch := range run.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// finishRun 定稿状态/耗时/历史并唤醒所有订阅者与等待者。
func (p *Plugin) finishRun(run *liveRun, status string, exitCode int) RunLog {
	p.mu.Lock()
	rl := p.finishLocked(run, status, exitCode)
	p.mu.Unlock()
	p.syncMenuBadge()
	return rl
}

// finishLocked 同 finishRun，调用方需持 p.mu。
func (p *Plugin) finishLocked(run *liveRun, status string, exitCode int) RunLog {
	if run.closed {
		return run.snapshot()
	}
	run.status, run.exitCode = status, exitCode
	run.durMs = 0
	if run.cancel != nil { // 只有真正启动过才有执行时长；排队中停止/作废不计排队等待
		run.durMs = time.Since(run.started).Milliseconds()
	}
	run.cancel = nil
	run.closed = true
	rl := run.snapshot()
	p.logs[run.HookID] = append([]RunLog{rl}, p.logs[run.HookID]...)
	if len(p.logs[run.HookID]) > 10 {
		p.logs[run.HookID] = p.logs[run.HookID][:10]
	}
	close(run.done)
	for ch := range run.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return rl
}

// runHook 同步执行（MCP 工具/旧调用方用）：等执行结束返回完整输出与错误。
func (p *Plugin) runHook(id string) (string, error) {
	run, err := p.startRun(id)
	if err != nil {
		return "", err
	}
	<-run.done
	p.mu.Lock()
	rl := run.snapshot()
	p.mu.Unlock()
	if rl.Status == "success" {
		return rl.Output, nil
	}
	if rl.Status == statusSkipped { // 排队中被新触发顶掉/队列满
		return rl.Output, webhookErr("plugin.webhooks.error.run_skipped", nil)
	}
	return rl.Output, webhookErr("plugin.webhooks.error.run_failed", map[string]any{"status": rl.Status, "exitCode": rl.ExitCode})
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// notify SMTP 邮件通知（原生 TLS/STARTTLS，避免 curl --user 在进程命令行暴露密码及邮件头 CRLF 注入）。
func (p *Plugin) notify(h *Hook, subject string, rl RunLog) {
	if h.NotifyMail == "" || p.smtp.server == "" || p.smtp.user == "" || p.smtp.pass == "" {
		return
	}
	body := i18n.T(i18n.LastSeen(), "plugin.webhooks.notify.mail_body", map[string]any{
		"hookId": rl.HookID, "startAt": rl.StartAt, "target": orLocal(rl.Target),
		"exitCode": rl.ExitCode, "output": rl.Output,
	})
	if err := sendHookMail(p.smtp.server, p.smtp.user, p.smtp.pass, p.smtp.from, h.NotifyMail, subject, body); err != nil {
		p.ctx.Logf("邮件通知失败: %v", err)
	}
}

func stripCRLF(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// orLocal 日志/邮件里展示执行目标（空=面板本机）。
func orLocal(target string) string {
	if target == "" {
		return i18n.T(i18n.LastSeen(), "plugin.webhooks.notify.local_machine", nil)
	}
	return target
}

func sendHookMail(addr, user, pass, from, to, subject, body string) error {
	host := addr
	if i := strings.LastIndex(addr, ":"); i > 0 {
		host = addr[:i]
	}
	from, to = stripCRLF(from), stripCRLF(to)
	msg := strings.Join([]string{
		"From: " + from,
		"To: " + to,
		"Subject: =?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte(subject)) + "?=",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: base64",
		"",
		base64.StdEncoding.EncodeToString([]byte(body)),
	}, "\r\n") + "\r\n"

	var c *smtp.Client
	if strings.HasSuffix(addr, ":465") {
		conn, err := tls.Dial("tcp", addr, &tls.Config{ServerName: host})
		if err != nil {
			return err
		}
		cli, err := smtp.NewClient(conn, host)
		if err != nil {
			_ = conn.Close()
			return err
		}
		c = cli
	} else {
		cli, err := smtp.Dial(addr)
		if err != nil {
			return err
		}
		if ok, _ := cli.Extension("STARTTLS"); ok {
			if err := cli.StartTLS(&tls.Config{ServerName: host}); err != nil {
				_ = cli.Close()
				return err
			}
		}
		c = cli
	}
	defer c.Close()
	if ok, _ := c.Extension("AUTH"); ok {
		if err := c.Auth(smtp.PlainAuth("", user, pass, host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// ---- MCP ----

func (p *Plugin) mcpList() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]map[string]any, 0, len(p.hooks))
	for id, h := range p.hooks {
		out = append(out, map[string]any{
			"id": id, "projectPath": h.ProjectPath, "deployCmd": h.DeployCmd,
			"enabled": h.Enabled, "notifyMail": h.NotifyMail, "sshHostId": h.SSHHostID,
			"onBusy": normalizeBusy(h.OnBusy),
		})
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}
