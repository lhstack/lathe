package main

import (
	"embed"
	"fmt"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/store"
)

//go:embed all:frontend/dist
var assets embed.FS

func openApp() (*App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	app := NewApp(cfg, st)
	app.AttachService(chat.NewService(st, app, cfg))
	return app, nil
}
