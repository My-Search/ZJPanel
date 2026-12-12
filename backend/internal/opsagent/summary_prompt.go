package opsagent

import "strings"

// 摘要 prompt：六段结构化输出（参考 ACode 的 Goal / Known Facts / Done / In Progress /
// Next Steps / Files），中文段落标题；末尾追加「逐字事实」要求，让模型主动保留硬事实。
//
// 六段里「进行中」和「下一步」最关键：压缩后模型最常犯的错不是忘了事实，而是不知道
// 接下来该干什么（把已完成的又做一遍，或停在半截不动）。
const summaryPromptHead = `以下是一段 AI 运维智能体与用户的对话记录。请把它压缩成结构化摘要，供后续对话作为历史上下文继续工作。

要求：
1. 只输出摘要正文，不要寒暄、不要解释你在做什么；
2. 关键事实必须逐字保留（主机名、路径、域名、端口、版本号、数值、报错原文），不要近似、不要取整、不要缩短；
3. 已完成的事写清结果，不要重做；进行中的写清停在哪一步；下一步要具体可执行；
4. 没有内容的段落可以省略。

输出格式：

## 目标
用户在这段对话里要达到的核心目标（1-2 句）。

## 已知事实
已确认的事实、结论、约束与用户偏好：主机/站点/路径/域名/端口/版本/数值，以及用户明确交代过的事项。

## 已完成
已经完成的操作与结果（不要重做）。

## 进行中
尚未完成的工作：停在哪一步、已有部分结果是什么。

## 下一步
紧接着要执行的动作（按优先级列出）。

## 涉及文件与主机
涉及的文件路径、主机与站点，各附一句说明。`

// summaryRequestPrompt 拼出摘要请求的指令部分：结构化要求 + 逐字事实清单 + 记录分隔。
func summaryRequestPrompt(anchors fidelityAnchors) string {
	var b strings.Builder
	b.WriteString(summaryPromptHead)
	b.WriteString("\n")
	if block := renderAnchorsForSummary(anchors); block != "" {
		b.WriteString("\n")
		b.WriteString(block)
	}
	b.WriteString("\n对话记录：\n")
	return b.String()
}
