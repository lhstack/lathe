// Package cli runs local coding clients. Only Lathe dispatches application tools.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"lathe/internal/config"
)

// Options is private to the backend. Never serialize resolved credentials to RPC or diagnostics.
type Options struct {
	Protocol, Source, Model, Effort string
	ContextWindow                   int          `json:"-"`
	CommandShell                    string       `json:"-"`
	DataDir                         string       `json:"-"`
	CatalogURL                      string       `json:"-"`
	CodexAccountID                  string       `json:"-"`
	CodexProfile                    CodexProfile `json:"-"`
	BaseURL                         string       `json:"-"`
	APIKey                          string       `json:"-"`
	// Only the selected local TOML provider can explicitly opt out of web.run.
	standaloneWebSearch *bool
}

var (
	errSource     = errors.New("CLI 授权来源无效，请检查供应商配置")
	errModel      = errors.New("请填写合法的 CLI 模型 ID 和对应推理档位")
	errIsolation  = errors.New("客户端未确认工具隔离，已中止。请检查 CLI 版本、插件和受管理配置")
	errProtocol   = errors.New("CLI 返回了无效的协议事件，已停止本轮")
	errProcess    = errors.New("CLI 意外退出，请检查客户端版本、登录和服务地址")
	modelPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\[\]-]{0,191}$`)
	envKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,95}_API_KEY$`)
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
	if o.CodexAccountID != "" && (o.Protocol != config.ProtocolCodexCLI || o.Source != config.CLIAuthOfficial || o.CodexProfile.ID != o.CodexAccountID || o.CodexProfile.owner == "" || o.CodexProfile.home == "") {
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
	env, err := clientEnvironment(ctx, options.CommandShell, options.DataDir)
	if err != nil {
		return Options{}, executable{}, err
	}
	client, err := env.locate(program(options.Protocol))
	if err != nil {
		return Options{}, executable{}, err
	}
	switch options.Source {
	case config.CLIAuthOfficial:
		if options.CodexAccountID == "" {
			if _, err := env.configDir(options.Protocol); err != nil {
				return Options{}, executable{}, err
			}
		}
		err = checkLogin(ctx, client, options)
	case config.CLIAuthLocal:
		options, err = env.localConfig(ctx, options)
	}
	if err != nil {
		return Options{}, executable{}, err
	}
	return options, client, nil
}

func validateEndpoint(o Options, retainKey bool) error {
	if strings.TrimSpace(o.BaseURL) == "" || o.BaseURL != strings.TrimSpace(o.BaseURL) || strings.ContainsAny(o.BaseURL, "?#\\") || config.ValidateResponsesURL(o.BaseURL) != nil || (!retainKey && strings.TrimSpace(o.APIKey) == "") || strings.ContainsAny(o.APIKey, "\x00\r\n") {
		return errors.New("CLI 需要配对的 API Key 和不含凭据、参数的 HTTPS 地址（本机回环允许 HTTP）")
	}
	return nil
}

func checkLogin(parent context.Context, client executable, options Options) error {
	protocol := options.Protocol
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "lathe-cli-check-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if protocol == config.ProtocolCodexCLI {
		p, _, err := codexProcess(ctx, options, client, dir)
		if err != nil {
			return err
		}
		defer p.close()
		return codexInit(ctx, p, true)
	}
	args := []string{"--restricted", "--setting-sources", "", "auth", "status", "--json"}
	text, err := capture(ctx, client.command(dir, client.clientEnv(protocol, true, dir), args...))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var status struct {
		LoggedIn                bool
		AuthMethod, APIProvider string
	}
	if err == nil && json.Unmarshal([]byte(text), &status) == nil && status.LoggedIn && status.AuthMethod == "claude.ai" && status.APIProvider == "firstParty" {
		return nil
	}
	return errors.New("未确认 Claude 账号登录，请以 Lathe 运行账号执行 claude auth login；不会自动切到 API Key")
}

func (env commandEnv) configDir(protocol string) (string, error) {
	key, sub := "CODEX_HOME", ".codex"
	if protocol == config.ProtocolClaudeCLI {
		key, sub = "CLAUDE_CONFIG_DIR", ".claude"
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

// Read only the explicitly selected static configuration. Do not inspect auth.json,
// keychains, project settings, token sources, shell commands or credential helpers.
func (env commandEnv) localConfig(ctx context.Context, o Options) (Options, error) {
	dir, err := env.configDir(o.Protocol)
	if err != nil {
		return Options{}, err
	}
	file := "config.toml"
	if o.Protocol == config.ProtocolClaudeCLI {
		file = "settings.json"
	}
	invalid := fmt.Errorf("无法从 %s 读取静态 API Key 和地址，请检查配置或改为手动填写；不支持凭据助手", file)
	f, err := os.OpenInRoot(dir, file)
	if err != nil {
		return Options{}, invalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return Options{}, invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return Options{}, invalid
	}
	defer clear(data)
	if o.Protocol == config.ProtocolClaudeCLI {
		var s struct {
			Env struct {
				Key string `json:"ANTHROPIC_API_KEY"`
				URL string `json:"ANTHROPIC_BASE_URL"`
			} `json:"env"`
		}
		if json.Unmarshal(data, &s) != nil {
			return Options{}, invalid
		}
		o.APIKey, o.BaseURL = s.Env.Key, s.Env.URL
	} else {
		type entry struct {
			Key                 string `toml:"api_key"`
			Env                 string `toml:"env_key"`
			URL                 string `toml:"base_url"`
			Wire                string `toml:"wire_api"`
			Catalog             string `toml:"model_catalog_url"`
			RequiresAuth        bool   `toml:"requires_openai_auth"`
			StandaloneWebSearch *bool  `toml:"supports_standalone_web_search"`
		}
		var s struct {
			Provider  string           `toml:"model_provider"`
			Providers map[string]entry `toml:"model_providers"`
			Key       string           `toml:"api_key"`
			BaseURL   string           `toml:"base_url"`
			OpenAIURL string           `toml:"openai_base_url"`
			Env       string           `toml:"env_key"`
		}
		if toml.Unmarshal(data, &s) != nil {
			return Options{}, invalid
		}
		e := entry{Key: s.Key, Env: s.Env, URL: s.BaseURL}
		if s.Provider != "" && s.Provider != "openai" {
			e = s.Providers[s.Provider]
		} else if e.URL == "" {
			e.URL = s.OpenAIURL
		}
		if e.Wire != "" && e.Wire != "responses" {
			return Options{}, invalid
		}
		if e.RequiresAuth && e.Env == "" && e.Key == "" {
			return Options{}, errors.New(`本地 Codex 提供商未指定 API 密钥来源。确认地址可信后请显式设置 env_key = "OPENAI_API_KEY"，或在 Lathe 选择 API Key 模式`)
		}
		o.CatalogURL = e.Catalog
		o.standaloneWebSearch = e.StandaloneWebSearch
		if e.Env != "" {
			if e.Key != "" {
				return Options{}, invalid
			}
			e.Key, err = env.localKey(ctx, e.Env)
			if err != nil {
				return Options{}, err
			}
		}
		o.APIKey, o.BaseURL = e.Key, e.URL
	}
	o.APIKey, o.BaseURL = strings.TrimSpace(o.APIKey), strings.TrimSpace(o.BaseURL)
	if validateEndpoint(o, false) != nil {
		return Options{}, invalid
	}
	return o, nil
}
