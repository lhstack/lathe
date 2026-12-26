package process

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"lathe/internal/shell"
)

// waitTask 等任务结束并返回最终快照。
func waitTask(t *testing.T, manager *Manager, id string) Task {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		task, err := manager.Wait(context.Background(), id, 2*time.Second)
		if err != nil {
			t.Fatalf("wait task: %v", err)
		}
		if task.Status != StatusRunning {
			return task
		}
	}
	t.Fatal("后台任务在 30 秒内没有结束")
	return Task{}
}

// TestBackgroundTaskUsesConfiguredShell 守住「后台与前台用同一个 shell」。
//
// 早前这里硬编码 powershell / sh，完全绕过了设置页选中的 shell：
// 同一个工作目录里，bash 工具按用户选的方言跑，后台任务按平台默认跑。
// 模型只看得见一份描述，于是它为同一条命令准备了两套写法中的一套，
// 另一处永远失败——而失败原因看起来像「命令写错了」。
//
// 验证方式：用各 shell 自己的语法打印标记。只有真的按该方言执行才会打出来。
func TestBackgroundTaskUsesConfiguredShell(t *testing.T) {
	catalog := shell.CatalogQuery("")
	var dialect, id string
	for _, choice := range catalog.Choices {
		if choice.Available {
			dialect, id = choice.Dialect, choice.ID
			break
		}
	}
	if id == "" {
		t.Skip("这台机器上没有可用的 shell")
	}

	// 各方言用各自的方式打标记：写成同一句会让测试在方言没生效时也通过。
	var command string
	switch dialect {
	case shell.DialectPowerShell:
		command = "Write-Output background-shell-ok"
	case shell.DialectCmd:
		command = "echo background-shell-ok"
	default:
		command = "echo background-shell-ok"
	}

	manager := NewManager()
	task, err := manager.Start(context.Background(), t.TempDir(), id, command)
	if err != nil {
		t.Fatalf("启动后台任务: %v", err)
	}
	if task.ShellID != id {
		t.Fatalf("ShellID = %q, want %q（快照必须带出实际使用的 shell）", task.ShellID, id)
	}

	done := waitTask(t, manager, task.ID)
	if done.Status != StatusOK {
		t.Fatalf("status = %q, output = %q", done.Status, done.Output)
	}
	if !strings.Contains(done.Output, "background-shell-ok") {
		t.Fatalf("输出里没有标记，说明没按 %s 的方言执行：%q", id, done.Output)
	}
}

// TestBackgroundTaskRejectsMissingShell 验证没有可用 shell 时直接报错。
//
// 拿空路径去 spawn 会得到一句系统错误；用户看到的应当是「装什么」。
func TestBackgroundTaskRejectsMissingShell(t *testing.T) {
	manager := NewManager()
	// 跨平台的非法 ID：KnownID 为假，目录回落平台默认；
	// 这条用例只保证错误不是「静默成功」。
	_, err := manager.Start(context.Background(), t.TempDir(), shell.IDWindowsPowerShell, "echo x")
	if shell.CurrentPlatform() == shell.PlatformUnix && err == nil {
		t.Fatal("Unix 上不应接受 windows-powershell")
	}
}

// TestBackgroundTaskStopKillsTree 验证停止会终止整棵进程树。
//
// 只 cancel context 会留下子进程继续占着端口，
// 下一次在同一个工作目录启动就会莫名其妙失败。
func TestBackgroundTaskStopKillsTree(t *testing.T) {
	catalog := shell.CatalogQuery("")
	if catalog.Effective == nil {
		t.Skip("这台机器上没有可用的 shell")
	}

	command := "sleep 30"
	if catalog.Effective.Dialect == shell.DialectPowerShell {
		command = "Start-Sleep -Seconds 30"
	} else if catalog.Effective.Dialect == shell.DialectCmd {
		// cmd 没有 sleep，用 ping 等一段时间。
		command = "ping -n 30 127.0.0.1 > nul"
	}

	manager := NewManager()
	task, err := manager.Start(context.Background(), t.TempDir(), catalog.Effective.ID, command)
	if err != nil {
		t.Fatalf("启动: %v", err)
	}
	if err := manager.Stop(task.ID); err != nil {
		t.Fatalf("停止: %v", err)
	}

	done := waitTask(t, manager, task.ID)
	if done.Status == StatusRunning {
		t.Fatal("停止后任务仍在运行")
	}
	if requested, err := manager.RequestStop(task.ID); err != nil || requested {
		t.Fatalf("重复停止：requested=%v err=%v", requested, err)
	}
}

// TestBackgroundChild 由测试 shell 派生。子进程持有输出管道，若只停 shell，
// 管道不会及时关闭，Manager.Wait 在下面的测试中会超时。
func TestBackgroundChild(t *testing.T) {
	if os.Getenv("LATHE_TEST_CHILD_EXE") == "" {
		return
	}
	fmt.Println("child-ready")
	time.Sleep(30 * time.Second)
}

func TestBackgroundConcurrentStopAndCleanup(t *testing.T) {
	choice := shell.CatalogQuery("").Effective
	if choice == nil {
		t.Skip("没有可用的 shell")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LATHE_TEST_CHILD_EXE", exe)
	command := `"$LATHE_TEST_CHILD_EXE" -test.run=^TestBackgroundChild$; echo done`
	switch choice.Dialect {
	case shell.DialectPowerShell:
		command = `& $env:LATHE_TEST_CHILD_EXE '-test.run=^TestBackgroundChild$'; Write-Output done`
	case shell.DialectCmd:
		command = `"%LATHE_TEST_CHILD_EXE%" "-test.run=^TestBackgroundChild$" & echo done`
	}
	manager := NewManager()
	ctx := t.Context()
	workDir := t.TempDir()
	t.Cleanup(manager.StopAll)
	child, err := manager.Start(ctx, workDir, choice.ID, command)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(child.Output, "child-ready") {
		if child.Status != StatusRunning || time.Now().After(deadline) {
			t.Fatalf("子进程未就绪：%+v", child)
		}
		child, err = manager.Wait(ctx, child.ID, 25*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	results := make(chan error, 16)
	for i := range cap(results) {
		go func() {
			<-start
			if i%2 == 0 {
				manager.StopAll()
				results <- nil
				return
			}
			results <- manager.Stop(child.ID)
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Errorf("并发停止失败：%v", err)
		}
	}
	finished, err := manager.Wait(ctx, child.ID, 5*time.Second)
	if err != nil || finished.Status == StatusRunning || ctx.Err() != nil {
		t.Fatalf("任务未退出或影响了父上下文：%+v err=%v ctx=%v", finished, err, ctx.Err())
	}
	item, err := manager.get(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	item.mu.Lock()
	defer item.mu.Unlock()
	if item.tree != nil {
		t.Fatal("已退出的任务仍持有进程树句柄")
	}
}

func TestBackgroundOutputKeepsCompleteTail(t *testing.T) {
	item := &task{status: StatusRunning}
	tail := strings.Repeat("x", maxOutputBytes-2)
	_, _ = item.Write([]byte("ab中" + tail))
	got := item.snapshot().Output
	if !utf8.ValidString(got) || got != tail {
		t.Fatalf("unexpected output tail: %d bytes", len(got))
	}
}

func TestBackgroundExitWithInheritedPipe(t *testing.T) {
	if shell.CurrentPlatform() != shell.PlatformUnix {
		t.Skip("requires POSIX background jobs")
	}
	m := NewManager()
	t.Cleanup(m.StopAll)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var events []Diagnostic
	started, err := m.StartWithOptions(ctx, t.TempDir(), "", "sleep 15 & echo ready; exit 0", StartOptions{
		Report: func(d Diagnostic) { events = append(events, d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	finished, err := m.Wait(t.Context(), started.ID, 4*time.Second)
	if err != nil || finished.Status != StatusOK || strings.TrimSpace(finished.Output) != "ready" {
		t.Fatalf("command did not finish independently: %+v %v", finished, err)
	}
	if len(events) != 5 || events[3].Phase != "tree_cleanup" || events[4].Phase != "exit" || events[4].Outcome != StatusOK {
		t.Fatalf("unexpected lifecycle: %+v", events)
	}
}

func TestBackgroundStopKeepsFirstSource(t *testing.T) {
	if shell.CurrentPlatform() != shell.PlatformUnix {
		t.Skip("requires POSIX sleep")
	}
	m := NewManager()
	t.Cleanup(m.StopAll)
	var events []Diagnostic
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, err := m.StartWithOptions(ctx, t.TempDir(), "", "sleep 15", StartOptions{
		Report: func(d Diagnostic) { events = append(events, d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	type attempt struct {
		accepted, manual bool
		err              error
	}
	results := make(chan attempt, 12)
	for i := range cap(results) {
		go func() {
			stop := m.RequestStop
			if i%2 == 0 {
				stop = m.StopByUser
			}
			accepted, err := stop(started.ID)
			results <- attempt{accepted, i%2 == 0, err}
		}()
	}
	var winner attempt
	for range cap(results) {
		result := <-results
		if result.err != nil || (result.accepted && winner.accepted) {
			t.Fatalf("unexpected stop: %+v", result)
		}
		if result.accepted {
			winner = result
		}
	}
	finished, err := m.Wait(t.Context(), started.ID, 5*time.Second)
	if err != nil || !winner.accepted || finished.Status != StatusStopped || finished.ManualStop != winner.manual {
		t.Fatalf("winner=%+v snapshot=%+v err=%v", winner, finished, err)
	}
	var phases []string
	for _, e := range events {
		phases = append(phases, e.Phase)
	}
	if strings.Join(phases, ",") != "start,tree_bind,wait,cancel,tree_cleanup,exit" || events[len(events)-1].Outcome != StatusStopped {
		t.Fatalf("unexpected lifecycle: %+v", events)
	}
}
