//go:build darwin && cgo

package main

/*
#cgo LDFLAGS: -framework Cocoa -framework UniformTypeIdentifiers
#include <stdint.h>
void latheInstallTray(uintptr_t handle);
void latheSetWindowAppearance(int dark);
*/
import "C"

import (
	"context"
	"runtime/cgo"
	"sync"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// macOS 的红色关闭按钮由 Wails 的 HideWindowOnClose 处理。
// 标题栏外观需要通过 AppKit 同步到原生窗口，单靠前端 CSS 不会改变它。
func setNativeAppearance(_ context.Context, mode string) {
	C.latheSetWindowAppearance(boolToCInt(mode == "dark"))
}

func boolToCInt(value bool) C.int {
	if value {
		return 1
	}
	return 0
}

// tray 管理 macOS 菜单栏图标。
type tray struct {
	once       sync.Once
	showWindow func()
	exitApp    func()
}

func (t *tray) attach(ctx context.Context) {
	t.showWindow = func() {
		// 红色按钮隐藏的是整个应用，单独显示窗口不能解除应用隐藏。
		runtime.Show(ctx)
		runtime.WindowUnminimise(ctx)
		runtime.WindowShow(ctx)
	}
	t.exitApp = func() { runtime.Quit(ctx) }
}

func (t *tray) start() {
	t.once.Do(func() {
		// 状态栏和窗口同生命周期。原生侧只保存整数句柄，不持有 Go 指针。
		C.latheInstallTray(C.uintptr_t(cgo.NewHandle(t)))
	})
}

func (t *tray) onBeforeClose(context.Context) bool { return false }

func (t *tray) quit() { t.exitApp() }

//export latheTrayShow
func latheTrayShow(handle uintptr) {
	cgo.Handle(handle).Value().(*tray).showWindow()
}

//export latheTrayQuit
func latheTrayQuit(handle uintptr) {
	cgo.Handle(handle).Value().(*tray).quit()
}
