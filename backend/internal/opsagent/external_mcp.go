package opsagent

// 内置运维 Agent 能力的「无会话」对外入口（外部 /mcp 使用）。
//
// 内置运维 Agent 的 memory_* / kb_* / subagent / await / cancel / subagent_list /
// host_exec / extmcp_* 原先挂在 opsagent 会话上。外部 MCP 客户端没有面板会话，
// 这里用同一套能力实现无会话版本并注册进 MCP 注册表：
//   - 记忆 / 知识库 / 外部 MCP 管理：直接复用同一套存储与实现，不依赖会话；
//   - subagent / await / cancel / subagent_list / host_exec：用进程内任务表
//     （extCmds / extSubs）承接后台命令与只读子代理，不创建 OpsAgentSession、
//     不写消息表；host_exec 超时转后台、await 等待、cancel 终止的语义与内置一致；
//   - 自动处置口径与内置 Agent「自动处置」模式一致：由 MCP Server 的作用域与
//     AI 设置「允许自动执行危险动作」开关门控；host_exec 仍受 AI 设置「允许 Agent
//     在主机上执行任意命令」总开关约束。
//
// todo_write / ask_user 是会话交互专用工具，不对外暴露。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

// extTaskKeep 进程内保留的已结束外部任务数量上限（运行中的任务不裁剪）。
const extTaskKeep = 30

// extCmdTask 外部 MCP 发起的无会话命令任务（host_exec）。
type extCmdTask struct {
	id         uint
	mu         sync.Mutex
	row        model.OpsAgentJob // 仅内存记录，复用 JobView 格式化
	proc       commandProcess
	done       chan struct{}
	finishOnce sync.Once
}

// extSubTask 外部 MCP 派发的无会话只读子代理任务。
type extSubTask struct {
	id         uint
	mu         sync.Mutex
	typ        string
	desc       string
	status     string // running | completed | failed | interrupted
	report     string
	errText    string
	tokens     int
	toolUses   int
	started    time.Time
	durationMs int64
	cancelFn   context.CancelFunc
	reason     string // cancel 写入的终止原因
	done       chan struct{}
	finishOnce sync.Once
}

// ===================== 注册到 MCP 注册表 =====================

// RegisterMCPTools 把内置运维 Agent 能力（除 todo_write / ask_user）以无会话实现
// 注册进 MCP 注册表，外部 /mcp 客户端可在 tools/list、expand_tools、call_tool
// 中看到并使用它们。注册项标记 AgentBuiltin，内置 Agent 工具表不会重复注入。
func (s *Service) RegisterMCPTools(reg *mcp.Registry) {
	for _, t := range s.mcpTools() {
		if err := reg.Register(t); err != nil {
			slog.Warn("注册内置运维工具到 MCP 失败", "tool", t.Name, "err", err)
		}
	}
}

// mcpTools 构造对外暴露的内置工具清单（schema 与内置 Agent 共用同一份定义）。
func (s *Service) mcpTools() []*mcp.Tool {
	var out []*mcp.Tool
	add := func(name, desc, category string, mutating bool, schema map[string]any, h func(context.Context, map[string]any) (string, error)) {
		out = append(out, &mcp.Tool{
			Name: name, Description: desc, InputSchema: schema,
			Owner: "core", Category: category, Mutating: mutating, AgentBuiltin: true,
			CtxHandler: h,
		})
	}

	// 记忆 / 知识库：无会话直接复用现有实现。
	for _, def := range memoryKBTools() {
		def := def
		var h func(context.Context, map[string]any) (string, error)
		category := "memory"
		switch def.Name {
		case "memory_save":
			h = func(_ context.Context, args map[string]any) (string, error) { return s.memorySave(nil, args), nil }
		case "memory_search":
			h = func(_ context.Context, args map[string]any) (string, error) { return s.toolMemorySearch(args), nil }
		case "memory_forget":
			h = func(_ context.Context, args map[string]any) (string, error) { return s.toolMemoryForget(args), nil }
		case "kb_search":
			category = "knowledge"
			h = func(_ context.Context, args map[string]any) (string, error) { return s.toolKBSearch(args), nil }
		case "kb_read":
			category = "knowledge"
			h = func(_ context.Context, args map[string]any) (string, error) { return s.toolKBRead(args), nil }
		default:
			continue
		}
		mutating := def.Name == "memory_save" || def.Name == "memory_forget"
		add(def.Name, def.Desc, category, mutating, def.Schema, h)
	}

	// 外部 MCP 管理（extmcp_*）：无会话直接复用现有实现。
	tag := sessionAuditTag(0)
	for _, def := range s.extManageAllTools() {
		def := def
		var h func(context.Context, map[string]any) (string, error)
		switch def.Name {
		case "extmcp_list":
			h = func(_ context.Context, _ map[string]any) (string, error) { return s.extMCPList(tag).Text, nil }
		case "extmcp_import":
			h = func(ctx context.Context, args map[string]any) (string, error) {
				return s.extMCPImport(ctx, tag, args).Text, nil
			}
		case "extmcp_remove":
			h = func(_ context.Context, args map[string]any) (string, error) {
				return s.extMCPRemove(tag, args).Text, nil
			}
		case "extmcp_sync":
			h = func(ctx context.Context, args map[string]any) (string, error) {
				return s.extMCPSync(ctx, tag, args).Text, nil
			}
		default:
			continue
		}
		add(def.Name, def.Desc, "mcp", def.Mutating, def.Schema, h)
	}

	// 只读子代理 / 后台任务等待与终止：无会话任务表实现。
	sub := subagentTool()
	add(sub.Name, "启动一个只读子代理执行独立的调查/分析任务（有自己的上下文与完整工具轨迹；只读面板查询/文件读取/知识检索，不能修改配置/文件、不能发通知/提问/再派生子代理）。"+
		"默认后台运行：立即返回子代理 id，可连续派发多个；用 subagent_list 查看状态、await 等待结果（targets=[\"sub:<id>\"]）、cancel 终止。"+
		"需要立刻拿结果时传 run_in_background=false（阻塞等待并直接返回报告）。", "agent", false, sub.Schema, s.extSubAgent)
	aw := awaitTool()
	add(aw.Name, "等待一个或多个后台任务完成，返回状态与结果；可混合等待后台命令与子代理。"+
		"targets 用 cmd:<id>（host_exec 超时转后台返回的 ID）和 sub:<id>（子代理 id）；省略/空 = 等待全部运行中的后台命令与子代理。"+
		"timeoutSec 默认 180、最大 600。", "agent", false, aw.Schema, s.extAwait)
	cn := cancelTool()
	add(cn.Name, "终止运行中的后台命令或子代理。targets 格式同 await（cmd:<id> / sub:<id>）；省略/空 = 终止全部运行中的后台任务。", "agent", true, cn.Schema, s.extCancel)
	sl := subagentListTool()
	add(sl.Name, "列出由外部 MCP 派生的子代理（id、状态、类型、tokens、工具数、耗时、结果摘要），只读。", "agent", false, sl.Schema,
		func(_ context.Context, _ map[string]any) (string, error) { return s.extSubAgentList(), nil })

	// host_exec：命令执行在目标主机上，与内置 Agent 共用「允许在主机上执行任意命令」总开关。
	he := hostExecTool()
	add(he.Name, he.Desc+"。外部 MCP 省略 hostId 时默认使用面板内置「本机」。", "host", true, hostExecSchema("主机 ID；省略时默认内置「本机」"), s.extHostExec)

	return out
}

// ===================== 进程内任务表 =====================

func (s *Service) newExtCmdTask(host model.SshHost, command string, proc commandProcess) *extCmdTask {
	now := time.Now()
	s.extTaskMu.Lock()
	if s.extCmds == nil {
		s.extCmds = map[uint]*extCmdTask{}
	}
	s.extCmdSeq++
	id := s.extCmdSeq
	row := model.OpsAgentJob{
		ID: id, Kind: "command", HostID: host.ID, HostName: host.Name,
		Command: command, Status: "running", StartedAt: now, UpdatedAt: now,
	}
	t := &extCmdTask{id: id, row: row, proc: proc, done: make(chan struct{})}
	s.extCmds[id] = t
	s.extTaskMu.Unlock()
	return t
}

func (s *Service) newExtSubTask(args subAgentArgs) *extSubTask {
	s.extTaskMu.Lock()
	if s.extSubs == nil {
		s.extSubs = map[uint]*extSubTask{}
	}
	s.extSubSeq++
	id := s.extSubSeq
	t := &extSubTask{
		id: id, typ: args.Type, desc: args.Description, status: "running",
		started: time.Now(), done: make(chan struct{}),
	}
	s.extSubs[id] = t
	s.extTaskMu.Unlock()
	return t
}

func (s *Service) extCmdTask(id uint) *extCmdTask {
	s.extTaskMu.Lock()
	defer s.extTaskMu.Unlock()
	return s.extCmds[id]
}

func (s *Service) extSubTask(id uint) *extSubTask {
	s.extTaskMu.Lock()
	defer s.extTaskMu.Unlock()
	return s.extSubs[id]
}

func (s *Service) removeExtCmd(id uint) {
	s.extTaskMu.Lock()
	delete(s.extCmds, id)
	s.extTaskMu.Unlock()
}

// pruneExtTasks 清理任务表里已结束的历史任务，只保留最近 extTaskKeep 个。
func (s *Service) pruneExtTasks() {
	s.extTaskMu.Lock()
	defer s.extTaskMu.Unlock()
	// 命令任务
	var termCmds []uint
	for id, t := range s.extCmds {
		if t.terminal() {
			termCmds = append(termCmds, id)
		}
	}
	if len(s.extCmds) > extTaskKeep {
		sort.Slice(termCmds, func(i, j int) bool { return termCmds[i] < termCmds[j] })
		for len(s.extCmds) > extTaskKeep && len(termCmds) > 0 {
			delete(s.extCmds, termCmds[0])
			termCmds = termCmds[1:]
		}
	}
	// 子代理任务
	var termSubs []uint
	for id, t := range s.extSubs {
		if t.isTerminal() {
			termSubs = append(termSubs, id)
		}
	}
	if len(s.extSubs) > extTaskKeep {
		sort.Slice(termSubs, func(i, j int) bool { return termSubs[i] < termSubs[j] })
		for len(s.extSubs) > extTaskKeep && len(termSubs) > 0 {
			delete(s.extSubs, termSubs[0])
			termSubs = termSubs[1:]
		}
	}
}

// runningExtCmdCount 外部运行中的后台命令数（全局上限，防止批量起长命令占满主机/面板）。
func (s *Service) runningExtCmdCount() int {
	s.extTaskMu.Lock()
	defer s.extTaskMu.Unlock()
	n := 0
	for _, t := range s.extCmds {
		if t.isRunning() {
			n++
		}
	}
	return n
}

// runningExtTargets 当前运行中的外部后台命令 + 子代理（await/cancel 省略 targets 时用）。
func (s *Service) runningExtTargets() []backgroundTarget {
	s.extTaskMu.Lock()
	cmdIDs := make([]uint, 0, len(s.extCmds))
	for id, t := range s.extCmds {
		if t.isRunning() {
			cmdIDs = append(cmdIDs, id)
		}
	}
	subIDs := make([]uint, 0, len(s.extSubs))
	for id, t := range s.extSubs {
		if t.isRunning() {
			subIDs = append(subIDs, id)
		}
	}
	s.extTaskMu.Unlock()
	sort.Slice(cmdIDs, func(i, j int) bool { return cmdIDs[i] < cmdIDs[j] })
	sort.Slice(subIDs, func(i, j int) bool { return subIDs[i] < subIDs[j] })
	out := make([]backgroundTarget, 0, len(cmdIDs)+len(subIDs))
	for _, id := range cmdIDs {
		out = append(out, backgroundTarget{Kind: "command", ID: id})
	}
	for _, id := range subIDs {
		out = append(out, backgroundTarget{Kind: "subagent", ID: id})
	}
	return out
}

// closeExtTasks 面板关闭时终止仍在运行的外部任务（子代理取消、命令进程停止）。
func (s *Service) closeExtTasks() {
	s.extTaskMu.Lock()
	cmds := make([]*extCmdTask, 0, len(s.extCmds))
	for _, t := range s.extCmds {
		cmds = append(cmds, t)
	}
	subs := make([]*extSubTask, 0, len(s.extSubs))
	for _, t := range s.extSubs {
		subs = append(subs, t)
	}
	s.extTaskMu.Unlock()
	for _, t := range cmds {
		t.cancel("面板正在关闭，外部 MCP 命令已终止")
	}
	for _, t := range subs {
		t.cancel("面板正在关闭")
	}
}

// ===================== 命令任务 =====================

func (t *extCmdTask) viewLocked() JobView {
	out := t.row.Output
	if t.row.Status == "running" && t.proc != nil {
		out = t.proc.output().snapshot()
	}
	return jobViewFromRecord(t.row, out)
}

func (t *extCmdTask) snapshotView() JobView {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.viewLocked()
}

func (t *extCmdTask) isRunning() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.row.Status == "running"
}

func (t *extCmdTask) terminal() bool {
	return !t.isRunning()
}

func (t *extCmdTask) finish(exit int, runErr error) {
	t.finishOnce.Do(func() {
		t.mu.Lock()
		now := time.Now()
		if t.proc != nil {
			t.row.Output = t.proc.output().snapshot()
		}
		if t.row.Status == "running" {
			t.row.ExitCode = exit
			if runErr != nil {
				t.row.Status = "failed"
				t.row.Error = runErr.Error()
			} else {
				t.row.Status = "completed"
				t.row.Error = ""
			}
		} else {
			t.row.ExitCode = exit
		}
		if t.row.FinishedAt == nil {
			t.row.FinishedAt = &now
		}
		t.row.UpdatedAt = now
		t.mu.Unlock()
		close(t.done)
	})
}

// cancel 把运行中的命令置为 cancelled 并终止进程。返回是否真的终止了一个运行中任务。
func (t *extCmdTask) cancel(reason string) bool {
	t.mu.Lock()
	if t.row.Status != "running" {
		t.mu.Unlock()
		return false
	}
	now := time.Now()
	t.row.Status = "cancelled"
	t.row.Error = reason
	if t.proc != nil {
		t.row.Output = t.proc.output().snapshot()
	}
	t.row.FinishedAt = &now
	t.row.UpdatedAt = now
	proc := t.proc
	t.mu.Unlock()
	if proc != nil {
		proc.stop()
	}
	t.finish(-1, errors.New(reason))
	return true
}

// markBackground 前台等待到期/请求中断：任务仍 running 时标记转后台（不终止进程），
// 返回快照与是否仍在运行。
func (t *extCmdTask) markBackground(waitSec int) (JobView, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.row.Status != "running" {
		return t.viewLocked(), false
	}
	now := time.Now()
	t.row.Background = true
	t.row.BlockingWaitSec = waitSec
	if t.proc != nil {
		t.row.Output = t.proc.output().snapshot()
	}
	t.row.UpdatedAt = now
	return t.viewLocked(), true
}

// ===================== 子代理任务 =====================

func (t *extSubTask) setCancel(cancel context.CancelFunc) {
	t.mu.Lock()
	t.cancelFn = cancel
	t.mu.Unlock()
}

func (t *extSubTask) isRunning() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status == "running"
}

func (t *extSubTask) isTerminal() bool {
	return !t.isRunning()
}

func (t *extSubTask) cancelReason() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reason
}

// cancel 取消运行中的子代理（ctx 取消后由 runner 收尾为 interrupted）。
func (t *extSubTask) cancel(reason string) bool {
	t.mu.Lock()
	if t.status != "running" {
		t.mu.Unlock()
		return false
	}
	if t.reason == "" {
		t.reason = reason
	}
	cancel := t.cancelFn
	t.mu.Unlock()
	if cancel == nil {
		// 极端竞态：cancel 函数尚未登记，直接落 interrupted 终态。
		t.finish("interrupted", "", reason, 0, 0)
		return true
	}
	cancel()
	return true
}

func (t *extSubTask) finish(status, report, errText string, tokens, toolUses int) {
	t.finishOnce.Do(func() {
		t.mu.Lock()
		t.status = status
		t.report = report
		t.errText = errText
		t.tokens = tokens
		t.toolUses = toolUses
		t.durationMs = time.Since(t.started).Milliseconds()
		t.mu.Unlock()
		close(t.done)
	})
}

// extSubSnapshot 子代理状态快照（列表/await 展示用）。
type extSubSnapshot struct {
	Info   subAgentInfo
	Report string
}

func (t *extSubTask) snapshot() extSubSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	dur := t.durationMs
	if t.status == "running" {
		dur = time.Since(t.started).Milliseconds()
	}
	return extSubSnapshot{
		Info: subAgentInfo{
			SessionID: t.id, Type: t.typ, Description: t.desc, Status: t.status,
			Tokens: t.tokens, ToolUses: t.toolUses, DurationMs: dur, Error: t.errText,
		},
		Report: t.report,
	}
}

// ===================== 对外 handler：memory / extmcp / subagent / await / cancel / host_exec =====================

// extSubAgent 外部 MCP 的 subagent：默认后台运行，run_in_background=false 时阻塞等待。
func (s *Service) extSubAgent(ctx context.Context, args map[string]any) (string, error) {
	raw, _ := json.Marshal(args)
	parsed, err := parseSubAgentArgs(string(raw))
	if err != nil {
		return "错误: " + err.Error(), nil
	}
	if !s.acquireSubAgentSlot() {
		return fmt.Sprintf("错误: 同时运行的子代理已达上限（%d），请等已有子代理完成后再派发", maxSubAgentConcurrent), nil
	}
	task := s.newExtSubTask(parsed)
	s.pruneExtTasks()
	if parsed.RunInBackground {
		bgCtx, cancel := context.WithTimeout(context.Background(), maxSubAgentDuration)
		task.setCancel(cancel)
		go func() {
			defer func() {
				cancel()
				s.releaseSubAgentSlot()
				s.pruneExtTasks()
			}()
			s.runExtSubAgent(bgCtx, task, parsed)
		}()
		return fmt.Sprintf("【子代理已后台启动】id=%d 类型=%s 任务=%s\n"+
			"它在后台运行；需要结果时调用 await（targets=[\"sub:%d\"]），用 subagent_list 查看状态，用 cancel 终止。",
			task.id, parsed.Type, parsed.Description, task.id), nil
	}
	subCtx, cancel := context.WithTimeout(ctx, maxSubAgentDuration)
	task.setCancel(cancel)
	defer cancel()
	defer s.releaseSubAgentSlot()
	defer s.pruneExtTasks()
	s.runExtSubAgent(subCtx, task, parsed)
	snap := task.snapshot()
	var runErr error
	if snap.Info.Error != "" {
		runErr = errors.New(snap.Info.Error)
	}
	return formatSubAgentHandback(parsed, snap.Info, snap.Report, runErr), nil
}

// runExtSubAgent 无会话只读子代理的模型循环：与 runSubAgent 相同的只读工具子集与步数限制，
// 但不落会话/消息表（结果只记在内存任务对象上）。
func (s *Service) runExtSubAgent(ctx context.Context, task *extSubTask, args subAgentArgs) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("外部 MCP 子代理异常退出", "task", task.id, "panic", r)
			task.finish("failed", "", fmt.Sprintf("子代理内部异常: %v", r), 0, 0)
		}
	}()
	var lastText string
	var tokens, toolUses int
	interrupt := func() {
		reason := task.cancelReason()
		if reason == "" {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				reason = "子代理运行超时"
			} else {
				reason = "子代理已取消"
			}
		}
		task.finish("interrupted", lastText, reason, tokens, toolUses)
	}
	cfg, err := s.LLMDetail()
	if err != nil {
		task.finish("failed", "", "子代理调用模型失败："+err.Error(), 0, 0)
		return
	}
	// 子代理使用全局默认思考强度，与内置一致。
	cfg.ReasoningEffort = s.resolveEffortForSession("")
	tools := toLLMTools(s.buildSubAgentToolset(args.Type))
	msgs := []llm.Message{
		{Role: "system", Content: s.buildSubAgentPrompt("外部 MCP 客户端（无面板会话）", nil, args)},
		{Role: "user", Content: args.Prompt},
	}
	// 无会话只读子代理：observe 级门控（由 buildSubAgentToolset 的只读过滤 + dispatchRich 双保险）。
	child := &model.OpsAgentSession{Title: "外部 MCP 子代理", Source: "mcp", Status: "running", DefenseMode: ModeObserve}
	completed := false
	for step := 0; step < maxSubAgentSteps; step++ {
		if ctx.Err() != nil {
			interrupt()
			return
		}
		resp, err := s.llm.Chat(ctx, cfg, msgs, tools)
		if err != nil {
			if ctx.Err() != nil {
				interrupt()
				return
			}
			task.finish("failed", lastText, err.Error(), tokens, toolUses)
			return
		}
		tokens += resp.Usage.TotalTokens
		if txt := strings.TrimSpace(resp.Content); txt != "" {
			lastText = txt
		}
		calls := resp.ToolCalls
		if len(calls) > maxSubAgentCallsPerRound {
			calls = calls[:maxSubAgentCallsPerRound]
		}
		if len(calls) == 0 {
			lastText = strings.TrimSpace(resp.Content)
			completed = true
			break
		}
		msgs = append(msgs, llm.Message{Role: "assistant", Content: resp.Content, ToolCalls: calls})
		for _, call := range calls {
			if ctx.Err() != nil {
				interrupt()
				return
			}
			var out toolOutcome
			if !s.subAgentToolAllowed(args.Type, call.Name) {
				out.Text = "错误: 子代理不可使用工具 " + call.Name
			} else {
				out = s.dispatchRich(ctx, child, call)
			}
			msgs = append(msgs, llm.Message{Role: "tool", ToolCallID: call.ID, Content: out.Text})
			toolUses++
		}
	}
	if lastText == "" {
		switch {
		case completed:
			lastText = "（子代理完成但未返回文本）"
		default:
			lastText = "（子代理达到最大步数，未产出最终报告）"
		}
	}
	task.finish("completed", lastText, "", tokens, toolUses)
}

// extAwait 外部 MCP 的 await：等待运行中的外部后台命令/子代理，返回状态与结果。
func (s *Service) extAwait(ctx context.Context, args map[string]any) (string, error) {
	var in struct {
		Targets    []string `json:"targets"`
		TimeoutSec int      `json:"timeoutSec"`
	}
	raw, _ := json.Marshal(args)
	_ = json.Unmarshal(raw, &in)
	targets, err := parseBackgroundTargets(in.Targets)
	if err != nil {
		return "错误: " + err.Error(), nil
	}
	if len(targets) == 0 {
		targets = s.runningExtTargets()
		if len(targets) == 0 {
			return "当前没有运行中的后台任务；可用 subagent_list 查看子代理。", nil
		}
	}
	timeoutSec := in.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = awaitDefaultSec
	}
	if timeoutSec > awaitMaxSec {
		timeoutSec = awaitMaxSec
	}
	timeout := time.Duration(timeoutSec) * time.Second
	states, timedOut := s.waitExtTargets(ctx, targets, timeout)
	if ctx.Err() != nil {
		return "（请求已取消，不再等待后台任务）", nil
	}
	return formatExtTaskStates(states, timedOut, timeout), nil
}

// extCancel 外部 MCP 的 cancel：终止指定的（或全部运行中的）外部后台命令/子代理。
func (s *Service) extCancel(_ context.Context, args map[string]any) (string, error) {
	raw, _, err := cancelTargetsFromArgs(args)
	if err != nil {
		return "错误: " + err.Error(), nil
	}
	targets, err := parseBackgroundTargets(raw)
	if err != nil {
		return "错误: " + err.Error(), nil
	}
	if len(targets) == 0 {
		targets = s.runningExtTargets()
	}
	if len(targets) == 0 {
		return "当前没有运行中的后台任务。", nil
	}
	var done, skipped []string
	for _, t := range targets {
		if t.Kind == "command" {
			if task := s.extCmdTask(t.ID); task != nil && task.cancel("已被外部 MCP 终止") {
				done = append(done, t.String()+"（命令）")
			} else {
				skipped = append(skipped, t.String())
			}
			continue
		}
		if task := s.extSubTask(t.ID); task != nil && task.cancel("已被外部 MCP 终止") {
			done = append(done, t.String()+"（子代理）")
		} else {
			skipped = append(skipped, t.String())
		}
	}
	if len(done) > 0 {
		s.audit("mcp.external.cancel", "targets="+strings.Join(done, "、"))
	}
	s.pruneExtTasks()
	var b strings.Builder
	if len(done) > 0 {
		fmt.Fprintf(&b, "已终止 %d 个后台任务：%s", len(done), strings.Join(done, "、"))
	}
	if len(skipped) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "未终止（已结束或不存在）：%s", strings.Join(skipped, "、"))
	}
	return b.String(), nil
}

// extSubAgentList 列出外部 MCP 派生的子代理（最新在前，最多 30 个）。
func (s *Service) extSubAgentList() string {
	s.extTaskMu.Lock()
	subs := make([]*extSubTask, 0, len(s.extSubs))
	for _, t := range s.extSubs {
		subs = append(subs, t)
	}
	s.extTaskMu.Unlock()
	if len(subs) == 0 {
		return "当前没有子代理。"
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].id > subs[j].id })
	total := len(subs)
	if len(subs) > 30 {
		subs = subs[:30]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "子代理列表（共 %d 个，最多展示最近 30 个）：\n", total)
	for _, t := range subs {
		snap := t.snapshot()
		info := snap.Info
		fmt.Fprintf(&b, "- sub:%d [%s] %s（%s）tokens=%d 工具=%d 耗时=%.1fs\n",
			info.SessionID, info.Status, info.Description, info.Type, info.Tokens, info.ToolUses, float64(info.DurationMs)/1000)
		if info.Status != "running" && strings.TrimSpace(snap.Report) != "" {
			fmt.Fprintf(&b, "  摘要：%s\n", trunc(strings.ReplaceAll(snap.Report, "\n", " "), 300))
		}
	}
	b.WriteString("需要等待结果时调用 await（targets=[\"sub:<id>\"]）；用 cancel 可终止运行中的任务。")
	return b.String()
}

// extHostExec 外部 MCP 的 host_exec：同步等待到结束或超时转后台；不依赖会话。
func (s *Service) extHostExec(ctx context.Context, args map[string]any) (string, error) {
	if !s.AgentConfig().AllowSSHExec {
		return "错误: 未开启「允许 Agent 在主机上执行任意命令」总开关（AI 设置里默认关闭），无法执行 host_exec；请先在面板设置中开启后再调用。", nil
	}
	var in struct {
		HostID     uint   `json:"hostId"`
		Command    string `json:"command"`
		Shell      string `json:"shell"`
		TimeoutSec int    `json:"timeoutSec"`
	}
	raw, _ := json.Marshal(args)
	if err := json.Unmarshal(raw, &in); err != nil {
		return "错误: 参数不合法", nil
	}
	command := strings.TrimSpace(in.Command)
	if command == "" {
		return "错误: command 必填", nil
	}
	hostID := in.HostID
	if hostID == 0 {
		// 外部 MCP 没有会话绑定主机：省略 hostId 时默认面板内置「本机」。
		var local model.SshHost
		if err := s.db.Where("local = ?", true).First(&local).Error; err != nil {
			return "错误: 未指定 hostId，且未找到内置「本机」主机", nil
		}
		hostID = local.ID
	}
	var host model.SshHost
	if err := s.db.First(&host, hostID).Error; err != nil {
		return "错误: 主机不存在", nil
	}
	waitSec := in.TimeoutSec
	if waitSec <= 0 {
		waitSec = hostExecDefaultWaitSec
	}
	if waitSec > hostExecMaxWaitSec {
		waitSec = hostExecMaxWaitSec
	}
	if s.runningExtCmdCount() >= maxRunningCommandJobs {
		return fmt.Sprintf("错误: 同时运行的外部后台命令已达上限（%d），请等已有命令完成或终止", maxRunningCommandJobs), nil
	}
	proc, err := s.startHostProcess(host, command, in.Shell)
	if err != nil {
		return "错误: " + err.Error(), nil
	}
	task := s.newExtCmdTask(host, command, proc)
	caller := mcp.CallerFrom(ctx)
	s.audit("opsagent.host_exec", fmt.Sprintf("via=external-mcp key=%d host=%d wait=%ds cmd=%s",
		caller.KeyID, hostID, waitSec, trunc(command, 200)))
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("外部 MCP 命令异常退出", "task", task.id, "panic", r)
				task.finish(-1, fmt.Errorf("后台命令异常: %v", r))
			}
			s.pruneExtTasks()
		}()
		code, werr := proc.wait()
		task.finish(code, werr)
	}()
	timer := time.NewTimer(time.Duration(waitSec) * time.Second)
	defer timer.Stop()
	finished := false
	select {
	case <-task.done:
		finished = true
	case <-timer.C:
	case <-ctx.Done():
	}
	if !finished {
		// 超时 / 请求中断：命令不终止，转后台继续运行（与内置 host_exec 同语义）。
		view, running := task.markBackground(waitSec)
		if !running {
			s.removeExtCmd(task.id)
			return formatCommandFinalText(view, false), nil
		}
		return formatExtBackgroundReceipt(view), nil
	}
	view := task.snapshotView()
	s.removeExtCmd(task.id)
	return formatCommandFinalText(view, false), nil
}

// formatExtBackgroundReceipt 外部 host_exec 超时转后台的回执（不提「本轮结束」约束）。
func formatExtBackgroundReceipt(view JobView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "【命令已转后台】执行超过 %d 秒：cmd:%d 主机 #%d「%s」已运行 %s\n",
		view.BlockingWaitSec, view.ID, view.HostID, view.HostName, formatDurationMs(view.DurationMs))
	fmt.Fprintf(&b, "命令：%s\n", oneLine(view.Command))
	b.WriteString("命令仍在目标机继续运行，输出会持续采集。\n")
	if tail := strings.TrimSpace(view.OutputTail); tail != "" {
		b.WriteString("当前输出（尾部）：\n")
		writeIndented(&b, tail, "  ")
	}
	fmt.Fprintf(&b, "- 等待结果：await targets=[\"cmd:%d\"]（可与其他命令/子代理混合等待；预计耗时的命令建议传 timeoutSec，最大 600）\n", view.ID)
	fmt.Fprintf(&b, "- 终止命令：cancel targets=[\"cmd:%d\"]\n", view.ID)
	return b.String()
}

// ===================== await 状态收集 / 格式化 =====================

type extTaskState struct {
	Target  backgroundTarget
	Missing bool
	Job     *JobView
	Sub     *extSubSnapshot
}

func (st extTaskState) terminal() bool {
	if st.Missing {
		return true
	}
	if st.Job != nil {
		return st.Job.Status != "running"
	}
	if st.Sub != nil {
		return st.Sub.Info.Status != "running"
	}
	return true
}

func (s *Service) collectExtTaskStates(targets []backgroundTarget) []extTaskState {
	out := make([]extTaskState, 0, len(targets))
	for _, t := range targets {
		st := extTaskState{Target: t}
		if t.Kind == "command" {
			task := s.extCmdTask(t.ID)
			if task == nil {
				st.Missing = true
				out = append(out, st)
				continue
			}
			view := task.snapshotView()
			st.Job = &view
			out = append(out, st)
			continue
		}
		task := s.extSubTask(t.ID)
		if task == nil {
			st.Missing = true
			out = append(out, st)
			continue
		}
		snap := task.snapshot()
		st.Sub = &snap
		out = append(out, st)
	}
	return out
}

// waitExtTargets 轮询等待目标全部到终态；返回最后一次快照与是否超时。
func (s *Service) waitExtTargets(ctx context.Context, targets []backgroundTarget, timeout time.Duration) ([]extTaskState, bool) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		states := s.collectExtTaskStates(targets)
		allDone := true
		for _, st := range states {
			if !st.terminal() {
				allDone = false
				break
			}
		}
		if allDone {
			return states, false
		}
		select {
		case <-ctx.Done():
			return states, false
		case <-timer.C:
			return s.collectExtTaskStates(targets), true
		case <-ticker.C:
		}
	}
}

func formatExtTaskStates(states []extTaskState, timedOut bool, timeout time.Duration) string {
	var b strings.Builder
	if len(states) == 0 {
		return "当前没有运行中的后台命令或子代理。"
	}
	if timedOut {
		fmt.Fprintf(&b, "后台任务等待超时（%ds）；当前状态：\n", int(timeout.Seconds()))
	} else {
		fmt.Fprintf(&b, "后台任务等待完成（目标 %d 个）：\n", len(states))
	}
	for _, st := range states {
		if st.Missing {
			fmt.Fprintf(&b, "- %s：目标不存在或已删除\n", st.Target)
			continue
		}
		if st.Job != nil {
			v := st.Job
			fmt.Fprintf(&b, "- cmd:%d [%s] 主机 #%d「%s」退出码=%d 耗时=%s\n",
				v.ID, commandStatusLabel(v.Status), v.HostID, v.HostName, v.ExitCode, formatDurationMs(v.DurationMs))
			fmt.Fprintf(&b, "  命令：%s\n", oneLine(v.Command))
			if v.Status == "running" {
				b.WriteString("  （仍在运行；可继续 await 或 cancel）\n")
				continue
			}
			if v.Error != "" {
				fmt.Fprintf(&b, "  错误：%s\n", sanitizeInline(v.Error))
			}
			if out := strings.TrimSpace(v.Output); out != "" {
				b.WriteString("  输出：\n")
				writeIndented(&b, trunc(out, 8000), "    ")
			}
			continue
		}
		if st.Sub != nil {
			info := st.Sub.Info
			fmt.Fprintf(&b, "- sub:%d [%s] 子代理「%s」（%s）tokens=%d 工具=%d 耗时=%s\n",
				info.SessionID, info.Status, info.Description, info.Type, info.Tokens, info.ToolUses,
				formatDurationMs(info.DurationMs))
			if info.Status == "running" {
				b.WriteString("  （仍在运行；可继续 await 或 cancel）\n")
				continue
			}
			if report := strings.TrimSpace(st.Sub.Report); report != "" {
				b.WriteString("  报告：\n")
				writeIndented(&b, trunc(report, 8000), "    ")
			}
			if info.Error != "" {
				fmt.Fprintf(&b, "  错误：%s\n", sanitizeInline(info.Error))
			}
		}
	}
	if timedOut {
		for _, st := range states {
			if !st.terminal() {
				b.WriteString("仍在运行的目标可继续 await 或 cancel。")
				break
			}
		}
	}
	return b.String()
}
