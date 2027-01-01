// Package cli runs local coding clients. Only Lathe dispatches application tools.
package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"lathe/internal/config"
	"lathe/internal/events"
)

// Options is private to the backend. Never serialize resolved credentials to RPC or diagnostics.
type Options struct {
	Protocol, Source, Model, Effort string
	// Empty keeps the CLI catalog unchanged. A matched preset always includes text.
	InputModalities string       `json:"-"`
	ContextWindow   int          `json:"-"`
	CommandShell    string       `json:"-"`
	DataDir         string       `json:"-"`
	CodexAccountID  string       `json:"-"`
	CodexProfile    CodexProfile `json:"-"`
	BaseURL         string       `json:"-"`
	APIKey          string       `json:"-"`
	// Pin only the native provider ID, never its endpoint or credentials.
	localProvider string
	// Private to the current turn, shared by native reconnect attempts.
	modelCatalog string
	// Set only after provider resolution and login checks, never on a login probe.
	scheduled       bool
	ephemeralSearch func(events.SearchRecord)
}

var (
	errSource    = errors.New("CLI 授权来源无效，请检查供应商配置")
	errModel     = errors.New("请填写合法的 CLI 模型 ID 和对应推理档位")
	errIsolation = errors.New("客户端未确认工具隔离，已中止。请检查 CLI 版本、插件和受管理配置")
	errProtocol  = errors.New("CLI 返回了无效的协议事件，已停止本轮")
	errProcess   = errors.New("CLI 意外退出，请检查客户端版本、登录和服务地址")
	modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\[\]-]{0,191}$`)
)

// Check only probes the installed executable and local auth source. It never bills a model request.
func Check(ctx context.Context, options Options) error {
	o, client, err := prepare(ctx, options)
	if err != nil {
		return err
	}
	_, err = installedVersion(ctx, client, o.Protocol)
	return err
}

// ValidateProvider validates the saved source only. A blank key may be retained
// by the store only for an unchanged explicit-key protocol and endpoint.
func ValidateProvider(o Options, retainKey bool) error {
	if o.Protocol != config.ProtocolCodexCLI {
		return errSource
	}
	if o.CodexAccountID != "" && (o.Source != config.CLIAuthOfficial || o.CodexProfile.ID != o.CodexAccountID || o.CodexProfile.owner == "" || o.CodexProfile.home == "") {
		return errSource
	}
	switch o.Source {
	case config.CLIAuthOfficial, config.CLIAuthLocal:
		if o.APIKey != "" || o.BaseURL != "" {
			return errSource
		}
		return nil
	case config.CLIAuthKey:
		return validateEndpoint(o, retainKey)
	}
	return errSource
}

func ValidateModel(name string, maxOutput int) error {
	if !modelPattern.MatchString(name) {
		return errModel
	}
	if maxOutput != 0 {
		return errors.New("CLI 的回复预算由客户端管理，请将模型输出上限设为 0")
	}
	return nil
}

func prepare(ctx context.Context, options Options) (Options, executable, error) {
	if !config.IsCLI(options.Protocol) {
		return Options{}, executable{}, errSource
	}
	if err := ValidateProvider(options, false); err != nil {
		return Options{}, executable{}, err
	}
	client, err := resolveClient(ctx, options)
	if err != nil {
		return Options{}, executable{}, err
	}
	if options.Source != config.CLIAuthKey {
		provider, err := checkCodexProfile(ctx, client, options)
		if err != nil {
			return Options{}, executable{}, err
		}
		if options.Source == config.CLIAuthLocal {
			options.localProvider = provider
		}
	}
	return options, client, nil
}

func resolveClient(ctx context.Context, o Options) (executable, error) {
	env, err := clientEnvironment(ctx, o.CommandShell, o.DataDir)
	if err != nil {
		return executable{}, err
	}
	if o.Source != config.CLIAuthKey && o.CodexAccountID == "" {
		if _, err := env.configDir(o.Protocol); err != nil {
			return executable{}, err
		}
	}
	return env.locate(program(o.Protocol))
}

func validateEndpoint(o Options, retainKey bool) error {
	if strings.TrimSpace(o.BaseURL) == "" || o.BaseURL != strings.TrimSpace(o.BaseURL) || strings.ContainsAny(o.BaseURL, "?#\\") || config.ValidateResponsesURL(o.BaseURL) != nil || (!retainKey && strings.TrimSpace(o.APIKey) == "") || strings.ContainsAny(o.APIKey, "\x00\r\n") {
		return errors.New("CLI 需要配对的 API Key 和不含凭据、参数的 HTTPS 地址（本机回环允许 HTTP）")
	}
	return nil
}

func checkCodexProfile(parent context.Context, client executable, options Options) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "lathe-cli-check-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	p, provider, err := codexProcess(ctx, options, client, dir)
	if err != nil {
		return "", err
	}
	defer p.close()
	return provider, nil
}

func (env commandEnv) configDir(protocol string) (string, error) {
	key, sub := "CODEX_HOME", ".codex"
	if protocol != config.ProtocolCodexCLI {
		return "", errSource
	}
	if dir := env.profiles[key]; dir != "" {
		if !filepath.IsAbs(dir) {
			return "", errSource
		}
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errSource
	}
	return filepath.Join(home, sub), nil
}
