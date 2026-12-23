// 整块 JSON 导入：把一份 mcpServers 配置一次写进某个作用域。
//
// 与 SaveServer 的差别只在入口：这里一次拿到整块 JSON，因此必须
// 「先全部校验、再一次性写盘」。半套写进配置文件比不写更糟：
// 用户会以为导入成功，却不知道其中一条被悄悄丢掉了。
//
// 只写 JSON 文件（mcp.json / .lathe/mcp.json）：TOML 只读，理由见 edit.go。
package mcps

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// 导入结果状态。
const (
	// ImportAdded 表示这个服务器是本次新增的。
	ImportAdded = "added"
	// ImportUpdated 表示这个服务器覆盖了同作用域里的原有配置。
	ImportUpdated = "updated"
)

// ImportResult 是单个服务器的导入结果。
type ImportResult struct {
	// Name 是服务器名，即 JSON 里的键。
	Name string `json:"name"`
	// Status 是 ImportAdded / ImportUpdated。
	Status string `json:"status"`
}

// ImportJSON 把整块 JSON 导入某个作用域。
//
// 支持的文档形状（两种都由用户在别处复制得来）：
//   - {"mcpServers": {...}}：Claude Code / Cursor 导出的原文；
//   - {...}：只含服务器表本身的内层内容。
//
// 两种形状的判定是确定的：有 mcpServers 键就只读它，否则把整篇当作服务器表；
// 每个值都必须是 JSON 对象，否则直接报错而不是当成一台「空配置」的服务器。
func ImportJSON(dataDir, workDir string, scope Scope, raw string) ([]ImportResult, error) {
	parsed, err := parseImportDocument(raw)
	if err != nil {
		return nil, err
	}
	if len(parsed) == 0 {
		return nil, errors.New("导入内容里没有任何服务器配置")
	}

	path, err := ScopePath(dataDir, workDir, scope)
	if err != nil {
		return nil, err
	}
	configWrite.Lock()
	defer configWrite.Unlock()
	servers, err := readJSONServers(path)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(parsed))
	for name := range parsed {
		names = append(names, name)
	}
	sort.Strings(names)

	// 先校验全部条目并算好结果，中途只要有一条不合格就整体放弃：
	// 这里不写盘，所以前面算出的结果会被一并丢弃。
	results := make([]ImportResult, 0, len(names))
	for _, name := range names {
		serverName := strings.TrimSpace(name)
		if serverName == "" {
			return nil, errors.New("导入内容里有服务器名为空")
		}
		cfg, err := parsed[name].toConfig(serverName)
		if err != nil {
			return nil, fmt.Errorf("导入项「%s」：%w", serverName, err)
		}
		if cfg, err = cfg.validateForWrite(); err != nil {
			return nil, fmt.Errorf("导入项「%s」：%w", name, err)
		}

		status := ImportAdded
		if existing, ok := servers[cfg.Name]; ok {
			status = ImportUpdated
			if cfg.Enabled == nil {
				cfg.Enabled = existing.Enabled
			}
			// 导入内容省略了 env / headers 时保留原值，与 SaveServer 同一条规则：
			// 只改命令行参数不应该顺手删掉用户已存的密钥。
			if cfg.Env == nil {
				cfg.Env = existing.Env
			}
			if cfg.Headers == nil {
				cfg.Headers = existing.Headers
			}
		}
		servers[cfg.Name] = toJSONServer(cfg)
		results = append(results, ImportResult{Name: cfg.Name, Status: status})
	}

	if err := writeJSONServers(path, servers); err != nil {
		return nil, err
	}
	return results, nil
}

// parseImportDocument 解析导入文档，返回服务器表。
func parseImportDocument(raw string) (map[string]jsonServer, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("导入内容为空：需要一段 mcpServers JSON")
	}

	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &document); err != nil {
		return nil, fmt.Errorf("导入内容不是合法 JSON：%w", err)
	}

	if wrapped, ok := document["mcpServers"]; ok {
		var servers map[string]jsonServer
		if err := json.Unmarshal(wrapped, &servers); err != nil {
			return nil, fmt.Errorf("mcpServers 字段不是服务器表：%w", err)
		}
		return servers, nil
	}
	if err := requireObjects(document); err != nil {
		return nil, err
	}

	var servers map[string]jsonServer
	if err := json.Unmarshal([]byte(trimmed), &servers); err != nil {
		return nil, fmt.Errorf("导入内容不是服务器表：%w", err)
	}
	return servers, nil
}

// requireObjects 要求每个顶层值都是 JSON 对象。
//
// 少了这一步，`{"foo": "bar"}` 会被解成一台字段全空的服务器，
// 随后报出「stdio 模式必须配置 command」，用户根本看不出是形状不对。
func requireObjects(document map[string]json.RawMessage) error {
	names := make([]string, 0, len(document))
	for name := range document {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if value := strings.TrimSpace(string(document[name])); !strings.HasPrefix(value, "{") {
			return fmt.Errorf("「%s」不是服务器配置对象，导入内容需要是 mcpServers 结构", name)
		}
	}
	return nil
}
