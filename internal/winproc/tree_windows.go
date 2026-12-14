//go:build windows

package winproc

import (
	"errors"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// treeHandle 在 Windows 上是一个 Job Object。
//
// 选 Job Object 而不是 taskkill /T：后者要额外起一个进程、依赖
// 命令行解析，且拿不到「这个进程已经退出」的确切状态。
// Job Object 由内核记账，进程组一关整棵树一起走。
type treeHandle struct {
	job windows.Handle
}

// isZero 判断是否未持有句柄。
func (h treeHandle) isZero() bool { return h.job == 0 }

// attachTree 在子进程启动后把它放进新的 Job Object。
//
// 关键点：
//   - JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE：宿主异常退出时内核仍会清理整棵树，
//     否则崩溃一次就留下一堆孤儿进程。
//   - 不设 JOB_OBJECT_LIMIT_BREAKAWAY_OK：那会允许子进程主动脱离作业，
//     树杀就形同虚设。
func attachTree(cmd *exec.Cmd) (treeHandle, error) {
	if cmd == nil || cmd.Process == nil {
		return treeHandle{}, errors.New("winproc: command has not started")
	}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return treeHandle{}, err
	}

	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		windows.CloseHandle(job)
		return treeHandle{}, err
	}

	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		return treeHandle{}, err
	}
	defer windows.CloseHandle(process)

	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		windows.CloseHandle(job)
		return treeHandle{}, err
	}
	return treeHandle{job: job}, nil
}

// kill 终止作业内的全部进程。
func (h treeHandle) kill() error {
	if h.job == 0 {
		return nil
	}
	return windows.TerminateJobObject(h.job, 1)
}

// close 释放作业句柄；KILL_ON_JOB_CLOSE 会让最后一个句柄关闭时清理剩余进程。
func (h treeHandle) close() {
	if h.job != 0 {
		windows.CloseHandle(h.job)
	}
}

// SetProcessGroup 在 Windows 上不需要额外设置。
//
// 整树终止靠 Job Object（见 attachTree），与 Unix 的进程组是两套机制。
// 保留同名函数是为了让调用点不写平台分支——漏掉一处就等于树杀失效。
func SetProcessGroup(_ *exec.Cmd) {}
