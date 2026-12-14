//go:build !windows

package winproc

import "os/exec"

// Hide 在非 Windows 平台是空操作。
//
// 这里刻意保留同名函数：调用方（tools 与 process）不该为了平台差异写分支，
// 也就不会漏掉某一个启动点。非 Windows 平台本就不会为此弹窗口。
func Hide(_ *exec.Cmd) {}
