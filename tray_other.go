//go:build !windows && (!darwin || !cgo)

package main

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// tray 用于没有原生托盘的构建，包括禁用 CGO 的 macOS 编译检查。
type tray struct {
	// ctx 供界面上的「退出」调用 runtime.Quit 使用。
	ctx context.Context
}

// attach 记录上下文，供退出入口使用。
func (t *tray) attach(ctx context.Context) {
	t.ctx = ctx
}

// start 不创建托盘。
func (t *tray) start() {}

// onBeforeClose 不拦截退出。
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
