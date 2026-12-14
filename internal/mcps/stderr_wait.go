// stderr 采集的小工具函数，与 registry 的失败上报配合使用。
package mcps

import (
	"time"
)

// waitStderr 等待子进程把 stderr 写完，最多等 budget。
//
// 为什么需要等：握手失败往往发生在子进程「刚打印完崩溃堆栈就退出」的瞬间。
// 立刻读缓冲可能只拿到半行，最关键的 `Error: Cannot find package ...` 还没到。
// 这里用轮询而不是等 EOF：stderr 管道的 EOF 依赖进程真正退出，
// 而进程可能还活着（比如只是握手协议不对），等 EOF 会白等到超时。
func waitStderr(buffer *stderrBuffer, budget time.Duration) string {
	if buffer == nil {
		return ""
	}
	deadline := time.Now().Add(budget)
	// 首次立刻取一次：已经写完的情况不必等待。
	last := buffer.String()
	if last != "" {
		// 已经拿到内容，再给一个极短的窗口让人把最后一行写完。
		time.Sleep(30 * time.Millisecond)
		return buffer.String()
	}
	for time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		if current := buffer.String(); current != "" {
			// 拿到第一段后继续观察到 budget 用完，避免只截到堆栈的前两行。
			time.Sleep(60 * time.Millisecond)
			return buffer.String()
		}
	}
	return ""
}
