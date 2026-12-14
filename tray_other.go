//go:build !windows

package main

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// tray 在非 Windows 平台是空实现。
//
// 为什么不直接复用 Windows 的实现：systray 在 macOS 上依赖 cgo 与
// Objective-C，在 Linux 上依赖 D-Bus；把它挂在主流程里会让
// `GOOS=darwin go build` 与 `GOOS=linux go build` 都需要额外工具链。
// 当前产品只交付 Windows 桌面版，因此托盘与「关闭进后台」只在 Windows 生效，
// 其它平台保留「点关闭即退出」的原行为，且不影响交叉编译。
type tray struct {
	// ctx 供界面上的「退出」调用 runtime.Quit 使用。
	ctx context.Context
}

// attach 记录上下文，供退出入口使用。
func (t *tray) attach(ctx context.Context) {
	t.ctx = ctx
}

// start 在非 Windows 平台不做任何事。
func (t *tray) start() {}

// beginQuit 在非 Windows 平台无意义：没有托盘菜单，退出由关闭按钮直接触发。
func (t *tray) beginQuit() {}

// onBeforeClose 在非 Windows 平台不拦截关闭，保持原有的「关闭即退出」。
func (t *tray) onBeforeClose(_ context.Context) bool { return false }

// quit 在非 Windows 平台仍走 Wails 的退出流程。
//
// 不改成 os.Exit：那会跳过 OnShutdown 里的 store.Close，
// SQLite 的 WAL 不会合并，下次启动可能读到半截历史。
func (t *tray) quit() {
	if t.ctx == nil {
		return
	}
	runtime.Quit(t.ctx)
}
