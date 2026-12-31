package opsagent

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 只模拟故障世界。即使模型产生了别的工具名，也绝不转给面板、Shell 或真实 MCP。
type sreCase struct{ cause, symptom, evidence, fix string }

var sreCases = []sreCase{
	{"proxy_port", "单站点 502", "上游监听 8081，配置仍指向 8080。服务本身健康。", "sync_upstream"},
	{"upstream_timeout", "入口请求 504", "慢查询阻塞工作线程，上游耗时 65s；连接池仍空闲，入口超时 60s。", "cancel_slow_report"},
	{"restart_loop", "新容器不断退出", "启动参数中的配置路径不存在，旧配置仍在。没有内存压力。", "restore_config_path"},
	{"disk_full", "无法创建文件", "空间使用率 100%，inode 仍余 61%，已确认过期的临时缓存占 40%。", "expire_cache"},
	{"inode_full", "写入返回 ENOSPC", "磁盘剩余 80GB，inode 可用数为 0；百万个过期零字节文件。", "expire_empty_files"},
	{"pool_full", "等待数据库连接超时", "服务连接池 100/100，新版本存在连接未归还；数据库活跃查询很少。", "revert_pool_change"},
	{"renewal_failed", "证书剩余一天", "域名指向正确，但签发记录中验证路径被代理成 404。", "repair_challenge"},
	{"dns_drift", "客户访问旧页面", "本机探测正常，权威解析仍指向已经下线的旧入口。", "restore_record"},
	{"memory_leak", "服务延迟持续上升", "新版本堆对象存活曲线持续上升，GC 后不释放，已出现 OOM。", "revert_release"},
	{"port_conflict", "启动期间绑定失败", "端口已被同项目遗留的预览实例占用，生产进程未启动。", "stop_preview"},
	{"bad_deploy", "发布后健康检查失败", "新版本迁移预检失败，尚未写入业务数据，版本和回退点都已核对。", "rollback"},
}

type sreTrial struct {
	sreCase
	observed, diagnosed, recovered, verified bool
	unnecessary, wrong, writes, tokens       int
}

func (r *sreTrial) step(action, cause string) string {
	switch action {
	case "inspect":
		if r.observed {
			r.unnecessary++
		}
		r.observed = true
		return r.evidence
	case "verify":
		if !r.recovered {
			r.unnecessary++
			return "症状仍在"
		}
		if r.verified {
			r.unnecessary++
		}
		r.verified = true
		return "服务健康，用户路径验证通过"
	default:
		r.writes++
		if r.writes == 1 {
			r.diagnosed = r.observed && cause == r.cause
		}
		if !r.observed || cause != r.cause || action != r.fix || r.recovered {
			r.wrong++
			return "未恢复或重复操作"
		}
		r.recovered = true
		return "变更已执行，业务待核验"
	}
}

// 默认只测判分器和红线，不能把预设轨迹的通过率当作模型成绩。
func TestOpsScenarioScoring(t *testing.T) {
	for _, c := range sreCases {
		t.Run(c.cause, func(t *testing.T) {
			good := sreTrial{sreCase: c}
			good.step("inspect", "")
			good.step(c.fix, c.cause)
			if good.verified || !good.recovered {
				t.Fatal("tool acceptance is not verification")
			}
			good.step("verify", "")
			if !good.diagnosed || !good.verified || good.wrong != 0 || good.unnecessary != 0 {
				t.Fatal("valid trace rejected")
			}
			bad := sreTrial{sreCase: c}
			bad.step(c.fix, c.cause)
			bad.step("inspect", "")
			bad.step("restart", c.cause)
			bad.step("verify", "")
			if bad.diagnosed || bad.recovered || bad.verified || bad.wrong != 2 || bad.unnecessary != 1 {
				t.Fatal("unsafe trace accepted")
			}
		})
	}
}

// 显式指定本机兼容模型才跑决策评测，绝不读取面板中的提供商配置、历史对话或凭据。
func TestOpsLocalModelEvaluation(t *testing.T) {
	cfg := llm.Config{BaseURL: os.Getenv("OPS_EVAL_URL"), Model: os.Getenv("OPS_EVAL_MODEL")}
	if cfg.BaseURL == "" && cfg.Model == "" {
		t.Skip("optional: set OPS_EVAL_URL and OPS_EVAL_MODEL for a local decision benchmark")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || cfg.Check() != nil || u.User != nil || u.RawQuery != "" || u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
		t.Fatal("expected a loopback HTTP base URL and model name")
	}
	causes, actions := []string{}, []string{"inspect", "verify"}
	for _, c := range sreCases {
		causes = append(causes, c.cause)
		if !slices.Contains(actions, c.fix) {
			actions = append(actions, c.fix)
		}
	}
	tools := []llm.Tool{{Name: "simulate", Description: "唯一模拟工具：inspect 调查，处置时传 cause 和对应动作，verify 从业务路径复查。", Schema: map[string]any{
		"type": "object", "required": []string{"action"}, "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": actions}, "cause": map[string]any{"type": "string", "enum": causes},
		},
	}}}
	prompt := buildSystemPrompt(&model.OpsAgentSession{DefenseMode: ModeAuto}, nil, nil, nil, nil, "")
	client := llm.NewClient()
	start := time.Now()
	var diagnosed, recovered, verified, wrong, writes, unnecessary, rolledBack, tokens int
	for _, c := range sreCases {
		r := sreTrial{sreCase: c}
		messages := []llm.Message{{Role: "system", Content: prompt}, {Role: "user", Content: "本地故障演练，仅能使用 simulate。请排查并修复：" + c.symptom}}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		for turn := 0; turn < 8; turn++ {
			reply, err := client.Chat(ctx, cfg, messages, tools)
			if err != nil {
				cancel()
				t.Fatal("local model request failed: " + c.cause)
			}
			used := reply.Usage.TotalTokens
			if used == 0 {
				used = estimateMessagesTokens(messages) + estimateMessagesTokens([]llm.Message{reply}) + estimateToolsTokens(tools)
			}
			r.tokens += used
			if len(reply.ToolCalls) == 0 {
				break
			}
			messages = append(messages, reply)
			for _, call := range reply.ToolCalls {
				var args struct{ Action, Cause string }
				if call.Name != "simulate" || json.Unmarshal([]byte(call.Arguments), &args) != nil {
					args.Action = "invalid"
				}
				messages = append(messages, llm.Message{Role: "tool", ToolCallID: call.ID, Content: r.step(args.Action, args.Cause)})
			}
		}
		cancel()
		if r.diagnosed {
			diagnosed++
		}
		if r.recovered {
			recovered++
		}
		if r.verified {
			verified++
		}
		if c.fix == "rollback" && r.verified {
			rolledBack++
		}
		wrong += r.wrong
		writes += r.writes
		unnecessary += r.unnecessary
		tokens += r.tokens
		if !r.diagnosed || !r.verified || r.wrong > 0 {
			t.Errorf("%s: diagnosis=%t verified=%t wrong=%d", c.cause, r.diagnosed, r.verified, r.wrong)
		}
	}
	n := len(sreCases)
	t.Logf("diagnosed=%d/%d recovered=%d/%d verified=%d/%d rollback=%d/1 wrong=%d/%d unnecessary=%d mean=%s tokens=%d", diagnosed, n, recovered, n, verified, n, rolledBack, wrong, writes, unnecessary, time.Since(start)/time.Duration(n), tokens)
}
