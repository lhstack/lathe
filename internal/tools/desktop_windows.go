package tools

import (
	"errors"
	"path/filepath"
	"runtime"

	"golang.org/x/sys/windows"
)

// DesktopDirectory 跟随 Windows 的桌面重定向（如 OneDrive），不创建目录。
// 是否存在和可读由选择器随后的目录浏览统一检查。
func DesktopDirectory() (string, error) {
	// COM 按线程计数；若宿主已用另一种模式初始化，就沿用它，不替宿主释放。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	switch windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED) {
	case nil, windows.Errno(windows.S_FALSE):
		defer windows.CoUninitialize()
	case windows.Errno(windows.RPC_E_CHANGED_MODE):
	default:
		return "", errors.New("无法初始化系统目录服务，请手动选择目录")
	}

	dir, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DONT_VERIFY)
	if err != nil || !filepath.IsAbs(dir) {
		return "", errors.New("无法确定系统桌面的位置，请手动选择目录")
	}
	return dir, nil
}
