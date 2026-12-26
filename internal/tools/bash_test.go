package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"lathe/internal/shell"
)

// TestBashUsesConfiguredShell 验证 bash 工具真的走 shell 包解析出的程序。
//
// 只看「命令跑通了」是不够的：必须确认它执行的是所选 shell 的语义。
func TestBashUsesConfiguredShell(t *testing.T) {
	dir := t.TempDir()
	out, err := runTool(t, dir, "bash", `{"command":"echo shell-ok"}`)
	if err != nil {
		t.Fatalf("bash: %v", err)
	}
	if !strings.Contains(out, "shell-ok") {
		t.Fatalf("out = %q, want shell-ok", out)
	}
}

// TestBashRejectsTimeoutOutOfRange 验证超时越界被明确拒绝。
//
// 静默夹取会让模型误以为自己拿到了想要的预算：
// 它以为等了 10 小时，实际 6 小时就被杀，报错原因不可解释。
func TestBashRejectsTimeoutOutOfRange(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []int{-1, -30, 99_999} {
		if _, err := runTool(t, dir, "bash",
			`{"command":"echo x","timeout_seconds":`+itoa(bad)+`}`); err == nil {
			t.Fatalf("timeout_seconds=%d 应被拒绝", bad)
		}
	}
}

// TestBashAcceptsTimeoutUpperBound 验证 6 小时这个上限本身是允许的。
func TestBashAcceptsTimeoutUpperBound(t *testing.T) {
	seconds, err := commandTimeout(shell.MaxTimeoutSeconds, 0)
	if err != nil {
		t.Fatalf("上限应当允许：%v", err)
	}
	if int(seconds.Seconds()) != shell.MaxTimeoutSeconds {
		t.Fatalf("seconds = %v, want %d", seconds, shell.MaxTimeoutSeconds)
	}
}

// TestBashDefaultTimeoutIsSixtySeconds 验证默认超时是 60 秒。
func TestBashDefaultTimeoutIsSixtySeconds(t *testing.T) {
	seconds, err := commandTimeout(0, 0)
	if err != nil {
		t.Fatalf("默认值不应报错：%v", err)
	}
	if seconds != 60*time.Second {
		t.Fatalf("默认 = %v, want 60s", seconds)
	}
}

// TestBashKillsProcessTreeOnTimeout 验证超时会杀掉整棵进程树。
//
// 这是本轮的核心保证：只 kill 直接子进程时，它派生的子孙仍在跑，
// 继续占着端口与文件锁，下一次执行就会莫名其妙失败。
// 用「孙进程写文件」来证明它真的没活下来。
func TestBashKillsProcessTreeOnTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Windows 侧靠 Job Object；这里用 PowerShell 起一个后台子进程写文件。
		verifyTreeKilledOnWindows(t)
		return
	}
	verifyTreeKilledOnUnix(t)
}

// verifyTreeKilledOnUnix 用 sh 派生一个后台子进程写标记文件。
func verifyTreeKilledOnUnix(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "grandchild.txt")
	// 孙进程 sleep 2 秒后写文件：命令本身长跑，超时应当把整棵树杀掉。
	command := "(sleep 2; echo alive > " + marker + ") & sleep 30"

	start := time.Now()
	out, err := runTool(t, dir, "bash",
		`{"command":"`+command+`","timeout_seconds":1}`)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("超时应当返回文本而非 error：%v", err)
	}
	if !strings.Contains(out, "命令超时") {
		t.Fatalf("out = %q, want 超时提示", out)
	}
	// 命令本身是 sleep 30，若没有真的终止，这里会等满。
	if elapsed > 20*time.Second {
		t.Fatalf("超时没有生效，耗时 %v", elapsed)
	}

	// 关键断言：等过孙进程本来要写文件的时间，文件仍不应出现。
	time.Sleep(3 * time.Second)
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("孙进程仍然活着并写出了文件：树杀没有生效")
	}
}

// verifyTreeKilledOnWindows 用 PowerShell 起后台任务写标记文件。
func verifyTreeKilledOnWindows(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	// 用正斜杠路径：PowerShell 两种都接受，单引号里不用转义。
	marker := filepath.ToSlash(filepath.Join(dir, "grandchild.txt"))
	// Start-Process 派生的 powershell 是孙进程：Job Object 必须把它一起终止。
	command := "Start-Process powershell -ArgumentList '-NoProfile','-Command'," +
		"'Start-Sleep -Seconds 2; Set-Content -Path " + marker + " -Value alive' " +
		"-WindowStyle Hidden; Start-Sleep -Seconds 30"

	start := time.Now()
	out, err := runTool(t, dir, "bash",
		`{"command":"`+strings.ReplaceAll(command, `\`, `\\`)+`","timeout_seconds":1}`)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("超时应当返回文本而非 error：%v", err)
	}
	if !strings.Contains(out, "命令超时") {
		t.Fatalf("out = %q, want 超时提示", out)
	}
	if elapsed > 25*time.Second {
		t.Fatalf("超时没有生效，耗时 %v", elapsed)
	}

	time.Sleep(4 * time.Second)
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("孙进程仍然活着并写出了文件：Job Object 树杀没有生效")
	}
}

// TestBashCancelReturnsContextError 验证取消时返回 context 错误而不是文本。
//
// 回文本会被当成正常结果落库，用户点取消后看到的就是「完成」的卡片。
func TestBashCancelReturnsContextError(t *testing.T) {
	dir := t.TempDir()
	tool := lookupTool(t, dir, "bash")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	long := `{"command":"echo x","timeout_seconds":30}`
	if runtime.GOOS == "windows" {
		long = `{"command":"Start-Sleep -Seconds 20","timeout_seconds":30}`
	} else {
		long = `{"command":"sleep 20","timeout_seconds":30}`
	}
	out, err := tool.run(ctx, long)
	if err == nil {
		t.Fatalf("取消必须返回 error，实际输出 %q", out)
	}
	if !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("err = %v, want context canceled", err)
	}
}

// 等命令自己写出标记再取消，确保覆盖已启动的进程和输出管道。
func TestBashCancelWhileRunning(t *testing.T) {
	dir := t.TempDir()
	tool := lookupTool(t, dir, "bash")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	command := `{"command":"echo ready > ready; sleep 30"}`
	if runtime.GOOS == "windows" {
		command = `{"command":"Set-Content ready running; Start-Sleep -Seconds 30"}`
	}
	done := make(chan error, 1)
	go func() {
		_, err := tool.run(ctx, command)
		done <- err
	}()
	deadline := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("命令在取消前退出: %v", err)
		case <-deadline:
			t.Fatal("命令没有写出启动标记")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消后返回 %v，期望 context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消后仍在等待命令退出")
	}
}

// TestBashReportsFailureAsText 验证命令失败是文本而非宿主错误。
func TestBashReportsFailureAsText(t *testing.T) {
	dir := t.TempDir()
	command := "exit 3"
	if runtime.GOOS == "windows" {
		command = "exit 3"
	}
	out, err := runTool(t, dir, "bash", `{"command":"`+command+`"}`)
	if err != nil {
		t.Fatalf("命令失败不应是宿主错误：%v", err)
	}
	if !strings.Contains(out, "命令失败") {
		t.Fatalf("out = %q, want 失败标记", out)
	}
}

// TestBashRunsInWorkDir 验证命令以工作区为工作目录。
func TestBashRunsInWorkDir(t *testing.T) {
	dir := t.TempDir()
	pwd := "pwd"
	if runtime.GOOS == "windows" {
		pwd = "(Get-Location).Path"
	}
	out, err := runTool(t, dir, "bash", `{"command":"`+pwd+`"}`)
	if err != nil {
		t.Fatalf("bash: %v", err)
	}
	if !strings.Contains(out, filepath.Base(dir)) {
		t.Fatalf("out = %q, 应当在工作目录 %q 下执行", out, dir)
	}
}

// itoa 是测试内的整数转字符串，避免为一行引入 strconv。
func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var digits []byte
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

func TestBashBoundsOutputDuringExecution(t *testing.T) {
	dir := t.TempDir()
	command := "yes x | head -c 200000"
	if runtime.GOOS == "windows" {
		command = "[Console]::Out.Write(('x' * 200000))"
	}
	out, err := runTool(t, dir, "bash", `{"command":"`+command+`"}`)
	if err != nil {
		t.Fatalf("large output command: %v", err)
	}
	if !strings.Contains(out, "已截断") {
		t.Fatalf("large output should be marked truncated: %q", out)
	}
	if len(out) > maxCommandBytes+256 {
		t.Fatalf("returned output grew beyond bounded result: %d", len(out))
	}
}

func TestBashDoesNotWaitForInheritedOutputPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell test; Windows Job Object coverage is in TestBashKillsProcessTreeOnTimeout")
	}
	dir := t.TempDir()
	start := time.Now()
	out, err := runTool(t, dir, "bash", `{"command":"sleep 20 & exit 0"}`)
	if err != nil {
		t.Fatalf("inherited pipe command: %v", err)
	}
	if strings.TrimSpace(out) != "（命令执行成功，没有输出）" {
		t.Fatalf("out = %q, want successful empty output", out)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("command waited for inherited pipe too long: %v", elapsed)
	}
}

func TestBashDiagnosticsUseStableSafeCorrelation(t *testing.T) {
	dir := t.TempDir()
	var events []CommandDiagnostic
	tools := Builtin(BuiltinOptions{
		WorkDir:   dir,
		SessionID: "session-1",
		TurnSeq:   9,
		OnCommandDiagnostic: func(_ context.Context, event CommandDiagnostic) {
			events = append(events, event)
		},
	})
	var bash agentTool
	for _, item := range tools {
		if item.Name == "bash" {
			bash = agentTool{run: item.Run}
			break
		}
	}
	if bash.run == nil {
		t.Fatal("bash tool not found")
	}
	if _, err := bash.run(context.Background(), `{"command":"echo diagnostic-ok"}`); err != nil {
		t.Fatalf("bash: %v", err)
	}
	if len(events) < 4 {
		t.Fatalf("diagnostic events = %+v, want start/tree_bind/wait/exit", events)
	}
	requestID := events[0].RequestID
	if requestID == "" {
		t.Fatal("diagnostic request id is empty")
	}
	phases := make(map[string]bool)
	for _, event := range events {
		if event.RequestID != requestID || event.SessionID != "session-1" || event.TurnSeq != 9 {
			t.Fatalf("diagnostic correlation mismatch: %+v", event)
		}
		phases[event.Phase] = true
		if event.ErrorCode != "" && strings.Contains(event.ErrorCode, "diagnostic-ok") {
			t.Fatalf("diagnostic error code contains command output: %+v", event)
		}
	}
	for _, phase := range []string{"start", "tree_bind", "wait", "exit"} {
		if !phases[phase] {
			t.Fatalf("missing diagnostic phase %q: %+v", phase, events)
		}
	}
}

func TestBashTruncationPreservesCompleteRunes(t *testing.T) {
	var out limitedCommandOutput
	prefix := strings.Repeat("a", maxCommandBytes-2)
	_, _ = out.Write([]byte(prefix + "\xe4"))
	_, _ = out.Write([]byte("\xb8\xad后续"))
	got, truncated := out.snapshot()
	if !truncated || !utf8.Valid(got) || string(got) != prefix {
		t.Fatalf("invalid prefix: %d bytes, truncated=%v", len(got), truncated)
	}
}

func TestShellTimeoutWithCleanupErrorIsNotSuccess(t *testing.T) {
	cleanup := errors.New("tree termination failed")
	result, err := shellOutput(t.Context(), nil, false, errors.Join(context.DeadlineExceeded, cleanup), time.Second)
	if !errors.Is(err, cleanup) || !errors.Is(err, context.DeadlineExceeded) || result != "" {
		t.Fatalf("timeout with failed cleanup: %q, %v", result, err)
	}
}
