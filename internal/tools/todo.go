package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"lathe/internal/agent"
)

// TodoStatus 是待办项的状态，取值与界面展示一一对应。
const (
	TodoPending    = "pending"
	TodoInProgress = "in_progress"
	TodoCompleted  = "completed"
)

// TodoItem 是一条待办。
type TodoItem struct {
	// ID 由模型给出，同一列表内唯一。
	ID string `json:"id"`
	// Content 是待办内容的祈使句式描述。
	Content string `json:"content"`
	// ActiveForm 是进行中时的展示文案。
	ActiveForm string `json:"activeForm"`
	// Status 是 pending / in_progress / completed。
	Status string `json:"status"`
}

// TodoList 保存单个会话的待办清单。
//
// 普通清单仅在内存中使用。会话清单先保存快照，成功后才公布新内容。
type TodoList struct {
	mu    sync.Mutex
	items []TodoItem
	save  func([]TodoItem) error
}

// NewTodoList 构造一个空清单。
func NewTodoList() *TodoList {
	return &TodoList{}
}

// Replace 用新清单整体替换旧清单。
func (l *TodoList) Replace(items []TodoItem) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.save != nil {
		if err := l.save(items); err != nil {
			return err
		}
	}
	l.items = items
	return nil
}

// NewSessionTodoList 只恢复快照；后续整表替换持锁串行保存，写入失败不发布新状态。
func NewSessionTodoList(items []TodoItem, save func([]TodoItem) error) *TodoList {
	return &TodoList{items: items, save: save}
}

// Snapshot 返回清单的副本，调用方可以安全读取。
func (l *TodoList) Snapshot() []TodoItem {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.items) == 0 {
		return nil
	}
	out := make([]TodoItem, len(l.items))
	copy(out, l.items)
	return out
}

// TodoTool 构造待办清单工具。
//
// onUpdate 在清单变化后被调用，用于把最新状态推给前端。
// 该工具只改内存状态，属于只读策略，不会触发审批。
func TodoTool(list *TodoList, onUpdate func(items []TodoItem)) agent.Tool {
	return agent.Tool{
		Name: "todo_write",
		Description: "创建或更新当前会话的待办清单。多步骤任务开始时先列清单，" +
			"每完成一步就把对应项标记为 completed，并保持至多一项 in_progress。" +
			"每次调用都要提交完整清单，未提交的项会被删除。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"todos": {
					"type": "array",
					"description": "完整待办清单",
					"items": {
						"type": "object",
						"properties": {
							"id": {"type": "string", "description": "唯一标识，如 1、2"},
							"content": {"type": "string", "description": "祈使句式的待办内容"},
							"active_form": {"type": "string", "description": "进行中的展示文案"},
							"status": {
								"type": "string",
								"enum": ["pending", "in_progress", "completed"]
							}
						},
						"required": ["id", "content", "status"]
					}
				}
			},
			"required": ["todos"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Todos []todoInput `json:"todos"`
			}
			if err := decodeArgs(arguments, &in); err != nil {
				return "", err
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}

			items, err := normalizeTodos(in.Todos)
			if err != nil {
				return "", err
			}
			if err := list.Replace(items); err != nil {
				return "", err
			}
			if onUpdate != nil {
				onUpdate(items)
			}
			return summarizeTodos(items), nil
		},
	}
}

// todoInput 是 todo_write 的入参形状。
type todoInput struct {
	ID         string `json:"id"`
	Content    string `json:"content"`
	ActiveForm string `json:"active_form"`
	Status     string `json:"status"`
}

// normalizeTodos 校验并归一化模型给出的清单。
func normalizeTodos(raw []todoInput) ([]TodoItem, error) {
	items := make([]TodoItem, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	inProgress := 0
	for _, item := range raw {
		id := strings.TrimSpace(item.ID)
		content := strings.TrimSpace(item.Content)
		if id == "" || content == "" {
			return nil, errors.New("待办项的 id 与 content 都是必填的")
		}
		if _, ok := seen[id]; ok {
			return nil, fmt.Errorf("待办项的 id %s 重复了，每一项的 id 必须唯一", quotePath(id))
		}
		seen[id] = struct{}{}

		status := strings.TrimSpace(item.Status)
		switch status {
		case TodoPending, TodoCompleted:
		case TodoInProgress:
			inProgress++
		default:
			return nil, fmt.Errorf("待办状态%s不是合法取值，只能是 %s / %s / %s",
				quotePath(item.Status), TodoPending, TodoInProgress, TodoCompleted)
		}
		if inProgress > 1 {
			return nil, errors.New("同一时间只允许一项待办是 in_progress，请把其它项改成 pending 或 completed")
		}

		activeForm := strings.TrimSpace(item.ActiveForm)
		if activeForm == "" {
			activeForm = content
		}
		items = append(items, TodoItem{
			ID:         id,
			Content:    content,
			ActiveForm: activeForm,
			Status:     status,
		})
	}
	return items, nil
}

// summarizeTodos 生成回传给模型的简短确认。
func summarizeTodos(items []TodoItem) string {
	if len(items) == 0 {
		return "待办清单已清空"
	}
	var done int
	for _, item := range items {
		if item.Status == TodoCompleted {
			done++
		}
	}
	return fmt.Sprintf("待办清单已更新：共 %d 项，已完成 %d 项", len(items), done)
}
