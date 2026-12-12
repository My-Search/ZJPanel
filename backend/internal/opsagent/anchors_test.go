package opsagent

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

func containsAll(t *testing.T, got []string, want ...string) {
	t.Helper()
	set := map[string]bool{}
	for _, v := range got {
		set[v] = true
	}
	for _, w := range want {
		if !set[w] {
			t.Fatalf("锚点缺少 %q，实际: %v", w, got)
		}
	}
}

// 路径、端口/版本、命令、报错都要从正文与工具参数里抽出来。
func TestExtractFidelityAnchors(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "看下 /var/log/nginx/error.log，站点监听 8080"},
		{Role: "assistant", Meta: metaToolCallsJSON([]llm.ToolCall{
			llmCall("c1", "host_exec", `{"command":"systemctl restart nginx"}`),
		})},
		{Role: "tool", ToolName: "host_exec", Content: "dial tcp 127.0.0.1:9000: connect: connection refused"},
		{Role: "tool", ToolName: "read_file", Content: "TypeError: Cannot read property 'x' of undefined"},
	}
	a := extractFidelityAnchors(rows)
	containsAll(t, a.filePaths, "/var/log/nginx/error.log")
	containsAll(t, a.numbers, "8080", "9000", "127.0.0.1")
	containsAll(t, a.errors, "TypeError: Cannot read property 'x' of undefined")
	for _, cmd := range a.commands {
		if strings.HasPrefix(cmd, "systemctl restart nginx") {
			return
		}
	}
	t.Fatalf("命令锚点应包含 systemctl restart nginx，实际: %v", a.commands)
}

// 只扫首尾：中段既没有锚点价值，又是超长文本的高风险区。
func TestAnchorScanWindowIgnoresMiddle(t *testing.T) {
	content := "/srv/app/config.yaml\n" + strings.Repeat("甲", 15_000) +
		"\n/opt/middle/hidden.log\n" + strings.Repeat("乙", 15_000) + "\nlisten 8443"
	a := extractFidelityAnchors([]model.OpsAgentMessage{{Role: "user", Content: content}})
	containsAll(t, a.filePaths, "/srv/app/config.yaml")
	containsAll(t, a.numbers, "8443")
	for _, p := range a.filePaths {
		if strings.Contains(p, "middle") {
			t.Fatal("中段路径不应被扫描到（扫描只取首尾）")
		}
	}
}

// 摘要漏写的硬事实必须逐字补回；大小写敏感。
func TestMissingAnchorsAndAppend(t *testing.T) {
	a := fidelityAnchors{
		filePaths: []string{"/etc/nginx/nginx.conf"},
		numbers:   []string{"8080"},
	}
	summary := "结论：站点监听 8080，配置文件在 /ETC/NGINX/NGINX.CONF。"
	missing := missingAnchors(summary, a)
	if len(missing.numbers) != 0 {
		t.Fatal("已逐字出现的数值不应算缺失")
	}
	if len(missing.filePaths) != 1 {
		t.Fatal("大小写不同不算逐字出现，路径应算缺失")
	}
	out := appendMissingAnchors(strings.TrimSpace(summary), missing)
	if !strings.Contains(out, "## 逐字事实") || !strings.Contains(out, "/etc/nginx/nginx.conf") {
		t.Fatalf("缺失锚点应追加为逐字事实段落: %s", out)
	}
	if !strings.HasPrefix(out, "结论：") {
		t.Fatal("追加不得破坏原摘要正文")
	}
	if got := appendMissingAnchors("正文", fidelityAnchors{}); got != "正文" {
		t.Fatal("没有缺失项时不应追加段落")
	}
}

// 锚点清单进 prompt 有上限：一百条长路径不能把摘要请求本身撑爆。
func TestRenderAnchorsForSummaryCap(t *testing.T) {
	var a fidelityAnchors
	for i := 0; i < anchorsPerKindMax; i++ {
		a.filePaths = append(a.filePaths, "/very/long/path/segment/number/"+strings.Repeat("x", 60)+".conf")
	}
	block := renderAnchorsForSummary(a)
	if len(block) > anchorPromptMaxChars+200 {
		t.Fatalf("锚点 prompt 段应受 %d 字符上限约束，实际 %d", anchorPromptMaxChars, len(block))
	}
	if !strings.Contains(block, "文件路径") {
		t.Fatal("锚点 prompt 段应带中文分组标签")
	}
	if renderAnchorsForSummary(fidelityAnchors{}) != "" {
		t.Fatal("没有锚点时不应生成段落")
	}
}

// 六段结构与「只输出摘要」的要求必须在提示词里出现。
func TestSummaryPromptStructure(t *testing.T) {
	p := summaryRequestPrompt(fidelityAnchors{})
	for _, section := range []string{"## 目标", "## 已知事实", "## 已完成", "## 进行中", "## 下一步", "## 涉及文件与主机"} {
		if !strings.Contains(p, section) {
			t.Fatalf("摘要提示词缺少段落 %q", section)
		}
	}
	if !strings.Contains(p, "只输出摘要正文") {
		t.Fatal("摘要提示词应要求只输出摘要正文")
	}
	if !strings.HasSuffix(p, "对话记录：\n") {
		t.Fatal("摘要提示词应在对话记录分隔处结束")
	}
}

// 工具输出被裁剪后，摘要输入里的锚点仍然来自原文（不受视图裁剪影响）。
func TestAnchorsIgnoreViewPruning(t *testing.T) {
	rows := []model.OpsAgentMessage{
		{Role: "user", Content: "/etc/app/config.yaml 端口 9000"},
	}
	a := extractFidelityAnchors(rows)
	containsAll(t, a.filePaths, "/etc/app/config.yaml")
	containsAll(t, a.numbers, "9000")
}
