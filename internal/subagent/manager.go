// Package subagent 管理由子代理执行的旁支任务。
//
// 子代理与主会话共用一套模型装配能力，但运行在独立上下文里：
// 它不阻塞主会话，也不共享主会话的历史，只把最终结论交回。
// 因此这里只负责「任务生命周期」，具体怎么跑由调用方注入的 runner 决定。
package subagent

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"lathe/internal/events"
)

// 状态取值。
const (
	StatusRunning = "running"
	StatusOK      = "success"
	StatusFailed  = "failed"
	StatusStopped = "stopped"
)

// maxTasks 是同时保留的历史任务上限。
const maxTasks = 32

// ErrNotFound 表示任务不存在或已被清理。
var ErrNotFound = errors.New("subagent: task not found")

// ErrRunning 表示任务仍在运行或正在取消，尚不可删除。
var ErrRunning = errors.New("subagent: task still running")

// Task 是一次子代理执行的快照。
type Task struct {
	ManualStop bool   `json:"-"` // 仅在手动取消赢得终态时用于通知会话。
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
	mu         sync.Mutex
	task       Task
	cancel     context.CancelFunc
	stopping   bool
	manualStop bool
	progress   *Progress
}

func (t *task) snapshot() Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.task
}

// Request 的路由在启动前固定，不能使用工作目录或可复用的消息序号。
type Request struct {
	SessionID, OriginID string
	AgentID             string // 调试目标的稳定 ID；不用于主会话的任务路由。
	AgentName, Prompt   string
}

// Runner 执行一次子代理调用并返回最终文本。
type Runner func(context.Context, *Progress) (string, error)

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

// Start 返回任务观测句柄和仅投递一次的终态。前台等待和超时转后台共用同一个接收端，
// 哪怕任务很快结束且已被历史列表淘汰，调用方仍能收到结果。
//
// ctx 使用 WithoutCancel：主会话被停止或结束不会连带杀掉子代理，
// 子代理的结论仍然可以被后续轮次取回。需要终止时走 Stop。
func (m *Manager) Start(ctx context.Context, req Request, run Runner, publish func(events.Subagent)) (*Progress, <-chan Task) {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	t := &task{
		task: Task{
			ID:        uuid.NewString(),
			AgentName: req.AgentName,
			Prompt:    req.Prompt,
			Status:    StatusRunning,
			StartedAt: time.Now().UnixMilli(),
		},
		cancel: cancel,
	}

	t.progress = newProgress(req, t.task, publish)
	m.mu.Lock()
	m.tasks[t.task.ID] = t
	m.order = append(m.order, t.task.ID)
	m.mu.Unlock()

	result := make(chan Task, 1)
	go func() {
		defer cancel()
		answer, err := run(runCtx, t.progress)
		t.mu.Lock()
		t.task.FinishedAt = time.Now().UnixMilli()
		switch {
		case runCtx.Err() != nil:
			t.task.Status = StatusStopped
			t.task.ManualStop = t.manualStop
		case err != nil:
			t.task.Status = StatusFailed
			t.task.Error = err.Error()
		default:
			t.task.Status = StatusOK
			t.task.Result = answer
		}
		finished := t.task
		t.mu.Unlock()
		t.progress.finish(finished)
		result <- finished
		close(result)
		m.trimHistory()
	}()

	return t.progress, result
}

// trimHistory 只淘汰已完成任务；并行任务集中结束后也要回收，发事件时不能持有管理器锁。
func (m *Manager) trimHistory() {
	m.mu.Lock()
	var expired []*Progress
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
			expired = append(expired, item.progress)
			delete(m.tasks, id)
			m.order = append(m.order[:i], m.order[i+1:]...)
			removed = true
			break
		}
		if !removed {
			break
		}
	}
	m.mu.Unlock()
	for _, progress := range expired {
		progress.Remove()
	}
}

// Runs 只返回发起会话的任务，包含还在前台等待、可能稍后转后台的任务。
func (m *Manager) Runs(sessionID string) []*Progress {
	m.mu.Lock()
	defer m.mu.Unlock()
	var runs []*Progress
	for _, id := range m.order {
		p := m.tasks[id].progress
		if p.sessionID == sessionID {
			runs = append(runs, p)
		}
	}
	return runs
}

// DeleteFinishedRuns 先整批核对归属和终态，全部通过才移除。回调可重入查询，
// 必须先释放管理器锁；返回与事件相同的删除标记，供发起端直接更新。
func (m *Manager) DeleteFinishedRuns(sessionID, agentID string, ids []string) ([]events.Subagent, error) {
	targets, err := m.detachFinishedRuns(sessionID, agentID, ids)
	if err != nil {
		return nil, err
	}
	removed := make([]events.Subagent, len(targets))
	for i, progress := range targets {
		removed[i] = progress.Remove()
	}
	return removed, nil
}

func (m *Manager) detachFinishedRuns(sessionID, agentID string, ids []string) ([]*Progress, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sessionID == "" || agentID == "" || len(ids) == 0 || len(ids) > len(m.tasks) {
		return nil, ErrNotFound
	}
	seen := make(map[string]bool, len(ids))
	targets := make([]*Progress, 0, len(ids))
	for _, id := range ids {
		item := m.tasks[id]
		if item == nil || seen[id] {
			return nil, ErrNotFound
		}
		if err := item.progress.checkFinished(sessionID, agentID); err != nil {
			return nil, err
		}
		seen[id] = true
		targets = append(targets, item.progress)
	}
	for _, id := range ids {
		delete(m.tasks, id)
	}
	m.order = slices.DeleteFunc(m.order, func(id string) bool { return seen[id] })
	return targets, nil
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
	item.stop(false)
	return nil
}

// StopBackground 只允许发起会话操作已转入后台、未移除的任务。
func (m *Manager) StopBackground(sessionID, id string, manual bool) (bool, error) {
	item, err := m.get(id)
	if err != nil {
		return false, err
	}
	if sessionID == "" || item.progress.SessionID() != sessionID {
		return false, ErrNotFound
	}
	if _, visible := item.progress.Snapshot(); !visible {
		return false, ErrNotFound
	}
	return item.stop(manual), nil
}

// 取消与发布终态共用任务锁；重复请求不能覆盖首次取消的来源。
func (t *task) stop(manual bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.task.Status != StatusRunning || t.stopping {
		return false
	}
	t.stopping = true
	t.manualStop = manual
	t.cancel()
	return true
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
		item.stop(false)
	}
}
