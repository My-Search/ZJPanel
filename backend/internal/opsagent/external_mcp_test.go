package opsagent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

// callExternalTool 以 MCP 注册表的调用方式（CallCtx）执行工具并返回文本。
func callExternalTool(t *testing.T, reg *mcp.Registry, ctx context.Context, name string, args map[string]any) (string, bool) {
	t.Helper()
	tool := reg.Get(name)
	if tool == nil {
		t.Fatalf("工具未注册: %s", name)
	}
	res, err := tool.CallCtx(ctx, args)
	if err != nil {
		t.Fatalf("调用 %s 出错: %v", name, err)
	}
	text := ""
	if res != nil && len(res.Content) > 0 {
		text = res.Content[0].Text
	}
	return text, res != nil && res.IsError
}

// 外部 MCP 的内置工具全部注册可见，且内置 Agent 工具表不重复注入。
func TestExternalMCPRegistryAndBuiltinToolsetNoDuplicates(t *testing.T) {
	s := newExternalTestService(t)
	s.RegisterMCPTools(s.reg)

	for _, forbidden := range []string{"todo_write", "ask_user"} {
		if s.reg.Get(forbidden) != nil {
			t.Errorf("会话交互专用工具不应注册给外部 MCP: %s", forbidden)
		}
	}
	exposed := []string{
		"memory_save", "memory_search", "memory_forget",
		"kb_search", "kb_read",
		"subagent", "subagent_list", "await", "cancel",
		"host_exec",
		"extmcp_list", "extmcp_import", "extmcp_remove", "extmcp_sync",
	}
	for _, name := range exposed {
		tool := s.reg.Get(name)
		if tool == nil {
			t.Errorf("内置能力应注册进 MCP 注册表: %s", name)
			continue
		}
		if !tool.AgentBuiltin {
			t.Errorf("注册项应标记 AgentBuiltin: %s", name)
		}
		if tool.Description == "" || tool.InputSchema == nil {
			t.Errorf("注册项缺少描述或 schema: %s", name)
		}
	}

	// 内置 Agent 工具表：每个内置工具恰好出现一次（注册项被跳过，不会重名），
	// todo_write / ask_user 仍只存在于内置 Agent 工具表。
	// （先打开 SSH 总开关，让 builtin 侧同样包含 host_exec；下面再验证关闭时两边都不注入。）
	setOpsAgentSetting(t, s, map[string]any{"defenseMode": "observe", "allowSSHExec": true})
	for label, ts := range map[string][]agentTool{
		"buildToolset":           s.buildToolset(ModeAuto, true, false),
		"buildToolsetUnfiltered": s.buildToolsetUnfiltered(),
	} {
		seen := map[string]int{}
		for _, tool := range ts {
			seen[tool.Name]++
		}
		for _, name := range append(exposed, "todo_write", "ask_user") {
			if seen[name] != 1 {
				t.Errorf("%s 中 %s 应恰好出现 1 次（注册项不得重复注入），实际 %d", label, name, seen[name])
			}
		}
	}
	// 未开启 SSH 总开关时，内置 Agent 工具表里不应出现 host_exec（外部注册项也不能漏进去）。
	setOpsAgentSetting(t, s, map[string]any{"defenseMode": "observe", "allowSSHExec": false})
	seenHost := 0
	for _, tool := range s.buildToolset(ModeAuto, false, false) {
		if tool.Name == "host_exec" {
			seenHost++
		}
	}
	if seenHost != 0 {
		t.Errorf("未开启 SSH 总开关时内置工具表不应注入 host_exec，实际 %d 次", seenHost)
	}
	for _, tool := range s.buildToolsetUnfiltered() {
		if tool.Name == "host_exec" {
			t.Errorf("未开启 SSH 总开关时 unfiltered 也不应出现 host_exec")
		}
	}
	if s.reg.Get("host_exec") == nil {
		t.Error("外部 MCP 注册表应始终可见 host_exec（执行时再由总开关门控）")
	}

	// 内置 Agent 不能经 call_tool 中转内置能力（否则 host_exec/subagent 会绕过会话门控）。
	sess := &model.OpsAgentSession{ID: 1, DefenseMode: ModeAuto}
	out := s.dispatchNestedPanelTool(context.Background(), sess, map[string]any{
		"name": "host_exec", "arguments": map[string]any{"command": "id"},
	})
	if !strings.Contains(out.Text, "不能经 call_tool 中转") {
		t.Errorf("内置 Agent 经 call_tool 调 host_exec 应被拒: %s", out.Text)
	}
}

func newExternalTestService(t *testing.T) *Service {
	t.Helper()
	s := &Service{db: testDBFile(t), reg: mcp.NewRegistry(), llm: llm.NewClient(),
		runs: map[uint]*sessionRun{}, jobs: map[uint]*commandJob{}}
	s.ext = extmcp.New(s.db, nil, t.TempDir())
	return s
}

func setOpsAgentSetting(t *testing.T, s *Service, cfg map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(cfg)
	var rec model.Setting
	if err := s.db.Where("key = ?", "opsagent.config").First(&rec).Error; err != nil {
		if err := s.db.Create(&model.Setting{Key: "opsagent.config", Value: string(raw)}).Error; err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := s.db.Model(&model.Setting{}).Where("key = ?", "opsagent.config").Update("value", string(raw)).Error; err != nil {
		t.Fatal(err)
	}
}

// 记忆工具不依赖会话：scope=host 时必须提供 hostId 参数，读写删全程可用。
func TestExternalMCPMemorySaveUsesHostIDParam(t *testing.T) {
	s := newExternalTestService(t)
	s.RegisterMCPTools(s.reg)
	ctx := context.Background()

	out, _ := callExternalTool(t, s.reg, ctx, "memory_save", map[string]any{"key": "k1", "content": "c1", "scope": "host"})
	if !strings.Contains(out, "需要提供 hostId") {
		t.Fatalf("无会话 scope=host 缺 hostId 应报错: %s", out)
	}
	out, _ = callExternalTool(t, s.reg, ctx, "memory_save", map[string]any{"key": "k1", "content": "c1", "scope": "host", "hostId": 7})
	if !strings.Contains(out, "已保存记忆") {
		t.Fatalf("带 hostId 应能保存: %s", out)
	}
	if out, _ = callExternalTool(t, s.reg, ctx, "memory_search", map[string]any{"query": "k1"}); !strings.Contains(out, "k1") {
		t.Fatalf("memory_search 应能搜到: %s", out)
	}
	if out, _ = callExternalTool(t, s.reg, ctx, "memory_forget", map[string]any{"key": "k1"}); !strings.Contains(out, "已删除") {
		t.Fatalf("memory_forget 应能删除: %s", out)
	}
}

// host_exec：默认被「允许 Agent 在主机上执行任意命令」总开关拦截；开启后省略 hostId 默认内置本机。
func TestExternalMCPHostExecGateAndLocalDefault(t *testing.T) {
	s := newExternalTestService(t)
	s.RegisterMCPTools(s.reg)
	ctx := context.Background()

	out, _ := callExternalTool(t, s.reg, ctx, "host_exec", map[string]any{"command": "echo hi"})
	if !strings.Contains(out, "未开启「允许 Agent 在主机上执行任意命令」总开关") {
		t.Fatalf("默认应被 SSH 执行总开关拒绝: %s", out)
	}

	setOpsAgentSetting(t, s, map[string]any{"defenseMode": "observe", "allowSSHExec": true})
	local := model.SshHost{Name: "本机", Host: "127.0.0.1", Local: true, OS: "linux"}
	if err := s.db.Create(&local).Error; err != nil {
		t.Fatal(err)
	}
	var gotHost model.SshHost
	s.startProcess = func(host model.SshHost, command string) (commandProcess, error) {
		gotHost = host
		return newFakeCommandProcess(20*time.Millisecond, "hello-external\n", 0), nil
	}
	out, _ = callExternalTool(t, s.reg, ctx, "host_exec", map[string]any{"command": "echo hi"})
	if !strings.Contains(out, "hello-external") {
		t.Fatalf("host_exec 应返回命令输出: %s", out)
	}
	if gotHost.ID != local.ID {
		t.Fatalf("省略 hostId 应默认内置本机 #%d，实际 #%d", local.ID, gotHost.ID)
	}
	if len(s.extCmds) != 0 {
		t.Fatalf("前台完成的命令不应留在任务表: %d", len(s.extCmds))
	}
}

// host_exec 超时转后台 → await 拿到结果；运行中可 cancel 终止。
func TestExternalMCPHostExecTimeoutAwaitCancel(t *testing.T) {
	s := newExternalTestService(t)
	s.RegisterMCPTools(s.reg)
	ctx := context.Background()
	setOpsAgentSetting(t, s, map[string]any{"defenseMode": "observe", "allowSSHExec": true})
	host := model.SshHost{Name: "web-01", Host: "127.0.0.1", Port: 22, Username: "root", AuthType: "password"}
	if err := s.db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	s.startProcess = func(model.SshHost, string) (commandProcess, error) {
		return newFakeCommandProcess(1500*time.Millisecond, "slow-done\n", 0), nil
	}
	out, _ := callExternalTool(t, s.reg, ctx, "host_exec", map[string]any{"hostId": host.ID, "command": "slow", "timeoutSec": 1})
	if !strings.Contains(out, "【命令已转后台】") || !strings.Contains(out, "cmd:1") {
		t.Fatalf("超时应转后台并返回 cmd id: %s", out)
	}
	out, _ = callExternalTool(t, s.reg, ctx, "await", map[string]any{"targets": []string{"cmd:1"}, "timeoutSec": 5})
	if !strings.Contains(out, "后台任务等待完成") || !strings.Contains(out, "slow-done") || !strings.Contains(out, "已完成") {
		t.Fatalf("await 应等到命令完成并带输出: %s", out)
	}
	// 已完成的任务取消应提示未终止（不报错）。
	if out, _ = callExternalTool(t, s.reg, ctx, "cancel", map[string]any{"targets": []string{"cmd:1"}}); !strings.Contains(out, "未终止") {
		t.Fatalf("已完成任务 cancel 应返回未终止: %s", out)
	}

	// 运行中的长命令：转后台后 cancel 终止，await 看到 cancelled 终态。
	s.startProcess = func(model.SshHost, string) (commandProcess, error) {
		return newFakeCommandProcess(10*time.Second, "never\n", 0), nil
	}
	out, _ = callExternalTool(t, s.reg, ctx, "host_exec", map[string]any{"hostId": host.ID, "command": "long", "timeoutSec": 1})
	if !strings.Contains(out, "cmd:2") {
		t.Fatalf("超时应转后台 cmd:2: %s", out)
	}
	if out, _ = callExternalTool(t, s.reg, ctx, "cancel", map[string]any{"targets": []string{"cmd:2"}}); !strings.Contains(out, "已终止 1 个后台任务") {
		t.Fatalf("cancel 应终止运行中的命令: %s", out)
	}
	out, _ = callExternalTool(t, s.reg, ctx, "await", map[string]any{"targets": []string{"cmd:2"}, "timeoutSec": 5})
	if !strings.Contains(out, "已终止") || !strings.Contains(out, "已被外部 MCP 终止") {
		t.Fatalf("await 应看到 cancelled 终态: %s", out)
	}
}

// 无会话子代理：后台派发 → subagent_list → await 拿报告 → cancel；不创建任何会话/消息行。
func TestExternalMCPSubagentBackgroundAwaitAndCancel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body, "慢慢来"):
			// 模拟慢子代理：等客户端取消上下文。
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Second):
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"（不该等到）"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"外部子代理报告：一切正常。"}}],"usage":{"total_tokens":30}}`))
		}
	}))
	defer server.Close()

	s := newExternalTestService(t)
	cfgJSON, _ := json.Marshal(map[string]any{"baseURL": server.URL, "model": "test-model", "contextTokens": 300000})
	if err := s.db.Create(&model.Setting{Key: "opsagent.llm", Value: string(cfgJSON)}).Error; err != nil {
		t.Fatal(err)
	}
	s.RegisterMCPTools(s.reg)
	ctx := context.Background()

	out, _ := callExternalTool(t, s.reg, ctx, "subagent", map[string]any{
		"description": "后台检查", "prompt": "检查应用是否正常", "run_in_background": true,
	})
	if !strings.Contains(out, "【子代理已后台启动】") || !strings.Contains(out, "sub:1") {
		t.Fatalf("subagent 应后台启动: %s", out)
	}
	if out, _ = callExternalTool(t, s.reg, ctx, "subagent_list", nil); !strings.Contains(out, "sub:1") {
		t.Fatalf("subagent_list 应列出 sub:1: %s", out)
	}
	out, _ = callExternalTool(t, s.reg, ctx, "await", map[string]any{"targets": []string{"sub:1"}, "timeoutSec": 5})
	if !strings.Contains(out, "后台任务等待完成") || !strings.Contains(out, "外部子代理报告：一切正常。") || !strings.Contains(out, "completed") {
		t.Fatalf("await 应等到子代理报告: %s", out)
	}

	// 同步模式：直接拿到最终报告。
	out, _ = callExternalTool(t, s.reg, ctx, "subagent", map[string]any{
		"description": "同步检查", "prompt": "再检查一次", "run_in_background": false,
	})
	if !strings.Contains(out, "[子代理最终报告]") || !strings.Contains(out, "外部子代理报告：一切正常。") {
		t.Fatalf("同步子代理应直接返回报告: %s", out)
	}

	// 取消运行中的子代理。
	out, _ = callExternalTool(t, s.reg, ctx, "subagent", map[string]any{
		"description": "慢检查", "prompt": "慢慢来", "run_in_background": true,
	})
	if !strings.Contains(out, "sub:3") {
		t.Fatalf("慢子代理应后台启动 sub:3: %s", out)
	}
	// 等它进入模型调用后再取消。
	waitFor(t, 2*time.Second, func() bool {
		task := s.extSubTask(3)
		return task != nil && task.isRunning()
	})
	if out, _ = callExternalTool(t, s.reg, ctx, "cancel", map[string]any{"targets": []string{"sub:3"}}); !strings.Contains(out, "已终止 1 个后台任务") {
		t.Fatalf("cancel 应终止运行中的子代理: %s", out)
	}
	out, _ = callExternalTool(t, s.reg, ctx, "await", map[string]any{"targets": []string{"sub:3"}, "timeoutSec": 5})
	if !strings.Contains(out, "interrupted") || !strings.Contains(out, "已被外部 MCP 终止") {
		t.Fatalf("await 应看到 interrupted 终态: %s", out)
	}

	// 不创建任何面板会话/消息行（完全无会话）。
	var sessions, msgs int64
	s.db.Model(&model.OpsAgentSession{}).Count(&sessions)
	s.db.Model(&model.OpsAgentMessage{}).Count(&msgs)
	if sessions != 0 || msgs != 0 {
		t.Fatalf("外部子代理不应落会话/消息表: sessions=%d messages=%d", sessions, msgs)
	}
	// 子代理槽全部归还。
	s.subAgentMu.Lock()
	running := s.subAgentRunning
	s.subAgentMu.Unlock()
	if running != 0 {
		t.Fatalf("子代理槽未归还: %d", running)
	}
}
