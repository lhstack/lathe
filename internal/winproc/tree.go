package winproc

import (
	"os/exec"
)

// Tree 是能整树终止一个子进程的句柄。
//
// 命令工具执行的是「shell + 它派生的整棵进程树」：
// 只 kill 直接子进程会留下孙进程（典型是 npx / go test 派生的
// 子编译器、开发服务器），它们继续占着端口和文件锁，
// 下一次执行就会莫名其妙失败。因此超时与取消都必须树杀。
type Tree struct {
	// windows Job Object / Unix 进程组，由平台文件实现。
	handle treeHandle
}

// treeHandle 是平台相关的实现（Windows: Job Object；Unix: 进程组），
// 由 tree_windows.go / tree_other.go 定义。

// IsZero 判断是否没有可终止的树（例如命令尚未启动）。
func (t *Tree) IsZero() bool { return t == nil || t.handle.isZero() }

// Kill 终止整棵进程树。重复调用是安全的。
func (t *Tree) Kill() error {
	if t.IsZero() {
		return nil
	}
	return t.handle.kill()
}

// Close 释放树句柄。Windows 的最后一个 Job 句柄关闭时也会清理树内进程。
func (t *Tree) Close() error {
	if t == nil || t.handle.isZero() {
		return nil
	}
	err := t.handle.close()
	t.handle = treeHandle{}
	return err
}

// AttachTree 在命令启动后把它的进程树纳入可终止管理。
//
// 必须在 Start 之后调用：Windows 的 Job Object 需要进程句柄，
// Unix 的进程组需要已存在进程的 pid。
func AttachTree(cmd *exec.Cmd) (*Tree, error) {
	handle, err := attachTree(cmd)
	if err != nil {
		return nil, err
	}
	return &Tree{handle: handle}, nil
}
