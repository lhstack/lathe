package reqlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestLoggerWritesJSONL 守住日志真的能落盘且格式可解析。
//
// 这是排查链路的根基：日志写不出来，「为什么没压缩」就永远只能靠反推。
func TestLoggerWritesJSONL(t *testing.T) {
	dir := t.TempDir()
	logger := New(filepath.Join(dir, "logs"))

	triggered := true
	logger.Write(Entry{
		Kind:       KindEstimate,
		SessionID:  "session-1",
		Estimated:  251000,
		Threshold:  252000,
		BaseTokens: 250000,
		Estimator:  "real-base+cjk",
		Messages:   12,
		Triggered:  &triggered,
	})

	files, err := filepath.Glob(filepath.Join(dir, "logs", "requests-*.log"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("应产出 1 个日志文件，got=%d", len(files))
	}

	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("应写入 1 行，got=%d", len(lines))
	}

	var entry Entry
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("日志行不是合法 JSON: %v", err)
	}
	if entry.Kind != KindEstimate {
		t.Fatalf("Kind 应为 %s，got=%s", KindEstimate, entry.Kind)
	}
	if entry.Estimated != 251000 || entry.Threshold != 252000 {
		t.Fatalf("估算值/阈值未正确落盘: %+v", entry)
	}
	if entry.BaseTokens != 250000 {
		t.Fatalf("BaseTokens 是排查关键字段，应为 250000，got=%d", entry.BaseTokens)
	}
	if entry.Time == "" {
		t.Fatal("Time 不应为空")
	}
}

// TestLoggerDisabledWritesNothing 守住「未配置目录时不产生任何文件」。
func TestLoggerDisabledWritesNothing(t *testing.T) {
	logger := New("")
	if logger.Enabled() {
		t.Fatal("空目录不应启用日志")
	}
	// 空操作不应 panic。
	logger.Write(Entry{Kind: KindRun})
	logger.WriteContext(ContextEntry{Phase: "request"})
	(*Logger)(nil).WriteContext(ContextEntry{Phase: "request"})
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestLoggerReleasesHandle 守住「写完就释放句柄」。
//
// Windows 上常开句柄会锁住文件，令数据目录（或测试临时目录）无法删除：
// 排查用旁路绝不能有这种副作用。
func TestLoggerReleasesHandle(t *testing.T) {
	dir := t.TempDir()
	logger := New(filepath.Join(dir, "logs"))
	logger.Write(Entry{Kind: KindRun, Phase: "start"})

	// 句柄若仍被持有，RemoveAll 会失败。
	if err := os.RemoveAll(filepath.Join(dir, "logs")); err != nil {
		t.Fatalf("日志文件句柄未释放，无法删除目录: %v", err)
	}
}

// TestLoggerAppendsAcrossWrites 守住「多次写入追加而不是覆盖」。
func TestLoggerAppendsAcrossWrites(t *testing.T) {
	dir := t.TempDir()
	logger := New(dir)
	logger.Write(Entry{Kind: KindRun, Phase: "start"})
	logger.Write(Entry{Kind: KindRun, Phase: "finish"})

	files, _ := filepath.Glob(filepath.Join(dir, "requests-*.log"))
	if len(files) != 1 {
		t.Fatalf("应只有 1 个文件，got=%d", len(files))
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("两次写入应得到 2 行，got=%d", len(lines))
	}
}

func TestLoggerRestrictsOldFileBeforeWritingError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 使用 ACL")
	}
	dir := t.TempDir()
	logger := New(dir)
	logger.Write(Entry{Kind: KindRun, Phase: "request"})
	files, err := filepath.Glob(filepath.Join(dir, "requests-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("log files: %v, %v", files, err)
	}
	if err := os.Chmod(files[0], 0o644); err != nil {
		t.Fatal(err)
	}
	logger.Write(Entry{Kind: KindRun, Phase: "retry", Err: "http_400", ErrorDetail: &ErrorDetail{Status: 400, Message: "unsupported option\ntry again"}})
	info, err := os.Stat(files[0])
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected owner-only access: %v, %v", info, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil || strings.Count(string(data), "\n") != 2 || !strings.Contains(string(data), `"message":"unsupported option\ntry again"`) {
		t.Fatalf("invalid JSONL: %s, %v", data, err)
	}
}

func TestContextLogSeparateDailyFiles(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	l.Write(Entry{Kind: KindRun, Phase: "request", Detail: "ordinary-log-only"})
	l.WriteContext(ContextEntry{Phase: "request", Input: &ContextInput{ToolResultBytes: 300}})
	l.WriteContext(ContextEntry{Phase: "result", Usage: &ContextUsage{Reported: true, PromptTokens: 11}})
	for _, prefix := range []string{"context", "requests"} {
		files, err := filepath.Glob(filepath.Join(dir, prefix+"-????-??-??.log"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %v", prefix, err)
		}
		var lines int
		for _, path := range files {
			if runtime.GOOS != "windows" {
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("insecure file %s: %v", path, err)
				}
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				lines++
				var e ContextEntry
				if err := json.Unmarshal([]byte(line), &e); err != nil || len(e.Time) < 10 || !strings.HasSuffix(path, prefix+"-"+e.Time[:10]+".log") {
					t.Fatalf("time/file mismatch: %s %v", line, err)
				}
				if (prefix == "requests") != strings.Contains(line, "ordinary-log-only") || (prefix == "context") != (e.Usage != nil || e.Input != nil) {
					t.Fatalf("mixed log: %s", line)
				}
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		if prefix == "requests" && lines != 1 || prefix == "context" && lines != 2 {
			t.Fatalf("%s: %d lines", prefix, lines)
		}
	}
	// 模拟日志位置不可写，不得使请求失败。
	bad := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(bad, nil, 0600); err != nil {
		t.Fatal(err)
	}
	New(bad).WriteContext(ContextEntry{Phase: "request"})
}

func TestContextLogWritesFunctionToolNames(t *testing.T) {
	dir := t.TempDir()
	logger := New(dir)
	want := []string{"read", "mcp__fixture__inspect"}
	logger.WriteContext(ContextEntry{
		SessionID: "session-1",
		Phase:     "request",
		Input:     &ContextInput{ToolDefinitions: len(want), FunctionTools: want},
	})

	files, err := filepath.Glob(filepath.Join(dir, "context-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("context log files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var entry ContextEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Input == nil || entry.Input.ToolDefinitions != len(want) || !slices.Equal(entry.Input.FunctionTools, want) {
		t.Fatalf("function tool names were not persisted: %+v", entry.Input)
	}
}

func TestDiagnosticsLogWritesSafeJSONL(t *testing.T) {
	dir := t.TempDir()
	logger := New(dir)
	logger.WriteDiagnostic(DiagnosticEntry{
		Kind:         "command",
		Phase:        "exit",
		SessionID:    "session-1",
		TurnSeq:      7,
		ToolCallID:   "PRIVATE-untrusted-call-id",
		RequestID:    "request-1",
		Outcome:      "success",
		DurationMs:   12,
		TreeAttached: new(true),
		ExitCode:     new(0),
	})

	files, err := filepath.Glob(filepath.Join(dir, "diagnostics-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("diagnostics files: %v, %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var entry DiagnosticEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("diagnostics is not JSON: %v", err)
	}
	if entry.Kind != "command" || entry.Phase != "exit" || entry.RequestID != "request-1" {
		t.Fatalf("unexpected diagnostics entry: %+v", entry)
	}
	if entry.ExitCode == nil || *entry.ExitCode != 0 || entry.ToolCallID == "" || strings.Contains(string(raw), "PRIVATE-") || strings.Contains(string(raw), "commandBody") || strings.Contains(string(raw), "output") {
		t.Fatalf("diagnostics contains forbidden payload fields: %s", raw)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(files[0])
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("diagnostics permissions: %v, %v", info, err)
		}
	}
}
