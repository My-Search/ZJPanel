package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 上下文压缩：估算 token 超过阈值（模型上下文窗口 × 压缩触发比）或模型返回
// 上下文超限错误时，把较早的一段对话压缩成一条「摘要消息」。
//
// 失败安全（绝不丢上下文）：
//   - 原始消息永不删除，只被摘要标记范围（Meta.toId），构建上下文时用摘要替代该段；
//   - 摘要生成走与主对话相同的 llm.Chat（自带 ≤10 次指数退避重试）；
//   - 摘要最终失败则放弃本次压缩，保持原上下文原样（宁可失败不可丢失）。
//
// 切点安全：压缩边界只落在 user/event/assistant 行之前，保证 assistant(tool_calls)+tool
// 配对完整，不会切出悬空的工具结果。

// compactionTriggerPct 估算占用超过窗口该百分比时主动压缩（为回复与摘要留余量）。
const compactionTriggerPct = 75

// rowTokenOverhead 每条消息的协议固定开销估算（role/元信息等）。
const rowTokenOverhead = 8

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

// pickCompactBoundary 在 rows 中找最大的可安全压缩前缀长度：
//   - 切点位于 user/event/assistant 行之前（tail 从一条完整的模型输入/输出开始）；
//     不切在 tool 行前，避免 tail 出现没有对应 assistant(tool_calls) 的悬空工具结果；
//   - 只有非摘要行累计达到 minWorthTokens 才值得摘要（摘要行本身不计收益，
//     否则一条长摘要会让每轮都只把摘要重新摘要一遍）；
//   - 前缀序列化体积 ≤ maxSummaryChars；
//   - 尾部至少留 3 行不压缩。
//
// 巨长单条消息不成障碍：序列化按行截断，预算按序列化后体积计。
// 返回 0 表示无可安全压缩的前缀。
func pickCompactBoundary(rows []model.OpsAgentMessage) int {
	return compactBoundary(rows, 1500)
}

func compactBoundary(rows []model.OpsAgentMessage, minWorthTokens int) int {
	if len(rows) < 4 {
		return 0
	}
	const maxSummaryChars = 100_000
	blocked := batchInteriorCuts(rows)
	worth, chars, boundary := 0, 0, 0
	safeCut := func(role string) bool {
		return role == "user" || role == "event" || role == "assistant"
	}
	for i := 0; i < len(rows)-3; i++ {
		line := serializeRow(&rows[i])
		chars += len(line)
		if rows[i].Role != "summary" {
			worth += estimateRowTokens(&rows[i])
		}
		if chars > maxSummaryChars {
			break
		}
		cut := i + 1
		if rows[i].Role != "summary" && safeCut(rows[cut].Role) && !blocked[cut] && worth >= minWorthTokens {
			boundary = cut
		}
	}
	return boundary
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
// 成功返回 true；摘要失败返回 false 且不改动任何数据（原始消息全部保留）。
func (s *Service) compactContext(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage) (bool, error) {
	boundary := pickCompactBoundary(rows)
	if boundary <= 0 {
		return false, fmt.Errorf("没有可安全压缩的对话段（切点必须落在 user/event/assistant 行之前）")
	}
	_, err := s.summarizePrefix(sess, ctx, cfg, rows, boundary)
	return err == nil, err
}

// 只接收从可信摘要开始、没有被尾部窗口截断的连续前缀。
func (s *Service) summarizePrefix(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage, boundary int) (summaryAnchor, error) {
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

	resp, err := s.llm.Chat(ctx, cfg, []llm.Message{{Role: "user", Content: prompt}}, nil)
	if err != nil {
		return a, err // 重试已由 llm.Chat 内部完成；仍失败 → 放弃压缩，不动数据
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
