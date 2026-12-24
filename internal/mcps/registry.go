// 运行期连接管理：把配置文件里的服务器变成可调用的工具。
//
// 三条稳定约定：
//   - 懒启动：第一次真正调用工具时才连，避免启动应用就拉起一堆子进程；
//   - 空闲超时：连接闲置超过 idleTimeout 后主动关闭，子进程随之退出；
//   - 单服务器失败只降级它自己：某个服务器起不来不会影响其它服务器，
//     也不会让整个 Agent 无法启动。
package mcps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lathe/internal/agent"
	"lathe/internal/winproc"
)

// ToolPrefix 是暴露给模型的 MCP 工具名前缀，形如 mcp__<server>__<tool>。
//
// 加前缀是必须的：不同服务器完全可能提供同名工具，
// 前缀让模型与用户都能看出这个调用实际打到哪台服务器。
const ToolPrefix = "mcp__"

// idleTimeout 是连接的空闲回收时间。
//
// 太长会让子进程常驻占内存，太短会让连续调用反复重连；
// 5 分钟覆盖一次交互式排查的节奏，同时保证挂着不动的服务器最终会退出。
const idleTimeout = 5 * time.Minute

// maxToolNameRunes 限制拼接后的工具名长度，避免超出上游 schema 限制。
const maxToolNameRunes = 64

// connectTimeout 限制单次连接建立时间。
//
// 这个值必须能包住 npx / uvx 这类「首次运行要拉包」的服务器：
// 实测冷启动拉包就要 13~20s，原来的 30s 已经勉强，
// 但真正的时限在管理页的探测预算上（见 mcpProbeTimeout），这里只是兜底。
const connectTimeout = 120 * time.Second

// failureCooldown 是失败后的冷却时间。
//
// 失败不能永久缓存（用户修好环境后应该能重试成功），
// 也不能完全不管（列表要避免每轮对话都去拉起一堆注定失败的子进程）。
// 折中：记下失败时间，超过冷却期就允许重试。
const failureCooldown = 15 * time.Second

// ToolInfo 是一个 MCP 工具的描述，用于界面展示与工具注册。
type ToolInfo struct {
	// Server 是提供该工具的服务器名。
	Server string
	// Name 是服务器内部的原始工具名。
	Name string
	// Exposed 是暴露给模型的完整名字（mcp__server__tool）。
	Exposed     string
	Description string
	// InputSchema 是服务器给出的 JSON Schema 原文。
	InputSchema map[string]any
}

// Registry 管理所有 MCP 服务器连接。
//
// 它是并发安全的：不同会话可能同时触发同一台服务器的调用。
type Registry struct {
	configs []ScopedConfig
	// dataDir 只用于解析相对 command 的基准目录。
	dataDir string

	mu    sync.Mutex
	conns map[string]*connection
	// tools 缓存每台服务器的工具清单，避免每次列举都启动子进程。
	tools map[string][]ToolInfo
	// failures 记录启动失败的服务器，避免反复重试拖慢每一轮对话。
	// 缓存在 failureCooldown 后自动失效，因此用户修好环境后能重试成功。
	failures map[string]failure
}

// failure 是一次启动失败及其发生时间。
type failure struct {
	err  error
	when time.Time
}

// connection 是一台服务器当前的活动连接。
type connection struct {
	session *mcp.ClientSession
	// lastUsed 由每次调用刷新，空闲回收协程据此判断是否关闭。
	lastUsed time.Time
	// closeOnce 保证连接只关一次。
	closeOnce sync.Once
	// cancel 停止该连接的空闲回收协程。
	cancel context.CancelFunc
	// stderr 保存子进程的 stderr（仅 stdio），失败时附在错误里。
	stderr *stderrBuffer
}

// NewRegistry 构造注册表。configs 为空时返回一个空注册表，所有方法都不报错。
func NewRegistry(configs []ScopedConfig, dataDir string) *Registry {
	return &Registry{
		configs:  configs,
		dataDir:  dataDir,
		conns:    make(map[string]*connection),
		tools:    make(map[string][]ToolInfo),
		failures: make(map[string]failure),
	}
}

// Configs 返回当前的服务器配置快照。
func (r *Registry) Configs() []ScopedConfig {
	out := make([]ScopedConfig, len(r.configs))
	copy(out, r.configs)
	return out
}

// Servers 返回配置里的服务器名列表，按名字排序。
func (r *Registry) Servers() []string {
	names := make([]string, 0, len(r.configs))
	for _, item := range r.configs {
		names = append(names, item.Name)
	}
	sort.Strings(names)
	return names
}

// Probe 直接返回本次探测错误，超时等瞬态错误不依赖失败缓存。
func (r *Registry) Probe(ctx context.Context, cfg ScopedConfig) ([]ToolInfo, error) {
	tools, err := r.serverTools(ctx, cfg)
	if err != nil {
		r.recordFailure(cfg.Name, err)
	}
	return tools, err
}

// Tools 返回所有服务器的工具清单。
//
// 某台服务器连不上时只记录失败，其余服务器的工具照常返回；
// 失败信息通过 Errors 提供给界面，不在这里中断。
func (r *Registry) Tools(ctx context.Context) []ToolInfo {
	var out []ToolInfo
	for _, cfg := range r.configs {
		items, err := r.Probe(ctx, cfg)
		if err != nil {
			continue
		}
		out = append(out, items...)
	}
	return out
}

// Errors 返回启动失败的服务器及原因。
func (r *Registry) Errors() map[string]error {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]error, len(r.failures))
	for name, item := range r.failures {
		out[name] = item.err
	}
	return out
}

// Retry 清掉所有失败缓存，让下一轮列举真的重试。
//
// 「重新连接」按钮必须走这里：只重新调 Tools() 是不够的，
// 因为失败一旦被记住，直接返回缓存的那一条，永远不会再去连。
func (r *Registry) Retry() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.failures)
}

// AgentTools 把 MCP 工具包装成 Agent 工具。
//
// 全部按 PolicyRead 注册：MCP 服务器能做什么由它自己决定，
// 宿主无法可靠判断某次调用是否有副作用，因此不臆造策略等级。
func (r *Registry) AgentTools(ctx context.Context) []agent.Tool {
	return r.FilteredAgentTools(ctx, nil)
}

// FilteredAgentTools 按原始名称筛选本轮工具，不修改连接缓存中的完整清单。
func (r *Registry) FilteredAgentTools(ctx context.Context, enabled func(ToolInfo) bool) []agent.Tool {
	infos := r.Tools(ctx)
	out := make([]agent.Tool, 0, len(infos))
	for _, info := range infos {
		if enabled != nil && !enabled(info) {
			continue
		}
		item := info
		out = append(out, agent.Tool{
			Name:        item.Exposed,
			Description: describeTool(item),
			Policy:      agent.PolicyRead,
			Params:      schemaOf(item),
			Run: func(ctx context.Context, arguments string) (string, error) {
				return r.Call(ctx, item.Server, item.Name, arguments)
			},
		})
	}
	return out
}

// Call 保持 Agent 工具的约定：工具自身的 isError 也作为 Go 错误上报。
func (r *Registry) Call(ctx context.Context, server, tool, arguments string) (string, error) {
	if strings.TrimSpace(arguments) == "" {
		arguments = "{}"
	}
	result, err := r.CallWithResult(ctx, server, tool, arguments)
	if err != nil {
		return "", err
	}
	if result.IsError {
		return result.Content, fmt.Errorf("MCP 服务器「%s」返回错误", server)
	}
	return result.Content, nil
}

// ToolResult 保留工具返回的状态和正文，便于调试时原样展示错误详情。
type ToolResult struct {
	Content string
	IsError bool
}

// CallWithResult 只发起一次调用，参数或传输错误与工具级错误分开返回。
func (r *Registry) CallWithResult(ctx context.Context, server, tool, arguments string) (ToolResult, error) {
	cfg, ok := r.configOf(server)
	if !ok {
		return ToolResult{}, fmt.Errorf("未找到 MCP 服务器「%s」", server)
	}
	args, err := decodeArguments(arguments)
	if err != nil {
		return ToolResult{}, err
	}
	session, err := r.sessionFor(ctx, cfg)
	if err != nil {
		return ToolResult{}, err
	}

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		// 调用出错通常意味着连接已坏，直接丢弃以便下次重连。
		r.onSessionError(server, session, callCtx, err)
		return ToolResult{}, fmt.Errorf("调用 MCP 工具 %s 失败：%w", tool, err)
	}
	r.touch(server)
	return formatToolResult(result)
}

// Close 关闭全部连接。应用退出时调用。
func (r *Registry) Close() {
	r.mu.Lock()
	names := make([]string, 0, len(r.conns))
	for name := range r.conns {
		names = append(names, name)
	}
	r.mu.Unlock()
	for _, name := range names {
		r.dropConnection(name)
	}
}

// serverTools 返回一台服务器的工具清单，必要时建立连接。
func (r *Registry) serverTools(ctx context.Context, cfg ScopedConfig) ([]ToolInfo, error) {
	r.mu.Lock()
	if cached, ok := r.tools[cfg.Name]; ok {
		r.mu.Unlock()
		return cached, nil
	}
	if err, ok := r.failureOf(cfg.Name); ok {
		r.mu.Unlock()
		return nil, err
	}
	r.mu.Unlock()

	session, err := r.sessionFor(ctx, cfg)
	if err != nil {
		return nil, err
	}

	listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// 只缓存完整清单。分页中途失败不能把部分工具当成服务器的全部工具。
	var infos []ToolInfo
	for tool, err := range session.Tools(listCtx, &mcp.ListToolsParams{}) {
		if err != nil {
			r.onSessionError(cfg.Name, session, listCtx, err)
			return nil, fmt.Errorf("列举 MCP 服务器「%s」的工具失败：%w", cfg.Name, err)
		}
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			continue
		}
		exposed := exposedName(cfg.Name, tool.Name)
		schema := map[string]any{}
		if raw, ok := tool.InputSchema.(map[string]any); ok {
			schema = raw
		}
		infos = append(infos, ToolInfo{
			Server:      cfg.Name,
			Name:        tool.Name,
			Exposed:     exposed,
			Description: tool.Description,
			InputSchema: schema,
		})
	}
	r.mu.Lock()
	if conn := r.conns[cfg.Name]; conn != nil && conn.session == session {
		r.tools[cfg.Name] = infos
		delete(r.failures, cfg.Name)
	}
	r.mu.Unlock()
	return infos, nil
}

// sessionFor 返回一台服务器的活动连接，不存在时按需建立。
func (r *Registry) sessionFor(ctx context.Context, cfg ScopedConfig) (*mcp.ClientSession, error) {
	r.mu.Lock()
	if conn, ok := r.conns[cfg.Name]; ok {
		conn.lastUsed = time.Now()
		session := conn.session
		r.mu.Unlock()
		return session, nil
	}
	r.mu.Unlock()

	conn, err := r.connect(ctx, cfg)
	if err != nil {
		r.recordFailure(cfg.Name, err)
		return nil, err
	}

	r.mu.Lock()
	// 并发情况下可能已被别处建好：保留先到的那一个，丢弃自己新建的连接。
	if existing, ok := r.conns[cfg.Name]; ok {
		r.mu.Unlock()
		closeConnection(conn)
		return existing.session, nil
	}
	r.conns[cfg.Name] = conn
	delete(r.failures, cfg.Name)
	r.mu.Unlock()
	return conn.session, nil
}

// connect 按配置建立一条新连接，并启动空闲回收。
//
// 超时边界要分清两件事：
//   - 握手（initialize）必须有时间上限，否则一台不响应的服务器会拖死整轮对话；
//   - 子进程本身必须活得比握手久。
//
// 曾经这里直接用握手 context 当 exec.CommandContext 的父 context，
// 于是 defer cancel() 在握手一完成就把子进程杀掉：连接看起来建立了，
// 紧接着 tools/list 立刻 EOF。因此 stdio 子进程改挂在连接自己的 idleCtx 上，
// 握手失败时手动取消 idleCtx 回收它，而不是把两套生命周期混在一个 context 里。
func (r *Registry) connect(ctx context.Context, cfg ScopedConfig) (*connection, error) {
	if err := cfg.validateConnection(); err != nil {
		return nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{
		Name:    "lathe",
		Version: "1.0.0",
	}, nil)

	// 先建连接的生命周期，它比握手长：空闲回收与子进程都用它。
	idleCtx, idleCancel := context.WithCancel(context.Background())
	conn := &connection{
		lastUsed: time.Now(),
		cancel:   idleCancel,
	}

	connectCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	var transport mcp.Transport
	// stdioTransport 持有 stderr 缓冲：失败时要用它拼出可诊断的错误。
	var stderr *stderrBuffer
	switch cfg.Transport {
	case TransportStdio:
		// 用 idleCtx 而不是 connectCtx：命令行进程要陪连接活着。
		cmd := exec.CommandContext(idleCtx, cfg.Command, cfg.Args...)
		cmd.Env = mergeEnv(os.Environ(), cfg.Env)
		// 宿主是无控制台的 GUI 程序（-H windowsgui），
		// MCP 服务器进程必须一起禁掉控制台窗口，否则每个 stdio 服务器都会闪黑框。
		winproc.Hide(cmd)
		// 子进程的工作目录跟随数据目录，避免相对路径落到随机位置。
		if r.dataDir != "" {
			cmd.Dir = r.dataDir
		}
		// 必须自己接管 stderr：CommandTransport 只接 stdout/stdin，
		// 不接的话子进程的崩溃堆栈会被直接丢弃，界面只能显示「连接失败」。
		stderr = newStderrBuffer()
		cmd.Stderr = stderr
		transport = &mcp.CommandTransport{Command: cmd}
	case TransportHTTP:
		transport = &mcp.StreamableClientTransport{
			Endpoint:   cfg.URL,
			HTTPClient: httpClientWithHeaders(cfg.Headers),
		}
	default:
		idleCancel()
		return nil, fmt.Errorf("不支持的传输方式「%s」", cfg.Transport)
	}

	session, err := client.Connect(connectCtx, transport, nil)
	if err != nil {
		// 握手失败：子进程可能已经起来了但没有用，立刻回收。
		idleCancel()
		// 等一小会儿让退出前的 stderr 写完，否则最关键的出错行常常还没到。
		settled := waitStderr(stderr, 300*time.Millisecond)
		if text := settled; text != "" {
			return nil, fmt.Errorf("连接 MCP 服务器「%s」失败：%w\n子进程输出：\n%s", cfg.Name, err, text)
		}
		return nil, fmt.Errorf("连接 MCP 服务器「%s」失败：%w", cfg.Name, err)
	}

	conn.session = session
	conn.stderr = stderr
	go r.reapIdle(idleCtx, cfg.Name, conn)
	return conn, nil
}

// reapIdle 在连接空闲超时后关闭它。
//
// 用轮询而不是定时器重置：连接数量很少，轮询实现更简单也更不容易漏取消。
func (r *Registry) reapIdle(ctx context.Context, name string, conn *connection) {
	ticker := time.NewTicker(idleTimeout / 4)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.mu.Lock()
			current, ok := r.conns[name]
			idle := ok && current == conn && time.Since(conn.lastUsed) > idleTimeout
			r.mu.Unlock()
			if idle {
				r.dropConnection(name)
				return
			}
		}
	}
}

// touch 刷新连接的最近使用时间。
func (r *Registry) touch(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if conn, ok := r.conns[name]; ok {
		conn.lastUsed = time.Now()
	}
}

// 用户取消或单请求超时不代表共享连接损坏。旧连接的迟到错误也不能关闭重连后的会话。
func (r *Registry) onSessionError(name string, session *mcp.ClientSession, ctx context.Context, err error) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || isTimeout(err) {
		return
	}
	r.dropIfCurrent(name, session)
}

// dropConnection 关闭并移除一台服务器的连接与工具缓存。
func (r *Registry) dropConnection(name string) { r.dropIfCurrent(name, nil) }

func (r *Registry) dropIfCurrent(name string, session *mcp.ClientSession) {
	r.mu.Lock()
	conn, ok := r.conns[name]
	if session != nil && (!ok || conn.session != session) {
		r.mu.Unlock()
		return
	}
	delete(r.conns, name)
	delete(r.tools, name)
	r.mu.Unlock()
	if ok {
		closeConnection(conn)
	}
}

// recordFailure 记下一台服务器的失败原因。
//
// 超时不写进缓存：超时说明「这次没等到」，不代表配置错了。
// 把它当终态会把一次冷启动拉包的延迟变成永久无法连接。
func (r *Registry) recordFailure(name string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if isTimeout(err) || errors.Is(err, context.Canceled) {
		// 只清旧的缓存，不要盖上新的：旧的也已经过期了。
		delete(r.failures, name)
		return
	}
	r.failures[name] = failure{err: err, when: time.Now()}
}

// failureOf 返回一台服务器仍在冷却期内的失败；已超过冷却期则当作没有失败。
//
// 必须在持有 r.mu 时调用。
func (r *Registry) failureOf(name string) (error, bool) {
	item, ok := r.failures[name]
	if !ok {
		return nil, false
	}
	if time.Since(item.when) > failureCooldown {
		delete(r.failures, name)
		return nil, false
	}
	return item.err, true
}

// isTimeout 判断错误是否由超时引起。
//
// 同时看 errors.Is 与文字：go-sdk 把底层错误包了好几层，
// 有些分支只留下字符串（例如 "context deadline exceeded"）。
func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	text := err.Error()
	return strings.Contains(text, "context deadline exceeded") ||
		strings.Contains(text, "context canceled")
}

// configOf 按名字查配置。
func (r *Registry) configOf(name string) (ScopedConfig, bool) {
	for _, item := range r.configs {
		if item.Name == name {
			return item, true
		}
	}
	return ScopedConfig{}, false
}

// closeConnection 关掉一条连接及其回收协程。
func closeConnection(conn *connection) {
	conn.closeOnce.Do(func() {
		if conn.cancel != nil {
			conn.cancel()
		}
		_ = conn.session.Close()
	})
}

// exposedName 拼接给模型看的工具名。保留合法 ASCII 名称，中文或其它不兼容字符
// 改为 ASCII slug + 稳定短 hash；调用仍由闭包按 MCP 原始 server/tool 名路由。
func exposedName(server, tool string) string {
	full := ToolPrefix + server + "__" + tool
	if isModelToolName(server) && isModelToolName(tool) && len(full) <= maxToolNameRunes {
		return full
	}
	const serverLimit = 24
	const toolLimit = maxToolNameRunes - len(ToolPrefix) - 2 - serverLimit
	return ToolPrefix + safeToolNamePart(server, serverLimit, "server") + "__" + safeToolNamePart(tool, toolLimit, "tool")
}

func isModelToolName(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func safeToolNamePart(value string, limit int, fallback string) string {
	var slug strings.Builder
	changed := false
	separator := false
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			slug.WriteRune(r)
			separator = false
			continue
		}
		changed = true
		if !separator {
			slug.WriteByte('_')
			separator = true
		}
	}
	name := slug.String()
	if name == "" {
		name = fallback
		changed = true
	}
	if len(name) > limit {
		changed = true
	}
	if !changed {
		return name
	}

	digest := sha256.Sum256([]byte(value))
	suffix := "_" + hex.EncodeToString(digest[:8])
	keep := limit - len(suffix)
	if keep < 1 {
		return hex.EncodeToString(digest[:])[:limit]
	}
	if len(name) > keep {
		name = name[:keep]
	}
	if name == "" {
		name = fallback
		if len(name) > keep {
			name = name[:keep]
		}
	}
	return name + suffix
}

// describeTool 拼出给模型看的工具描述。
func describeTool(info ToolInfo) string {
	desc := strings.TrimSpace(info.Description)
	origin := fmt.Sprintf("来自 MCP 服务器「%s」的工具「%s」。", info.Server, info.Name)
	if desc == "" {
		return origin
	}
	return origin + " " + desc
}

// mergeEnv 把追加的环境变量合并进基础环境，同名时覆盖。
func mergeEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	keys := make([]string, 0, len(extra))
	for key := range extra {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	out := make([]string, 0, len(base)+len(extra))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if _, ok := extra[name]; ok {
			continue
		}
		out = append(out, entry)
	}
	for _, key := range keys {
		out = append(out, key+"="+extra[key])
	}
	return out
}

// ErrNoServer 表示配置里没有任何 MCP 服务器。
var ErrNoServer = errors.New("没有配置 MCP 服务器")
