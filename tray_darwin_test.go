//go:build darwin && cgo

package main

import (
	"context"
	"runtime/cgo"
	"testing"
)

func TestTrayAllowsApplicationQuit(t *testing.T) {
	var host tray
	host.attach(context.Background())
	if host.onBeforeClose(context.Background()) {
		t.Fatal("macOS Dock 与 ⌘Q 退出必须交给 Wails 正常收尾")
	}
	if host.showWindow == nil || host.exitApp == nil {
		t.Fatal("托盘操作必须在安装前完成初始化")
	}
}

func TestTrayNativeActions(t *testing.T) {
	var shown, exited int
	host := &tray{
		showWindow: func() { shown++ },
		exitApp:    func() { exited++ },
	}
	handle := cgo.NewHandle(host)
	defer handle.Delete()

	latheTrayShow(uintptr(handle))
	if shown != 1 || exited != 0 {
		t.Fatalf("显示主窗口：show=%d quit=%d", shown, exited)
	}
	latheTrayQuit(uintptr(handle))
	if shown != 1 || exited != 1 {
		t.Fatalf("退出：show=%d quit=%d", shown, exited)
	}
}
