//go:build !web

package main

import (
	"context"
	"log"
	"runtime"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	"lathe/internal/config"
)

func main() {
	app, err := openApp()
	if err != nil {
		log.Fatal(err)
	}

	// 托盘与窗口生命周期：关窗和退出分开，真正退出仍由 Wails 收尾。
	var trayHost tray
	// 界面上的「退出」也走同一条路，不能另开一条 os.Exit。
	app.SetQuitHandler(trayHost.quit)

	err = wails.Run(&options.App{
		Title:     config.AppName,
		Width:     1280,
		Height:    860,
		MinWidth:  940,
		MinHeight: 620,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 20, G: 20, B: 24, A: 1},
		OnStartup: func(ctx context.Context) {
			app.startup(ctx)
			// 先把上下文交给托盘，再启动托盘：
			// 托盘回调可能在启动后立刻被点击，那时必须已经能拿到 ctx。
			trayHost.attach(ctx)
			trayHost.start()
		},
		OnShutdown: func(ctx context.Context) {
			shutdownControlVoice()
			app.shutdown(ctx)
		},
		// macOS 由原生 windowShouldClose 隐藏，不能在退出回调拦截 Dock 或 ⌘Q。
		HideWindowOnClose: runtime.GOOS == "darwin",
		OnBeforeClose:     trayHost.onBeforeClose,
		Bind:              []any{app},
		Windows: &windows.Options{
			Theme:                windows.Dark,
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
		},
	})
	if err != nil {
		log.Fatalf("run app: %v", err)
	}
}
