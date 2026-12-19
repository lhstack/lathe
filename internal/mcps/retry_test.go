package mcps

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestRegistryRetriesAfterCooldown 锁定「失败不是永久的」。
//
// 这是用户报的核心问题：服务器明明可用，界面却一直显示连不上，
// 点「重新连接」也恢复不了。根因就是失败被永久缓存、从不重试。
//
// 这里直接改写内部记录的发生时间（而不是真等 15s）：
// 冷却期的语义是「多久之后允许重试」，用时间戳表达最直接。
func TestRegistryRetriesAfterCooldown(t *testing.T) {
	cfg := ServerConfig{
		Name:      "broken",
		Transport: TransportStdio,
		Command:   "this-command-does-not-exist-xyz",
	}
	registry := NewRegistry([]ScopedConfig{{ServerConfig: cfg, Scope: ScopeGlobal}}, t.TempDir())
	defer registry.Close()

	registry.Tools(context.Background())
	if _, ok := registry.Errors()["broken"]; !ok {
		t.Fatal("首次失败应被记录")
	}

	// 冷却期内：仍然报同一条失败（不重复拉起进程）。
	registry.Tools(context.Background())
	if _, ok := registry.Errors()["broken"]; !ok {
		t.Fatal("冷却期内应保持失败状态")
	}

	// 把失败时间往前推，模拟冷却期已过：此时应允许重试，
	// 重试仍失败说明真的去连了，而不是继续返回缓存。
	registry.mu.Lock()
	item := registry.failures["broken"]
	item.when = time.Now().Add(-2 * failureCooldown)
	registry.failures["broken"] = item
	registry.mu.Unlock()

	if _, ok := registry.failureOfAfterLock("broken"); ok {
		t.Fatal("冷却期过后不应再命中失败缓存")
	}
}

// failureOfAfterLock 是测试辅助：按生产代码同样的规则判断是否还在冷却期。
//
// 单独包一层是为了避免测试里直接读 failures 时绕过 expiry 逻辑。
func (r *Registry) failureOfAfterLock(name string) (error, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failureOf(name)
}

// TestRegistryRetryClearsFailures 锁定「重新连接」按钮的实际效果。
//
// 只重新调 Tools() 是不够的：失败一旦被记住就直接返回缓存。
// Retry 必须能把缓存清掉，否则按钮只是个装饰。
func TestRegistryRetryClearsFailures(t *testing.T) {
	cfg := ServerConfig{
		Name:      "broken",
		Transport: TransportStdio,
		Command:   "this-command-does-not-exist-xyz",
	}
	registry := NewRegistry([]ScopedConfig{{ServerConfig: cfg, Scope: ScopeGlobal}}, t.TempDir())
	defer registry.Close()

	registry.Tools(context.Background())
	if len(registry.Errors()) != 1 {
		t.Fatal("首次失败应被记录")
	}

	registry.Retry()
	if len(registry.Errors()) != 0 {
		t.Fatal("Retry 必须清空失败缓存")
	}
}

// TestTimeoutIsNotCachedAsFailure 锁定「超时不算终态」。
//
// 超时只说明「这次没等到」，不代表配置错了。
// 把它当终态会把一次冷启动拉包的延迟变成永久无法连接
// ——npx 首次运行实测就要 13~20s。
func TestTimeoutIsNotCachedAsFailure(t *testing.T) {
	registry := NewRegistry(nil, t.TempDir())
	registry.recordFailure("slow", context.DeadlineExceeded)

	if _, ok := registry.Errors()["slow"]; ok {
		t.Fatal("超时不应被记成永久失败")
	}
}

// TestCanceledIsNotCachedAsFailure 同上，取消也属于「这次没等到」。
func TestCanceledIsNotCachedAsFailure(t *testing.T) {
	registry := NewRegistry(nil, t.TempDir())
	registry.recordFailure("slow", context.Canceled)

	if _, ok := registry.Errors()["slow"]; ok {
		t.Fatal("取消不应被记成永久失败")
	}
}

// TestWrappedTimeoutIsNotCachedAsFailure 覆盖被包了一层的超时。
//
// go-sdk 会把底层错误包好几层，有些分支只留下字符串，
// 因此 isTimeout 既看 errors.Is 也看文字。
func TestWrappedTimeoutIsNotCachedAsFailure(t *testing.T) {
	registry := NewRegistry(nil, t.TempDir())
	wrapped := errors.Join(errors.New("连接 MCP 服务器失败"), context.DeadlineExceeded)
	registry.recordFailure("slow", wrapped)

	if _, ok := registry.Errors()["slow"]; ok {
		t.Fatal("被包裹的超时也不应被记成永久失败")
	}
}

// TestStderrIsCapturedOnConnectFailure 锁定「子进程 stderr 要进错误信息」。
//
// 用户看到的「连不上」背后几乎总有 stderr 里的真因
// （npm 缺包、node 版本不对、脚本路径错），不采集就只能让人干瞪眼。
func TestStderrIsCapturedOnConnectFailure(t *testing.T) {
	dir := t.TempDir()
	command, args := "/bin/sh", []string{"-c", "echo 'Error: Cannot find package minimatch' >&2; exit 1"}
	if runtime.GOOS == "windows" {
		command, args = "cmd.exe", []string{"/d", "/c", "echo Error: Cannot find package minimatch 1>&2 & exit /b 1"}
	}

	cfg := ServerConfig{
		Name:      "crashing",
		Transport: TransportStdio,
		Command:   command,
		Args:      args,
	}
	registry := NewRegistry([]ScopedConfig{{ServerConfig: cfg, Scope: ScopeGlobal}}, dir)
	defer registry.Close()

	registry.Tools(context.Background())
	failure := registry.Errors()["crashing"]
	if failure == nil {
		t.Fatal("脚本崩溃时应记录失败")
	}
	if !strings.Contains(failure.Error(), "minimatch") {
		t.Fatalf("错误信息应包含子进程 stderr 的关键行，实际：%v", failure)
	}
}

// TestStderrBufferKeepsTail 锁定「只保留尾部」。
//
// 采集必须有上限：某些服务器会持续刷日志，无上限累积会吃满内存。
// 保留尾部而不是头部，是因为崩溃堆栈与最终错误总在最后。
func TestStderrBufferKeepsTail(t *testing.T) {
	buffer := newStderrBuffer()
	// 写超过上限的内容，确保触发裁剪。
	filler := strings.Repeat("x", maxStderrBytes)
	if _, err := buffer.Write([]byte("EARLY-MARKER\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := buffer.Write([]byte(filler)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := buffer.Write([]byte("\nLATE-MARKER")); err != nil {
		t.Fatalf("Write: %v", err)
	}

	text := buffer.String()
	if !strings.Contains(text, "LATE-MARKER") {
		t.Fatal("必须保留尾部内容")
	}
	if strings.Contains(text, "EARLY-MARKER") {
		t.Fatal("超出上限后应丢弃头部内容")
	}
	if !strings.Contains(text, "更早的输出已省略") {
		t.Fatal("截断后应提示还有更早的输出")
	}
	if len(text) > maxStderrBytes+256 {
		t.Fatalf("保留量应有上限，实际 %d 字节", len(text))
	}
}
