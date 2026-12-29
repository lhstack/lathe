//go:build web

package main

import "context"

// No CLI management methods are compiled into the Web RPC host.
type cliClients struct{}

func (a *App) startClients(context.Context) {}
func (cliClients) close()                   {}
