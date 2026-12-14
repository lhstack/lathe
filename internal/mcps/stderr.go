// stdio 子进程的 stderr 采集。
//
// 为什么必须采：MCP 服务器起不来时，真正的原因几乎总在 stderr 里
// ——npm 缓存缺包、node 版本不对、python 依赖没装、脚本路径写错。
// 不采的话界面只能显示「连接失败」，用户完全无从下手。
//
// 采集必须有上限：某些服务器会持续刷日志，无上限累积会让桌面进程吃满内存。
package mcps

import (
	"io"
	"strings"
	"sync"
)

// maxStderrBytes 是单个服务器 stderr 的保留上限。
//
// 只保留尾部：崩溃堆栈与最终错误总在最后，前面的启动日志价值更低。
const maxStderrBytes = 8 * 1024

// stderrBuffer 是一个只保留尾部的并发安全缓冲。
type stderrBuffer struct {
	mu   sync.Mutex
	data []byte
	// truncated 表示曾经丢弃过前面的内容，用于提示用户「还有更多」。
	truncated bool
}

// newStderrBuffer 构造一个空缓冲。
func newStderrBuffer() *stderrBuffer {
	return &stderrBuffer{}
}

// Write 实现 io.Writer，供 exec.Cmd 直接使用。
func (b *stderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.data = append(b.data, p...)
	if len(b.data) > maxStderrBytes {
		// 多丢一点，避免每来一小段就搬一次内存。
		drop := len(b.data) - maxStderrBytes
		b.data = append(b.data[:0], b.data[drop:]...)
		b.truncated = true
	}
	// 永远返回已消费全部字节：对 exec.Cmd 而言写成功，不会因此报写入错误。
	return len(p), nil
}

// String 返回当前采集到的内容（已去除首尾空白）。
func (b *stderrBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := strings.TrimSpace(string(b.data))
	if text == "" {
		return ""
	}
	if b.truncated {
		return "[更早的输出已省略]\n" + text
	}
	return text
}

// 确认实现 io.Writer；编译期检查，避免签名被改坏。
var _ io.Writer = (*stderrBuffer)(nil)
