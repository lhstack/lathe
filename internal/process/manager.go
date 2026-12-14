// Package process 管理在后台运行的系统命令。
//
// 与 tools.run_command 的区别：run_command 同步等命令结束并把输出交回模型，
// 一旦命令长时间运行（构建、测试、开发服务器），主会话会被彻底阻塞。
// 这里的进程以独立 goroutine 启动，调用方立即拿到句柄，
// 之后可以轮询增量输出与退出状态，而不占用 Agent 的一轮。
//
// 全部输出保留在内存里并设上限：后台命令常用于日志类输出，
// 无限累积会直接吃掉桌面进程的内存。
package process

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"lathe/internal/winproc"
)

// 输出缓冲上限，超出部分只保留尾部。
const maxOutputBytes = 256 * 1024

// maxTasks 是单个工作目录同时保留的历史任务数，避免长时间使用后无限增长。
const maxTasks = 32

// ErrNotFound 表示任务不存在（可能属于别的工作目录或已被清理）。
var ErrNotFound = errors.New("process: task not found")

// Status 是任务的运行状态取值。
const (
	StatusRunning = "running"
	StatusOK      = "success"
	StatusFailed  = "failed"
)

// Task 是一个后台运行的任务快照。
type Task struct {
	ID         string `json:"id"`
	Command    string `json:"command"`
	WorkDir    string `json:"workDir"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exitCode"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt"`
	// Output 是到目前为止累积的输出（已按上限裁剪到尾部）。
	Output string `json:"output"`
}

type task struct {
	mu      sync.Mutex
	id      string
	command string
	workDir string
	status  string
	code    int
	start   time.Time
	end     time.Time
	output  []byte
	done    chan struct{}
	cancel  context.CancelFunc
}

// snapshot 返回任务的可序列化快照。
func (t *task) snapshot() Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := Task{
		ID:       t.id,
		Command:  t.command,
		WorkDir:  t.workDir,
		Status:   t.status,
		ExitCode: t.code,
		Output:   string(t.output),
	}
	if !t.start.IsZero() {
		out.StartedAt = t.start.UnixMilli()
	}
	if !t.end.IsZero() {
		out.FinishedAt = t.end.UnixMilli()
	}
	return out
}

// write 追加输出并裁剪到上限。
func (t *task) write(chunk []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.output = append(t.output, chunk...)
	if len(t.output) > maxOutputBytes {
		t.output = t.output[len(t.output)-maxOutputBytes:]
	}
}

// Manager 管理某个工作目录下的后台任务。
type Manager struct {
	mu    sync.Mutex
	tasks map[string]*task
	order []string
}

// NewManager 构造一个空的后台任务管理器。
func NewManager() *Manager {
	return &Manager{tasks: make(map[string]*task)}
}

// Start 启动一条后台命令并立即返回任务快照。
//
// shell 与 tools.shellCommand 保持一致：Windows 走 powershell，其余走 sh。
func (m *Manager) Start(ctx context.Context, workDir, command string) (Task, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return Task{}, errors.New("process: command is required")
	}

	// 后台任务不跟随单轮取消：用户停止某轮对话不应连带杀掉整条构建。
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	var cmd *exec.Cmd
	if isWindows() {
		cmd = exec.CommandContext(runCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command", command)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", command)
	}
	// 与 tools.shellCommand 一致：宿主是无控制台的 GUI 程序，
	// 子进程必须显式禁掉控制台窗口，否则后台任务会弹出黑框。
	winproc.Hide(cmd)
	if workDir != "" {
		cmd.Dir = workDir
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return Task{}, fmt.Errorf("process: attach stdout: %w", err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		cancel()
		return Task{}, fmt.Errorf("process: start command: %w", err)
	}

	t := &task{
		id:      uuid.NewString(),
		command: command,
		workDir: workDir,
		status:  StatusRunning,
		start:   time.Now(),
		done:    make(chan struct{}),
		cancel:  cancel,
	}

	m.mu.Lock()
	m.tasks[t.id] = t
	m.order = append(m.order, t.id)
	// 超出上限时淘汰最早结束的任务；还在跑的永远保留。
	m.evictLocked()
	m.mu.Unlock()

	go func() {
		reader := bufio.NewReader(stdout)
		buf := make([]byte, 4096)
		for {
			n, readErr := reader.Read(buf)
			if n > 0 {
				t.write(buf[:n])
			}
			if readErr != nil {
				break
			}
		}
		err := cmd.Wait()
		t.mu.Lock()
		t.end = time.Now()
		t.status = StatusOK
		if err != nil {
			t.status = StatusFailed
			t.code = cmd.ProcessState.ExitCode()
		}
		t.mu.Unlock()
		close(t.done)
	}()

	return t.snapshot(), nil
}

// evictLocked 淘汰超出上限的已完成任务，保持最近的 maxTasks 条。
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
			running := item.status == StatusRunning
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
			// 全部都在跑：不再淘汰，宁可暂时超出上限。
			return
		}
	}
}

// get 取出任务，不存在时返回 ErrNotFound。
func (m *Manager) get(id string) (*task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item, ok := m.tasks[strings.TrimSpace(id)]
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

// Wait 最多等待 timeout，之后返回当前状态（不报超时错误）。
//
// 后台任务本来就可能是长跑命令，等不到不是错误，调用方按状态自行判断。
func (m *Manager) Wait(ctx context.Context, id string, timeout time.Duration) (Task, error) {
	item, err := m.get(id)
	if err != nil {
		return Task{}, err
	}
	if timeout <= 0 {
		return item.snapshot(), nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-item.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	return item.snapshot(), nil
}

// List 返回全部任务快照，按启动顺序。
func (m *Manager) List() []Task {
	m.mu.Lock()
	ids := make([]string, len(m.order))
	copy(ids, m.order)
	items := make([]*task, 0, len(ids))
	for _, id := range ids {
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

// Stop 终止一条后台命令。
func (m *Manager) Stop(id string) error {
	item, err := m.get(id)
	if err != nil {
		return err
	}
	item.cancel()
	return nil
}

// StopAll 终止全部后台命令，供应用退出时清理。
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

// isWindows 判断宿主平台。
func isWindows() bool {
	return isWindowsHost
}
