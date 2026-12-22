package tools

import (
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDesktopDirectoryUsesWindowsKnownFolder(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// 模拟宿主已初始化 COM 的工作线程。
	switch err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err {
	case nil, windows.Errno(windows.S_FALSE):
		defer windows.CoUninitialize()
	case windows.Errno(windows.RPC_E_CHANGED_MODE):
	default:
		t.Fatal(err)
	}

	// 只查询路径，不列举或创建实际桌面上的任何文件。
	want, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DONT_VERIFY)
	if err != nil {
		t.Skip("当前测试账户没有可解析的桌面")
	}
	got, err := DesktopDirectory()
	if err != nil || got != want {
		t.Fatalf("desktop does not match the current Windows known folder: %v", err)
	}
}
