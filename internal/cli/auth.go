// Package cli runs local coding clients. Only Lathe dispatches application tools.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"lathe/internal/config"
)

// Options is private to the backend. Never serialize resolved credentials to RPC or diagnostics.
type Options struct {
	Protocol, Source, Model, Effort string
	WebSearch                       bool               `json:"-"`
	BaseURL                         string             `json:"-"`
	APIKey                          string             `json:"-"`
	Clock                           TurnClock          `json:"-"`
	OnCodexCatalog                  func(CodexCatalog) `json:"-"`
}

// TurnClock belongs to one persistent run, never to the provider or process pool.
type TurnClock interface {
	Deadline() (time.Time, error)
	Complete(hasTools bool)
}

var (
	errDesktop   = errors.New("本地 CLI 只能在 Lathe 桌面端使用")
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
	if !config.DesktopCLI {
		return errDesktop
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
	if !config.DesktopCLI {
		return Options{}, executable{}, errDesktop
	}
	if !config.IsCLI(options.Protocol) {
		return Options{}, executable{}, errSource
	}
	if err := ValidateProvider(options, false); err != nil {
		return Options{}, executable{}, err
	}
	client, err := locate(program(options.Protocol))
	if err != nil {
		return Options{}, executable{}, err
	}
	switch options.Source {
	case config.CLIAuthOfficial:
		err = checkLogin(ctx, client, options.Protocol)
	case config.CLIAuthLocal:
		options, err = localConfig(options)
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
	if o.Protocol == config.ProtocolCodexCLI {
		u, err := url.Parse(o.BaseURL)
		if err != nil {
			return errSource
		}
		path := strings.TrimRight(strings.ToLower(u.Path), "/")
		if strings.HasSuffix(path, "/responses") || strings.HasSuffix(path, "/chat/completions") {
			return errors.New("Codex 请填写 Base URL（例如 https://域名/v1），不要填写完整的 /responses 或 /chat/completions 接口路径")
		}
	}
	return nil
}

func checkLogin(parent context.Context, client executable, protocol string) error {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "lathe-cli-check-*")
	if err != nil {
		return errors.New("无法创建 CLI 授权检查临时目录，请检查目录权限")
	}
	defer os.RemoveAll(dir)
	if protocol == config.ProtocolCodexCLI {
		p, _, err := codexProcess(ctx, Options{Protocol: protocol, Source: config.CLIAuthOfficial}, client, dir)
		if err != nil {
			return err
		}
		defer p.close()
		return codexInit(ctx, p, true)
	}
	args := []string{"--restricted", "--setting-sources", "", "auth", "status", "--json"}
	text, err := capture(ctx, client.command(dir, clientEnv(protocol, true, dir), args...))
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
	return errors.New("未确认 Claude 账号登录，请在本机运行 claude auth login；不会自动切到 API Key")
}

func configDir(protocol string) (string, error) {
	key, sub := "CODEX_HOME", ".codex"
	if protocol == config.ProtocolClaudeCLI {
		key, sub = "CLAUDE_CONFIG_DIR", ".claude"
	}
	if dir := os.Getenv(key); dir != "" {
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
func localConfig(o Options) (Options, error) {
	dir, err := configDir(o.Protocol)
	if err != nil {
		if o.Protocol == config.ProtocolCodexCLI {
			return Options{}, errors.New("无法定位 config.toml，请将 CODEX_HOME 设为绝对目录或检查用户主目录")
		}
		return Options{}, err
	}
	file := "config.toml"
	if o.Protocol == config.ProtocolClaudeCLI {
		file = "settings.json"
	}
	invalid := fmt.Errorf("无法从 %s 读取静态 API Key 和地址，请检查配置或改为手动填写；不支持凭据助手", file)
	if o.Protocol == config.ProtocolCodexCLI {
		info, err := os.Lstat(filepath.Join(dir, file))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Options{}, errors.New("无法检查 config.toml，请检查配置目录和权限")
		}
		if err == nil && !info.Mode().IsRegular() {
			return Options{}, errors.New("config.toml 必须为普通文件，不读取符号链接")
		}
	}
	f, err := os.OpenInRoot(dir, file)
	if o.Protocol == config.ProtocolCodexCLI && err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Options{}, errors.New("找不到 config.toml，请检查 CODEX_HOME 或用户主目录下的 .codex 目录")
		}
		return Options{}, errors.New("无法打开 config.toml，请检查配置目录与读取权限")
	}
	if err != nil {
		return Options{}, invalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		if o.Protocol == config.ProtocolCodexCLI {
			return Options{}, errors.New("config.toml 不可读或不是 1 MiB 以内的普通文件")
		}
		return Options{}, invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		if o.Protocol == config.ProtocolCodexCLI {
			return Options{}, errors.New("读取 config.toml 失败或超过 1 MiB 限制")
		}
		return Options{}, invalid
	}
	defer clear(data)
	if o.Protocol == config.ProtocolCodexCLI {
		return codexStaticConfig(o, data)
	}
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
	o.APIKey, o.BaseURL = strings.TrimSpace(o.APIKey), strings.TrimSpace(o.BaseURL)
	if validateEndpoint(o, false) != nil {
		return Options{}, invalid
	}
	return o, nil
}
