//go:build !web

package main

import (
	"context"
	"errors"

	"lathe/internal/cli"
	"lathe/internal/events"
)

type cliClients struct{ manager *cli.Manager }

func (a *App) startClients(ctx context.Context) {
	if a.cfg != nil && a.cfg.DataDir != "" {
		a.clients.manager = cli.NewManager(ctx, a.cfg.DataDir, func() { a.Emit(events.NameCLIChecked, nil) })
	}
}

func (c cliClients) close() {
	if c.manager != nil {
		c.manager.Close()
	}
}

func (a *App) CLIStatus(refresh bool) ([]cli.Status, error) {
	if a.clients.manager == nil {
		return nil, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.Status(refresh)
}

func (a *App) InstallCLI(protocol, manager, action string) ([]cli.Status, error) {
	if a.clients.manager == nil {
		return nil, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.Install(protocol, manager, action)
}
