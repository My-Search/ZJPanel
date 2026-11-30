package opsagent

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"zjpanel/backend/internal/model"
)

// 会话任务清单：由内置 todo_write 工具维护，按会话持久化。
// 前端在输入框上方展示未完成项，全部完成时整块隐藏。
const (
	TodoPending    = "pending"
	TodoInProgress = "in_progress"
	TodoCompleted  = "completed"

	todoMaxItems   = 50
	todoContentMax = 200
)

// TodoItem 一条任务清单。
type TodoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// todoTool 返回内置 todo_write 工具定义。
func todoTool() agentTool {
	itemSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":      map[string]any{"type": "string", "description": "任务标识，同一任务内保持不变（可省略，服务端按序号补全）"},
			"content": map[string]any{"type": "string", "description": "任务内容（简短、可执行）"},
			"status": map[string]any{
				"type":        "string",
				"enum":        []string{TodoPending, TodoInProgress, TodoCompleted},
				"description": "pending 待处理 / in_progress 进行中 / completed 已完成",
			},
		},
		"required": []string{"content", "status"},
	}
	return agentTool{
		Name: "todo_write",
		Desc: "维护当前会话的任务清单。每次提交完整列表（覆盖旧清单）；多步骤任务开始时先建清单，" +
			"推进过程中及时更新状态，全部完成后把所有项标为 completed。简单问答不要使用。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"todos": map[string]any{
					"type":        "array",
					"description": "完整任务列表；空数组表示清空清单",
					"items":       itemSchema,
				},
			},
			"required": []string{"todos"},
		},
		Builtin: true,
	}
}

// TodoItems 读取会话任务清单（解析失败按空处理，避免脏数据打挂 UI）。
func (s *Service) TodoItems(sessionID uint) ([]TodoItem, error) {
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return nil, err
	}
	return ParseTodos(sess.Todos), nil
}

// ParseTodos 解析会话里持久化的 JSON 清单。
func ParseTodos(raw string) []TodoItem {
	if strings.TrimSpace(raw) == "" {
		return []TodoItem{}
	}
	var items []TodoItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return []TodoItem{}
	}
	return normalizeTodos(items)
}

func normalizeTodos(items []TodoItem) []TodoItem {
	out := make([]TodoItem, 0, len(items))
	seen := map[string]bool{}
	for i, it := range items {
		content := strings.TrimSpace(it.Content)
		if content == "" {
			continue
		}
		if utf8.RuneCountInString(content) > todoContentMax {
			content = string([]rune(content)[:todoContentMax])
		}
		status := strings.ToLower(strings.TrimSpace(it.Status))
		switch status {
		case TodoPending, TodoInProgress, TodoCompleted:
		case "done", "complete", "已完成":
			status = TodoCompleted
		case "doing", "active", "running", "in-progress", "inprogress", "进行中":
			status = TodoInProgress
		default:
			status = TodoPending
		}
		id := strings.TrimSpace(it.ID)
		if id == "" {
			id = fmt.Sprintf("t%d", i+1)
		}
		if seen[id] {
			id = fmt.Sprintf("%s-%d", id, i+1)
		}
		seen[id] = true
		out = append(out, TodoItem{ID: id, Content: content, Status: status})
		if len(out) >= todoMaxItems {
			break
		}
	}
	return out
}

// toolTodoWrite 保存智能体提交的任务清单，广播给前端并返回摘要文本。
func (s *Service) toolTodoWrite(sess *model.OpsAgentSession, args map[string]any) string {
	list, ok := args["todos"]
	if !ok || list == nil {
		return "错误：todos 必填（空数组表示清空清单）"
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return "错误：todos 参数格式不正确"
	}
	var input []TodoItem
	if err := json.Unmarshal(raw, &input); err != nil {
		return "错误：todos 必须是 {content, status, id?} 组成的数组"
	}
	if len(input) > todoMaxItems {
		input = input[:todoMaxItems]
	}
	items := normalizeTodos(input)
	payload, err := json.Marshal(items)
	if err != nil {
		return "错误：任务清单序列化失败"
	}
	if err := s.db.Model(&model.OpsAgentSession{}).Where("id = ?", sess.ID).
		Update("todos", string(payload)).Error; err != nil {
		return "错误：任务清单保存失败: " + err.Error()
	}
	sess.Todos = string(payload)
	s.broadcast(map[string]any{"type": "todo", "sessionId": sess.ID, "todos": items})

	if len(items) == 0 {
		return "任务清单已清空。"
	}
	var pending, doing, done int
	for _, it := range items {
		switch it.Status {
		case TodoInProgress:
			doing++
		case TodoCompleted:
			done++
		default:
			pending++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "任务清单已更新：共 %d 项，%d 项进行中，%d 项待处理，%d 项已完成。\n", len(items), doing, pending, done)
	for _, it := range items {
		fmt.Fprintf(&b, "- [%s] %s\n", todoStatusLabel(it.Status), it.Content)
	}
	return strings.TrimSpace(b.String())
}

func todoStatusLabel(status string) string {
	switch status {
	case TodoInProgress:
		return "进行中"
	case TodoCompleted:
		return "已完成"
	default:
		return "待处理"
	}
}
