package opsagent

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"zjpanel/backend/internal/model"
)

// 逐字锚点（Fidelity Anchors）：摘要由 LLM 生成，可能把端口写成近似值、把路径少写
// 一层目录、把报错原文改写成语义相近但不可检索的表述。压缩前从原文抽取硬事实，
// 生成后逐字校验，缺失项以清单形式追加到摘要末尾——这是唯一能兜住「输出侧丢信息」的机制。
//
// 正则全部有上界：无界量词在超长连续字符上会灾难性回溯（ACode 事故：200KB 的 "xxxx…"
// 让单次抽取卡 50~120 秒）。RE2 本身没有回溯问题，但有界量词能把匹配结果收敛到现实长度。
// 抽取只扫首尾（锚点集中在输出两端），单条最多 2 万字符。

const (
	// anchorsPerKindMax 每类锚点上限：防止摘要 prompt / 追加段落被锚点撑爆。
	anchorsPerKindMax = 100
	// anchorScanMaxChars 单条消息的扫描上限（首尾各一半）。
	anchorScanMaxChars = 20_000
	// anchorPromptMaxChars 锚点清单塞进摘要 prompt 的字符上限。
	anchorPromptMaxChars = 4_000
	// anchorAppendMaxChars 缺失锚点追加段落的字符上限（超出部分提示查看原文）。
	anchorAppendMaxChars = 4_000
	// anchorMatchesPerScan 单次正则扫描的匹配上限（先粗筛再按 rune 长度过滤）。
	anchorMatchesPerScan = 400
)

type fidelityAnchors struct {
	filePaths   []string
	commands    []string
	errors      []string
	identifiers []string
	numbers     []string
}

func (a fidelityAnchors) empty() bool {
	return len(a.filePaths) == 0 && len(a.commands) == 0 && len(a.errors) == 0 &&
		len(a.identifiers) == 0 && len(a.numbers) == 0
}

var (
	// 带扩展名的相对/绝对路径；每段有上界（现实路径段不会超过 60 字符，
	// 内层上限 × 外层段数是 960，低于 RE2 的展开上限）。
	anchorFilePaths = regexp.MustCompile(`(?:[A-Za-z]:[\\/]|\.{1,2}[\\/]|/)?(?:[\w.@-]{1,60}[\\/]){1,16}[\w.@-]{1,120}\.[A-Za-z0-9]{1,8}\b`)
	// 常见命令前缀（含运维常用），只取首行的参数部分。
	anchorCommands = regexp.MustCompile(`\b(?:npm|npx|yarn|pnpm|git|docker|kubectl|mvn|gradle|python|python3|node|deno|bun|cargo|go|make|pytest|vitest|tsc|systemctl|journalctl|nginx|ufw|iptables|nft|ss|netstat|df|du|ps|curl|wget|tar|apt|yum|dnf)\s+[^\n"'\x60]{2,120}`)
	// 报错类型 + 首行消息（不吞整段堆栈）。
	anchorErrors = regexp.MustCompile(`\b(?:[A-Z][A-Za-z]*(?:Error|Exception)|E[A-Z]{3,})\b[^\n]{0,120}`)
	// 配置键 / 常量 / 环境变量 / 函数名（snake / camel），各段长度有界。
	anchorIdentifiers = regexp.MustCompile(`\b(?:[A-Z][A-Z0-9_]{2,31}|[a-z][a-z0-9]{0,30}(?:_[a-z0-9]{1,20})+|[a-z][a-z0-9]{0,30}[A-Z][A-Za-z0-9]{0,30})\b`)
	// 端口 / 版本 / 行号 / 超时等（两位以上，忽略个位数噪声）。
	anchorNumbers = regexp.MustCompile(`\b\d{2,}(?:\.\d+){0,3}\b`)
)

// anchorKind 一类锚点的正则、最小长度与目标切片。
type anchorKind struct {
	label  string
	re     *regexp.Regexp
	minLen int
	values *[]string
}

func anchorKinds(a *fidelityAnchors) []anchorKind {
	return []anchorKind{
		{"文件路径", anchorFilePaths, 5, &a.filePaths},
		{"命令", anchorCommands, 6, &a.commands},
		{"报错", anchorErrors, 8, &a.errors},
		{"标识符", anchorIdentifiers, 4, &a.identifiers},
		{"数值", anchorNumbers, 2, &a.numbers},
	}
}

// extractFidelityAnchors 从待压缩原文抽取「必须逐字保留」的硬事实。
// 只看 user/event/assistant/tool 的正文与工具参数，不看摘要（它已被压缩过）。
func extractFidelityAnchors(rows []model.OpsAgentMessage) fidelityAnchors {
	var a fidelityAnchors
	kinds := anchorKinds(&a)
	seen := make([]map[string]bool, len(kinds))
	for i := range seen {
		seen[i] = map[string]bool{}
	}
	for i := range rows {
		r := &rows[i]
		if r.Role == "summary" {
			continue
		}
		texts := []string{r.Content}
		if r.ToolArgs != "" {
			texts = append(texts, r.ToolArgs)
		}
		// 助手的工具参数只存在 Meta 的 tool_calls 里：命令/路径硬事实大多在这里。
		if r.Role == "assistant" {
			for _, c := range metaToolCalls(r.Meta) {
				if c.Arguments != "" {
					texts = append(texts, c.Arguments)
				}
			}
		}
		for _, text := range texts {
			if strings.TrimSpace(text) == "" {
				continue
			}
			scanned := anchorScanWindow(text)
			for k, kind := range kinds {
				if len(*kind.values) >= anchorsPerKindMax {
					continue
				}
				for _, match := range kind.re.FindAllString(scanned, anchorMatchesPerScan) {
					v := strings.TrimSpace(match)
					if utf8.RuneCountInString(v) < kind.minLen || seen[k][v] {
						continue
					}
					if len(*kind.values) >= anchorsPerKindMax {
						break
					}
					seen[k][v] = true
					*kind.values = append(*kind.values, v)
				}
			}
		}
	}
	return a
}

// anchorScanWindow 只扫首尾：锚点集中在输出两端，中段与正则回溯高风险区不值得扫。
func anchorScanWindow(s string) string {
	// 每 rune 至少 1 字节：字节数不超过上限时，字符数必然不超过上限。
	if len(s) <= anchorScanMaxChars {
		return s
	}
	runes := []rune(s)
	if len(runes) <= anchorScanMaxChars {
		return s
	}
	half := anchorScanMaxChars / 2
	return string(runes[:half]) + "\n" + string(runes[len(runes)-half:])
}

// renderAnchorsForSummary 把锚点渲染成摘要 prompt 的硬事实段落（有字符上限）。
func renderAnchorsForSummary(a fidelityAnchors) string {
	if a.empty() {
		return ""
	}
	var b strings.Builder
	b.WriteString("以下硬事实必须逐字出现在摘要里（不要改写、不要取整、不要缩短路径或省略端口）：\n")
	used := 0
	for _, kind := range anchorKinds(&a) {
		if len(*kind.values) == 0 || used >= anchorPromptMaxChars {
			continue
		}
		head := fmt.Sprintf("\n%s：\n", kind.label)
		if used+len(head) > anchorPromptMaxChars {
			break
		}
		b.WriteString(head)
		used += len(head)
		for _, v := range *kind.values {
			line := "- " + v + "\n"
			if used+len(line) > anchorPromptMaxChars {
				break
			}
			b.WriteString(line)
			used += len(line)
		}
	}
	return b.String()
}

// missingAnchors 返回摘要里没有逐字出现的锚点（大小写敏感：路径/标识符区分大小写）。
func missingAnchors(summary string, a fidelityAnchors) fidelityAnchors {
	var missing fidelityAnchors
	kinds := anchorKinds(&a)
	out := anchorKinds(&missing)
	for i, kind := range kinds {
		for _, v := range *kind.values {
			if !strings.Contains(summary, v) {
				*out[i].values = append(*out[i].values, v)
			}
		}
	}
	return missing
}

// appendMissingAnchors 把缺失锚点追加为 `## 逐字事实` 段落——高保真的最后一道保险：
// 无论 LLM 怎么改写，硬事实至少以清单形式在摘要里出现一次。
func appendMissingAnchors(summary string, missing fidelityAnchors) string {
	if missing.empty() {
		return summary
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(summary, "\n"))
	b.WriteString("\n\n## 逐字事实\n（以下事实来自原始记录，逐字保留，未做改写。）")
	used := 0
	truncated := false
	for _, kind := range anchorKinds(&missing) {
		if len(*kind.values) == 0 {
			continue
		}
		head := fmt.Sprintf("\n%s：\n", kind.label)
		if used+len(head) > anchorAppendMaxChars {
			truncated = true
			break
		}
		b.WriteString(head)
		used += len(head)
		for _, v := range *kind.values {
			line := "- " + v + "\n"
			if used+len(line) > anchorAppendMaxChars {
				truncated = true
				break
			}
			b.WriteString(line)
			used += len(line)
		}
	}
	if truncated {
		b.WriteString("\n（逐字事实较多，其余保存在原始记录中，可下载会话查看。）\n")
	}
	return b.String()
}
