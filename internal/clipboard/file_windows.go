//go:build windows && !web

package clipboard

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	registerFormat   = user32.NewProc("RegisterClipboardFormatW")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	setClipboardData = user32.NewProc("SetClipboardData")
	globalAlloc      = kernel32.NewProc("GlobalAlloc")
	globalFree       = kernel32.NewProc("GlobalFree")
)

// CopyFile 使用 CF_HDROP，让资源管理器按文件处理附件，而不是粘贴路径文字。
func CopyFile(abs string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// EmptyClipboard 后写入必须有窗口所有者，不能像读位图时传 NULL。
	owner := windows.GetForegroundWindow()
	var pid uint32
	windows.GetWindowThreadProcessId(owner, &pid)
	if owner == 0 || pid != windows.GetCurrentProcessId() {
		return errors.New("请切回应用窗口后重新复制文件")
	}
	copyFormat, err := preferredDropEffectFormat()
	if err != nil {
		return err
	}
	if ok, _, err := openClipboard.Call(uintptr(owner)); ok == 0 {
		return fmt.Errorf("剪贴板正被占用，请重新复制: %w", err)
	}
	defer closeClipboard.Call()
	if ok, _, err := emptyClipboard.Call(); ok == 0 {
		return fmt.Errorf("清空剪贴板失败: %w", err)
	}
	// 先明确声明 DROPEFFECT_COPY，再提供文件，绝不请求移动附件原件。
	if err := writeClipboardData(copyFormat, []byte{1, 0, 0, 0}); err != nil {
		return err
	}
	const cfHDrop = 15
	return writeClipboardData(cfHDrop, fileDropData(abs))
}

func preferredDropEffectFormat() (uintptr, error) {
	name, err := windows.UTF16PtrFromString("Preferred DropEffect")
	if err != nil {
		return 0, err
	}
	format, _, err := registerFormat.Call(uintptr(unsafe.Pointer(name)))
	if format == 0 {
		return 0, fmt.Errorf("注册文件复制格式失败: %w", err)
	}
	return format, nil
}

func writeClipboardData(format uintptr, data []byte) error {
	handle, err := allocateClipboardData(data)
	if err != nil {
		return err
	}
	if ok, _, err := setClipboardData.Call(format, handle); ok == 0 {
		globalFree.Call(handle)
		return fmt.Errorf("复制文件失败: %w", err)
	}
	// SetClipboardData 成功后内存归系统所有。
	return nil
}

func allocateClipboardData(data []byte) (uintptr, error) {
	const gmemMoveable = 0x0002
	size := uintptr(len(data))
	handle, _, err := globalAlloc.Call(gmemMoveable, size)
	if handle == 0 {
		return 0, fmt.Errorf("分配文件剪贴板内存失败: %w", err)
	}
	address, _, err := globalLock.Call(handle)
	if address == 0 {
		globalFree.Call(handle)
		return 0, fmt.Errorf("锁定文件剪贴板内存失败: %w", err)
	}
	err = windows.WriteProcessMemory(windows.CurrentProcess(), address, &data[0], size, nil)
	globalUnlock.Call(handle)
	if err != nil {
		globalFree.Call(handle)
		return 0, fmt.Errorf("写入文件剪贴板内存失败: %w", err)
	}
	return handle, nil
}
