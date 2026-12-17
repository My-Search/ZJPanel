package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 上下文压缩 = Prune（prune.go，可逆裁剪旧工具输出）+ Summarize（结构化摘要）。
//
// 触发与水位（参考 ACode）：
//   - 触发比例按窗口分级：小窗口压缩便宜、早压；大窗口一次摘要要重读历史、代价高，
//     把窗口用满再压（32k 以下 70%，128k 以下 75%，512k 以下 80%，更大 85%）；
//   - 同时不超过「窗口 - 输出预留」，否则压缩还没做完请求就先爆了；
//   - 压到触发阈值的 75% 才收手：贴着阈值收手会让下一轮立刻再压（压缩抖动）。
//
// 摘要输入（保真优先）：
//   - 单条消息先按完整内容序列化；装不进单次请求预算才逐级降采样（32k/8k/2k 字符）；
//   - 摘要请求走流式（非流式的 120 秒整体超时会直接把大段历史的重建判死）；
//   - 模型仍报上下文超限时，把压缩段折半后重试；
//   - 摘要生成后校验「逐字锚点」（路径/命令/报错/标识符/数值），缺失项原样追加，
//     LLM 改写或漏写硬事实也能兜住。
//
// 失败安全（绝不丢原文）：
//   - 原始消息永不删除，只被摘要标记范围（Meta.toId），构建上下文时用摘要替代该段；
//   - 摘要最终失败也不让会话卡死：写入显式的「缺口摘要」（标记 degraded），
//     说明这段原文未能纳入上下文但仍可在会话记录里查看。原文一条不删。
//
// 切点安全：压缩边界只落在 user/event/assistant 行之前，保证 assistant(tool_calls)+tool
// 配对完整，不会切出悬空的工具结果。

const (
	// compactionBufferTokens 触发阈值与窗口上限之间预留的空闲（输出 + 一轮工具结果的突发）。
	compactionBufferTokens = 20_000

	// compactionMinWorthTokens 前缀里非摘要内容不足该值时不值得压
	// （摘要行自身不计收益，否则每轮都只把摘要重新摘要一遍）。
	compactionMinWorthTokens = 1500

	// summaryInputPct 单次摘要请求的输入预算：可用窗口的比例（扣除输出预留）。
	summaryInputPct = 80
	// summaryInputMinTokens 摘要输入下限：工具表本身挤满窗口时也不至于切成几十块。
	summaryInputMinTokens = 2_000

	// summarySplitRetries 模型报上下文超限时，按安全切点折半重试的次数上限。
	summarySplitRetries = 6

	// summaryMaxChars 摘要正文上限（字符）。摘要会长期留在每次请求里，不能无限膨胀。
	summaryMaxChars = 6000

	// keepRecentTokensMax 压缩后保留的尾部原文 token 上限。
	// 条数（400）不等于体积：一条 read_file 返回 200KB 就能顶满窗口。
	keepRecentTokensMax = 120_000
	// keepRecentPct 尾部预算占窗口的比例。
	keepRecentPct = 45

	// compactionTargetPct 目标水位：触发阈值的比例。
	compactionTargetPct = 75

	// pruneTriggerPct Prune 的启用门槛：占用达到触发阈值的该比例才裁旧工具输出，
	// 平时无感（Prune 可逆、免费，但仍会隐藏旧结果，不必过早启用）。
	pruneTriggerPct = 90

	// rowTokenOverhead 每条消息的协议固定开销估算（role/元信息等）。
	rowTokenOverhead = 8

	// summarizeRowMemoryGuardRunes 单条消息序列化的内存护栏：0 档（完整内容）并不真的无限大。
	serializeRowMemoryGuardRunes = 400_000

	// downsampleMinRunes 降采样的最小保留字符数：再小就只剩 marker，没有信息量。
	downsampleMinRunes = 800
	// downsampleHeadPct 降采样保留头部的比例：尾部常是报错与收尾结论，不能整段丢。
	downsampleHeadPct = 60
)

// summaryRowCaps 摘要输入的单条消息字符上限阶梯：先完整内容，装不进才降级。
// 顺序即优先级；每级都先试「单次请求」，因为完整脉络优于分块/截断。
// 0 表示不截断（只受 serializeRowMemoryGuardRunes 约束）。
var summaryRowCaps = []int{0, 32_000, 8_000, 2_000}

// compactionTriggerRatioPct 按窗口大小返回触发比例（百分数）。
func compactionTriggerRatioPct(limit int) int {
	switch {
	case limit < 32_000:
		return 70
	case limit < 128_000:
		return 75
	case limit < 512_000:
		return 80
	default:
		return 85
	}
}

// compactionReserve 为输出与突发工具结果预留的空闲：窗口的 1/8，且不超过 20k。
func compactionReserve(limit int) int {
	if limit <= 0 {
		return 0
	}
	r := limit / 8
	if r > compactionBufferTokens {
		r = compactionBufferTokens
	}
	return r
}

// compactionThresholdTokens 触发压缩的 token 阈值；limit<=0 时返回 0（不按 token 触发）。
func compactionThresholdTokens(limit int) int {
	if limit <= 0 {
		return 0
	}
	ratioBased := limit * compactionTriggerRatioPct(limit) / 100
	if hard := limit - compactionReserve(limit); hard < ratioBased {
		return hard
	}
	return ratioBased
}

// compactionTargetTokens 压缩后应达到的目标水位：阈值的 75%，留出余量避免抖动。
func compactionTargetTokens(limit int) int {
	t := compactionThresholdTokens(limit)
	if t <= 0 {
		return 0
	}
	return t * compactionTargetPct / 100
}

// keepRecentTokens 压缩后尾部原文的 token 预算。
//
// 取三者最小值：固定上限、窗口的 45%、目标水位的 3/4（尾部自己就超过目标水位时，
// 压缩永远收不了手——小窗口尤其明显）。
func keepRecentTokens(limit int) int {
	if limit <= 0 {
		return 0
	}
	keep := limit * keepRecentPct / 100
	if target := compactionTargetTokens(limit); target > 0 && keep > target*3/4 {
		keep = target * 3 / 4
	}
	if keep > keepRecentTokensMax {
		keep = keepRecentTokensMax
	}
	return keep
}

// summaryBudgetFor 摘要输入预算（tokens）：可用窗口的 80%，夹在 [2k, 窗口] 之间。
func summaryBudgetFor(limit int) int {
	if limit <= 0 {
		limit = defaultContextTokens
	}
	usable := limit - compactionReserve(limit)
	if usable <= 0 {
		usable = limit
	}
	b := usable * summaryInputPct / 100
	if b < summaryInputMinTokens {
		b = summaryInputMinTokens
	}
	if b > limit {
		b = limit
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

// summaryPlan 一次压缩的切点与单条消息的序列化口径。
type summaryPlan struct {
	boundary int
	capRunes int
}

// planSummary 找可压缩前缀：从「完整内容」开始，每个口径找一个不超过预算的最大安全切点；
// 完整内容都放不下（单条就超预算）才降级到更小的单条上限。
//
// 切点还会被「尾部预算」钳制：最近的 keepRecentTokens 不该被吞进摘要（否则压缩完只剩
// 最后几行原文，近段细节全在摘要里）。整窗不足预算或找不到安全切点时以可推进为先。
func (s *Service) planSummary(rows []model.OpsAgentMessage, minWorthTokens int) (summaryPlan, bool) {
	budget := s.summaryInputBudget()
	keepCap := s.tailBoundary(rows)
	for _, capRunes := range summaryRowCaps {
		b := compactBoundary(rows, minWorthTokens, budget, capRunes)
		if b <= 0 {
			continue
		}
		orig := b
		if keepCap > 0 && b > keepCap {
			if capped := highestSafeCut(rows, keepCap); capped > 0 {
				b = capped
			}
		}
		// 切点前缀必须至少覆盖一条原文：只有既有摘要一行的前缀（boundary=1）不能摘要，
		// 否则新摘要的 toId 指向摘要行，validCoverage 不认，窗口会塌缩成只剩摘要。
		if !validSummaryCut(rows, b) {
			b = orig
		}
		// 尾部预算把切点压得太小时不值得为几行内容发一次摘要请求：
		// 宁可多留一点尾部（退回未钳制的切点），也不要反复发小摘要。
		// 收益只算原文行（既有摘要不计），避免「只把旧摘要再摘要一遍」也算达标。
		if minWorthTokens > 0 && nonSummaryTokens(rows[:b]) < minWorthTokens {
			b = orig
		}
		return summaryPlan{boundary: b, capRunes: capRunes}, true
	}
	return summaryPlan{}, false
}

// validSummaryCut 切点前缀必须覆盖至少一条原文行。
// rows 首行可能是既有摘要（role=summary），切在它之后就只剩摘要进入新摘要，
// 新摘要的 toId 会指向摘要行而非原文，validCoverage 会判为非法，窗口锚点随之错乱。
func validSummaryCut(rows []model.OpsAgentMessage, cut int) bool {
	if cut <= 0 || cut > len(rows) {
		return false
	}
	return rows[cut-1].Role != "summary"
}

// nonSummaryTokens 统计前缀里原文行的估算 token（不计摘要行自身）。
func nonSummaryTokens(rows []model.OpsAgentMessage) int {
	n := 0
	for i := range rows {
		if rows[i].Role != "summary" {
			n += estimateRowTokens(&rows[i])
		}
	}
	return n
}

// tailBoundary 尾部预算对应的切点上限：从最新往旧累计，凑够 keepRecentTokens 的行起点。
// 返回 0 表示不限制（整窗都装得进 keep 预算：行数溢出时仍要能压缩）。
func (s *Service) tailBoundary(rows []model.OpsAgentMessage) int {
	keep := keepRecentTokens(s.contextLimit())
	if keep <= 0 {
		return 0
	}
	tail := 0
	for i := len(rows) - 1; i > 0; i-- {
		tail += estimateRowTokens(&rows[i])
		if tail >= keep {
			return i
		}
	}
	return 0
}

// highestSafeCut 不超过 upto 的最高安全切点（工具批次内部与 tool 行前不能切）。
func highestSafeCut(rows []model.OpsAgentMessage, upto int) int {
	if upto >= len(rows) {
		upto = len(rows) - 1
	}
	blocked := batchInteriorCuts(rows)
	for cut := upto; cut >= 1; cut-- {
		if !validSummaryCut(rows, cut) {
			continue
		}
		if isSafeCutRole(rows[cut].Role) && !blocked[cut] {
			return cut
		}
	}
	return 0
}

// pickCompactBoundary 在 rows 中找最大的可安全压缩前缀长度（测试/默认预算用）：
//   - 切点位于 user/event/assistant 行之前（tail 从一条完整的模型输入/输出开始）；
//     不切在 tool 行前，避免 tail 出现没有对应 assistant(tool_calls) 的悬空工具结果；
//   - 只有非摘要行累计达到 minWorthTokens 才值得摘要；
//   - 前缀序列化后的估算 token ≤ maxInputTokens；
//   - 尾部至少留 3 行不压缩。
//
// 返回 0 表示无可安全压缩的前缀。
func pickCompactBoundary(rows []model.OpsAgentMessage) int {
	return compactBoundary(rows, compactionMinWorthTokens, 120_000, 0)
}

// compactBoundary 在不超过摘要输入预算的前提下找最大的安全前缀。
// maxInputTokens <= 0 表示不设预算（只用于寻找折半后的安全切点）。
// capRunes 是单条消息的序列化字符上限（0 = 完整内容，仅受内存护栏约束）。
func compactBoundary(rows []model.OpsAgentMessage, minWorthTokens, maxInputTokens, capRunes int) int {
	if len(rows) < 4 {
		return 0
	}
	blocked := batchInteriorCuts(rows)
	worth, est, boundary := 0, 0, 0
	for i := 0; i < len(rows)-3; i++ {
		est += estimateTextTokens(serializeRowCap(&rows[i], capRunes))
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
			if b := compactBoundary(rows[:target], 0, 0, 0); b > 0 && b < current {
				return b
			}
			continue
		}
		if validSummaryCut(rows, target) && isSafeCutRole(rows[target].Role) {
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

// serializeRowCap 单行序列化；capRunes 为单条字符上限（0 = 完整内容，仅受内存护栏约束）。
func serializeRowCap(r *model.OpsAgentMessage, capRunes int) string {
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
		// 既有摘要本身就是压缩产物，原样带入下一轮摘要（不再二次截断）。
		return "[既有摘要] " + r.Content
	default:
		return ""
	}
	line = strings.TrimSpace(line)
	if capRunes <= 0 {
		capRunes = serializeRowMemoryGuardRunes
	}
	return downsampleText(line, capRunes)
}

// downsampleText 单条消息降采样：保留头部 60%、尾部 40%，中段明确标注省略。
// 头部是路径与结构，尾部是报错与收尾结论——直接截断会把两端关键信息一起丢掉。
//
// 用字节偏移切 rune 边界而不好把整串转成 []rune：用户可能粘 10MB 日志，
// 转 []rune 会瞬时长出 4 倍内存。
func downsampleText(s string, capRunes int) string {
	if capRunes <= 0 {
		return s
	}
	// rune 数 ≤ 字节数；字节数都不超上限时必然不用裁。
	if len(s) <= capRunes {
		return s
	}
	if capRunes < downsampleMinRunes {
		capRunes = downsampleMinRunes
	}
	head := capRunes * downsampleHeadPct / 100
	tail := capRunes - head
	headEnd := byteOffsetAfterRunes(s, head)
	tailStart := byteOffsetBeforeLastRunes(s, tail)
	if tailStart < headEnd {
		tailStart = headEnd
	}
	omitted := utf8.RuneCountInString(s[headEnd:tailStart])
	var b strings.Builder
	b.WriteString(s[:headEnd])
	fmt.Fprintf(&b, "\n…[省略 %d 字符]…\n", omitted)
	b.WriteString(s[tailStart:])
	return b.String()
}

// byteOffsetAfterRunes 前 n 个 rune 之后的字节偏移（落在 rune 边界，不会切出非法 UTF-8）。
func byteOffsetAfterRunes(s string, n int) int {
	if n <= 0 {
		return 0
	}
	count := 0
	for i := range s {
		if count == n {
			return i
		}
		count++
	}
	return len(s)
}

// byteOffsetBeforeLastRunes 最后 n 个 rune 之前的字节偏移。
func byteOffsetBeforeLastRunes(s string, n int) int {
	if n <= 0 {
		return len(s)
	}
	off := len(s)
	for ; n > 0 && off > 0; n-- {
		_, size := utf8.DecodeLastRuneInString(s[:off])
		off -= size
	}
	return off
}

// serializeRows 把待压缩消息序列化成摘要输入文本。
func serializeRows(rows []model.OpsAgentMessage, upto, capRunes int) string {
	var b strings.Builder
	for _, row := range projectToolHistory(rows[:upto]) {
		line := serializeRowCap(&row, capRunes)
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
	plan, ok := s.planSummary(rows, compactionMinWorthTokens)
	if !ok {
		return false, fmt.Errorf("没有可安全压缩的对话段（切点必须落在 user/event/assistant 行之前）")
	}
	_, err := s.compactPrefix(sess, ctx, cfg, rows, plan)
	return err == nil, err
}

// compactPrefix 压缩 plan.boundary 之前的内容；摘要调用彻底失败时写入显式的缺口摘要
// 而不是让会话卡死。原文一条不删：缺口摘要只标记覆盖范围，内容明确提示原始记录仍可查看。
func (s *Service) compactPrefix(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage, plan summaryPlan) (summaryAnchor, error) {
	if !validSummaryCut(rows, plan.boundary) {
		return summaryAnchor{}, fmt.Errorf("压缩切点无效：前缀必须覆盖至少一条原文，不能只重新摘要既有摘要")
	}
	a, err := s.summarizePrefix(sess, ctx, cfg, rows, plan)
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
	slog.Error("上下文摘要生成失败，写入缺口摘要后继续（原文保留）", "session", sess.ID, "rows", plan.boundary, "err", err)
	return s.insertGapSummary(sess, rows, plan.boundary, err)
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
func (s *Service) summarizePrefix(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage, plan summaryPlan) (summaryAnchor, error) {
	cur := plan
	for i := 0; i < summarySplitRetries+2; i++ {
		a, err := s.summarizePrefixAt(sess, ctx, cfg, rows, cur)
		if err == nil {
			return a, nil
		}
		if ctx.Err() != nil {
			return a, ctx.Err()
		}
		if errors.Is(err, llm.ErrContextLength) {
			next := smallerSafeBoundary(rows, cur.boundary)
			if next <= 0 || next >= cur.boundary {
				return a, err
			}
			slog.Warn("摘要请求超出模型窗口，缩小压缩段后重试", "session", sess.ID, "from", cur.boundary, "to", next)
			cur.boundary = next
			continue
		}
		if i > 0 { // 瞬时故障（空闲超时/网络中断）只再试一次，避免长时间卡住
			return a, err
		}
	}
	return summaryAnchor{}, fmt.Errorf("摘要重试次数已用完")
}

// summarizePrefixAt 单次摘要调用：序列化较早前缀 → 模型摘要 → 校验逐字锚点 → 插入摘要行。
func (s *Service) summarizePrefixAt(sess *model.OpsAgentSession, ctx context.Context, cfg llm.Config, rows []model.OpsAgentMessage, plan summaryPlan) (summaryAnchor, error) {
	var a summaryAnchor
	text := serializeRows(rows, plan.boundary, plan.capRunes)
	if strings.TrimSpace(text) == "" {
		return a, fmt.Errorf("待压缩内容为空")
	}
	// 锚点从原文抽取（不是从序列化后可能已降采样的文本），保证硬事实不因截断而消失。
	anchors := extractFidelityAnchors(rows[:plan.boundary])
	prompt := summaryRequestPrompt(anchors) + text

	// 摘要走流式：非流式客户端的 120 秒整体超时会把大段历史的重建直接判死。
	resp, err := s.llm.ChatStream(ctx, cfg, []llm.Message{{Role: "user", Content: prompt}}, nil, nil)
	if err != nil {
		return a, err
	}
	summary := strings.TrimSpace(resp.Content)
	if summary == "" {
		return a, fmt.Errorf("摘要为空")
	}
	// 正文先封顶，再把 LLM 漏掉的硬事实逐字补回（锚点不能被截断吃掉）。
	summary = trunc(summary, summaryMaxChars)
	summary = appendMissingAnchors(summary, missingAnchors(summary, anchors))

	a.summaryCoverage = summaryCoverage{ToID: rows[plan.boundary-1].ID, Count: uint(plan.boundary), Continuous: true}
	if rows[0].Role == "summary" {
		a.Count += metaInt(rows[0].Meta, "count")
		a.Count--
	}
	meta, _ := json.Marshal(a.summaryCoverage)
	row := s.addMessage(sess.ID, "summary", summary, string(meta), "", "")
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
