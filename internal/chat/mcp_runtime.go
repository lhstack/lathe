package chat

import (
	"reflect"

	"github.com/google/uuid"

	"lathe/internal/mcps"
)

// mcpConnection 持有一台服务器的运行态。config 只用于判断能否复用 registry；
// users 由 mcpMu 保护，覆盖一次管理探测、调试调用或一整轮对话。
type mcpConnection struct {
	// 配置或作用域变更会创建新 ID，防止旧弹窗把入参发给同名的新服务器。
	configID string
	config   mcps.ScopedConfig
	registry *mcps.Registry
	users    int
}

// acquireMCP 每次都从文件读取生效配置，只复用配置未变的服务器运行态。
// 读取和更新连接索引按 mcpMu 串行，避免并发探测用较早读到的配置覆盖新一版。
// 已有使用者的旧连接由最后一个使用者释放，不影响进行中的工具调用。
func (s *Service) acquireMCP(workDir string, policy extensionPolicy) ([]*mcpConnection, []error) {
	connections, _, errs := s.acquireMCPInventory(workDir, policy)
	return connections, errs
}

func (s *Service) acquireMCPInventory(workDir string, policy extensionPolicy) ([]*mcpConnection, []mcps.ScopedConfig, []error) {
	s.mcpMu.Lock()
	inventory, errs := mcps.LoadConfigured(s.cfg.DataDir, workDir)
	configs := mcps.Active(inventory)
	previous := s.mcp[workDir]
	current := make(map[string]*mcpConnection, len(configs))
	connections := make([]*mcpConnection, 0, len(configs))
	for _, cfg := range configs {
		if !policy.server(cfg).Enabled {
			continue
		}
		conn := previous[cfg.Name]
		if conn == nil || !reflect.DeepEqual(conn.config, cfg) {
			conn = &mcpConnection{
				configID: uuid.NewString(),
				config:   cfg,
				registry: mcps.NewRegistry([]mcps.ScopedConfig{cfg}, s.cfg.DataDir),
			}
		}
		conn.users++
		current[cfg.Name] = conn
		connections = append(connections, conn)
	}
	if len(current) == 0 {
		delete(s.mcp, workDir)
	} else {
		s.mcp[workDir] = current
	}

	var unused []*mcpConnection
	for name, conn := range previous {
		if current[name] != conn && conn.users == 0 {
			unused = append(unused, conn)
		}
	}
	s.mcpMu.Unlock()
	closeMCPConnections(unused)
	return connections, inventory, errs
}

// releaseMCP 回收已经被替换或删除、且不再被任何回合或探测使用的连接。
func (s *Service) releaseMCP(workDir string, connections []*mcpConnection) {
	s.mcpMu.Lock()
	current := s.mcp[workDir]
	var unused []*mcpConnection
	for _, conn := range connections {
		conn.users--
		if conn.users == 0 && current[conn.config.Name] != conn {
			unused = append(unused, conn)
		}
	}
	s.mcpMu.Unlock()
	closeMCPConnections(unused)
}

// 关闭连接可能等待 MCP 进程退出，不能占着复用索引的锁。
func closeMCPConnections(connections []*mcpConnection) {
	for _, conn := range connections {
		conn.registry.Close()
	}
}
