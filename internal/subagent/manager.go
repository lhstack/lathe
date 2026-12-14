// Package subagent 管理由子代理执行的旁支任务。
//
// 子代理与主会话共用一套模型装配能力，但运行在独立上下文里：
// 它不阻塞主会话，也不共享主会话的历史，只把最终结论交回。
// 因此这里只负责「任务生命周期」，具体怎么跑由调用方注入的 runner 决定。
package subagent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
)

// 状态取值。
const (
	StatusRunning = "running"
	StatusOK      = "success"
	StatusFailed  = "failed"
)

// maxTasks 是同时保留的历史任务上限。
const maxTasks = 32

// ErrNotFound 表示任务不存在或已被清理。
var ErrNotFound = errors.New("subagent: task not found")

// Task 是一次子代理执行的快照。
type Task struct {
	ID         string `json:"id"`
	AgentName  string `json:"agentName"`
	Prompt     string `json:"prompt"`
	Status     string `json:"status"`
	Result     string `json:"result"`
	Error      string `json:"error"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt"`
}

type task struct {
	mu     sync.Mutex
	task   Task
	done   chan struct{}
	cancel context.CancelFunc
}

func (t *task) snapshot() Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.task
}

// Runner 执行一次子代理调用并返回最终文本。
type Runner func(ctx context.Context) (string, error)

// Manager 管理子代理任务。
type Manager struct {
	mu    sync.Mutex
	tasks map[string]*task
	order []string
}

// NewManager 构造空的任务管理器。
func NewManager() *Manager {
	return &Manager{tasks: make(map[string]*task)}
}

// Start 在后台启动子代理，立即返回任务快照。
//
// ctx 使用 WithoutCancel：主会话被停止或结束不会连带杀掉子代理，
// 子代理的结论仍然可以被后续轮次取回。需要终止时走 Stop。
func (m *Manager) Start(ctx context.Context, agentName, prompt string, run Runner) Task {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t := &task{
		task: Task{
			ID:        uuid.NewString(),
			AgentName: agentName,
			Prompt:    prompt,
			Status:    StatusRunning,
			StartedAt: time.Now().UnixMilli(),
		},
		done:   make(chan struct{}),
		cancel: cancel,
	}

	m.mu.Lock()
	m.tasks[t.task.ID] = t
	m.order = append(m.order, t.task.ID)
	m.evictLocked()
	m.mu.Unlock()

	go func() {
		defer close(t.done)
		result, err := run(runCtx)
		t.mu.Lock()
		defer t.mu.Unlock()
		t.task.FinishedAt = time.Now().UnixMilli()
		if err != nil {
			t.task.Status = StatusFailed
			t.task.Error = err.Error()
			return
		}
		t.task.Status = StatusOK
		t.task.Result = result
	}()

	return t.snapshot()
}

// evictLocked 淘汰超出上限的已完成任务。
func (m *Manager) evictLocked() {
	for len(m.order) > maxTasks {
		removed := false
		for i, id := range m.order {
			item, ok := m.tasks[id]
			if !ok {
				m.order = append(m.order[:i], m.order[i+1:]...)
				removed = true
				break
			}
			item.mu.Lock()
			running := item.task.Status == StatusRunning
			item.mu.Unlock()
			if running {
				continue
			}
			delete(m.tasks, id)
			m.order = append(m.order[:i], m.order[i+1:]...)
			removed = true
			break
		}
		if !removed {
			return
		}
	}
}

func (m *Manager) get(id string) (*task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.tasks[id]
	if !ok {
		return nil, ErrNotFound
	}
	return item, nil
}

// Snapshot 读取任务当前状态。
func (m *Manager) Snapshot(id string) (Task, error) {
	item, err := m.get(id)
	if err != nil {
		return Task{}, err
	}
	return item.snapshot(), nil
}

// Wait 最多等待 timeout，之后返回当前状态（未完成不是错误）。
func (m *Manager) Wait(ctx context.Context, id string, timeout time.Duration) (Task, error) {
	item, err := m.get(id)
	if err != nil {
		return Task{}, err
	}
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-item.done:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return item.snapshot(), nil
}

// List 返回全部任务快照，按启动顺序。
func (m *Manager) List() []Task {
	m.mu.Lock()
	items := make([]*task, 0, len(m.order))
	for _, id := range m.order {
		if item, ok := m.tasks[id]; ok {
			items = append(items, item)
		}
	}
	m.mu.Unlock()

	out := make([]Task, 0, len(items))
	for _, item := range items {
		out = append(out, item.snapshot())
	}
	return out
}

// Stop 终止一条子代理任务。
func (m *Manager) Stop(id string) error {
	item, err := m.get(id)
	if err != nil {
		return err
	}
	item.cancel()
	return nil
}

// StopAll 终止全部任务，供退出时清理。
func (m *Manager) StopAll() {
	m.mu.Lock()
	items := make([]*task, 0, len(m.tasks))
	for _, item := range m.tasks {
		items = append(items, item)
	}
	m.mu.Unlock()
	for _, item := range items {
		item.cancel()
	}
}
