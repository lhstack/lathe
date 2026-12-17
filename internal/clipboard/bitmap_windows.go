//go:build windows

package clipboard

import (
	"errors"
	"fmt"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

var (
	user32            = windows.NewLazySystemDLL("user32.dll")
	kernel32          = windows.NewLazySystemDLL("kernel32.dll")
	openClipboard     = user32.NewProc("OpenClipboard")
	closeClipboard    = user32.NewProc("CloseClipboard")
	getClipboardData  = user32.NewProc("GetClipboardData")
	clipboardSequence = user32.NewProc("GetClipboardSequenceNumber")
	globalSize        = kernel32.NewProc("GlobalSize")
	globalLock        = kernel32.NewProc("GlobalLock")
	globalUnlock      = kernel32.NewProc("GlobalUnlock")
)

// 剪贴板按线程打开；WebView 可能仍在处理同一次粘贴，短暂等待它释放。
func readBitmap() ([]byte, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	sequence, _, _ := clipboardSequence.Call()
	for attempt := 0; ; attempt++ {
		opened, _, err := openClipboard.Call(0)
		if opened != 0 {
			break
		}
		if attempt == 4 {
			return nil, fmt.Errorf("剪贴板正被占用，请重新粘贴: %w", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer closeClipboard.Call()
	if current, _, _ := clipboardSequence.Call(); current != sequence {
		return nil, errors.New("剪贴板内容已更改，请重新粘贴")
	}
	// Windows 可从 CF_BITMAP 自动合成 DIB。优先保留 V5 的透明通道。
	const cfDIBV5, cfDIB = 17, 8
	handle, _, _ := getClipboardData.Call(cfDIBV5)
	if handle == 0 {
		handle, _, _ = getClipboardData.Call(cfDIB)
	}
	if handle == 0 {
		return nil, nil
	}
	size, _, err := globalSize.Call(handle)
	if size == 0 {
		return nil, fmt.Errorf("获取剪贴板位图大小失败: %w", err)
	}
	if size > 128<<20 {
		return nil, errors.New("剪贴板原始位图超过 128 MB")
	}
	address, _, err := globalLock.Call(handle)
	if address == 0 {
		return nil, fmt.Errorf("锁定剪贴板位图失败: %w", err)
	}
	defer globalUnlock.Call(handle)
	// 系统持有原始缓冲区，关闭剪贴板之前必须完成复制。
	dib := make([]byte, size)
	if err := windows.ReadProcessMemory(windows.CurrentProcess(), address, &dib[0], size, nil); err != nil {
		return nil, fmt.Errorf("复制剪贴板位图失败: %w", err)
	}
	return dib, nil
}
