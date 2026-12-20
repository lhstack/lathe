// Package process 管理在后台运行的系统命令。
//
// 与 tools.run_command 的区别：run_command 同步等命令结束并把输出交回模型，
// 一旦命令长时间运行（构建、测试、开发服务器），主会话会被彻底阻塞。
// 这里的进程以独立 goroutine 启动，调用方立即拿到句柄，
// 命令结束后直接通知发起者，不占用 Agent 的一轮来等待。
//
// 全部输出保留在内存里并设上限：后台命令常用于日志类输出，
// 无限累积会直接吃掉桌面进程的内存。
package process

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"lathe/internal/shell"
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
	StatusStopped = "stopped"
)

// Task 是一个后台运行的任务快照。
type Task struct {
	Revision uint64 `json:"-"`
	OriginID string `json:"-"`
	// ManualStop 只随终态交给宿主，不属于命令输出或工具协议。
	ManualStop bool   `json:"-"`
	ID         string `json:"id"`
	Command    string `json:"command"`
	WorkDir    string `json:"workDir"`
	// ShellID 是这条命令实际由哪个 shell 执行（稳定 ID，见 internal/shell）。
	//
	// 必须随快照带出去：同一个工作目录里，设置改过之后新旧任务的方言可能不同，
	// 没有这个字段就无法解释「同样一条命令，昨天能跑今天不行」。
	ShellID    string `json:"shellId"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exitCode"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt"`
	// Output 是到目前为止累积的输出（已按上限裁剪到尾部）。
	Output string `json:"output"`
}

type task struct {
	mu       sync.Mutex
	id       string
	origin   string
	command  string
	workDir  string
	shellID  string
	status   string
	code     int
	start    time.Time
	end      time.Time
	output   []byte
	revision uint64
	changed  chan struct{}
	done     chan struct{}
	cancel   context.CancelFunc
	// 任务发布后，tree 的使用、关闭和置空都必须持有 mu。
	tree          *winproc.Tree
	treeError     error
	stopRequested bool
	manualStop    bool
}

// snapshot 返回任务的可序列化快照。
func (t *task) snapshot() Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := Task{OriginID: t.origin, Revision: t.revision,
		ID:         t.id,
		Command:    t.command,
		WorkDir:    t.workDir,
		ShellID:    t.shellID,
		ManualStop: t.status == StatusStopped && t.manualStop,
		Status:     t.status,
		ExitCode:   t.code,
		Output:     string(t.output),
	}
	if !t.start.IsZero() {
		out.StartedAt = t.start.UnixMilli()
	}
	if !t.end.IsZero() {
		out.FinishedAt = t.end.UnixMilli()
	}
	return out
}

// Write 由 exec 的输出复制协程调用，保留有限的输出尾部。
func (t *task) Write(chunk []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.output = append(t.output, chunk...)
	if len(t.output) > maxOutputBytes {
		t.output = t.output[len(t.output)-maxOutputBytes:]
	}
	t.revision++
	select {
	case t.changed <- struct{}{}:
	default:
	}
	return len(chunk), nil
}

// Manager 管理某个工作目录下的后台任务。
type Manager struct {
	mu      sync.Mutex
	tasks   map[string]*task
	order   []string
	observe func(Task)
}

// NewObservedManager 的快照只供展示，与逐次启动绑定的结果回调分开。
func NewObservedManager(observe func(Task)) *Manager {
	return &Manager{tasks: make(map[string]*task), observe: observe}
}

// NewManager 构造一个空的后台任务管理器。
func NewManager() *Manager {
	return NewObservedManager(nil)
}

// Start 启动一条后台命令并立即返回任务快照。
//
// 使用的 shell 与 bash 工具一致：走 shell.ResolveEffective + shell.BuildInvocation，
// 取用户在设置里选中的那个。早前这里硬编码 powershell / sh，于是设置页写着
// 「不影响后台任务」，模型也需要猜两套语法——同一个机器的同一批命令
// 在前台和后台竟然是两种方言。
func (m *Manager) Start(ctx context.Context, workDir, shellID, command string) (Task, error) {
	return m.StartWithNotify(ctx, workDir, shellID, command, nil)
}

// StartWithNotify 为本次启动绑定完成回调。同目录下可有多个会话，不能共用回调。
func (m *Manager) StartWithNotify(ctx context.Context, workDir, shellID, command string, notify func(Task)) (Task, error) {
	return m.StartForOrigin(ctx, workDir, shellID, command, "", notify)
}

func (m *Manager) StartForOrigin(ctx context.Context, workDir, shellID, command, origin string, notify func(Task)) (Task, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return Task{}, errors.New("process: command is required")
	}

	program, option, err := shell.ResolveEffective(shellID)
	if err != nil {
		return Task{}, err
	}
	invocation, err := shell.BuildInvocation(program.Program, option.ID, command)
	if err != nil {
		return Task{}, err
	}

	// 后台任务不跟随单轮取消：用户停止某轮对话不应连带杀掉整条构建。
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	cmd := exec.CommandContext(runCtx, invocation.Program, invocation.Args...)
	// 与 tools.runShell 一致：宿主是无控制台的 GUI 程序，
	// 子进程必须显式禁掉控制台窗口，否则后台任务会弹出黑框。
	winproc.Hide(cmd)
	if workDir != "" {
		cmd.Dir = workDir
	}
	// 必须在 Start 之前设好进程组（Unix）：启动后再设会漏掉已派生的孙进程。
	winproc.SetProcessGroup(cmd)
	// Wait 先回收直接子进程，孙进程即使保留写端也只允许有限的尾部排空时间。
	t := &task{id: uuid.NewString(), command: command, origin: origin, workDir: workDir, shellID: option.ID, status: StatusRunning, start: time.Now(), done: make(chan struct{}), cancel: cancel}
	if m.observe != nil {
		t.changed = make(chan struct{}, 1)
	}
	cmd.Stdout, cmd.Stderr = t, t
	cmd.WaitDelay = 300 * time.Millisecond
	if err := cmd.Start(); err != nil {
		cancel()
		return Task{}, fmt.Errorf("process: start command: %w", err)
	}
	// 启动后立刻纳入进程树管理，理由同上。
	// 拿不到作业句柄不是启动失败：命令已在跑，停在启动前反而让用户无从回收。
	// 但必须记下来，否则超时只会杀掉直接子进程，留下占着端口的子孙。
	tree, treeErr := winproc.AttachTree(cmd)

	t.tree, t.treeError = tree, treeErr
	m.mu.Lock()
	m.tasks[t.id] = t
	m.order = append(m.order, t.id)
	// 超出上限时淘汰最早结束的任务；还在跑的永远保留。
	m.evictLocked()
	m.mu.Unlock()

	started := t.snapshot()
	if m.observe != nil {
		// 登记后才发布；即使立即退出，也先发布可取消的运行态。
		m.observe(started)
		go t.observeOutput(m.observe, started.Revision)
	}
	go func() {
		err := cmd.Wait()
		if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
			err = nil
		}
		cancel()
		// 与 stop 互斥：关闭句柄和发布终态必须是同一个临界区。
		t.mu.Lock()
		if t.tree != nil {
			if !t.stopRequested {
				_ = t.tree.Kill()
			}
			t.tree.Close()
			t.tree = nil
		}
		t.end = time.Now()
		t.status = StatusOK
		if err != nil {
			t.status = StatusFailed
			t.code = cmd.ProcessState.ExitCode()
		}
		if t.stopRequested {
			t.status = StatusStopped
		}
		t.revision++
		t.mu.Unlock()
		close(t.done)
		finished := t.snapshot()
		if m.observe != nil {
			m.observe(finished)
		}
		if notify != nil {
			notify(finished)
		}
	}()

	return started, nil
}

// 管道只发非阻塞变更信号。合并高频写入，静默时不启动定时器。
func (t *task) observeOutput(publish func(Task), revision uint64) {
	for {
		select {
		case <-t.done:
			return
		case <-t.changed:
		}
		select {
		case <-t.done:
			return
		case <-time.After(200 * time.Millisecond):
		}
		snap := t.snapshot()
		if snap.Status != StatusRunning {
			return
		}
		if snap.Revision > revision {
			publish(snap)
			revision = snap.Revision
		}
	}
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

// Stop 终止一条后台命令（包括它派生的整棵进程树）。
//
// 必须同时 kill 进程树而不是只 cancel context：
// 后台命令往往是 npm run dev / go test 这类会自己再派生一堆子孙的程序，
// 只取消直接子进程会留下它们继续占着端口，下一次执行就莫名其妙失败。
func (m *Manager) Stop(id string) error {
	_, err := m.RequestStop(id)
	return err
}

// RequestStop 在同一次加锁中判断任务是否已结束并发出停止请求。
// 返回 false, nil 表示任务已经结束，不需要停止。
func (m *Manager) RequestStop(id string) (bool, error) {
	item, err := m.get(id)
	if err != nil {
		return false, err
	}
	return item.stop(false)
}

// StopByUser 与工具停止竞争同一把锁，只有成功发出树杀的第一个请求能标记来源。
func (m *Manager) StopByUser(id string) (bool, error) {
	item, err := m.get(id)
	if err != nil {
		return false, err
	}
	return item.stop(true)
}

// stop 持锁到 Kill 返回，不能把句柄带出锁再用：Wait 收尾可能已经关闭它。
func (t *task) stop(manual bool) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.status != StatusRunning {
		return false, nil
	}
	if t.stopRequested {
		return false, nil
	}
	// 先终止整组，再通知 CommandContext，防止它提前结束组长。
	if !manual {
		defer t.cancel()
	}
	if t.treeError != nil {
		return false, fmt.Errorf("process: 终止命令时拿不到进程树句柄，可能留下子进程：%w", t.treeError)
	}
	if err := t.tree.Kill(); err != nil {
		return false, err
	}
	t.stopRequested = true
	t.manualStop = manual
	if manual {
		t.cancel()
	}
	return true, nil
}

// StopAll 终止全部后台命令（同样树杀），供应用退出时清理。
func (m *Manager) StopAll() { m.StopOrigin("") }

// StopOrigin 只取消被作废轮次启动的命令。空值表示会话整体结束。
func (m *Manager) StopOrigin(origin string) {
	m.mu.Lock()
	items := make([]*task, 0, len(m.tasks))
	for _, item := range m.tasks {
		if origin == "" || origin == item.origin {
			items = append(items, item)
		}
	}
	m.mu.Unlock()
	for _, item := range items {
		// 退出时尽力清理所有运行中的任务，已完成的任务不会再碰句柄。
		_, _ = item.stop(false)
	}
}
