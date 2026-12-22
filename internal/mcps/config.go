// Package mcps 负责 MCP（Model Context Protocol）服务器的配置解析与运行期连接。
//
// 配置只读本项目自己的目录，不读取 ~/.claude 或 ~/.codex：
//   - 全局：<dataDir>/mcp.json（Claude Code 的 mcpServers 结构）
//   - 全局：<dataDir>/mcp.toml（Codex 的 mcp_servers 结构）
//   - 项目：<workDir>/.mcp.json（同上 JSON 结构）
//   - 项目：<workDir>/.lathe/mcp.toml（同上 TOML 结构）
//
// 两种格式都只是「文件形状」兼容，路径与所有权仍归本应用，
// 避免用户误以为能直接复用另一款客户端的全局配置。
package mcps

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// 传输方式。
const (
	// TransportStdio 通过子进程 stdin/stdout 通信。
	TransportStdio = "stdio"
	// TransportHTTP 通过 Streamable HTTP 通信。
	TransportHTTP = "http"
)

// ServerConfig 是一个 MCP 服务器的连接参数。
type ServerConfig struct {
	// Name 是服务器标识，工具名会以它为前缀。
	Name string
	// Transport 是 TransportStdio 或 TransportHTTP。
	Transport string
	// Command 是 stdio 模式下要启动的可执行文件。
	Command string
	// Args 是传给 Command 的参数。
	Args []string
	// Env 是追加到子进程环境里的变量。
	Env map[string]string
	// URL 是 HTTP 模式下的端点地址。
	URL string
	// Headers 是 HTTP 模式下附加的请求头，常用于鉴权。
	Headers map[string]string
	// Source 记录它来自哪个配置文件，仅用于诊断与界面展示。
	Source string
	// Enabled 为 nil 时沿用缺省启用；停用仍保留完整配置。
	Enabled           *bool
	connectionProblem string
}

// Scope 是配置的作用域。
type Scope string

const (
	// ScopeGlobal 是全局配置，所有会话共享。
	ScopeGlobal Scope = "global"
	// ScopeProject 是项目配置，只对同一个工作目录生效。
	ScopeProject Scope = "project"
)

// ScopedConfig 带上作用域的服务器配置。
type ScopedConfig struct {
	ServerConfig
	Scope Scope
}

// GlobalPaths 返回全局配置文件的候选路径。
//
// 后者沿用 Codex 的形状；同一作用域内 JSON 优先，跨作用域项目优先。
func GlobalPaths(dataDir string) []string {
	return []string{
		filepath.Join(dataDir, "mcp.json"),
		filepath.Join(dataDir, "mcp.toml"),
	}
}

// ProjectPaths 返回某个工作目录下的项目配置文件候选路径。
func ProjectPaths(workDir string) []string {
	if strings.TrimSpace(workDir) == "" {
		return nil
	}
	return []string{
		filepath.Join(workDir, ".mcp.json"),
		filepath.Join(workDir, ".lathe", "mcp.toml"),
	}
}

// Load 返回已启用且会话实际使用的服务器。
func Load(dataDir, workDir string) ([]ScopedConfig, []error) {
	configured, errs := LoadConfigured(dataDir, workDir)
	return Active(configured), errs
}

// LoadConfigured 返回每个作用域的配置，包括停用或被另一作用域遮蔽的条目。
// 同一作用域内仍由 JSON 覆盖 TOML。
func LoadConfigured(dataDir, workDir string) ([]ScopedConfig, []error) {
	global, errs := loadScope(GlobalPaths(dataDir), ScopeGlobal)
	project, projectErrs := loadScope(ProjectPaths(workDir), ScopeProject)
	return append(project, global...), append(projectErrs, errs...)
}

// Active 只在已启用的服务器之间按项目优先选出同名配置。
func Active(configured []ScopedConfig) []ScopedConfig {
	var out []ScopedConfig
	seen := make(map[string]bool)
	for _, item := range configured {
		if seen[item.Name] {
			continue
		}
		seen[item.Name] = true
		if !item.IsEnabled() {
			continue
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (c ServerConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

func loadScope(paths []string, scope Scope) ([]ScopedConfig, []error) {
	var out []ScopedConfig
	var errs []error
	seen := make(map[string]bool)
	for _, path := range paths {
		items, err := parseFile(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var overrides map[string]bool
		if len(items) > 0 && filepath.Ext(path) == ".toml" {
			overrides, err = readTOMLEnabled(path)
			if err != nil {
				errs = append(errs, err)
				continue // 开关不可读时不能意外启动已停用的服务器。
			}
		}
		for _, item := range items {
			if seen[item.Name] {
				continue
			}
			seen[item.Name] = true
			if enabled, ok := overrides[item.Name]; ok {
				item.Enabled = &enabled
			}
			item.Source = path
			out = append(out, ScopedConfig{ServerConfig: item, Scope: scope})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errs
}

// parseFile 按扩展名解析一个配置文件；文件不存在不算错误。
func parseFile(path string) ([]ServerConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 MCP 配置 %s 失败：%w", path, err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}

	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		return parseJSON(path, raw)
	case ".toml":
		return parseTOML(path, raw)
	default:
		return nil, fmt.Errorf("不支持的 MCP 配置文件扩展名：%s", path)
	}
}

// jsonFile 是 Claude Code 的 mcpServers 形状。
type jsonFile struct {
	MCPServers map[string]jsonServer `json:"mcpServers"`
}

// jsonServer 是一个 JSON 里的服务器定义。
type jsonServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	// Type 允许显式声明传输方式，缺省按有无 url 判断。
	Type    string            `json:"type"`
	Headers map[string]string `json:"headers"`
	Enabled *bool             `json:"enabled,omitempty"`
}

// parseJSON 解析 JSON 配置。
func parseJSON(path string, raw []byte) ([]ServerConfig, error) {
	var file jsonFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("解析 MCP 配置 %s 失败：%w", path, err)
	}
	out := make([]ServerConfig, 0, len(file.MCPServers))
	for name, item := range file.MCPServers {
		cfg, err := item.toConfig(name)
		if err != nil {
			return nil, fmt.Errorf("%s 里的服务器「%s」：%w", path, name, err)
		}
		if cfg, err = cfg.validate(); err != nil {
			return nil, fmt.Errorf("%s 里的服务器「%s」：%w", path, name, err)
		}
		out = append(out, cfg)
	}
	return out, nil
}

// toConfig 把 JSON 条目归一化为 ServerConfig。
func (s jsonServer) toConfig(name string) (ServerConfig, error) {
	transport := strings.TrimSpace(s.Type)
	switch transport {
	case "", "stdio", "http", "streamable-http", "sse":
	default:
		return ServerConfig{}, fmt.Errorf("不支持的传输方式「%s」", transport)
	}
	if transport == "" {
		if strings.TrimSpace(s.URL) != "" {
			transport = TransportHTTP
		} else {
			transport = TransportStdio
		}
	}
	if transport == "sse" {
		// 旧版 sse 已由 Streamable HTTP 取代，这里直接拒绝而不是悄悄降级。
		return ServerConfig{}, errors.New("不支持 sse 传输，请改用 http")
	}
	if transport == "streamable-http" {
		transport = TransportHTTP
	}
	return ServerConfig{
		Name:      strings.TrimSpace(name),
		Transport: transport,
		Command:   strings.TrimSpace(s.Command),
		Args:      s.Args,
		Env:       s.Env,
		URL:       strings.TrimSpace(s.URL),
		Headers:   s.Headers,
		Enabled:   s.Enabled,
	}, nil
}

// tomlFile 是 Codex 的 mcp_servers 形状。
type tomlFile struct {
	MCPServers map[string]tomlServer `toml:"mcp_servers"`
}

// tomlServer 是一个 TOML 里的服务器定义。
type tomlServer struct {
	Command        string            `toml:"command"`
	Args           []string          `toml:"args"`
	Env            map[string]string `toml:"env"`
	URL            string            `toml:"url"`
	Type           string            `toml:"type"`
	HTTPHeaders    map[string]string `toml:"http_headers"`
	EnvHTTPHeaders map[string]string `toml:"env_http_headers"`
	// Enabled 允许在文件里临时关掉一个服务器；缺省视为启用。
	Enabled *bool `toml:"enabled"`
}

// parseTOML 解析 TOML 配置。
func parseTOML(path string, raw []byte) ([]ServerConfig, error) {
	var file tomlFile
	if err := toml.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("解析 MCP 配置 %s 失败：%w", path, err)
	}
	out := make([]ServerConfig, 0, len(file.MCPServers))
	for name, item := range file.MCPServers {
		cfg, err := item.toConfig(name)
		if err != nil {
			return nil, fmt.Errorf("%s 里的服务器「%s」：%w", path, name, err)
		}
		if _, err := cfg.validate(); err != nil && cfg.IsEnabled() {
			return nil, fmt.Errorf("%s 里的服务器「%s」：%w", path, name, err)
		}
		out = append(out, cfg)
	}
	return out, nil
}

// toConfig 把 TOML 条目归一化为 ServerConfig。
func (s tomlServer) toConfig(name string) (ServerConfig, error) {
	jsonish := jsonServer{
		Command: s.Command,
		Args:    s.Args,
		Env:     s.Env,
		URL:     s.URL,
		Type:    s.Type,
		Headers: s.HTTPHeaders,
		Enabled: s.Enabled,
	}
	cfg, err := jsonish.toConfig(name)
	if err != nil {
		return ServerConfig{}, err
	}
	// env_http_headers 的值是环境变量名，需要在这里展开成真实请求头。
	if len(s.EnvHTTPHeaders) > 0 {
		if cfg.Headers == nil {
			cfg.Headers = make(map[string]string, len(s.EnvHTTPHeaders))
		}
		for header, envName := range s.EnvHTTPHeaders {
			value := os.Getenv(envName)
			if value == "" && cfg.connectionProblem == "" {
				cfg.connectionProblem = fmt.Sprintf("请求头 %s 需要的环境变量 %s 未设置", header, envName)
			}
			cfg.Headers[header] = value
		}
	}
	return cfg, nil
}

func (c ServerConfig) validateConnection() error {
	if _, err := c.validate(); err != nil {
		return err
	}
	if c.connectionProblem != "" {
		return errors.New(c.connectionProblem)
	}
	return nil
}

// validate 检查连接参数是否自洽。
//
// 不在这里做「缺什么就补什么」的兜底：参数不全说明配置写错了，
// 直接报错比启动一个注定失败的子进程更容易排查。
//
// 这里刻意**不**拒绝与协议无关的多余字段（例如 stdio 带 headers）：
// 这个函数也会在读取已有配置文件时调用，多一个字段就让整份配置读不出来，
// 比静默忽略它更糟。显式保存时的严格校验见 validateForWrite。
func (c ServerConfig) validate() (ServerConfig, error) {
	if c.Name == "" {
		return c, errors.New("服务器名不能为空")
	}
	switch c.Transport {
	case TransportStdio:
		if c.Command == "" {
			return c, errors.New("stdio 模式必须配置 command")
		}
		if c.URL != "" {
			return c, errors.New("stdio 模式不能同时配置 url")
		}
	case TransportHTTP:
		if c.URL == "" {
			return c, errors.New("http 模式必须配置 url")
		}
		if c.Command != "" {
			return c, errors.New("http 模式不能同时配置 command")
		}
	default:
		return c, fmt.Errorf("未知传输方式「%s」", c.Transport)
	}
	return c, nil
}

// validateForWrite 在 validate 之上，拒绝当前协议根本用不上的字段。
//
// 只用于「用户显式保存」与「整块导入」：这两个入口能当场把错误返回给用户，
// 而读取旧配置文件时不能这么严（一个多余字段就让整份配置失效）。
//
// 目前只拦 stdio 带 headers 一种：stdio 根本不存在 HTTP 请求头，
// 写进去只会让人以为鉴权配好了，实际从未被使用。
//
// 不拦 http 带 env / args：这两个字段虽然对 Streamable HTTP 无意义，
// 但已有配置里可能存着它们（例如拿 env 当凭据旁路），
// 一律拒绝会让「改了 URL 却保存不了」成为新的坏体验。
func (c ServerConfig) validateForWrite() (ServerConfig, error) {
	cfg, err := c.validate()
	if err != nil {
		return cfg, err
	}
	if cfg.Transport == TransportStdio && len(cfg.Headers) > 0 {
		return cfg, errors.New("stdio 模式没有 HTTP 请求头，请把参数改到 env 或 args")
	}
	return cfg, nil
}
