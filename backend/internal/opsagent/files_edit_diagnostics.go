package opsagent

import (
	"fmt"
	"strings"
)

// editMultipleMatchesError 给出每个匹配的起始行号，便于补充唯一上下文或决定是否 replace_all。
func editMultipleMatchesError(content, pattern string, count int) error {
	const maxShown = 8
	lines := make([]int, 0, maxShown)
	offset := 0
	for len(lines) < maxShown && offset <= len(content) {
		idx := strings.Index(content[offset:], pattern)
		if idx < 0 {
			break
		}
		pos := offset + idx
		lines = append(lines, 1+strings.Count(content[:pos], "\n"))
		offset = pos + len(pattern)
		if len(pattern) == 0 {
			break
		}
	}
	shown := make([]string, len(lines))
	for i, n := range lines {
		shown[i] = fmt.Sprintf("%d", n)
	}
	if count > len(lines) {
		return fmt.Errorf("old_string 匹配到 %d 处（前 %d 处起始行：%s…）；请补充上下文保证唯一，或设置 replace_all=true",
			count, len(lines), strings.Join(shown, "、"))
	}
	return fmt.Errorf("old_string 匹配到 %d 处（起始行：%s）；请补充上下文保证唯一，或设置 replace_all=true",
		count, strings.Join(shown, "、"))
}

// editNotFoundError 找不到原文时，定位最接近的片段并指出首个差异位置，
// 避免模型只拿到「未找到」后反复盲试缩进/上下文。
func editNotFoundError(content, oldString string) error {
	contentLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	oldLines := strings.Split(strings.ReplaceAll(oldString, "\r\n", "\n"), "\n")
	if len(oldLines) > 1 && strings.HasSuffix(oldString, "\n") && oldLines[len(oldLines)-1] == "" {
		oldLines = oldLines[:len(oldLines)-1]
	}
	if len(oldLines) == 0 || (len(oldLines) == 1 && oldLines[0] == "") {
		return fmt.Errorf("old_string 未在文件中找到；old_string 不能为空")
	}

	start, score := bestEditWindow(contentLines, oldLines)
	if start < 0 {
		return fmt.Errorf("old_string 未在文件中找到（文件共 %d 行）；请先 read_file 确认精确原文（含缩进与换行）", len(contentLines))
	}
	end := start + len(oldLines) - 1
	if end >= len(contentLines) {
		end = len(contentLines) - 1
	}
	var b strings.Builder
	if end == start {
		fmt.Fprintf(&b, "old_string 未在文件中找到；最接近的匹配位于第 %d 行（内容相似度 %d%%）：\n", start+1, int(score*100))
	} else {
		fmt.Fprintf(&b, "old_string 未在文件中找到；最接近的匹配位于第 %d-%d 行（内容相似度 %d%%）：\n", start+1, end+1, int(score*100))
	}
	b.WriteString(formatEditSnippet(contentLines, start, end))

	diffLine := -1
	for i, want := range oldLines {
		idx := start + i
		if idx >= len(contentLines) || contentLines[idx] != want {
			diffLine = i
			break
		}
	}
	if diffLine >= 0 {
		expected := oldLines[diffLine]
		idx := start + diffLine
		fmt.Fprintf(&b, "首个差异位置：第 %d 行\n", idx+1)
		if idx >= len(contentLines) {
			b.WriteString("文件在该位置已结束（old_string 可能多写了后续行）。\n")
		} else {
			actual := contentLines[idx]
			if strings.TrimSpace(actual) == strings.TrimSpace(expected) {
				b.WriteString("差异原因：缩进或空白不一致（行内文字相同）。\n")
				fmt.Fprintf(&b, "期望空白: %q\n文件空白: %q\n", leadingWhitespace(expected), leadingWhitespace(actual))
			} else {
				fmt.Fprintf(&b, "期望: %s\n", truncLine(expected, 240))
				fmt.Fprintf(&b, "文件: %s\n", truncLine(actual, 240))
			}
		}
	}
	b.WriteString("请对照 read_file 返回的精确原文（含缩进与换行）重试。")
	return fmt.Errorf("%s", b.String())
}

func formatEditSnippet(lines []string, start, end int) string {
	from := start - 1
	if from < 0 {
		from = 0
	}
	to := end + 1
	if to >= len(lines) {
		to = len(lines) - 1
	}
	const maxLines = 12
	var shownIdx []int
	if to-from+1 <= maxLines {
		for i := from; i <= to; i++ {
			shownIdx = append(shownIdx, i)
		}
	} else {
		head := maxLines / 2
		tail := maxLines - head
		for i := from; i < from+head; i++ {
			shownIdx = append(shownIdx, i)
		}
		shownIdx = append(shownIdx, -1)
		for i := to - tail + 1; i <= to; i++ {
			shownIdx = append(shownIdx, i)
		}
	}
	var b strings.Builder
	for _, idx := range shownIdx {
		if idx < 0 {
			b.WriteString("  …\n")
			continue
		}
		fmt.Fprintf(&b, "%5d | %s\n", idx+1, truncLine(lines[idx], 240))
	}
	return b.String()
}

func leadingWhitespace(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, " \t"))]
}

// bestEditWindow 返回最可能对应 oldString 的文件窗口（0 基起始行）与行平均相似度。
// 先按「去缩进后的整行」精确命中生成候选，再用前缀/后缀/近似行兜底，避免 O(N*M) 扫全文件。
func bestEditWindow(contentLines, oldLines []string) (int, float64) {
	if len(contentLines) == 0 || len(oldLines) == 0 {
		return -1, 0
	}
	candidates := map[int]struct{}{}
	exact := map[string][]int{}
	for i, ln := range contentLines {
		key := strings.TrimSpace(ln)
		if key != "" {
			exact[key] = append(exact[key], i)
		}
	}
	addCandidate := func(lineIdx, oldIdx int) {
		if lineIdx < 0 || lineIdx >= len(contentLines) {
			return
		}
		start := lineIdx - oldIdx
		if start >= 0 && start < len(contentLines) {
			candidates[start] = struct{}{}
		}
	}
	anchors := 0
	for j, want := range oldLines {
		key := strings.TrimSpace(want)
		if key == "" {
			continue
		}
		for _, i := range exact[key] {
			addCandidate(i, j)
		}
		if anchors < 4 {
			addApproxLineCandidates(contentLines, want, j, addCandidate)
			anchors++
		}
	}
	if len(candidates) == 0 {
		// 最后兜底：拿 old_string 最长的一行在文件里找最相似的行。
		oldIdx, bestLine := 0, 0
		for j, want := range oldLines {
			if r := len([]rune(strings.TrimSpace(want))); r > bestLine {
				oldIdx, bestLine = j, r
			}
		}
		for i := range contentLines {
			sim := lineSimilarity(contentLines[i], oldLines[oldIdx])
			if sim >= 0.35 {
				addCandidate(i, oldIdx)
			}
		}
	}
	if len(candidates) == 0 {
		return -1, 0
	}
	bestStart, bestScore := -1, -1.0
	for start := range candidates {
		score := 0.0
		for j, want := range oldLines {
			idx := start + j
			if idx >= len(contentLines) {
				break
			}
			score += lineSimilarity(contentLines[idx], want)
		}
		score /= float64(len(oldLines))
		if score > bestScore+0.0001 || (score > bestScore-0.0001 && (bestStart < 0 || start < bestStart)) {
			bestStart, bestScore = start, score
		}
	}
	return bestStart, bestScore
}

// addApproxLineCandidates 用前缀/后缀索引快速找出近似行（适合中间打错一个字的长行）。
func addApproxLineCandidates(contentLines []string, want string, oldIdx int, add func(lineIdx, oldIdx int)) {
	trimmed := strings.TrimSpace(want)
	runes := []rune(trimmed)
	if len(runes) < 8 {
		return
	}
	n := 12
	if len(runes) < n {
		n = len(runes)
	}
	prefix := string(runes[:n])
	suffix := string(runes[len(runes)-n:])
	for i, ln := range contentLines {
		t := strings.TrimSpace(ln)
		if len(t) < n {
			continue
		}
		tr := []rune(t)
		if strings.HasPrefix(t, prefix) || strings.HasSuffix(t, suffix) ||
			(len(tr) >= n && string(tr[:n]) == prefix) || (len(tr) >= n && string(tr[len(tr)-n:]) == suffix) {
			add(i, oldIdx)
		}
	}
}

func lineSimilarity(a, b string) float64 {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return 1
	}
	ar, br := []rune(a), []rune(b)
	if len(ar) == 0 || len(br) == 0 {
		return 0
	}
	if len(ar) > 240 {
		ar = ar[:240]
	}
	if len(br) > 240 {
		br = br[:240]
	}
	maxLen := len(ar)
	if len(br) > maxLen {
		maxLen = len(br)
	}
	if absInt(len(ar)-len(br)) > maxLen/2 {
		return 0
	}
	return 1 - float64(levenshteinRunes(ar, br))/float64(maxLen)
}

func levenshteinRunes(a, b []rune) int {
	if len(a) < len(b) {
		a, b = b, a
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = minInt(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func minInt(values ...int) int {
	m := values[0]
	for _, v := range values[1:] {
		if v < m {
			m = v
		}
	}
	return m
}
