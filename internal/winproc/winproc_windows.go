//go:build windows

// Package winproc 负责 Windows 下子进程与窗口表观的开关。
//
// 只有一处职责：让「宿主是 GUI 程序」这件事不泄漏到子进程上。
// 主程序用 `-H windowsgui` 构建后自身没有控制台，
// 此时启动 powershell 这类控制台程序，Windows 会为它新建一个黑窗口，
// 每次工具调用都闪一下，用户会以为程序出错。必须在创建处显式禁掉。
package winproc

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Hide 让子进程不创建控制台窗口。
//
// 用 CREATE_NO_WINDOW 而不是 DETACHED_PROCESS：
// 前者仍然给子进程一个不可见的控制台，stdout/stderr 管道照常工作；
// 后者会让子进程完全没有控制台，某些程序（尤其是 powershell）行为会变。
// 两个标志互斥，因此这里只做位或，不覆盖调用方已有的其它标志。
func Hide(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
