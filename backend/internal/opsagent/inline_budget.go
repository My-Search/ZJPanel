package opsagent

import "strings"

// 单条消息的上下文预算与截断。
//
// 为什么需要：压缩只能处理「较早的」前缀，最新一条消息永远要原样发给模型。
// 如果用户粘贴了超长日志、或文本附件内联后单条就超过模型窗口，任何压缩都救不回来
// ——表现为每轮都「上下文超限且自动压缩失败」。
//
// 这里只截断「发给模型的视图」，落库的原文不变，会话导出仍能看到完整内容。

// inlineMessageBudget 单条消息正文的 token 预算（窗口的 1/3，至少 2048）。
func (s *Service) inlineMessageBudget() int {
	return inlineMessageBudgetFor(s.contextLimit())
}

// inlineMessageBudgetFor 纯函数版：buildContext 里只读一次配置，避免 400 条消息引来几百次 SQL。
func inlineMessageBudgetFor(limit int) int {
	if limit <= 0 {
		limit = defaultContextTokens
	}
	budget := limit / 3
	if budget < 2048 {
		budget = 2048
	}
	return budget
}

// clampInlinedContent 按估算 token 把正文截到单条预算内，并明确告知模型/用户被截断。
func (s *Service) clampInlinedContent(text string) string {
	return clampInlinedContent(text, s.inlineMessageBudget())
}

// clampInlinedContent 与 Service 解耦：buildContext 每条消息循环里只有一次配置读取。
func clampInlinedContent(text string, budget int) string {
	if estimateTextTokens(text) <= budget {
		return text
	}
	cut := truncateTextToTokens(text, budget-64)
	if strings.TrimSpace(cut) == "" {
		return text
	}
	return cut + "\n…（内容超过单条消息的上下文预算，已截断；完整内容仍保存在会话记录中，需要时可让工具分段读取）"
}

// truncateTextToTokens 按估算 token 截断文本：非 ASCII 记 1 token，ASCII 记 1/4 token。
// 只在 rune 边界切，不会产生非法 UTF-8。
func truncateTextToTokens(text string, budget int) string {
	if budget <= 0 {
		return ""
	}
	left := budget * 4
	for i, r := range text {
		cost := 1
		if r > 127 {
			cost = 4
		}
		if left < cost {
			return text[:i]
		}
		left -= cost
	}
	return text
}
