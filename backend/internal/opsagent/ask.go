package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/model"
)

// ask_user：向用户发起结构化提问并阻塞当前工具调用，等用户回答后把 Q&A 作为工具结果回给模型。
//
// 与 confirm 门控共用会话状态 waiting_confirm：
//   - 两者都是「runner 在等用户」；前端按 pending 工具行的 meta 区分渲染确认卡 / 提问卡。
//   - 一次性只允许一个在途 ask（run.pendingAsk），迟到回答按 callId 丢弃。
//   - 面板重启时 Start() 会把 waiting_confirm 会话标为 interrupted、pending 行标为未执行，
//     提问随之失效；用户发消息/点继续即可重新开始。

const (
	askMaxQuestions = 4
	askMinOptions   = 2
	askMaxOptions   = 4
	askMaxAnswerLen = 4000 // 单题回答字符上限（防止把超长粘贴内容灌进模型上下文）
)

var askWaitTimeout = confirmWaitTimeout

type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type AskQuestion struct {
	Question    string      `json:"question"`
	Header      string      `json:"header,omitempty"`
	Options     []AskOption `json:"options"`
	MultiSelect bool        `json:"multiSelect,omitempty"`
}

type askReply struct {
	CallID  string
	Action  string // accept | decline
	Answers map[string]string
}

type pendingAsk struct {
	CallID    string
	RowID     uint
	Questions []AskQuestion
}

// AskQuestionsFromArguments 解析并校验模型传入的 questions（供执行器与测试复用）。
func AskQuestionsFromArguments(arguments string) ([]AskQuestion, error) {
	var in struct {
		Questions []struct {
			Question    string      `json:"question"`
			Header      string      `json:"header"`
			Options     []AskOption `json:"options"`
			MultiSelect bool        `json:"multiSelect"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(arguments), &in); err != nil {
		return nil, fmt.Errorf("questions 参数不是合法 JSON: %w", err)
	}
	if len(in.Questions) == 0 {
		return nil, fmt.Errorf("至少需要 1 个问题")
	}
	if len(in.Questions) > askMaxQuestions {
		return nil, fmt.Errorf("最多 %d 个问题", askMaxQuestions)
	}
	out := make([]AskQuestion, 0, len(in.Questions))
	seenQuestion := map[string]bool{}
	for _, q := range in.Questions {
		question := strings.TrimSpace(q.Question)
		if question == "" {
			return nil, fmt.Errorf("问题内容不能为空")
		}
		if utf8.RuneCountInString(question) > 1000 {
			question = string([]rune(question)[:1000]) + "…"
		}
		if seenQuestion[question] {
			return nil, fmt.Errorf("问题内容不能重复")
		}
		seenQuestion[question] = true
		if len(q.Options) < askMinOptions || len(q.Options) > askMaxOptions {
			return nil, fmt.Errorf("每个问题需要 %d-%d 个选项", askMinOptions, askMaxOptions)
		}
		header := strings.TrimSpace(q.Header)
		if r := []rune(header); len(r) > 24 {
			header = string(r[:24])
		}
		options := make([]AskOption, 0, len(q.Options))
		seenLabel := map[string]bool{}
		for _, opt := range q.Options {
			label := strings.TrimSpace(opt.Label)
			if label == "" {
				return nil, fmt.Errorf("选项 label 不能为空")
			}
			if lowered := strings.ToLower(strings.TrimSpace(label)); lowered == "other" || label == "其他" {
				return nil, fmt.Errorf("选项里不要包含「其他」，界面会自动提供自定义输入")
			}
			if seenLabel[label] {
				return nil, fmt.Errorf("同一问题内选项 label 不能重复")
			}
			seenLabel[label] = true
			if r := []rune(label); len(r) > 120 {
				label = string(r[:120])
			}
			desc := strings.TrimSpace(opt.Description)
			if r := []rune(desc); len(r) > 400 {
				desc = string(r[:400])
			}
			options = append(options, AskOption{Label: label, Description: desc})
		}
		out = append(out, AskQuestion{Question: question, Header: header, Options: options, MultiSelect: q.MultiSelect})
	}
	return out, nil
}

// execAsk 执行 ask_user：先落一条 pending 工具行，挂起等待 HTTP 回答，再把结果写回该行。
// 返回 stop=true 表示会话应终止（用户停止/取消）。
func (s *Service) execAsk(id uint, sess *model.OpsAgentSession, ctx context.Context, run *sessionRun, call llm.ToolCall) bool {
	if isBackgroundSession(sess) || sess.ParentID != nil {
		row := s.addMessage(id, "tool", "错误: 后台会话/子代理不能向用户提问", metaToolJSON(call.ID), call.Name, call.Arguments)
		return row.ID == 0
	}
	questions, err := AskQuestionsFromArguments(call.Arguments)
	if err != nil {
		row := s.addMessage(id, "tool", "错误: "+err.Error(), metaToolJSON(call.ID), call.Name, call.Arguments)
		return row.ID == 0
	}
	if run.askCh == nil {
		row := s.addMessage(id, "tool", "错误: 提问通道未初始化，请重试", metaToolJSON(call.ID), call.Name, call.Arguments)
		return row.ID == 0
	}
	drainAsk(run.askCh)
	row := s.addMessage(id, "tool", "等待用户回答问题…", metaAskJSON(call.ID, questions, nil, false, true), call.Name, call.Arguments)
	if row.ID == 0 {
		s.finish(id, "error", "提问落库失败，已停止会话")
		return true
	}
	s.setStatus(id, "waiting_confirm", "")
	run.mu.Lock()
	run.pendingAsk = &pendingAsk{CallID: call.ID, RowID: row.ID, Questions: questions}
	run.mu.Unlock()
	clearPending := func() {
		run.mu.Lock()
		run.pendingAsk = nil
		run.mu.Unlock()
	}
	timer := time.NewTimer(askWaitTimeout)
	defer timer.Stop()
	for {
		select {
		case reply := <-run.askCh:
			if reply.CallID != call.ID {
				continue // 迟到的上一题回答：丢弃
			}
			clearPending()
			s.setStatus(id, "running", "")
			answers := reply.Answers
			declined := reply.Action == "decline"
			if declined {
				s.updateMessage(row.ID, "用户跳过了提问，未提供答案。", metaAskJSON(call.ID, questions, nil, true, false))
				return false
			}
			s.updateMessage(row.ID, formatAskAnswers(questions, answers), metaAskJSON(call.ID, questions, answers, false, false))
			return false
		case <-timer.C:
			clearPending()
			s.updateMessage(row.ID, "等待用户回答超时，未提供答案。", metaAskJSON(call.ID, questions, nil, true, false))
			s.setStatus(id, "running", "")
			return false
		case <-ctx.Done():
			clearPending()
			s.updateMessage(row.ID, "（会话已停止，问题未回答）", metaAskJSON(call.ID, questions, nil, true, false))
			s.finish(id, "interrupted", "已手动停止")
			return true
		}
	}
}

// AnswerAsk 用户提交提问的回答（HTTP 入口）。callId 必须与当前挂起提问一致。
func (s *Service) AnswerAsk(sessionID uint, callID, action string, answers map[string]string) error {
	action = strings.TrimSpace(action)
	if action == "" {
		action = "accept"
	}
	if action != "accept" && action != "decline" {
		return fmt.Errorf("非法的回答动作: %s", action)
	}
	s.mu.Lock()
	run := s.runs[sessionID]
	s.mu.Unlock()
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return err
	}
	if sess.Status != "waiting_confirm" || run == nil {
		return fmt.Errorf("会话当前没有等待回答的问题")
	}
	run.mu.Lock()
	pending := run.pendingAsk
	run.mu.Unlock()
	if pending == nil || pending.CallID != callID {
		return fmt.Errorf("问题已失效或已被回答")
	}
	clean := map[string]string{}
	if action == "accept" {
		for _, q := range pending.Questions {
			v := strings.TrimSpace(answers[q.Question])
			if v == "" {
				continue
			}
			if r := []rune(v); len(r) > askMaxAnswerLen {
				v = string(r[:askMaxAnswerLen]) + "…"
			}
			clean[q.Question] = v
		}
	}
	if run.askCh == nil {
		return fmt.Errorf("回答通道未初始化")
	}
	select {
	case run.askCh <- askReply{CallID: callID, Action: action, Answers: clean}:
		return nil
	case <-time.After(10 * time.Second):
		return fmt.Errorf("回答通道异常，请重试")
	}
}

func drainAsk(ch chan askReply) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func metaAskJSON(callID string, questions []AskQuestion, answers map[string]string, declined, pending bool) string {
	ask := map[string]any{"questions": questions}
	if answers != nil {
		ask["answers"] = answers
	}
	if declined {
		ask["declined"] = true
	}
	m := map[string]any{"callId": callID, "ask": ask}
	if pending {
		m["pending"] = true
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func formatAskAnswers(questions []AskQuestion, answers map[string]string) string {
	var b strings.Builder
	b.WriteString("用户回答了以下问题：\n")
	answered := 0
	for _, q := range questions {
		v := strings.TrimSpace(answers[q.Question])
		if v == "" {
			continue
		}
		answered++
		fmt.Fprintf(&b, "问题：%s\n回答：%s\n", q.Question, v)
	}
	if answered == 0 {
		return "用户没有填写任何回答（跳过了所有问题）。"
	}
	return b.String()
}
