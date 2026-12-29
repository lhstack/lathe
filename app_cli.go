package main

import (
	"errors"
	"strings"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func validateClientProvider(name, endpoint, key, protocol string, opts config.ResponsesOptions, old store.Provider) error {
	if name == provider.MockProviderName {
		return errors.New("离线 Mock 供应商不支持 CLI 协议")
	}
	options, err := opts.ForProtocol(protocol)
	if err != nil {
		return err
	}
	retain := old.Protocol == protocol && old.Responses.CLIAuth == config.CLIAuthKey && old.BaseURL == endpoint && old.APIKey != ""
	return cli.ValidateProvider(cli.Options{Protocol: protocol, Source: options.CLIAuth, BaseURL: endpoint, APIKey: strings.TrimSpace(key)}, retain)
}
