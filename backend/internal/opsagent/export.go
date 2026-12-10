package opsagent

import (
	"fmt"
	"strings"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/paneltz"
)

// ExportMarkdown 导出整个会话为 Markdown（下载按钮用）。
// 直接读库里的全量消息，不受前端「只加载最近一页」的限制；保留摘要/回退清单/工具轨迹与附件清单，
// 便于把一次排查过程留档或贴到工单里。思考过程（Reasoning）不导出——它是过程性内容，体积大且易误导。
func (s *Service) ExportMarkdown(sessionID uint) (string, error) {
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return "", err
	}
	var rows []model.OpsAgentMessage
	if err := s.db.Where("session_id = ?", sessionID).Order("id asc").Find(&rows).Error; err != nil {
		return "", err
	}
	title := strings.TrimSpace(sess.Title)
	if title == "" {
		title = "运维会话"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- 会话 ID：%d\n", sess.ID)
	fmt.Fprintf(&b, "- 来源：%s\n", sess.Source)
	fmt.Fprintf(&b, "- 防御模式：%s\n", sess.DefenseMode)
	if sess.ReasoningEffort != "" {
		effort := sess.ReasoningEffort
		if effort == EffortModelDefault {
			effort = "模型默认（不发送）"
		}
		fmt.Fprintf(&b, "- 思考强度：%s\n", effort)
	}
	if sess.HostID != nil {
		fmt.Fprintf(&b, "- 绑定主机：#%d\n", *sess.HostID)
	}
	fmt.Fprintf(&b, "- 创建时间：%s\n", sess.CreatedAt.In(paneltz.Current()).Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "- 更新时间：%s\n", sess.UpdatedAt.In(paneltz.Current()).Format("2006-01-02 15:04:05"))
	b.WriteString("\n---\n")

	for i := range rows {
		r := &rows[i]
		switch r.Role {
		case "summary":
			fmt.Fprintf(&b, "\n> （早期上下文摘要，%d 条）%s\n", metaInt(r.Meta, "count"), indentQuote(r.Content))
		case "note":
			fmt.Fprintf(&b, "\n> （回退清单）\n\n%s\n", r.Content)
		case "user", "event":
			who := "用户"
			if r.Role == "event" {
				who = "事件"
			}
			fmt.Fprintf(&b, "\n## %s\n\n", who)
			if strings.TrimSpace(r.Content) != "" {
				b.WriteString(r.Content)
				b.WriteString("\n")
			}
			writeExportReferences(&b, r.References)
			writeExportAttachments(&b, r.Attachments)
		case "assistant":
			if strings.TrimSpace(r.Content) != "" {
				fmt.Fprintf(&b, "\n## 助手\n\n%s\n", r.Content)
			}
		case "tool":
			fmt.Fprintf(&b, "\n> 工具 `%s`%s\n\n", r.ToolName, exportToolArgs(r.ToolArgs))
			b.WriteString(fencedBlock(r.Content))
			writeExportAttachments(&b, r.Attachments)
		}
	}
	return strings.TrimSpace(b.String()) + "\n", nil
}

// writeExportReferences 资源引用清单（@ 应用/网站/主机/文件或目录），与输入区展示的引用一致。
func writeExportReferences(b *strings.Builder, refs []model.OpsAgentRef) {
	if len(refs) == 0 {
		return
	}
	parts := make([]string, 0, len(refs))
	for _, r := range refs {
		label := strings.TrimSpace(r.Label)
		if label == "" {
			label = fmt.Sprintf("%s#%d", r.Kind, r.ID)
		}
		parts = append(parts, kindLabel(r.Kind)+" "+label)
	}
	fmt.Fprintf(b, "- 引用：%s\n", strings.Join(parts, "、"))
}

func kindLabel(kind string) string {
	switch kind {
	case "app":
		return "应用"
	case "site":
		return "网站"
	case "host":
		return "主机"
	case "dir":
		return "目录"
	case "file":
		return "文件"
	default:
		return kind
	}
}

// writeExportAttachments 附件清单：下载后的 Markdown 脱离面板无法再取文件，
// 因此只列元数据（名称/类型/大小），并注明可从原会话重新下载。
func writeExportAttachments(b *strings.Builder, refs []model.OpsAgentAttachmentRef) {
	if len(refs) == 0 {
		return
	}
	for _, a := range refs {
		fmt.Fprintf(b, "- 附件：%s（%s，%s）\n", a.Name, a.MimeType, exportSize(a.Size))
	}
}

// fencedBlock 用比正文里最长反引号串多一个的围栏包住工具输出，避免日志内的 ``` 提前闭合。
func fencedBlock(text string) string {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	return "\n" + fence + "\n" + text + "\n" + fence + "\n"
}

func exportToolArgs(args string) string {
	s := strings.TrimSpace(args)
	if s == "" || s == "{}" {
		return ""
	}
	rs := []rune(s)
	if len(rs) > 300 {
		s = string(rs[:300]) + "…"
	}
	return " " + s
}

func exportSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%c", float64(n)/float64(div), "KMGTPE"[exp])
}

func indentQuote(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n> ")
}
