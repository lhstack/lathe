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
		a.clients.manager = cli.NewManager(ctx, a.cfg.DataDir, func() { a.Emit(events.NameCLIChecked, nil) }, func() (string, error) {
			settings, err := a.GetSettings()
			return settings.CommandShell, err
		})
	}
}

func (c cliClients) close() {
	if c.manager != nil {
		c.manager.Close()
	}
}

// The browser URL and Codex login ID stay in the desktop process.
func (a *App) LoginCodex(attempt string) error {
	if a.clients.manager == nil {
		return errors.New("CLI 管理器尚未就绪")
	}
	return a.clients.manager.LoginCodex(attempt, a.OpenExternalURL)
}

func (a *App) CancelCodexLogin(attempt string) {
	if a.clients.manager != nil {
		a.clients.manager.CancelCodexLogin(attempt)
	}
}

// ListCLIModels is separate from TestProvider: checking a client never probes its API.
func (a *App) ListCLIModels(providerID string) ([]string, error) {
	p, err := a.store.GetProvider(a.ctx, providerID)
	if err != nil {
		return nil, err
	}
	service, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return service.ListCLIModels(a.ctx, p)
}

// CodexAudioSupported checks a manual selection against local metadata only.
func (a *App) CodexAudioSupported(providerID string, names []string) (bool, error) {
	service, err := a.chatService()
	if err != nil {
		return false, err
	}
	p, err := a.store.GetProvider(a.ctx, providerID)
	if err != nil {
		return false, err
	}
	return service.CodexAudioSupported(a.ctx, p, names)
}

func (a *App) CLIStatus(refresh bool) ([]cli.Status, error) {
	if a.clients.manager == nil {
		return nil, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.Status(refresh)
}

func (a *App) RefreshCLILocal() error {
	if a.clients.manager == nil {
		return errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.RefreshLocal()
}

func (a *App) InstallCLI(protocol, manager, action, shellID string) ([]cli.Status, error) {
	if a.clients.manager == nil {
		return nil, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.Install(protocol, manager, action, shellID)
}

func (a *App) CLIToolchain() (cli.Toolchain, error) {
	if a.clients.manager == nil {
		return cli.Toolchain{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.Toolchain()
}

func (a *App) InstallCLITool(name, method, shellID string) (cli.Toolchain, error) {
	if a.clients.manager == nil {
		return cli.Toolchain{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.InstallTool(name, method, shellID)
}
