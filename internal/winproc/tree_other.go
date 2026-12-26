//go:build !windows

package winproc

import (
	"errors"
	"os/exec"
	"syscall"
)

// treeHandle 在 Unix 上退化为进程组 id。
type treeHandle struct {
	pgid int
	// valid 表示进程组已经生效（命令确实启动过）。
	valid bool
}

// isZero 判断是否未持有进程组。
func (h treeHandle) isZero() bool { return !h.valid }

// attachTree 记录子进程的进程组。
//
// 进程组必须在 Start 之前通过 SysProcAttr.Setpgid 设好：
// 启动之后再改，子进程可能已经派生了孙进程，它们仍留在旧组里，
// 于是 Kill(-pgid) 只能杀掉一部分。因此这里只读取、不回设。
func attachTree(cmd *exec.Cmd) (treeHandle, error) {
	if cmd == nil || cmd.Process == nil {
		return treeHandle{}, errors.New("winproc: command has not started")
	}
	// Setpgid 由 SetProcessGroup 在 Start 之前设入；没设时 pid 就是它自己的组。
	return treeHandle{pgid: cmd.Process.Pid, valid: true}, nil
}

// kill 向整个进程组发送 SIGKILL。
//
// 负 pid 是「发给该进程组」的约定，比逐个枚举子孙进程可靠：
// 后者有竞态，遍历时仍可能漏掉刚被派生的进程。
func (h treeHandle) kill() error {
	if !h.valid {
		return nil
	}
	err := syscall.Kill(-h.pgid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		// 进程组已经全退出了，这不是失败。
		return nil
	}
	return err
}

// close 在 Unix 上没有额外资源要释放。
func (h treeHandle) close() error { return nil }

// SetProcessGroup 让子进程自成进程组，以便整组终止。
//
// 必须在 cmd.Start() 之前调用，理由见 attachTree。
func SetProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}
