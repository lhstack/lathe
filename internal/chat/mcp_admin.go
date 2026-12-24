// MCP 服务器的管理端用例：列表、调试、保存、删除。
//
// 定位参数是工作目录而不是会话：项目级配置本来就属于目录，
// 侧栏按目录进入时根本没有「当前会话」可用。
package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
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
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	Command   string   `json:"command"`
	Args      []string `json:"args"`
	URL       string   `json:"url"`
	Scope     string   `json:"scope"`
	Source    string   `json:"source"`
	extensionState
	Shadowed   bool     `json:"shadowed"`
	Active     bool     `json:"active"`
	EnvKeys    []string `json:"envKeys"`
	HeaderKeys []string `json:"headerKeys"`
}

// MCPToolView 是一台服务器提供的工具。
type MCPToolView struct {
	extensionState
	Server      string         `json:"server"`
	Name        string         `json:"name"`
	ExposedName string         `json:"exposedName"`
	Description string         `json:"description"`
	ConfigID    string         `json:"configId"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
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
	policy, err := s.extensionPolicy(ctx, workDir)
	if err != nil {
		return MCPStatus{}, err
	}
	connections, inventory, errs := s.acquireMCPInventory(workDir, policy)
	defer s.releaseMCP(workDir, connections)
	status := MCPStatus{
		WorkDir:      workDir,
		Servers:      make([]MCPServerView, 0, len(inventory)),
		Failures:     map[string]string{},
		ConfigErrors: make([]string, 0, len(errs)),
	}
	for _, configErr := range errs {
		status.ConfigErrors = append(status.ConfigErrors, configErr.Error())
	}
	active := make(map[string]mcps.Scope, len(connections))
	for _, conn := range connections {
		active[conn.config.Name] = conn.config.Scope
	}
	seen := make(map[string]bool)
	for _, item := range inventory {
		view := mcpServerView(item, active[item.Name] == item.Scope, policy)
		view.Shadowed = seen[item.Name]
		seen[item.Name] = true
		status.Servers = append(status.Servers, view)
	}

	// 列工具会真的去连服务器，而界面不能被一台坏服务器拖死：
	// 超出预算的连接尝试就当作失败，原因照实写进 Failures。
	probeCtx, cancel := context.WithTimeout(ctx, mcpProbeTimeout)
	defer cancel()
	for _, conn := range connections {
		if retry {
			conn.registry.Retry()
		}
		infos, probeErr := conn.registry.Probe(probeCtx, conn.config)
		if probeErr != nil {
			status.Failures[conn.config.Name] = probeErr.Error()
			continue
		}
		for _, info := range infos {
			status.Tools = append(status.Tools, MCPToolView{
				extensionState: policy.tool(conn.config, info.Name),
				Server:         info.Server,
				Name:           info.Name,
				ExposedName:    info.Exposed,
				Description:    info.Description,
				ConfigID:       conn.configID,
				InputSchema:    info.InputSchema,
			})
		}
	}
	return status, nil
}

// MCPDebugRequest 只接受列表中的服务器和原始工具名，不接受连接地址或凭据。
type MCPDebugRequest struct {
	ConfigID  string `json:"configId"`
	Server    string `json:"server"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type MCPDebugResult struct {
	Content string `json:"content"`
	IsError bool   `json:"isError"`
}

// DebugMCPTool 只在用户明确执行时调用一次，不通过模型，也不写入会话。
func (s *Service) DebugMCPTool(ctx context.Context, workDir string, req MCPDebugRequest) (MCPDebugResult, error) {
	if req.ConfigID == "" || strings.TrimSpace(req.Server) == "" || strings.TrimSpace(req.Name) == "" {
		return MCPDebugResult{}, errors.New("请从 MCP 服务器列表中选择要调试的工具")
	}
	if strings.TrimSpace(req.Arguments) == "" {
		return MCPDebugResult{}, errors.New("请填写 JSON 对象，无参数时使用 {}")
	}
	if workDir != "" {
		if _, err := preferenceDirectory(workDir, "project"); err != nil {
			return MCPDebugResult{}, err
		}
	}
	policy, err := s.extensionPolicy(ctx, workDir)
	if err != nil {
		return MCPDebugResult{}, err
	}
	connections, errs := s.acquireMCP(workDir, policy)
	defer s.releaseMCP(workDir, connections)
	for _, conn := range connections {
		if conn.config.Name != req.Server || conn.configID != req.ConfigID {
			continue
		}
		if !policy.tool(conn.config, req.Name).Enabled {
			return MCPDebugResult{}, errors.New("此 MCP 工具已停用，请先启用再调试")
		}
		return conn.debugTool(ctx, req)
	}
	if err := errors.Join(errs...); err != nil {
		return MCPDebugResult{}, fmt.Errorf("找不到原 MCP 服务器，请检查配置：%w", err)
	}
	return MCPDebugResult{}, errors.New("MCP 服务器已停用或配置已变更，请刷新列表后重新选择工具")
}

func (conn *mcpConnection) debugTool(ctx context.Context, req MCPDebugRequest) (MCPDebugResult, error) {
	probeCtx, cancel := context.WithTimeout(ctx, mcpProbeTimeout)
	defer cancel()
	tools, err := conn.registry.Probe(probeCtx, conn.config)
	if err != nil {
		return MCPDebugResult{}, fmt.Errorf("读取 MCP 工具列表失败：%w", err)
	}
	if !slices.ContainsFunc(tools, func(tool mcps.ToolInfo) bool { return tool.Name == req.Name }) {
		return MCPDebugResult{}, errors.New("服务器未提供此工具，请刷新列表后重新选择")
	}
	result, err := conn.registry.CallWithResult(ctx, req.Server, req.Name, req.Arguments)
	if err != nil {
		return MCPDebugResult{}, fmt.Errorf("调试 MCP 工具失败：%w", err)
	}
	return MCPDebugResult{Content: result.Content, IsError: result.IsError}, nil
}

// mcpServerView 把带作用域的配置转成界面视图，剥掉凭据值。
func mcpServerView(item mcps.ScopedConfig, active bool, policy extensionPolicy) MCPServerView {
	return MCPServerView{
		Name:           item.Name,
		Transport:      item.Transport,
		Command:        item.Command,
		Args:           item.Args,
		URL:            item.URL,
		Scope:          string(item.Scope),
		Source:         item.Source,
		extensionState: policy.server(item),
		Active:         active,
		EnvKeys:        sortedKeys(item.Env),
		HeaderKeys:     sortedKeys(item.Headers),
	}
}

// SaveMCPServer 写入或更新一台服务器。下一轮对话会重新读取配置。
func (s *Service) SaveMCPServer(ctx context.Context, workDir string, cfg mcps.ServerConfig, scope string) error {
	return mcps.SaveServer(s.cfg.DataDir, workDir, mcps.Scope(scope), cfg)
}

// SetMCPServerEnabled 更新开关；下一轮读取新配置，不中止进行中的调用。
func (s *Service) SetMCPServerEnabled(workDir, scope, name string, enabled bool) error {
	return mcps.SetEnabled(s.cfg.DataDir, workDir, mcps.Scope(scope), name, enabled)
}

// DeleteMCPServer 从配置文件删除一台服务器。
func (s *Service) DeleteMCPServer(ctx context.Context, workDir, name, scope string) error {
	return mcps.DeleteServer(s.cfg.DataDir, workDir, mcps.Scope(scope), name)
}

// ImportMCPServers 校验并原子写入整块 mcpServers JSON。
func (s *Service) ImportMCPServers(ctx context.Context, workDir, scope, document string) ([]mcps.ImportResult, error) {
	return mcps.ImportJSON(s.cfg.DataDir, workDir, mcps.Scope(scope), document)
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
