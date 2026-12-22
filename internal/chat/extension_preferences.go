package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"lathe/internal/mcps"
	"lathe/internal/skills"
	"lathe/internal/store"
)

// ExtensionChange 的 Scope 是设置的作用域，Source 是资源来源。项目覆盖不能写全局配置。
type ExtensionChange struct {
	Scope  string   `json:"scope"`
	Source string   `json:"source"`
	Kind   string   `json:"kind"`   // tool / server / skill
	Server string   `json:"server"` // 仅 tool 指定所属服务器
	Names  []string `json:"names"`
	Mode   string   `json:"mode"` // on / off / inherit
}

func (s *Service) SetExtensionPreference(ctx context.Context, workDir string, change ExtensionChange) error {
	dir, err := preferenceDirectory(workDir, change.Scope)
	if err != nil {
		return err
	}
	if change.Source != "global" && change.Source != "project" || dir == "" && change.Source != "global" {
		return errors.New("扩展来源与设置作用域不匹配")
	}
	inherited := dir != "" && change.Source == "global"
	if change.Mode != "on" && change.Mode != "off" && !(inherited && change.Mode == "inherit") {
		return errors.New("请选择开启、关闭或跟随全局")
	}
	if len(change.Names) == 0 {
		return errors.New("请选择要设置的扩展")
	}
	switch change.Kind {
	case "tool":
		if strings.TrimSpace(change.Server) == "" {
			return errors.New("请选择工具所属的 MCP 服务器")
		}
	case "server", "skill":
		if !inherited || change.Server != "" {
			return errors.New("只能在项目中覆盖全局 MCP 服务器或技能")
		}
	default:
		return errors.New("未知的扩展类型")
	}
	keys := make([]store.ExtensionKey, 0, len(change.Names))
	for _, name := range change.Names {
		if strings.TrimSpace(name) == "" {
			return errors.New("扩展名称不能为空")
		}
		keys = append(keys, store.ExtensionKey{WorkDir: dir, Source: change.Source, Kind: change.Kind, Server: change.Server, Name: name})
	}
	enabled := change.Mode == "on"
	value := &enabled
	if change.Mode == "inherit" || !inherited && enabled {
		value = nil // 自有工具默认开启，只记停用项。
	}
	if err := s.store.SetExtensionPreferences(ctx, keys, value); err != nil {
		return fmt.Errorf("保存扩展开关失败：%w", err)
	}
	return nil
}

func (s *Service) ResetProjectOverrides(ctx context.Context, workDir, section string) error {
	dir, err := preferenceDirectory(workDir, "project")
	if err != nil {
		return err
	}
	if section != "mcp" && section != "skills" {
		return errors.New("请选择 MCP 或技能")
	}
	if err := s.store.ResetProjectOverrides(ctx, dir, section == "skills"); err != nil {
		return fmt.Errorf("恢复跟随全局失败：%w", err)
	}
	return nil
}

func preferenceDirectory(workDir, scope string) (string, error) {
	if scope == "global" && workDir == "" {
		return "", nil
	}
	if scope != "project" || strings.TrimSpace(workDir) == "" || !filepath.IsAbs(workDir) {
		return "", errors.New("项目设置需要明确的工作目录，全局设置不应传入目录")
	}
	info, err := os.Stat(workDir)
	if err != nil {
		return "", fmt.Errorf("无法访问项目目录：%w", err)
	}
	if !info.IsDir() {
		return "", errors.New("项目路径不是目录")
	}
	return preferenceKey(workDir), nil
}

func preferenceKey(dir string) string {
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	return dir
}

type extensionPolicy struct {
	dir    string
	values map[store.ExtensionKey]bool
}

func (s *Service) extensionPolicy(ctx context.Context, workDir string) (extensionPolicy, error) {
	dir := preferenceKey(workDir)
	values, err := s.store.ExtensionPreferences(ctx, dir)
	if err != nil {
		return extensionPolicy{}, fmt.Errorf("读取扩展开关失败：%w", err)
	}
	return extensionPolicy{dir: dir, values: values}, nil
}

// 开关值和最终可用性分离：同名项目遮蔽、服务器总开关仍优先于个人偏好。
type extensionState struct {
	Enabled        bool   `json:"enabled"`
	DefaultEnabled bool   `json:"defaultEnabled"`
	Mode           string `json:"mode"`
}

func (p extensionPolicy) state(key store.ExtensionKey, base bool) extensionState {
	if key.Source == "global" {
		if v, ok := p.values[key]; ok {
			base = v
		}
	}
	state := extensionState{Enabled: base, DefaultEnabled: base, Mode: "inherit"}
	if p.dir == "" {
		return state
	}
	key.WorkDir = p.dir
	if v, ok := p.values[key]; ok {
		state.Enabled = v
		state.Mode = "off"
		if v {
			state.Mode = "on"
		}
	}
	return state
}

func (p extensionPolicy) server(item mcps.ScopedConfig) extensionState {
	state := p.state(store.ExtensionKey{Source: string(item.Scope), Kind: "server", Name: item.Name}, item.IsEnabled())
	state.Enabled = state.Enabled && item.IsEnabled() // 全局服务器总开关不可绕过。
	return state
}

func (p extensionPolicy) tool(server mcps.ScopedConfig, name string) extensionState {
	return p.state(store.ExtensionKey{Source: string(server.Scope), Kind: "tool", Server: server.Name, Name: name}, true)
}

func (p extensionPolicy) skill(item skills.Skill) extensionState {
	state := p.state(store.ExtensionKey{Source: item.Scope, Kind: "skill", Name: item.Name}, !item.Disabled)
	state.Enabled = state.Enabled && !item.SwitchError
	return state
}
