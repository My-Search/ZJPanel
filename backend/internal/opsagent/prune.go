package opsagent

import (
	"log/slog"
	"sort"

	"zjpanel/backend/internal/model"
)

// Prune：只裁剪「发给模型的请求视图」里较旧的工具输出，把内容换成占位符。
//
// 为什么先 Prune 再 Summarize：旧工具输出（日志、目录清单、命令回显）通常是上下文里
// 体积最大、时效性最差的部分。裁剪它们不动消息结构、不动角色顺序，可逆（库里原文仍在），
// 比立刻做一次有损摘要便宜得多。
//
// 规则（参考 ACode / OpenCode）：
//   - 从最新往旧累计工具输出 token，最近一轮完整保护（不计入候选）；
//   - 保护线内的输出不动：protect = min(40k, 窗口的一半)；
//   - 超出保护线的输出按工具重要性分组：低重要性先裁、同类先裁大的；高重要性最后裁、先裁小的；
//   - 累计可释放量不足 min(20k, 窗口的 10%) 时放弃本次裁剪（避免为了几 KB 大动干戈）；
//   - 白名单工具的输出永不裁剪（记忆、知识库、待办、提问、子代理回执这类"结论型"内容）。
//
// 只改请求视图：返回的是浅拷贝切片，库里的 ops_agent_messages 不会被写回。

const (
	// pruneProtectTokens 保护线默认值：最近这么多 token 的工具输出保持完整。
	pruneProtectTokens = 40_000
	// pruneProtectRatio 保护线占窗口的比例（取较小者，小窗口才能触发）。
	pruneProtectRatio = 2 // limit/pruneProtectRatio

	// pruneMinimumTokens 最小收益默认值：释放不足这么多 token 就不裁。
	pruneMinimumTokens = 20_000
	// pruneMinimumRatio 最小收益占窗口的比例。
	pruneMinimumRatio = 10

	// toolPrunePlaceholder 裁剪后的占位符。明确告诉模型"内容被裁剪、原文仍在"，
	// 避免它把空结果误当成"工具没返回"。
	toolPrunePlaceholder = "（旧工具输出已裁剪以释放上下文；完整记录仍保存在会话中，需要时可重新调用工具读取）"
)

// pruneProtectedTools 输出永不裁剪的工具：它们的结果是结论（用户答复、子代理结论、
// 长期记忆与知识库），体积小、复用价值高。
var pruneProtectedTools = map[string]bool{
	"memory_save":   true,
	"memory_search": true,
	"memory_forget": true,
	"kb_search":     true,
	"kb_read":       true,
	"ask_user":      true,
	"subagent":      true,
	"subagent_wait": true,
	"subagent_list": true,
	"await":         true,
	"cancel":        true,
	"todo_write":    true,
	"todo_read":     true,
	"skill":         true,
	"extmcp_list":   true,
	"extmcp_import": true,
	"extmcp_remove": true,
	"extmcp_sync":   true,
	"plugin_manage": true,
}

// toolImportance 工具输出的重要性：数字越小越重要，裁剪时越靠后。
// 只覆盖差异明显的工具，其余走默认值。
var toolImportance = map[string]int{
	// 文件读取/搜索：结论所依赖的原始证据，最后才裁。
	"read_file": 0, "grep": 0, "glob": 0, "fs_list": 0, "fs_read": 0, "fs_browse": 0,
	// 写入/编辑：回执是变更凭证。
	"write_file": 1, "edit_file": 1,
	// 命令执行/数据库查询：回显与结果集通常体积大、可重跑。
	"host_exec": 3, "ssh_exec": 3, "dbadmin_query": 3,
	// 浏览器操作：快照最易过期。
	"browser_admin": 4,
}

const defaultToolImportance = 2

// pruneResult 一次裁剪的结果（供日志/诊断）。
type pruneResult struct {
	count       int
	freedTokens int
}

type pruneCandidate struct {
	index      int
	tokens     int
	importance int
}

// pruneToolOutputs 按上述规则裁剪旧工具输出；返回新的切片（内容未变时原样返回）。
func pruneToolOutputs(rows []model.OpsAgentMessage, limit int) ([]model.OpsAgentMessage, pruneResult) {
	if limit <= 0 || len(rows) == 0 {
		return rows, pruneResult{}
	}
	protectLine := limit / pruneProtectRatio
	if protectLine > pruneProtectTokens {
		protectLine = pruneProtectTokens
	}
	minGain := limit / pruneMinimumRatio
	if minGain > pruneMinimumTokens {
		minGain = pruneMinimumTokens
	}

	names := toolNamesByCallID(rows)
	// 最近一轮（从最后一条 user/event 往后的全部行）整体不动。
	lastTurn := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Role == "user" || rows[i].Role == "event" {
			lastTurn = i
			break
		}
	}
	var low, high []pruneCandidate
	accumulated := 0
	for i := lastTurn - 1; i >= 0; i-- {
		r := &rows[i]
		if r.Role != "tool" || isPrunedContent(r.Content) {
			continue
		}
		name := r.ToolName
		if name == "" {
			name = names[metaString(r.Meta, "callId")]
		}
		if pruneProtectedTools[name] {
			continue
		}
		tokens := estimateTextTokens(r.Content)
		if tokens <= 0 {
			continue
		}
		accumulated += tokens
		if accumulated <= protectLine {
			continue
		}
		c := pruneCandidate{index: i, tokens: tokens, importance: toolImportanceOf(name)}
		if c.importance <= 1 {
			high = append(high, c)
		} else {
			low = append(low, c)
		}
	}

	// 低重要性先裁（先裁大的），高重要性最后裁（先裁小的），尽量保住信息量高的结果。
	sort.SliceStable(low, func(i, j int) bool { return low[i].tokens > low[j].tokens })
	sort.SliceStable(high, func(i, j int) bool { return high[i].tokens < high[j].tokens })

	picked := make([]pruneCandidate, 0, len(low)+len(high))
	freed := 0
	for _, c := range low {
		if freed >= minGain {
			break
		}
		picked = append(picked, c)
		freed += c.tokens
	}
	if freed < minGain {
		for _, c := range high {
			picked = append(picked, c)
			freed += c.tokens
			if freed >= minGain {
				break
			}
		}
	}
	if freed < minGain {
		return rows, pruneResult{}
	}

	out := make([]model.OpsAgentMessage, len(rows))
	copy(out, rows)
	for _, c := range picked {
		out[c.index].Content = toolPrunePlaceholder
	}
	return out, pruneResult{count: len(picked), freedTokens: freed}
}

// shouldPrune 请求视图占用达到触发阈值的 90% 才启用 Prune（平时无感）。
func shouldPrune(rows []model.OpsAgentMessage, limit int) bool {
	threshold := compactionThresholdTokens(limit)
	if threshold <= 0 {
		return false
	}
	return estimateRowsTokens(rows)*100 >= threshold*pruneTriggerPct
}

// pruneRequestView 构建请求视图前统一入口：仅在越过门槛时裁剪，并留下诊断日志。
func pruneRequestView(rows []model.OpsAgentMessage, limit int) []model.OpsAgentMessage {
	if !shouldPrune(rows, limit) {
		return rows
	}
	pruned, res := pruneToolOutputs(rows, limit)
	if res.count > 0 {
		slog.Debug("已裁剪旧工具输出以释放上下文（原文保留）",
			"rows", res.count, "freedTokens", res.freedTokens)
	}
	return pruned
}

func isPrunedContent(s string) bool { return s == toolPrunePlaceholder }

// toolImportanceOf 查表；支持前缀匹配（插件工具名常带命名空间前缀）。
func toolImportanceOf(name string) int {
	if name == "" {
		return defaultToolImportance
	}
	if v, ok := toolImportance[name]; ok {
		return v
	}
	bestKey, bestVal := "", defaultToolImportance
	for k, v := range toolImportance {
		if len(k) > len(bestKey) && len(name) >= len(k) && name[:len(k)] == k {
			bestKey, bestVal = k, v
		}
	}
	return bestVal
}

// toolNamesByCallID 一次构建 callId → 工具名索引（避免每条工具结果向前扫描声明，O(n²)）。
func toolNamesByCallID(rows []model.OpsAgentMessage) map[string]string {
	names := map[string]string{}
	for i := range rows {
		if rows[i].Role != "assistant" {
			continue
		}
		for _, c := range metaToolCalls(rows[i].Meta) {
			if c.ID != "" {
				names[c.ID] = c.Name
			}
		}
	}
	return names
}
