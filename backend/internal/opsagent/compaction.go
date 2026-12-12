package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 上下文压缩：估算 token 超过阈值（模型上下文窗口 × 压缩触发比）或模型返回
// 上下文超限错误时，把较早的一段对话压缩成一条「摘要消息」。
//
// 失败安全（绝不丢原文）：
//   - 原始消息永不删除，只被摘要标记范围（Meta.toId），构建上下文时用摘要替代该段；
//   - 摘要请求按模型窗口的固定比例取输入预算（不是固定字节数），保证摘要本身放得进窗口；
//   - 模型仍报上下文超限时，把压缩段折半后重试，直到放得进为止；
//   - 摘要最终失败也不让会话卡死：写入一条显式的「缺口摘要」（标记 degraded），
//     说明这段原文未能纳入上下文但仍可在会话记录里查看。原文一条不删。
//
// 切点安全：压缩边界只落在 user/event/assistant 行之前，保证 assistant(tool_calls)+tool
// 配对完整，不会切出悬空的工具结果。

// compactionTriggerPct 估算占用超过窗口该百分比时主动压缩（为回复与摘要留余量）。
const compactionTriggerPct = 75

// rowTokenOverhead 每条消息的协议固定开销估算（role/元信息等）。
const rowTokenOverhead = 8

// 摘要请求的输入预算：按模型窗口比例取。固定字节数在多语言/小窗口下要么压不动、
// 要么摘要请求自己就超窗——那会让重建永远失败（会话表现为「无法继续」）。
const (
	summaryInputPct       = 45
	summaryInputCapTokens = 120_000
	summaryInputMinTokens = 4_000
	// 模型报上下文超限时，按安全切点折半重试的次数上限。
	summarySplitRetries = 6
)

// summaryBudgetFor 摘要输入预算（tokens）：窗口的固定比例，并夹在上下限之间。
func summaryBudgetFor(limit int) int {
	if limit <= 0 {
		limit = defaultContextTokens
	}
	b := limit * summaryInputPct / 100
	if b < summaryInputMinTokens {
		b = summaryInputMinTokens
	}
	if b > summaryInputCapTokens {
		b = summaryInputCapTokens
	}
	return b
}

// summaryInputBudget 当前配置下的摘要输入预算；summaryBudget 非零时优先（测试收紧用）。
func (s *Service) summaryInputBudget() int {
	if s.summaryBudget > 0 {
		return s.summaryBudget
	}
	return summaryBudgetFor(s.contextLimit())
}

// estimateTextTokens 轻量估算：非 ASCII 字符（中日韩等）≈1 token，ASCII ≈4 字符/token。
// 无 tokenizer 依赖的启发式，误差 ±20% 量级，足够做压缩触发判断。
func estimateTextTokens(text string) int {
	if text == "" {
		return 0
	}
	cjk, ascii := 0, 0
	for _, r := range text {
		if r > 127 {
			cjk++
		} else {
			ascii++
		}
	}
	return cjk + ascii/4 + 1
}

func estimateRowTokens(r *model.OpsAgentMessage) int {
	n := estimateTextTokens(r.Content) + estimateTextTokens(r.ToolArgs) + estimateTextTokens(r.ToolName)
	if r.Role == "assistant" && r.Meta != "" {
		n += estimateTextTokens(r.Meta)
	}
	return n + rowTokenOverhead
}

func estimateRowsTokens(rows []model.OpsAgentMessage) int {
	n := 0
	for i := range rows {
		n += estimateRowTokens(&rows[i])
	}
	return n
}

func estimateMessagesTokens(msgs []llm.Message) int {
	n := 0
	for i := range msgs {
		m := &msgs[i]
		n += estimateTextTokens(m.Content) + estimateTextTokens(m.ToolCallID) + rowTokenOverhead
		for _, p := range m.Parts {
			if p.Type == "image_url" {
				// 视觉模型的图片 token 与像素相关：按面积估算，设上限避免 4K 图把估算值拉爆。
				w, h := p.Width, p.Height
				if w <= 0 || h <= 0 {
					w, h = 720, 720
				}
				t := (w * h) / 750
				if t < 256 {
					t = 256
				}
				if t > 2000 {
					t = 2000
				}
				n += t
			} else {
				n += estimateTextTokens(p.Text)
			}
		}
		for _, tc := range m.ToolCalls {
			n += estimateTextTokens(tc.Name) + estimateTextTokens(tc.Arguments) + rowTokenOverhead
		}
	}
	return n
}

// pickCompactBoundary 在 rows 中找最大的可安全压缩前缀长度（测试/默认预算用）：
//   - 切点位于 user/event/assistant 行之前（tail 从一条完整的模型输入/输出开始）；
//     不切在 tool 行前，避免 tail 出现没有对应 assistant(tool_calls) 的悬空工具结果；
//   - 只有非摘要行累计达到 minWorthTokens 才值得摘要（摘要行本身不计收益，
//     否则一条长摘要会让每轮都只把摘要重新摘要一遍）；
//   - 前缀序列化后的估算 token ≤ maxInputTokens；
//   - 尾部至少留 3 行不压缩。
//
// 巨长单条消息不成障碍：序列化按行截断，预算按序列化后体积计。
// 返回 0 表示无可安全压缩的前缀。
func pickCompactBoundary(rows []model.OpsAgentMessage) int {
	return compactBoundary(rows, 1500, summaryInputCapTokens)
}

// compactBoundary 在不超过摘要输入预算的前提下找最大的安全前缀。
// maxInputTokens <= 0 表示不设预算（只用于寻找折半后的安全切点）。
func compactBoundary(rows []model.OpsAgentMessage, minWorthTokens, maxInputTokens int) int {
	if len(rows) < 4 {
		return 0
	}
	blocked := batchInteriorCuts(rows)
	worth, est, boundary := 0, 0, 0
	for i := 0; i < len(rows)-3; i++ {
		line := serializeRow(&rows[i])
		est += estimateTextTokens(line)
		if rows[i].Role != "summary" {
			worth += estimateRowTokens(&rows[i])
		}
		if maxInputTokens > 0 && est > maxInputTokens {
			break
		}
		cut := i + 1
		if rows[i].Role != "summary" && isSafeCutRole(rows[cut].Role) && !blocked[cut] && worth >= minWorthTokens {
			boundary = cut
		}
	}
	return boundary
}

// isSafeCutRole 切点只能落在这些行之前：tail 才以一条完整的模型输入/输出开始，
// 不会出现悬空的工具结果。
func isSafeCutRole(role string) bool {
	return role == "user" || role == "event" || role == "assistant"
}

// smallerSafeBoundary 取比 current 更小、且仍落在安全切点上的边界；找不到返回 0。
// 摘要请求被模型拒绝（上下文超限）时用它折半，而不是直接失败。
// 允许缩到 1 条：一条消息也可能是压缩段里放不下的那一部分。
func smallerSafeBoundary(rows []model.OpsAgentMessage, current int) int {
	for target := current / 2; target >= 1; target /= 2 {
		if target >= len(rows) {
			continue
		}
		if target >= 4 {
			if b := compactBoundary(rows[:target], 0, 0); b > 0 && b < current {
				return b
			}
			continue
		}
		if isSafeCutRole(rows[target].Role) {
			return target
		}
	}
	return 0
}

// 标记声明与最后一个匹配结果之间的物理切点，包括夹在旧批次里的用户消息或事件。
func batchInteriorCuts(rows []model.OpsAgentMessage) []bool {
	blocked := make([]bool, len(rows)+1)
	for first := 0; first < len(rows); first++ {
		if rows[first].Role != "assistant" {
			continue
		}
		calls := metaToolCalls(rows[first].Meta)
		if len(calls) == 0 {
			continue
		}
		wanted := make(map[string]string, len(calls))
		seen := map[string]bool{}
		for _, c := range calls {
			wanted[c.ID] = c.Name
		}
		last := first
		next := first + 1
		for ; next < len(rows) && rows[next].Role != "assistant"; next++ {
			r := rows[next]
			if r.Role != "tool" || (r.ToolBatchID != 0 && r.ToolBatchID != rows[first].ID) {
				continue
			}
			key := metaString(r.Meta, "callId")
			if name, ok := wanted[key]; ok && (name == r.ToolName || r.ToolName == "") {
				last = next
				seen[key] = true
			}
		}
		// 缺行的旧批次在下一次 assistant 声明前不能提前断开，尤其不能在分页末尾猜它结束了。
		if len(seen) < len(wanted) {
			last = next - 1
		}
		for cut := first + 1; cut <= last; cut++ {
			blocked[cut] = true
		}
		first = next - 1
	}
	return blocked
}

// serializeRow 单行序列化（每行截断，控制摘要调用自身的体积）。
func serializeRow(r *model.OpsAgentMessage) string {
	line := ""
	switch r.Role {
	case "user":
		line = "[用户] " + r.Content
		if len(r.Attachments) > 0 {
			line += fmt.Sprintf("（附件 %d 个）", len(r.Attachments))
		}
	case "event":
		line = "[事件] " + r.Content
	case "assistant":
		line = "[助手] " + r.Content
		if calls := metaToolCalls(r.Meta); len(calls) > 0 {
			names := make([]string, 0, len(calls))
			for _, c := range calls {
				names = append(names, c.Name)
			}
			line += "（调用工具: " + strings.Join(names, ", ") + "）"
		}
	case "tool":
		line = "[工具:" + r.ToolName + "] " + r.Content
		if len(r.Attachments) > 0 {
			line += fmt.Sprintf("（附件 %d 个）", len(r.Attachments))
		}
	case "summary":
		return "[既有摘要] " + r.Content
	}
	return trunc(strings.TrimSpace(line), 800)
}

// serializeRows 把待压缩消息序列化成摘要输入文本。
func serializeRows(rows []model.OpsAgentMessage, upto int) string {
	var b strings.Builder
	for _, row := range projectToolHistory(rows[:upto]) {
		line := serializeRow(&row)
		if line == "" {
			continue
		}
		fmt.Fprintf(&b, "%s\n", line)
	}
	return b.String()
}

// compactContext 执行一次压缩：序列化较早前缀 → LLM 摘要 → 插入摘要行（标记范围）。
// 成功返回 true；摘要调用失败时写入缺口摘要并返回 true（原文均在，会话可继续）。
func (s *Service) compactContext(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage) (bool, error) {
	boundary := compactBoundary(rows, 1500, s.summaryInputBudget())
	if boundary <= 0 {
		return false, fmt.Errorf("没有可安全压缩的对话段（切点必须落在 user/event/assistant 行之前）")
	}
	_, err := s.compactPrefix(sess, ctx, cfg, rows, boundary)
	return err == nil, err
}

// compactPrefix 压缩 rows[:boundary]；摘要调用彻底失败时写入显式的缺口摘要而不是让会话卡死。
// 原文一条不删：缺口摘要只标记覆盖范围，内容明确提示原始记录仍可查看。
func (s *Service) compactPrefix(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage, boundary int) (summaryAnchor, error) {
	a, err := s.summarizePrefix(sess, ctx, cfg, rows, boundary)
	if err == nil {
		return a, nil
	}
	if ctx.Err() != nil {
		return a, ctx.Err()
	}
	// 鉴权/地址/模型名配错时不要写缺口摘要：用户修好配置就能原样重建，
	// 提前降级反而把原文永久藏在缺口后面。
	if isConfigError(err) {
		return a, err
	}
	slog.Error("上下文摘要生成失败，写入缺口摘要后继续（原文保留）", "session", sess.ID, "rows", boundary, "err", err)
	return s.insertGapSummary(sess, rows, boundary, err)
}

// isConfigError 模型接入配置错误（未授权/地址或模型不存在）：重试和降级都没有意义。
func isConfigError(err error) bool {
	msg := err.Error()
	for _, marker := range []string{" 401", " 403", " 404", "Unauthorized", "invalid_api_key", "model_not_found"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// summarizePrefix 生成摘要；模型报上下文超限时折半压缩段重试，其他错误重试一次。
// 只接收从可信摘要开始、没有被尾部窗口截断的连续前缀。
func (s *Service) summarizePrefix(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage, boundary int) (summaryAnchor, error) {
	cur := boundary
	for i := 0; i < summarySplitRetries+2; i++ {
		a, err := s.summarizePrefixAt(sess, ctx, cfg, rows, cur)
		if err == nil {
			return a, nil
		}
		if ctx.Err() != nil {
			return a, ctx.Err()
		}
		if errors.Is(err, llm.ErrContextLength) {
			next := smallerSafeBoundary(rows, cur)
			if next <= 0 || next >= cur {
				return a, err
			}
			slog.Warn("摘要请求超出模型窗口，缩小压缩段后重试", "session", sess.ID, "from", cur, "to", next)
			cur = next
			continue
		}
		if i > 0 { // 瞬时故障（空闲超时/网络中断）只再试一次，避免长时间卡住
			return a, err
		}
	}
	return summaryAnchor{}, fmt.Errorf("摘要重试次数已用完")
}

// summarizePrefixAt 单次摘要调用：序列化较早前缀 → 模型摘要 → 插入摘要行（标记范围）。
func (s *Service) summarizePrefixAt(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage, boundary int) (summaryAnchor, error) {
	var a summaryAnchor
	text := serializeRows(rows, boundary)
	if strings.TrimSpace(text) == "" {
		return a, fmt.Errorf("待压缩内容为空")
	}
	prompt := "以下是一段 AI 运维智能体与用户的对话记录。请把它压缩成一份要点摘要，供后续对话作为历史上下文使用。必须保留：\n" +
		"1. 用户明确的指令、偏好与交代过的事项；\n" +
		"2. 已确认的关键事实（主机名/路径/域名/版本号/数值等）；\n" +
		"3. 已执行过的操作及其结果（工具名与关键参数）；\n" +
		"4. 未完成的事项与悬而未决的问题。\n" +
		"用简洁的条目输出，不要寒暄，总长不超过 600 字。\n\n对话记录：\n" + text

	// 摘要走流式：非流式客户端的 120 秒整体超时会把大段历史的重建直接判死。
	resp, err := s.llm.ChatStream(ctx, cfg, []llm.Message{{Role: "user", Content: prompt}}, nil, nil)
	if err != nil {
		return a, err
	}
	summary := strings.TrimSpace(resp.Content)
	if summary == "" {
		return a, fmt.Errorf("摘要为空")
	}
	a.summaryCoverage = summaryCoverage{ToID: rows[boundary-1].ID, Count: uint(boundary), Continuous: true}
	if rows[0].Role == "summary" {
		a.Count += metaInt(rows[0].Meta, "count")
		a.Count--
	}
	meta, _ := json.Marshal(a.summaryCoverage)
	row := s.addMessage(sess.ID, "summary", trunc(summary, 4000), string(meta), "", "")
	if row.ID == 0 {
		return a, fmt.Errorf("摘要落库失败")
	}
	a.row = *row
	return a, nil
}

// insertGapSummary 写入一条显式的缺口摘要：覆盖范围照常前进，但内容说明这段原文未被纳入。
func (s *Service) insertGapSummary(sess *model.OpsAgentSession, rows []model.OpsAgentMessage, boundary int, cause error) (summaryAnchor, error) {
	var a summaryAnchor
	a.summaryCoverage = summaryCoverage{ToID: rows[boundary-1].ID, Count: uint(boundary), Continuous: true, Degraded: true}
	if rows[0].Role == "summary" {
		a.Count += metaInt(rows[0].Meta, "count")
		a.Count--
	}
	meta, _ := json.Marshal(a.summaryCoverage)
	row := s.addMessage(sess.ID, "summary", trunc(gapSummaryText(rows, boundary, cause), 4000), string(meta), "", "")
	if row.ID == 0 {
		return a, fmt.Errorf("缺口摘要落库失败")
	}
	a.row = *row
	return a, nil
}

// gapSummaryText 缺口摘要保留最关键的线索：用户明说过的指令与调用过的工具。
// 它不冒充完整摘要，并明确告诉模型/用户原始记录仍在。
func gapSummaryText(rows []model.OpsAgentMessage, boundary int, cause error) string {
	var b strings.Builder
	fmt.Fprintf(&b, "【摘要生成失败】更早的 %d 条原文未能压缩成摘要（%s）。这些原始记录仍完整保存在会话中，可在「下载会话」里查看，不是被删除了。",
		boundary, trunc(oneLine(cause.Error()), 200))
	var said []string
	tools := map[string]bool{}
	var order []string
	for i := 0; i < boundary; i++ {
		r := &rows[i]
		switch r.Role {
		case "user", "event":
			if s := strings.TrimSpace(r.Content); s != "" && len(said) < 5 {
				said = append(said, trunc(oneLine(s), 160))
			}
		case "tool":
			if r.ToolName != "" && !tools[r.ToolName] {
				tools[r.ToolName] = true
				order = append(order, r.ToolName)
			}
		}
	}
	if len(said) > 0 {
		b.WriteString("\n- 该段中的用户指令：\n")
		for _, s := range said {
			b.WriteString("  - " + s + "\n")
		}
	}
	if len(order) > 0 {
		if len(order) > 12 {
			order = order[:12]
		}
		b.WriteString("- 该段调用过的工具：" + strings.Join(order, ", ") + "\n")
	}
	return b.String()
}

// estimateToolsTokens 工具表也占请求上下文（且体积可观），估算必须算进去，
// 否则触发压缩时真实请求往往已经超窗。
func estimateToolsTokens(tools []llm.Tool) int {
	n := 0
	for _, t := range tools {
		n += estimateTextTokens(t.Name) + estimateTextTokens(t.Description) + rowTokenOverhead
		if b, err := json.Marshal(t.Schema); err == nil {
			n += estimateTextTokens(string(b))
		}
	}
	return n
}
