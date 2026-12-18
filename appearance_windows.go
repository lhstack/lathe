//go:build windows

package main

import (
	"context"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

var nativeWindowUser32 = windows.NewLazySystemDLL("user32.dll")

const (
	frameChangedFlags = 0x0001 | 0x0002 | 0x0004 | 0x0010 | 0x0020
	redrawFrameFlags  = 0x0001 | 0x0080 | 0x0100 | 0x0400
)

// setNativeAppearance synchronizes the native Windows title bar/chrome with the
// app's explicit theme choice (the static windows.Options.Theme only sets startup).
func setNativeAppearance(ctx context.Context, mode string) {
	if ctx == nil {
		return
	}
	if mode == "light" {
		runtime.WindowSetLightTheme(ctx)
		runtime.WindowSetBackgroundColour(ctx, 244, 246, 249, 255)
	} else {
		runtime.WindowSetDarkTheme(ctx)
		runtime.WindowSetBackgroundColour(ctx, 15, 15, 17, 255)
	}
	// Wails changes the DWM theme attribute, but Windows can leave the non-client
	// frame cached until the next resize. Force a frame recalculation/repaint after
	// Wails' queued theme update has reached the UI thread.
	time.AfterFunc(100*time.Millisecond, refreshNativeWindowFrame)
}

func refreshNativeWindowFrame() {
	pid := windows.GetCurrentProcessId()
	var hwnd windows.HWND
	foreground := windows.GetForegroundWindow()
	var foregroundPID uint32
	windows.GetWindowThreadProcessId(foreground, &foregroundPID)
	if foregroundPID == pid && windows.IsWindowVisible(foreground) {
		hwnd = foreground
	} else {
		callback := windows.NewCallback(func(candidate uintptr, _ uintptr) uintptr {
			window := windows.HWND(candidate)
			var windowPID uint32
			windows.GetWindowThreadProcessId(window, &windowPID)
			if windowPID == pid && windows.IsWindowVisible(window) {
				hwnd = window
				return 0
			}
			return 1
		})
		_ = windows.EnumWindows(callback, nil)
	}
	if hwnd == 0 {
		return
	}
	setWindowPos := nativeWindowUser32.NewProc("SetWindowPos")
	_, _, _ = setWindowPos.Call(uintptr(hwnd), 0, 0, 0, 0, 0, frameChangedFlags)
	redrawWindow := nativeWindowUser32.NewProc("RedrawWindow")
	_, _, _ = redrawWindow.Call(uintptr(hwnd), 0, 0, redrawFrameFlags)
}
