package main

import (
	"context"
	"embed"
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/store"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}

	app := NewApp(cfg, st)
	app.AttachService(chat.NewService(st, app, cfg))

	// 托盘与窗口生命周期：关闭按钮隐藏到托盘，真正退出只走托盘菜单。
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
		OnShutdown: app.shutdown,
		// 返回 true 表示阻止关闭：Windows 上改为隐藏到托盘。
		OnBeforeClose: trayHost.onBeforeClose,
		Bind:          []any{app},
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
