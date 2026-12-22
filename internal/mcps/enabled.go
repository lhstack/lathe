package mcps

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"lathe/internal/fileops"
)

// SetEnabled changes only the selected server's switch. JSON is updated in place;
// TOML stays read-only, with the override stored beside it.
func SetEnabled(dataDir, workDir string, scope Scope, name string, enabled bool) error {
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
	found, err := setJSONEnabled(path, name, enabled)
	if found || err != nil {
		return err
	}
	paths := GlobalPaths(dataDir)
	if scope == ScopeProject {
		paths = ProjectPaths(workDir)
	}
	return setTOMLEnabled(paths[1], name, enabled)
}

func setJSONEnabled(path, name string, enabled bool) (bool, error) {
	var doc map[string]json.RawMessage
	if err := readSwitchJSON(path, &doc); err != nil {
		return false, err
	}
	if doc["mcpServers"] == nil {
		return false, nil
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(doc["mcpServers"], &servers); err != nil {
		return false, fmt.Errorf("解析 MCP 配置 %s 的服务器列表失败：%w", path, err)
	}
	key := ""
	for candidate := range servers {
		if strings.TrimSpace(candidate) != name {
			continue
		}
		if key != "" {
			return false, fmt.Errorf("MCP 配置 %s 有多个名为「%s」的服务器", path, name)
		}
		key = candidate
	}
	if key == "" {
		return false, nil
	}
	var server map[string]json.RawMessage
	if err := json.Unmarshal(servers[key], &server); err != nil {
		return true, fmt.Errorf("解析 MCP 服务器「%s」失败：%w", name, err)
	}
	if server == nil {
		return true, fmt.Errorf("MCP 服务器「%s」不是配置对象", name)
	}
	server["enabled"] = json.RawMessage("false")
	if enabled {
		server["enabled"] = json.RawMessage("true")
	}
	var err error
	if servers[key], err = json.Marshal(server); err != nil {
		return true, fmt.Errorf("序列化 MCP 服务器「%s」失败：%w", name, err)
	}
	if doc["mcpServers"], err = json.Marshal(servers); err != nil {
		return true, fmt.Errorf("序列化 MCP 服务器列表失败：%w", err)
	}
	return true, writeSwitchJSON(path, doc)
}

func setTOMLEnabled(path, name string, enabled bool) error {
	servers, err := parseFile(path)
	if err != nil {
		return err
	}
	for _, server := range servers {
		if server.Name != name {
			continue
		}
		states, err := readTOMLEnabled(path)
		if err != nil {
			return err
		}
		if enabled == server.IsEnabled() {
			if _, exists := states[name]; !exists {
				return nil
			}
			delete(states, name)
		} else {
			states[name] = enabled
		}
		return writeSwitchJSON(tomlEnabledPath(path), states)
	}
	return fmt.Errorf("当前作用域没有名为「%s」的 MCP 服务器", name)
}

func readTOMLEnabled(path string) (map[string]bool, error) {
	states := make(map[string]bool)
	err := readSwitchJSON(tomlEnabledPath(path), &states)
	if states == nil && err == nil {
		err = fmt.Errorf("MCP 开关配置 %s 必须是 JSON 对象", tomlEnabledPath(path))
	}
	return states, err
}

func tomlEnabledPath(path string) string {
	return strings.TrimSuffix(path, ".toml") + "-enabled.json"
}

func readSwitchJSON(path string, target any) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 MCP 配置 %s 失败：%w", path, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("解析 MCP 配置 %s 失败：%w", path, err)
	}
	return nil
}

func writeSwitchJSON(path string, content any) error {
	raw, err := json.MarshalIndent(content, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 MCP 配置失败：%w", err)
	}
	if err := fileops.Replace(path, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("写入 MCP 配置 %s 失败：%w", path, err)
	}
	return nil
}
