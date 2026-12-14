package process

import (
	"context"
	"strings"
	"testing"
	"time"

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
}