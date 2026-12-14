// MCP 服务器的管理端用例：列表、保存、删除。
//
// 这里只做「把界面的一次操作落到配置文件，并让下一次对话看到新配置」，
// 连接与降级逻辑仍在 mcps.Registry 里。
//
// 定位参数是工作目录而不是会话：项目级配置本来就属于目录，
// 侧栏按目录进入时根本没有「当前会话」可用。
package chat

import (
	"context"
	"sort"
	"time"

	"lathe/internal/mcps"
)

// mcpProbeTimeout 限制管理页列举工具的总耗时。
//
// 这个值不能太小：npx / uvx 这类服务器首次运行要拉包，实测冷启动就要 13~20s。
// 原来的 8s 会把「正在下载」误判成「连不上」，而失败一旦被记住，
// 用户点「重新连接」也恢复不了。
//
// 界面因此不能被拖死：探测跑在独立的请求里，卡片先渲染再逐台补状态。
const mcpProbeTimeout = 90 * time.Second

// MCPServerView 是暴露给界面的一台 MCP 服务器。
//
// 凭据一律不回传：Env 与 Headers 只给出键名，值留在配置文件里。
// 界面因此无法展示明文，也就不可能把它写回日志或别处。
type MCPServerView struct {
	Name       string   `json:"name"`
	Transport  string   `json:"transport"`
	Command    string   `json:"command"`
	Args       []string `json:"args"`
	URL        string   `json:"url"`
	Scope      string   `json:"scope"`
	Source     string   `json:"source"`
	EnvKeys    []string `json:"envKeys"`
	HeaderKeys []string `json:"headerKeys"`
}

// MCPToolView 是一台服务器提供的工具。
type MCPToolView struct {
	Server      string `json:"server"`
	Name        string `json:"name"`
	ExposedName string `json:"exposedName"`
	Description string `json:"description"`
}

// MCPStatus 是某个工作目录下 MCP 的完整状态。
type MCPStatus struct {
	WorkDir string          `json:"workDir"`
	Servers []MCPServerView `json:"servers"`
	Tools   []MCPToolView   `json:"tools"`
	// Failures 记录连不上或列不出工具的服务器及原因，键为服务器名。
	Failures map[string]string `json:"failures"`
	// ConfigErrors 是配置文件解析失败的信息，不影响其它服务器。
	ConfigErrors []string `json:"configErrors"`
}

// MCPStatus 返回某个工作目录下的 MCP 配置与运行状态。
//
// Tools 会真的去连服务器：管理页显示「连上了 / 起不来」必须基于真实连接，
// 不能靠配置文件是否存在来推测。
//
// retry 为 true 时清掉失败缓存重新试：「重新连接」按钮必须走这里，
// 只重新调一次 Tools() 是不够的——失败一旦被记住，就直接返回缓存的那一条。
func (s *Service) MCPStatus(ctx context.Context, workDir string, retry bool) (MCPStatus, error) {
	configs, errs := mcps.Load(s.cfg.DataDir, workDir)
	status := MCPStatus{
		WorkDir:      workDir,
		Servers:      make([]MCPServerView, 0, len(configs)),
		Failures:     map[string]string{},
		ConfigErrors: make([]string, 0, len(errs)),
	}
	for _, item := range configs {
		status.Servers = append(status.Servers, mcpServerView(item))
	}
	for _, configErr := range errs {
		status.ConfigErrors = append(status.ConfigErrors, configErr.Error())
	}

	registry, registryErrs := s.mcpRegistryFor(workDir)
	for _, configErr := range registryErrs {
		// 走到这里说明注册表是刚建的：同样的问题上面已经报过一次，只补漏。
		if !containsString(status.ConfigErrors, configErr.Error()) {
			status.ConfigErrors = append(status.ConfigErrors, configErr.Error())
		}
	}
	if retry {
		registry.Retry()
	}

	// 列工具会真的去连服务器，而界面不能被一台坏服务器拖死：
	// 超出预算的连接尝试就当作失败，原因照实写进 Failures。
	probeCtx, cancel := context.WithTimeout(ctx, mcpProbeTimeout)
	defer cancel()
	for _, info := range registry.Tools(probeCtx) {
		status.Tools = append(status.Tools, MCPToolView{
			Server:      info.Server,
			Name:        info.Name,
			ExposedName: info.Exposed,
			Description: info.Description,
		})
	}
	for name, failure := range registry.Errors() {
		status.Failures[name] = failure.Error()
	}
	return status, nil
}

// mcpServerView 把带作用域的配置转成界面视图，剥掉凭据值。
func mcpServerView(item mcps.ScopedConfig) MCPServerView {
	return MCPServerView{
		Name:       item.Name,
		Transport:  item.Transport,
		Command:    item.Command,
		Args:       item.Args,
		URL:        item.URL,
		Scope:      string(item.Scope),
		Source:     item.Source,
		EnvKeys:    sortedKeys(item.Env),
		HeaderKeys: sortedKeys(item.Headers),
	}
}

// SaveMCPServer 写入或更新一台服务器，并让该目录的注册表失效。
//
// 注册表按目录缓存，改完配置如果不作废，界面上的改动要等重启才生效；
// 这里直接丢弃缓存，下一次对话重新读盘。
func (s *Service) SaveMCPServer(ctx context.Context, workDir string, cfg mcps.ServerConfig, scope string) error {
	if err := mcps.SaveServer(s.cfg.DataDir, workDir, mcps.Scope(scope), cfg); err != nil {
		return err
	}
	s.resetMCP(workDir)
	return nil
}

// DeleteMCPServer 删除某台服务器，并让该目录的注册表失效。
func (s *Service) DeleteMCPServer(ctx context.Context, workDir, name, scope string) error {
	if err := mcps.DeleteServer(s.cfg.DataDir, workDir, mcps.Scope(scope), name); err != nil {
		return err
	}
	s.resetMCP(workDir)
	return nil
}

// ImportMCPServers 整块导入一段 mcpServers JSON，并让该目录的注册表失效。
//
// 校验、保留凭据、整批原子写入都在 mcps.ImportJSON 里；
// 这里负责让下一次对话看到新配置。
func (s *Service) ImportMCPServers(ctx context.Context, workDir, scope, document string) ([]mcps.ImportResult, error) {
	results, err := mcps.ImportJSON(s.cfg.DataDir, workDir, mcps.Scope(scope), document)
	if err != nil {
		return nil, err
	}
	s.resetMCP(workDir)
	return results, nil
}

// resetMCP 丢弃某个工作目录的注册表缓存，并关掉它已建立的连接。
//
// 旧注册表可能还有别的会话在用：关掉连接只会让它们下次调用时重连，
// 不会改变它们已经注册给模型的工具集合。
func (s *Service) resetMCP(workDir string) {
	s.mcpMu.Lock()
	previous := s.mcp[workDir]
	delete(s.mcp, workDir)
	s.mcpMu.Unlock()
	if previous != nil {
		previous.Close()
	}
}

// sortedKeys 返回 map 的键名列表，绝不返回值的任何片段。
func sortedKeys(source map[string]string) []string {
	if len(source) == 0 {
		return nil
	}
	keys := make([]string, 0, len(source))
	for key := range source {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// containsString 判断切片里是否已有同一内容。
func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
