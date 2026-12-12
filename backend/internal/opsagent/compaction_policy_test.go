package opsagent

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// 触发比例按窗口分级：小窗口早压，大窗口用满再压。
func TestCompactionTriggerRatioTiers(t *testing.T) {
	cases := []struct {
		limit int
		want  int
	}{
		{1, 70}, {31_999, 70},
		{32_000, 75}, {127_999, 75},
		{128_000, 80}, {511_999, 80},
		{512_000, 85}, {1_000_000, 85},
	}
	for _, c := range cases {
		if got := compactionTriggerRatioPct(c.limit); got != c.want {
			t.Errorf("窗口 %d 的触发比例应为 %d%%，实际 %d%%", c.limit, c.want, got)
		}
	}
}

// 阈值、目标水位与尾部预算：目标水位是阈值的 75%，避免压完立刻再压。
func TestCompactionBudgetDerivation(t *testing.T) {
	cases := []struct {
		limit, threshold, target, keep int
	}{
		{300_000, 240_000, 180_000, 120_000}, // 120k 固定上限生效
		{500_000, 400_000, 300_000, 120_000},
		{1_000_000, 850_000, 637_500, 120_000},
		{32_000, 24_000, 18_000, 13_500},
		{20_000, 14_000, 10_500, 7_875},
	}
	for _, c := range cases {
		if got := compactionThresholdTokens(c.limit); got != c.threshold {
			t.Errorf("窗口 %d 的阈值应为 %d，实际 %d", c.limit, c.threshold, got)
		}
		if got := compactionTargetTokens(c.limit); got != c.target {
			t.Errorf("窗口 %d 的目标水位应为 %d，实际 %d", c.limit, c.target, got)
		}
		if got := keepRecentTokens(c.limit); got != c.keep {
			t.Errorf("窗口 %d 的尾部预算应为 %d，实际 %d", c.limit, c.keep, got)
		}
	}
	if compactionThresholdTokens(0) != 0 || compactionTargetTokens(0) != 0 || keepRecentTokens(0) != 0 {
		t.Fatal("未配置窗口时不应产生 token 预算")
	}
}

// 摘要输入预算 = 可用窗口（扣除输出预留）的 80%。
func TestSummaryBudgetUsesUsableWindow(t *testing.T) {
	cases := map[int]int{300_000: 224_000, 100_000: 70_000, 10_000: 7_000}
	for limit, want := range cases {
		if got := summaryBudgetFor(limit); got != want {
			t.Errorf("窗口 %d 的摘要预算应为 %d，实际 %d", limit, want, got)
		}
	}
	if got := summaryBudgetFor(0); got != summaryBudgetFor(defaultContextTokens) {
		t.Fatalf("未配置窗口时应回落到默认窗口预算，实际 %d", got)
	}
}

// 第一档必须用完整内容：以前一律截到 800 字符，会把路径、参数和结论一起截掉。
func TestSummaryLadderKeepsFullContentWhenItFits(t *testing.T) {
	s := &Service{summaryBudget: 20_000, db: testDB(t)}
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "HEAD " + cjk(5000) + " TAILMARK"},
		{Role: "assistant"},
		{Role: "user"},
		{Role: "assistant"},
		{Role: "user"},
	}
	plan, ok := s.planSummary(rows, 0)
	if !ok || plan.capRunes != 0 {
		t.Fatalf("内容装得下时应选择完整序列化（capRunes=0），得到 ok=%t plan=%+v", ok, plan)
	}
	text := serializeRows(rows, plan.boundary, plan.capRunes)
	if !strings.Contains(text, "TAILMARK") {
		t.Fatal("完整内容序列化不应丢失尾部")
	}
}

// 单条就超过单次请求预算时，逐级降采样（保头保尾），而不是放弃压缩。
func TestSummaryLadderDownsamplesOversizedRows(t *testing.T) {
	s := &Service{summaryBudget: 2_100, db: testDB(t)}
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "HEAD " + cjk(20_000) + " TAILMARK"},
		{Role: "assistant"},
		{Role: "user"},
		{Role: "assistant"},
		{Role: "user"},
	}
	plan, ok := s.planSummary(rows, 0)
	if !ok || plan.capRunes != 2_000 {
		t.Fatalf("超大单条应降到 2000 字符档，得到 ok=%t plan=%+v", ok, plan)
	}
	text := serializeRows(rows, plan.boundary, plan.capRunes)
	if !strings.Contains(text, "HEAD") || !strings.Contains(text, "TAILMARK") {
		t.Fatal("降采样必须保头保尾（头部是路径，尾部是结论/报错）")
	}
	if !strings.Contains(text, "省略") {
		t.Fatal("降采样应明确标注省略了多少字符")
	}
	if estimateTextTokens(text) > s.summaryBudget {
		t.Fatalf("降采样后仍超出预算: %d > %d", estimateTextTokens(text), s.summaryBudget)
	}
}

// 降采样按 rune 边界切分：不能切出非法 UTF-8，也不能只留头部。
func TestDownsampleTextKeepsValidUTF8AndBothEnds(t *testing.T) {
	src := "头" + strings.Repeat("数", 5000) + "🙂尾"
	out := downsampleText(src, 800)
	if !utf8.ValidString(out) {
		t.Fatal("降采样后仍是合法 UTF-8")
	}
	parts := strings.SplitN(out, "\n…[省略 ", 2)
	if len(parts) != 2 {
		t.Fatalf("缺少省略标记: %q", out[:40])
	}
	rest := strings.SplitN(parts[1], "]…\n", 2)
	if len(rest) != 2 {
		t.Fatalf("省略标记格式不对: %q", parts[1][:40])
	}
	head, tail := parts[0], rest[1]
	if !strings.HasPrefix(head, "头") || !strings.HasSuffix(tail, "🙂尾") {
		t.Fatal("必须同时保留头部与尾部")
	}
	if n := utf8.RuneCountInString(head); n != 480 {
		t.Fatalf("头部应为 60%%×800=480 rune，实际 %d", n)
	}
	if n := utf8.RuneCountInString(tail); n != 320 {
		t.Fatalf("尾部应为 40%%×800=320 rune，实际 %d", n)
	}
	if downsampleText("短文本", 800) != "短文本" {
		t.Fatal("不足上限的文本不应变化")
	}
}

// 尾部预算：压缩切点不能把最近 keepRecentTokens 的原文也吞进摘要。
func TestPlanSummaryKeepsRecentTailBudget(t *testing.T) {
	s := &Service{db: testDB(t)} // 未配置窗口时按默认 300k
	rows := make([]model.OpsAgentMessage, 0, 400)
	for i := 0; i < 400; i++ {
		rows = append(rows, model.OpsAgentMessage{Role: "user", Content: cjk(499)})
	}
	plan, ok := s.planSummary(rows, 0)
	if !ok {
		t.Fatal("整窗装得进摘要预算时应能找到切点")
	}
	if plan.boundary >= len(rows)-3 {
		t.Fatalf("切点应被尾部预算钳制，实际切到 %d/%d", plan.boundary, len(rows))
	}
	keep := keepRecentTokens(s.contextLimit())
	if got := estimateRowsTokens(rows[plan.boundary:]); got < keep {
		t.Fatalf("留下的尾部应不少于 keep 预算 %d，实际 %d", keep, got)
	}
}

// 摘要提示词必须带上从原文抽取的硬事实；模型漏写时逐字补回摘要。
func TestCompactionSummaryCarriesVerbatimAnchors(t *testing.T) {
	s, requests := windowModel(t, false)
	sess := mustCreateSession(t, s, "锚点", "running", nil)
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "请检查 /etc/nginx/nginx.conf，站点监听 8443"},
		{Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{llmCall("c1", "read_file", `{"path":"/etc/nginx/nginx.conf"}`)})},
		{Role: "tool", Meta: metaToolJSON("c1"), ToolName: "read_file", Content: "server { listen 8443; }"},
		{Role: "user", Content: "继续"},
		{Role: "assistant", Content: "好的"},
	}
	cfg, err := s.LLMDetail()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.compactPrefix(sess, context.Background(), cfg, rows, summaryPlan{boundary: 3}); err != nil {
		t.Fatalf("压缩失败: %v", err)
	}
	prompts := requests()
	if len(prompts) != 1 || !strings.Contains(prompts[0].text(), "/etc/nginx/nginx.conf") {
		t.Fatalf("摘要请求应带上逐字事实清单，实际请求: %+v", prompts)
	}
	var row model.OpsAgentMessage
	if err := s.db.Where("session_id = ? AND role = ?", sess.ID, "summary").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(row.Content, "## 逐字事实") {
		t.Fatalf("模型漏写的硬事实应追加到摘要末尾: %s", row.Content)
	}
	for _, want := range []string{"/etc/nginx/nginx.conf", "8443"} {
		if !strings.Contains(row.Content, want) {
			t.Fatalf("摘要缺少硬事实 %q: %s", want, row.Content)
		}
	}
	if row.Content == fakeSummary(1) {
		t.Fatal("摘要不应只有模型回执（锚点校验未生效）")
	}
}
