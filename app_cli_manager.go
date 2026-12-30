package main

import (
	"context"
	"errors"

	"lathe/internal/cli"
	"lathe/internal/events"
	"lathe/internal/store"
)

type cliClients struct {
	manager  *cli.Manager
	accounts *cli.CodexAuthorizer
}

var errNoAuthorizer = errors.New("Codex 授权服务未启动")

func (a *App) clientShell(ctx context.Context) (string, error) {
	settings, err := a.store.LoadSettings(ctx)
	if err != nil {
		return "", errors.New("读取命令 Shell 设置失败，请检查应用数据目录")
	}
	return settings.CommandShell, nil
}

func (a *App) startClients(ctx context.Context) {
	if a.cfg != nil && a.cfg.DataDir != "" {
		a.clients.manager = cli.NewManager(ctx, a.cfg.DataDir, a.clientShell, func() { a.Emit(events.NameCLIChecked, nil) })
		a.clients.accounts = cli.NewCodexAuthorizer(ctx, a.store, a.cfg.DataDir, a.clientShell, a.webEvents != nil)
	}
}

func (c cliClients) close() {
	if c.accounts != nil {
		c.accounts.Close()
	}
	if c.manager != nil {
		c.manager.Close()
	}
}

func (a *App) CLIStatus(refresh bool) (cli.Snapshot, error) {
	if a.clients.manager == nil {
		return cli.Snapshot{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.Status(refresh)
}

func (a *App) InstallCLI(protocol, manager, action string) (cli.Snapshot, error) {
	if a.clients.manager == nil {
		return cli.Snapshot{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.Install(protocol, manager, action)
}

func (a *App) InstallCLIManager(name, installer, action string) (cli.Snapshot, error) {
	if a.clients.manager == nil {
		return cli.Snapshot{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.InstallManager(name, installer, action)
}

func (a *App) StartCLIInstall(target, installer, action string, privateDir bool) (cli.InstallState, error) {
	if a.clients.manager == nil {
		return cli.InstallState{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.StartInstall(target, installer, action, privateDir)
}

func (a *App) CLIInstallStatus() (cli.InstallState, error) {
	if a.clients.manager == nil {
		return cli.InstallState{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.InstallStatus(), nil
}

func (a *App) CancelCLIInstall(id string) (cli.InstallState, error) {
	if a.clients.manager == nil {
		return cli.InstallState{}, errors.New("CLI 管理器未启动")
	}
	return a.clients.manager.CancelInstall(id)
}

func (a *App) ListCodexAccounts() ([]store.CodexAccount, error) {
	if a.clients.accounts == nil {
		return nil, errNoAuthorizer
	}
	return a.clients.accounts.List()
}

func (a *App) CheckCodexAccount(id string) (cli.CodexAccountStatus, error) {
	if a.clients.accounts == nil {
		return cli.CodexAccountStatus{}, errNoAuthorizer
	}
	return a.clients.accounts.Check(id)
}

func (a *App) StartCodexLogin(id string, renew bool) (cli.CodexLoginTicket, error) {
	if a.clients.accounts == nil {
		return cli.CodexLoginTicket{}, errNoAuthorizer
	}
	return a.clients.accounts.Begin(id, renew)
}

func (a *App) CodexLoginStatus(id string) (cli.CodexLoginResult, error) {
	if a.clients.accounts == nil {
		return cli.CodexLoginResult{}, errNoAuthorizer
	}
	return a.clients.accounts.Status(id)
}

func (a *App) CancelCodexLogin(id string) error {
	if a.clients.accounts == nil {
		return errNoAuthorizer
	}
	return a.clients.accounts.Cancel(id)
}
