// 配置文件的读取与写回：全局/项目的 MCP 服务器增删改。
//
// 写回只操作 JSON 文件（mcp.json / .mcp.json）。TOML 只做只读解析：
// 两种格式同时存在时，修改 TOML 需要保留用户的注释与排版，
// 用通用编码器重写会毁掉这些内容，因此写操作一律落在 JSON 文件里。
package mcps

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"lathe/internal/fileops"
)

// 管理页和会话内工具共用同一读改写临界区，避免路径别名绕开互斥。
var configWrite sync.Mutex

// ScopePath 返回某个作用域下用于写回配置的 JSON 文件路径。
func ScopePath(dataDir, workDir string, scope Scope) (string, error) {
	switch scope {
	case ScopeGlobal:
		return filepath.Join(dataDir, "mcp.json"), nil
	case ScopeProject:
		if strings.TrimSpace(workDir) == "" {
			return "", errors.New("这个会话没有工作目录，无法保存项目级 MCP 配置")
		}
		return filepath.Join(workDir, ".mcp.json"), nil
	default:
		return "", fmt.Errorf("未知的配置作用域「%s」", scope)
	}
}

// SaveServer 写入或更新一个服务器配置。
//
// 校验失败直接报错：配置写坏了会让下次启动连不上，
// 因此宁可拒绝写入也不保存半成品。
//
// Env 与 Headers 为 nil 表示「保持原样」：界面不回传凭据值，
// 若把它们当成「清空」，改一个命令行参数就会顺手删掉用户的密钥。
// 要真正清空，传一个非 nil 的空 map。
func SaveServer(dataDir, workDir string, scope Scope, cfg ServerConfig) error {
	path, err := ScopePath(dataDir, workDir, scope)
	if err != nil {
		return err
	}
	cfg.Name = strings.TrimSpace(cfg.Name)
	cfg.Command = strings.TrimSpace(cfg.Command)
	cfg.URL = strings.TrimSpace(cfg.URL)
	if cfg, err = cfg.validateForWrite(); err != nil {
		return err
	}

	configWrite.Lock()
	defer configWrite.Unlock()
	servers, err := readJSONServers(path)
	if err != nil {
		return err
	}
	if existing, ok := servers[cfg.Name]; ok {
		if cfg.Enabled == nil {
			cfg.Enabled = existing.Enabled
		}
		if cfg.Env == nil {
			cfg.Env = existing.Env
		}
		if cfg.Headers == nil {
			cfg.Headers = existing.Headers
		}
	}
	servers[cfg.Name] = toJSONServer(cfg)
	return writeJSONServers(path, servers)
}

// DeleteServer 从指定作用域的 JSON 配置里删掉一个服务器。
//
// 只删 JSON 文件里的条目：如果同名服务器来自 TOML，这里会明确报错，
// 提示用户去改文件，而不是留下一个「删了但还在」的假象。
func DeleteServer(dataDir, workDir string, scope Scope, name string) error {
	path, err := ScopePath(dataDir, workDir, scope)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("服务器名不能为空")
	}

	configWrite.Lock()
	defer configWrite.Unlock()
	servers, err := readJSONServers(path)
	if err != nil {
		return err
	}
	if _, ok := servers[name]; !ok {
		return fmt.Errorf("「%s」不在 %s 里，可能来自 TOML 配置，请直接编辑该文件", name, path)
	}
	delete(servers, name)
	return writeJSONServers(path, servers)
}

// readJSONServers 读取 JSON 配置里的服务器条目；文件不存在返回空表。
func readJSONServers(path string) (map[string]jsonServer, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]jsonServer{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 MCP 配置 %s 失败：%w", path, err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return map[string]jsonServer{}, nil
	}

	var file jsonFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("解析 MCP 配置 %s 失败：%w", path, err)
	}
	if file.MCPServers == nil {
		return map[string]jsonServer{}, nil
	}
	return file.MCPServers, nil
}

// writeJSONServers 把服务器条目写回 JSON 配置。
func writeJSONServers(path string, servers map[string]jsonServer) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("创建配置目录失败：%w", err)
	}

	// 固定键顺序，避免每次保存都产生无意义的整体 diff。
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	ordered := make(map[string]jsonServer, len(servers))
	for _, name := range names {
		ordered[name] = servers[name]
	}

	raw, err := json.MarshalIndent(jsonFile{MCPServers: ordered}, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 MCP 配置失败：%w", err)
	}
	raw = append(raw, '\n')
	if err := fileops.Replace(path, raw, 0o600); err != nil {
		return fmt.Errorf("写入 MCP 配置 %s 失败：%w", path, err)
	}
	return nil
}

// toJSONServer 把规范化后的配置转回 JSON 形状。
func toJSONServer(cfg ServerConfig) jsonServer {
	return jsonServer{
		Command: cfg.Command,
		Args:    cfg.Args,
		Env:     cfg.Env,
		URL:     cfg.URL,
		Type:    cfg.Transport,
		Headers: cfg.Headers,
		Enabled: cfg.Enabled,
	}
}
