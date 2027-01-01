// Package chat 编排一轮对话：读取历史、驱动 Agent、持久化、发布事件。
package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"

	"lathe/internal/agent"
	"lathe/internal/attachments"
	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/fileops"
	"lathe/internal/mcps"
	"lathe/internal/media"
	"lathe/internal/process"
	"lathe/internal/provider"
	"lathe/internal/reqlog"
	"lathe/internal/shell"
	"lathe/internal/skills"
	"lathe/internal/store"
	"lathe/internal/subagent"
	"lathe/internal/tools"
	"lathe/internal/tools/hashline"
)

// Instruction 是默认系统提示词。
const Instruction = "你是一个乐于助人的桌面助手。回答简洁、准确，必要时使用工具。"

// DefaultTitle 是新建会话的初始标题。
const DefaultTitle = "新对话"

// maxContextTokens 限制压缩阈值的上限，避免用户把阈值调到模型窗口之外。
const maxContextTokens = 2_000_000

// quoteValue 把用户可见取值包成引号，空值给出可读占位。
//
// 错误文案直接面向用户，%q 在空串时只会给出两个引号，看起来像排版错误。
func quoteValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "「空值」"
	}
	return "「" + value + "」"
}

// Emitter 是向前端推送事件的出口。
type Emitter interface {
	Emit(name string, payload any)
}

// Service 是对话用例的入口。
type Service struct {
	controlCatalog   ControlCatalog
	timeline         *controlTimeline
	personalMu       sync.Mutex
	personalDone     chan struct{}
	personalRevision uint64
	personalActive   *personalTurn // 注册、封口与追加均由 mu 保护。
	memoryJobs       sync.WaitGroup
	personalProcs    *process.Manager
	held             map[string]bool

	controlBash      *controlBashWindow          // 仅桌面窗口授权，受 mu 保护，不属于项目会话。
	controlClocks    map[string]*controlClock    // 主控持久化推理按本轮随机标识隔离，受 mu 保护。
	controlProgress  map[string]*controlProgress // 仅本轮存活，不进入会话或公共事件。
	draftLocks       sync.Map                    // sessionID -> *sync.Mutex, serializes draft file replacement and cleanup
	cacheComparisons provider.CacheComparisons
	responseSockets  provider.ResponseSockets
	promptSnapshots  promptSnapshotCache
	store            *store.Store
	emitter          Emitter
	cfg              *config.Config
	approver         *approvalRequester
	// files 负责把附件落盘与回读，二进制不进数据库。
	files *attachments.Store
	// asker 管理带选项的提问：模型问、用户答，答案作为工具结果回传。
	asker *asker
	// subagents 管理后台运行的子代理任务。
	subagents *subagent.Manager
	// 调试使用独立任务空间，不参与普通任务的查询、取消、历史淘汰和结果投递。
	debugSubagents *subagent.Manager
	debugDone      map[string]chan struct{} // 每会话仅一项调试；退出时等待临时附件清理。
	// mcp 保存各目录当前可复用的 MCP 连接，不是配置的读取来源。
	mcp   map[string]map[string]*mcpConnection
	mcpMu sync.Mutex

	closed   atomic.Bool
	mu       sync.Mutex
	sessions map[string]*runningSession
	// 仅保留当前或最近一次执行的时钟快照；下一次占用执行槽即清除。
	clocks map[string]*reasoningClock
	// queue 按会话保存等待执行的消息（排队与引导插队）。
	// 后台 runner 结束时从队头取下一条继续跑，因此同一会话始终至多一轮在执行。
	queue map[string][]QueuedMessage
	// 只为被重做的轮首记录版本。普通轮次默认为 0，按会话清理，读写均持有 mu。
	taskVersions map[string]map[string]uint64
	// 单调序号随快照在锁内分配，桥接层的投递顺序不影响新旧判定。
	queueRevision uint64
	// todos 按会话保存待办清单，首次访问从会话快照恢复。
	todos map[string]*tools.TodoList
	// retries 保存当前请求的失败记录，耗尽时保留到下一轮，成功或停止即丢弃。
	retries map[string][]events.Retry
	// snapshots 保存每个会话「哪些行的哪一版被看见过」，是 edit 的 tag
	// 与出处校验的唯一来源。只在内存中，不落库：重启后旧 tag 不被识别，
	// 这正好逼着模型重新 read 一次。
	snapshots *hashline.Store
	// procs 按发起会话隔离；共用工作目录不授予查看和停止其他会话任务的权限。
	procs map[string]*process.Manager
	// recorder 记录每次模型请求的估算与真实用量，用于排查压缩为何未触发。
	// 数据目录不可写时它自身会吞掉错误，不影响对话。
	recorder *reqlog.Logger
}

// runningSession 保存单个会话正在执行中的取消函数。
type runningSession struct {
	// 先独占执行槽，轮首落库后才有序号。交接、压缩、清空时不能借用历史末轮。
	activeUserSeq int64
	preview       liveReply
	// 最后一次模型输出和引导入队在同一把锁下交接。
	sealed bool
	// 在占用执行槽时固定本轮授权，不能用会话的下一轮偏好代替。非对话操作没有引导目标。
	target       events.SteeringTarget
	done         chan struct{}
	deleting     bool
	searches     *searchTurn
	codexSteer   chan struct{}
	codexMedia   codexMediaPolicy // 当前轮的输入协议，不随下一轮的模型选择改变
	codexCancels cli.CodexCancels
	codexCards   map[string]events.CodexControl // 仅当前执行中的原生卡片，受 s.mu 保护
	activeTools  map[string]events.Tool
	codexTools   []events.Tool // 本轮显示快照，不参与授权
	cancel       context.CancelFunc
	// cancels 记录本轮正在执行的工具调用，供界面按 callID 单独取消。
	//
	// 跟着回合走而不是放在 Service 全局：回合结束后旧 callID 必须立即失效，
	// 否则用户点上一轮的卡片上的取消按钮会命中一次已经结束的调用。
	cancels *agent.ToolCancels
	// stopped 标记本轮是被用户主动停止的（而不是自然结束或报错），
	// 收尾时据此决定发出去的 done 事件是否带 Stopped。
	stopped    bool
	finalizing bool // 已固定回合结局，仍在落库，不能再接受停止。
	// 已通知界面结束，后台还在收尾，执行槽尚未释放。
	ended       bool
	continueSeq int64
	compacting  *events.Compacting
	// 轮间准备失败或 Codex 尚未确认接收时保留队头，释放执行槽时不能原地重发。
	deferredTask *events.TaskNotice
}

// NewService 构造对话服务。
func NewService(st *store.Store, emitter Emitter, cfg *config.Config) *Service {
	timeline := &controlTimeline{store: st, next: emitter}
	emitter = timeline
	return &Service{
		timeline:       timeline,
		store:          st,
		personalProcs:  process.NewManager(),
		held:           make(map[string]bool),
		emitter:        emitter,
		cfg:            cfg,
		approver:       newApprovalRequester(emitter, st),
		files:          attachments.NewStore(cfg.DataDir),
		asker:          newSessionAsker(emitter, st),
		subagents:      subagent.NewManager(),
		debugSubagents: subagent.NewManager(),
		debugDone:      make(map[string]chan struct{}),
		mcp:            make(map[string]map[string]*mcpConnection),
		sessions:       make(map[string]*runningSession),
		clocks:         make(map[string]*reasoningClock),
		queue:          make(map[string][]QueuedMessage),
		taskVersions:   make(map[string]map[string]uint64),
		todos:          make(map[string]*tools.TodoList),
		retries:        make(map[string][]events.Retry),
		snapshots:      hashline.NewStore(),
		procs:          make(map[string]*process.Manager),
		recorder:       reqlog.New(filepath.Join(cfg.DataDir, "logs")),
	}
}

// Close 停止后台任务并关闭日志，退出期间的终态不再唤醒模型。
//
// 日志失败不影响对话，同样不能在退出阶段报错：
// 它只是排查旁路，报错只会让退出流程多一条噪音。
func (s *Service) Close() {
	if s == nil || s.closed.Swap(true) {
		return
	}
	s.asker.shutdown()
	s.DisableControlBash("")
	if s.personalProcs != nil {
		s.personalProcs.StopAll()
	}
	s.mu.Lock()
	var runs []<-chan struct{}
	if s.personalDone != nil {
		if s.personalActive != nil {
			s.personalActive.cancel()
		}
		runs = append(runs, s.personalDone)
	}
	for _, clock := range s.controlClocks {
		clock.cancel(context.Canceled)
		runs = append(runs, clock.done)
	}
	for _, p := range s.controlProgress {
		p.mu.Lock()
		if p.stop != nil {
			p.stop(context.Canceled)
		}
		p.mu.Unlock()
	}
	for _, run := range s.sessions {
		run.stopped = true
		if run.cancel != nil {
			run.cancel()
		}
		if run.done != nil {
			runs = append(runs, run.done)
		}
	}
	for _, done := range s.debugDone {
		runs = append(runs, done)
	}
	var undelivered []QueuedMessage
	for id := range s.queue {
		undelivered = append(undelivered, s.detachScheduledLocked(id)...)
	}
	clear(s.queue)
	s.mu.Unlock()
	s.rejectScheduled(undelivered, "应用退出，未追加到当前轮")
	// 所有写入任务都在锁内检查 closed 后登记；退出后不会再增加。
	s.memoryJobs.Wait()
	if s.subagents != nil {
		s.subagents.StopAll()
	}
	if s.debugSubagents != nil {
		s.debugSubagents.StopAll()
	}
	if s.approver != nil {
		s.approver.reset()
	}
	if s.asker != nil {
		s.asker.reset()
	}
	// 共用一次等待预算，避免持有服务锁等待写库收尾；再清理启动期间移交的任务。
	timeout, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, done := range runs {
		select {
		case <-done:
		case <-timeout.Done():
		}
	}
	s.responseSockets.Close()
	s.promptSnapshots.clear()
	if s.subagents != nil {
		s.subagents.StopAll()
	}
	s.mu.Lock()
	managers := make([]*process.Manager, 0, len(s.procs))
	for _, manager := range s.procs {
		managers = append(managers, manager)
	}
	s.mu.Unlock()
	if s.personalProcs != nil {
		managers = append(managers, s.personalProcs)
	}
	for _, manager := range managers {
		manager.StopAll()
	}
	for _, manager := range managers {
		manager.WaitForCleanup(timeout)
	}
	s.mcpMu.Lock()
	var idle []*mcpConnection
	for _, group := range s.mcp {
		for _, conn := range group {
			if conn.users == 0 {
				idle = append(idle, conn)
			}
		}
	}
	clear(s.mcp)
	s.mcpMu.Unlock()
	closeMCPConnections(idle)
	if s.recorder != nil {
		_ = s.recorder.Close()
	}
}

// CreateSession 新建会话，并继承默认供应商与模型。
func (s *Service) CreateSession(ctx context.Context, title, workDir string) (store.Session, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = DefaultTitle
	}
	defaults, err := s.defaultSelection(ctx)
	if err != nil {
		return store.Session{}, err
	}
	// 新建会话的审批档位取全局设置，而不是硬编码 suggest。
	approvalMode, err := s.defaultApproval(ctx)
	if err != nil {
		return store.Session{}, err
	}
	// 工作目录在创建时快照：此后改全局默认值不会静默改变已有关话的路径边界。
	snapshot, err := s.createWorkDirSnapshot(ctx, workDir)
	if err != nil {
		return store.Session{}, err
	}
	return s.store.CreateSessionWithPreferences(ctx, store.Session{
		ID:            uuid.NewString(),
		Title:         title,
		ProviderID:    defaults.ProviderID,
		ModelID:       defaults.ModelID,
		Reasoning:     defaults.Reasoning,
		Approval:      approvalMode,
		WorkDir:       snapshot,
		UseDefaultDir: strings.TrimSpace(workDir) == "",
	}, newSessionPreferences())
}

// createWorkDirSnapshot 解析并校验新建会话要快照的目录。
//
// 显式传入时必须是存在且真实的绝对目录；显式传入非法目录直接报错，
// 不能默默回落到默认值——用户明确选了目录，静默换掉会让人以为选对了。
func (s *Service) createWorkDirSnapshot(ctx context.Context, workDir string) (string, error) {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		defaultDir, err := s.defaultWorkDir(ctx)
		if err != nil {
			return "", fmt.Errorf("读取默认工作目录失败: %w", err)
		}
		workDir = strings.TrimSpace(defaultDir)
		if workDir == "" {
			return "", errors.New("请先在设置中指定默认工作目录")
		}
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return "", fmt.Errorf("无法解析目录%s：%w", quoteValue(workDir), err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("目录%s不存在或无法访问：%w", quoteValue(abs), err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s 不是目录，请选一个文件夹", quoteValue(abs))
	}
	return abs, nil
}

// ListSessions 列出全部会话。
func (s *Service) ListSessions(ctx context.Context) ([]store.Session, error) {
	sessions, err := s.store.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range sessions {
		run := s.sessions[sessions[i].ID]
		sessions[i].Running = run != nil && (!run.ended || len(s.queue[sessions[i].ID]) > 0)
	}
	return sessions, nil
}

// ListMessages 列出会话的持久化消息。
func (s *Service) ListMessages(ctx context.Context, sessionID string) ([]store.Message, error) {
	return s.store.ListMessages(ctx, sessionID)
}

// ListMessagesPage 读取游标之前的整轮对话，包含正在执行的回合已保存的部分。
func (s *Service) ListMessagesPage(ctx context.Context, sessionID string, beforeSeq int64, turnLimit int) (store.MessagePage, error) {
	return s.store.ListMessagesPage(ctx, sessionID, beforeSeq, turnLimit)
}

// GetSession 读取会话设置。
func (s *Service) GetSession(ctx context.Context, sessionID string) (store.Session, error) {
	return s.store.GetSession(ctx, sessionID)
}

// SetSessionModel 切换会话使用的供应商、模型与推理级别。
//
// 只校验这次明确选择的档位，不因切换模型或编辑预设重写其他会话。
func (s *Service) SetSessionModel(ctx context.Context, sessionID, providerID, modelID, reasoning string) error {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	reasoning = strings.TrimSpace(reasoning)
	if err := s.verifySelection(ctx, providerID, modelID, reasoning); err != nil {
		return err
	}
	return s.store.SetSessionModel(ctx, sessionID, providerID, modelID, reasoning)
}

// DeleteSession 删除会话。
func (s *Service) DeleteSession(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	if s.closed.Load() || s.sessions[sessionID] != nil || s.held[sessionID] {
		s.mu.Unlock()
		return errors.New("会话正在执行或关闭，请先停止并等待结束再删除")
	}
	s.claimRunLocked(ctx, sessionID, nil, nil)
	s.sessions[sessionID].deleting = true
	s.mu.Unlock()
	defer s.finishRun(sessionID, context.WithoutCancel(ctx))
	unlock := s.lockDraft(sessionID)
	defer unlock()
	draft, err := s.store.Draft(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := s.store.DeleteSession(ctx, sessionID); err != nil {
		return err
	}
	if err := s.removeDraftFiles(draft.Files); err != nil {
		s.emitError(sessionID, err)
	}
	s.draftLocks.Delete(sessionID)
	s.mu.Lock()
	delete(s.held, sessionID)
	delete(s.queue, sessionID)
	s.mu.Unlock()
	if s.timeline != nil {
		s.timeline.heads.Delete(sessionID)
		s.timeline.failures.Delete(sessionID)
	}
	s.clearTaskRuns(sessionID)
	s.clearRetries(sessionID)
	s.approver.forgetSession(sessionID)
	s.asker.forgetSession(sessionID)
	s.clearTodos(sessionID)
	s.responseSockets.Drop(sessionID)
	s.promptSnapshots.drop(sessionID)
	// 快照跟着会话走：删了会话就该忘了它看过哪些文件，
	// 否则会话 ID 被复用时旧 tag 会神奇地对上。
	s.snapshots.DropSession(sessionID)
	return nil
}

// SetSessionWebSearch 保存后续回合的偏好；已排队的消息仍使用发送时的选项。
func (s *Service) SetSessionWebSearch(ctx context.Context, sessionID string, enabled bool) error {
	if enabled {
		session, err := s.store.GetSession(ctx, sessionID)
		if err != nil {
			return err
		}
		if err := s.verifyTurnOptions(ctx, session, TurnOptions{WebSearch: true}); err != nil {
			return err
		}
	}
	return s.store.SetSessionWebSearch(ctx, sessionID, enabled)
}

// SetSessionNativeTools 只保存后续会话偏好；每条已提交的消息持有各自的授权快照。
func (s *Service) SetSessionNativeTools(ctx context.Context, id string, tools config.NativeTools) error {
	if tools != 0 {
		session, err := s.store.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if err := s.verifyTurnOptions(ctx, session, TurnOptions{NativeTools: tools}); err != nil {
			return err
		}
	}
	return s.store.SetSessionNativeTools(ctx, id, tools)
}

// SetSessionApproval 切换会话的审批模式。
func (s *Service) SetSessionApproval(ctx context.Context, sessionID, approval string) error {
	if !config.IsValidApprovalMode(approval) {
		return fmt.Errorf("审批档位%s不可用，请重新选择", quoteValue(approval))
	}
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return s.store.SetSessionApproval(ctx, sessionID, config.NormalizeApproval(approval))
}

// ResolveApproval 把用户对一次工具调用的裁决交给挂起的请求，并写入审计记录。
func (s *Service) ResolveApproval(ctx context.Context, requestID string, approved, alwaysAllow bool, reason string) error {
	return s.approver.resolve(ctx, requestID, agent.Decision{
		Approved:    approved,
		AlwaysAllow: alwaysAllow,
		Reason:      reason,
	})
}

// ApprovalModes 返回可用的审批模式。
func (s *Service) ApprovalModes() []string {
	return config.ApprovalModes()
}

// Usage 返回会话累计 token 用量。
func (s *Service) Usage(ctx context.Context, sessionID string) (store.SessionUsage, error) {
	return s.store.UsageTotals(ctx, sessionID)
}

// UsageTotalsAll 返回全部会话累计 token 用量。
func (s *Service) UsageTotalsAll(ctx context.Context) (store.SessionUsage, error) {
	return s.store.UsageTotalsAll(ctx)
}

// UsageBySession 返回各会话的用量明细，按总量倒序。
func (s *Service) UsageBySession(ctx context.Context, limit int) ([]store.SessionUsageRow, error) {
	return s.store.UsageBySession(ctx, limit)
}

// SetSessionPinned 设置会话是否置顶。
func (s *Service) SetSessionPinned(ctx context.Context, sessionID string, pinned bool) error {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return s.store.SetSessionPinned(ctx, sessionID, pinned)
}

// SetSessionArchived 设置会话是否归档。
func (s *Service) SetSessionArchived(ctx context.Context, sessionID string, archived bool) error {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return s.store.SetSessionArchived(ctx, sessionID, archived)
}

// ListApprovals 返回审批审计记录，sessionID 为空表示跨会话读取。
func (s *Service) ListApprovals(ctx context.Context, sessionID string, limit int) ([]store.ApprovalRecord, error) {
	return s.store.ListApprovals(ctx, sessionID, limit)
}

// SessionTodos 返回会话的待办清单，供界面在打开会话时回填。
func (s *Service) SessionTodos(ctx context.Context, sessionID string) ([]tools.TodoItem, error) {
	list, err := s.sessionTodoList(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return list.Snapshot(), nil
}

func (s *Service) TodoList(sessionID string) []tools.TodoItem {
	items, err := s.SessionTodos(context.Background(), sessionID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.emitError(sessionID, err)
	}
	return items
}

// SearchMessages 在会话正文中检索关键词，供左侧搜索框跨会话检索。
func (s *Service) SearchMessages(ctx context.Context, keyword string, limit int) ([]store.MessageHit, error) {
	return s.store.SearchMessages(ctx, keyword, limit)
}

// SetMessageFeedback 记录用户对某条消息的评价。
//
// 只接受 good / bad / 空串（清除已有评价），其它值直接拒绝。
func (s *Service) SetMessageFeedback(ctx context.Context, messageID, feedback string) error {
	return s.store.SetMessageFeedback(ctx, messageID, feedback)
}

// DeleteMessage 删除一条消息及其配对的工具消息。
//
// 两条拒绝是硬约束，不做兼容处理：
//   - 会话正在跑：历史会在收尾时被回写，并发删会把两边的状态搅在一起；
//   - 消息不存在：直接报错，不静默成功。
//
// 已被摘要覆盖的消息**允许删除**：摘要是压缩后的叙述，不是原文的镜像，
// 覆盖区的原文本来就不会再发给模型；删掉它既不改模型可见历史（仍只有摘要），
// 也不会让边界失效（边界是序号，不依赖某条消息存在）。
// 早前这里直接拒绝，等于让「压缩过一次的会话永远删不掉任何旧消息」。
func (s *Service) DeleteMessage(ctx context.Context, sessionID, messageID string) error {
	if _, err := s.claimRun(ctx, sessionID); err != nil {
		return err
	}
	defer s.finishRun(sessionID, context.WithoutCancel(ctx))

	deleted, err := s.store.DeleteMessage(ctx, sessionID, messageID)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("要删除的消息已不存在，刷新后重试")
	}
	if err != nil {
		return err
	}
	if deleted == 0 {
		return fmt.Errorf("要删除的消息已不存在，刷新后重试")
	}
	s.pruneSubagentRuns(context.WithoutCancel(ctx), sessionID)
	s.responseSockets.Drop(sessionID)
	s.promptSnapshots.drop(sessionID)
	return nil
}

// ClearMessages 清空一个会话的聊天记录与摘要。
//
// 与 /compact 的区别：压缩保留结论、丢弃原文；清空是两者都不要。
// 因此标题、工作目录、模型选择都保留，只把消息与摘要一并抹掉。
//
// **待办清单一并清掉**：待办是这一会话对话过程的工作记忆，只在内存里。
// 不清的话「清空聊天记录」之后待办面板里还挂着一份已完成/进行中的清单，
// 而对话原文早就不在了（用户报障）。清空必须与 DeleteSession 一致地
// 把 s.todos 里那一份也删掉，否则下一次 loadTodos 又原样拉回来。
func (s *Service) ClearMessages(ctx context.Context, sessionID string) error {
	if _, err := s.claimRun(ctx, sessionID); err != nil {
		return err
	}
	defer s.finishRun(sessionID, context.WithoutCancel(ctx))
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	if _, err := s.store.ClearMessages(ctx, sessionID); err != nil {
		return err
	}
	s.clearTodos(sessionID)
	s.responseSockets.Drop(sessionID)
	s.promptSnapshots.drop(sessionID)
	s.clearRetries(sessionID)
	s.clearTaskRuns(sessionID)
	// 清空后上下文占用水位不再有意义，一并归零。
	s.resetContextUsage(ctx, sessionID)
	return nil
}

// clearTodos 删除会话的待办清单并推一条空快照。
//
// 必须推事件而不仅是删 map：前端可能还挂着上一次的清单，
// 事件是两端唯一的同步契约（与 todo_write 改动清单后的推送同一条）。
func (s *Service) clearTodos(sessionID string) {
	s.mu.Lock()
	_, existed := s.todos[sessionID]
	delete(s.todos, sessionID)
	s.mu.Unlock()
	// 从未有过清单时不必发事件：空清单的推送只会让界面闪一下。
	if existed {
		s.emitTodos(sessionID, nil)
	}
}

// SetSessionCompactionModel 设置压缩摘要使用的供应商与模型。
//
// 两者都传空表示跟随会话当前模型；只传一个属于调用方错误，
// 因为「用 A 供应商的模型 B 做摘要」必须成对给出。
func (s *Service) SetSessionCompactionModel(ctx context.Context, sessionID, providerID, modelID string) error {
	providerID = strings.TrimSpace(providerID)
	modelID = strings.TrimSpace(modelID)
	if (providerID == "") != (modelID == "") {
		return fmt.Errorf("压缩模型必须同时指定供应商与模型，或两者都留空表示跟随会话模型")
	}
	if providerID != "" {
		if err := s.verifySelection(ctx, providerID, modelID, ""); err != nil {
			return err
		}
	}
	return s.store.SetSessionCompactionModel(ctx, sessionID, providerID, modelID)
}

// ListSubAgents 返回全部子代理定义。
func (s *Service) ListSubAgents(ctx context.Context) ([]store.SubAgent, error) {
	return s.store.ListSubAgents(ctx)
}

// SaveSubAgent 新建或更新一条子代理定义。
func (s *Service) SaveSubAgent(ctx context.Context, item store.SubAgent) (store.SubAgent, error) {
	item.Name = strings.TrimSpace(item.Name)
	item.Description = strings.TrimSpace(item.Description)
	item.ProviderID = strings.TrimSpace(item.ProviderID)
	item.ModelID = strings.TrimSpace(item.ModelID)
	item.Instruction = strings.TrimSpace(item.Instruction)
	if item.Name == "" {
		return store.SubAgent{}, fmt.Errorf("子代理名称不能为空")
	}
	if item.ProviderID == "" || item.ModelID == "" {
		return store.SubAgent{}, fmt.Errorf("子代理必须指定供应商与模型")
	}
	if err := s.verifySelection(ctx, item.ProviderID, item.ModelID, ""); err != nil {
		return store.SubAgent{}, err
	}
	all, err := s.store.ListSubAgents(ctx)
	if err != nil {
		return store.SubAgent{}, fmt.Errorf("检查子代理名称失败：%w", err)
	}
	for _, existing := range all {
		if existing.ID != item.ID && existing.Name == item.Name {
			return store.SubAgent{}, fmt.Errorf("子代理名称「%s」已存在，请换一个名称", item.Name)
		}
	}
	if strings.TrimSpace(item.ID) == "" {
		item.ID = uuid.NewString()
		return s.store.CreateSubAgent(ctx, item)
	}
	if err := s.store.UpdateSubAgent(ctx, item); err != nil {
		return store.SubAgent{}, err
	}
	return s.store.GetSubAgent(ctx, item.ID)
}

// DeleteSubAgent 删除子代理定义及其会话关联。
func (s *Service) DeleteSubAgent(ctx context.Context, id string) error {
	return s.store.DeleteSubAgent(ctx, strings.TrimSpace(id))
}

// SessionSubAgents 返回会话可用的子代理清单与已启用集合。
func (s *Service) SessionSubAgents(ctx context.Context, sessionID string) ([]store.SubAgent, []string, error) {
	all, err := s.store.ListSubAgents(ctx)
	if err != nil {
		return nil, nil, err
	}
	enabled, err := s.store.ListSessionSubAgents(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	return all, enabled, nil
}

// SetSessionSubAgents 替换会话启用的子代理集合。
func (s *Service) SetSessionSubAgents(ctx context.Context, sessionID string, ids []string) error {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	return s.store.SetSessionSubAgents(ctx, sessionID, ids)
}

// ResolveAsk 把用户对提问的选择回传给挂起的工具。
func (s *Service) ResolveAsk(ctx context.Context, requestID, answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return fmt.Errorf("回答不能为空")
	}
	handled, err := s.asker.resolve(ctx, requestID, answer)
	if handled || err != nil {
		return err
	}
	return s.answerAfterRestart(ctx, requestID, answer)
}

// SessionSubAgentView 是会话子代理选择器的返回形状。
//
// 一次把「可选项」与「已启用」都交回，避免前端两次往返后出现短暂不一致。
type SessionSubAgentView struct {
	Agents  []store.SubAgent `json:"agents"`
	Enabled []string         `json:"enabled"`
}

// BackgroundTaskView 是后台任务在前端的展示形状。
//
// 直接用 process.Task 会把 internal/process 的类型泄露给前端，
// 因此在这里显式声明一份独立契约。
type BackgroundTaskView = events.Command

func commandSnapshot(sessionID string, task process.Task) events.Command {
	return events.Command{
		SessionID: sessionID, OriginID: task.OriginID, Revision: task.Revision,
		ID: task.ID, Command: task.Command, ShellID: task.ShellID, Status: task.Status,
		ExitCode: task.ExitCode, StartedAt: task.StartedAt, FinishedAt: task.FinishedAt,
		Output: task.Output,
	}
}

// BackgroundTasks 只返回本会话启动的后台任务。
func (s *Service) BackgroundTasks(ctx context.Context, sessionID string) ([]BackgroundTaskView, error) {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	tasks := s.processManagerFor(sessionID).List()
	out := make([]BackgroundTaskView, 0, len(tasks))
	for _, task := range tasks {
		out = append(out, commandSnapshot(sessionID, task))
	}
	return out, nil
}

// StopBackgroundTask 终止一条后台命令。
func (s *Service) StopBackgroundTask(ctx context.Context, sessionID, taskID string) error {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	accepted, err := s.processManagerFor(sessionID).StopByUser(strings.TrimSpace(taskID))
	if errors.Is(err, process.ErrNotFound) {
		return errors.New("当前会话中找不到这条后台命令，请刷新任务列表")
	}
	if err != nil {
		return fmt.Errorf("无法终止后台命令：%w", err)
	}
	if !accepted {
		return errors.New("这条后台命令已结束或正在停止，请刷新任务列表")
	}
	return nil
}

// BranchSession 从 sourceID 中序号不超过 untilSeq 的历史分支出一个新会话。
//
// untilSeq 为 0 表示取整个会话；分支必须至少含一条用户消息，
// 否则新会话没有可继续的上下文，属于调用方错误。
func (s *Service) BranchSession(ctx context.Context, sourceID string, untilSeq int64) (store.Session, error) {
	source, err := s.store.GetSession(ctx, sourceID)
	if err != nil {
		return store.Session{}, err
	}
	if untilSeq <= 0 {
		history, err := s.store.ListMessages(ctx, sourceID)
		if err != nil {
			return store.Session{}, err
		}
		if len(history) == 0 {
			return store.Session{}, errors.New("这个会话还没有任何消息，无法分支")
		}
		untilSeq = history[len(history)-1].Seq
	}

	title := branchTitle(source.Title)
	return s.store.BranchSession(ctx, sourceID, uuid.NewString(), title, untilSeq)
}

// branchTitle 给分支会话一个可辨认的标题。
func branchTitle(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		title = DefaultTitle
	}
	title = strings.TrimSuffix(title, "…")
	const suffix = " · 分支"
	runes := []rune(title)
	// 标题上限 24 字符（与 deriveTitle 一致），扣掉后缀保证不超长。
	limit := 24 - len([]rune(suffix))
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes) + suffix
}

// exportMarkdown 把全会话导出为 Markdown 文本（含工具调用摘要）。
//
// 只导出可读的内容：工具参数与结果按代码块包裹，思考过程不导出。
func (s *Service) exportMarkdown(ctx context.Context, sessionID string) (title, markdown string, err error) {
	session, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return "", "", err
	}
	messages, err := s.store.ListMessages(ctx, sessionID)
	if err != nil {
		return "", "", err
	}

	var out strings.Builder
	title = session.Title
	heading := title
	if strings.TrimSpace(heading) == "" {
		heading = "未命名"
	}
	fmt.Fprintf(&out, "# %s\n\n", heading)
	if session.CreatedAt > 0 {
		fmt.Fprintf(&out, "> 创建于 %s\n\n", time.UnixMilli(session.CreatedAt).Format("2006-01-02 15:04"))
	}
	headerLength := out.Len()

	for _, msg := range messages {
		switch schema.RoleType(msg.Role) {
		case schema.User, store.RoleSteer:
			fmt.Fprintf(&out, "## 用户\n\n%s\n\n", strings.TrimSpace(msg.Content))
		case store.RoleTask, store.RoleTaskResult:
			if msg.Task != nil {
				fmt.Fprintf(&out, "## 后台任务通知 · %s (%s)\n\n```\n%s\n```\n\n", msg.Task.Name, msg.Task.Status, msg.Content)
			}
		case schema.Assistant:
			for _, call := range msg.ToolCalls {
				fmt.Fprintf(&out, "### 工具调用 `%s`\n\n```json\n%s\n```\n\n", call.Name, prettyJSON(call.Arguments))
			}
			if content := strings.TrimSpace(msg.Content); content != "" {
				fmt.Fprintf(&out, "## 助手\n\n%s\n\n", content)
			}
		case schema.Tool:
			fmt.Fprintf(&out, "### 工具结果 `%s`\n\n```\n%s\n```\n\n", msg.ToolName, strings.TrimSpace(msg.Content))
		}
	}
	if out.Len() == headerLength {
		return "", "", errors.New("当前会话还没有可导出的内容")
	}
	return title, out.String(), nil
}

// prettyJSON 尝试缩进 JSON 参数，失败时原样返回。
func prettyJSON(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(raw), "", "  "); err != nil {
		return raw
	}
	return buf.String()
}

// ReasoningLevels 返回可用的推理级别。
func (s *Service) ReasoningLevels() []string {
	return config.ReasoningLevels()
}

// ReasoningLevelsFor 返回某个供应商可用的推理级别。
func (s *Service) ReasoningLevelsFor(ctx context.Context, providerID string) ([]string, error) {
	protocol, err := s.providerProtocol(ctx, providerID)
	if err != nil {
		return nil, err
	}
	return config.ReasoningLevelsFor(protocol), nil
}

func (s *Service) providerProtocol(ctx context.Context, providerID string) (string, error) {
	if strings.TrimSpace(providerID) == "" {
		return config.ProtocolOpenAIChat, nil
	}
	p, err := s.store.GetProvider(ctx, providerID)
	if err != nil {
		return "", err
	}
	return config.Protocol(p.Protocol), nil
}

// CompactResult 是一次手动压缩的结果。
type CompactResult struct {
	Native bool `json:"native,omitempty"`
	// SummarizedUntil 是压缩后的摘要边界，此前的消息不再回放原文。
	SummarizedUntil int64 `json:"summarizedUntil"`
	// SummaryRunes 是摘要的字符数，供界面提示工作量。
	SummaryRunes int `json:"summaryRunes"`
}

// Compact 手动压缩会话历史。
//
// 与自动压缩共用同一套摘要模型与提示词，区别只在于触发时机：
// 用户明确要求时立即执行，不等 token 阀值。
// 顺序仍是「先落库、后替换内存历史」：摘要未落库就丢原文，
// 一旦写库失败会永久丢失上下文。
func (s *Service) Compact(ctx context.Context, sessionID string) (CompactResult, error) {
	session, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return CompactResult{}, err
	}

	// 压缩会重写历史，不能在模型正在写同一条会话时并发进行。
	// 压缩期间发来的消息会入队等待；收尾必须走 finishRun 才能把队列排空。
	runCtx, err := s.claimRunWithOptions(ctx, sessionID, nil, &events.Compacting{
		SessionID: sessionID, Manual: true, Sync: session.CompactionSync, StartedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		return CompactResult{}, err
	}
	defer func() {
		s.takeStopped(sessionID)
		if runCtx.Err() != nil {
			s.clearRetries(sessionID)
		}
		s.finishCompaction(sessionID)
		s.finishRun(sessionID, context.WithoutCancel(ctx))
	}()

	if asks, err := s.store.SessionAsks(runCtx, sessionID); err != nil {
		return CompactResult{}, fmt.Errorf("读取待回答问题失败：%w", err)
	} else if len(asks) > 0 {
		return CompactResult{}, errors.New("请先回答或取消待回答问题，再压缩会话")
	}
	s.clearRetries(sessionID)
	// 手动压缩没有 agent:user，切走后侧栏靠这份快照感知开始；结束由 finishRun 交接。
	s.emitQueue(sessionID, false)
	p, err := s.store.GetProvider(runCtx, session.ProviderID)
	if err != nil {
		return CompactResult{}, err
	}
	if p.Protocol == config.ProtocolCodexCLI {
		return s.compactCodex(runCtx, session)
	}

	before, err := s.store.LoadSummary(runCtx, sessionID)
	if err != nil {
		return CompactResult{}, err
	}
	result, err := s.compactHistory(runCtx, session, session.Reasoning, true, &turnUsage{})
	if err == nil {
		s.emitSummaryIfChanged(context.WithoutCancel(runCtx), sessionID, before)
	}
	if hint := modelErrorHint(err); hint != "" {
		return CompactResult{}, errors.New(hint)
	}
	return result, err
}

// 手动和回合末压缩复用执行槽，只压缩当前模型可见的历史，并固定本次输入的末行。
func (s *Service) compactHistory(runCtx context.Context, session store.Session, reasoning string, manual bool, usage *turnUsage) (result CompactResult, err error) {
	sessionID := session.ID
	var trace requestTrace
	trace.Entry = reqlog.Entry{Kind: reqlog.KindSummarize, SessionID: sessionID, Phase: "before", Detail: "auto:turn-end",
		Estimated: int(usage.context), Threshold: int(usage.threshold)}
	if manual {
		trace.Detail = "manual"
	}
	s.recorder.Write(trace.Entry)
	defer func() { s.logSummaryResult(trace, err) }()
	history, through, err := s.historySnapshot(runCtx, sessionID)
	if err != nil {
		return CompactResult{}, err
	}
	if len(history) == 0 {
		return CompactResult{}, errors.New("这个会话还没有可压缩的历史消息")
	}

	settings, err := s.store.LoadSettings(runCtx)
	if err != nil {
		return CompactResult{}, err
	}

	// 摘要可能引用完整 transcript 回读，先把它落成最新快照。
	if err := s.WriteTranscript(runCtx, sessionID); err != nil {
		return CompactResult{}, err
	}

	summary, err := agent.Compact(runCtx, agent.Options{
		SummaryModel:   s.summaryModel(session, reasoning, settings, manual, &trace),
		TranscriptPath: s.transcriptPath(sessionID),
	}, history)
	if err != nil {
		return CompactResult{}, err
	}

	until, err := s.store.MarkSummarySnapshot(runCtx, sessionID, summary, through)
	if err != nil {
		return CompactResult{}, fmt.Errorf("压缩摘要写库失败，历史未变动：%w", err)
	}
	// 不能将未完成的尾部同时留在原文和新摘要里。
	if until == 0 {
		return CompactResult{}, errors.New("还没有完整的一轮对话可以压缩，等这一轮回答完再试")
	}
	s.logContextRange(sessionID, "commit", trace.Detail, store.SessionSummary{Summary: summary, SummarizedUntil: until})

	// 完整回合压缩后只剩摘要，旧回复的用量锚点不再有效。
	usage.context = int64(agent.EstimateMessageTokens(schema.SystemMessage(summary)))
	s.responseSockets.Drop(sessionID)
	s.promptSnapshots.drop(sessionID)
	s.saveBreakdown(runCtx, sessionID, store.ContextBreakdown{System: int(usage.context), SnapshotUsed: usage.context, Source: "summary"})
	s.publishUsage(context.WithoutCancel(runCtx), sessionID, *usage)

	return CompactResult{
		SummarizedUntil: until,
		SummaryRunes:    len([]rune(summary)),
	}, nil
}

// resetContextUsage 把上下文占用水位归零并推一条用量事件。
func (s *Service) resetContextUsage(ctx context.Context, sessionID string) {
	s.publishUsage(ctx, sessionID, turnUsage{})
}

// publishUsage 只在请求边界写入水位；流式临时值不写库，也不计入累计用量。
func (s *Service) publishUsage(ctx context.Context, sessionID string, usage turnUsage) {
	if usage.native == nil {
		if err := s.store.SetSessionContextUsed(ctx, sessionID, int(usage.context)); err != nil {
			s.emitError(sessionID, err)
			return
		}
	}
	totals, err := s.store.UsageTotals(ctx, sessionID)
	if err != nil {
		s.emitError(sessionID, err)
		return
	}
	var window, reasoning int64
	if usage.native != nil {
		window = usage.native.binding.Window
		reasoning = usage.native.binding.Reasoning
	}
	s.emitter.Emit(events.NameAgentUsage, events.Usage{
		TotalCachedTokens: totals.CachedTokens, ModelContextWindow: window, ReasoningTokens: reasoning,
		SessionID:                sessionID,
		PromptTokens:             usage.prompt,
		CompletionTokens:         usage.completion,
		TotalPromptTokens:        totals.PromptTokens,
		TotalCompletionTokens:    totals.CompletionTokens,
		TotalCacheWriteTokens:    totals.CacheWriteTokens,
		TotalWebSearchRequests:   totals.WebSearchRequests,
		TotalWebFetchRequests:    totals.WebFetchRequests,
		TotalImageSearchRequests: totals.ImageSearchRequests,
		ContextUsed:              usage.context,
	})
}

// Settings 返回全局偏好。
func (s *Service) Settings(ctx context.Context) (store.Settings, error) {
	return s.store.LoadSettings(ctx)
}

// SaveSettings 校验并保存全局偏好。
//
// 工作目录会影响文件与命令工具的边界，因此必须是非空的绝对路径且真实存在。
func (s *Service) SaveSettings(ctx context.Context, in store.Settings) error {
	if !config.IsValidApprovalMode(in.DefaultApproval) {
		return fmt.Errorf("默认审批档位%s不可用，请重新选择", quoteValue(in.DefaultApproval))
	}
	if in.ContextTokens < 0 || in.ContextTokens > maxContextTokens {
		return fmt.Errorf("压缩阀值必须在 0 到 %d 之间，当前 %d", maxContextTokens, in.ContextTokens)
	}
	if in.WorkDir != "" {
		abs, err := filepath.Abs(in.WorkDir)
		if err != nil {
			return fmt.Errorf("无法解析目录%s：%w", quoteValue(in.WorkDir), err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return fmt.Errorf("目录%s不存在或无法访问：%w", quoteValue(abs), err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s 不是目录，请选一个文件夹", quoteValue(abs))
		}
		in.WorkDir = abs
	}
	if in.MaxIterations < 1 || in.MaxIterations > config.MaxIterationsLimit {
		return fmt.Errorf("最大迭代次数必须在 1 到 %d 之间", config.MaxIterationsLimit)
	}
	if in.RetryMax < 0 {
		return fmt.Errorf("重试次数不能小于 0，当前 %d", in.RetryMax)
	}
	if in.RetryDelayMs < 0 || in.RetryDelayMs > store.MaxRetryDelayMs {
		return fmt.Errorf("重试间隔必须在 0 到 %d 毫秒之间，当前 %d", store.MaxRetryDelayMs, in.RetryDelayMs)
	}
	// shell 白名单在写入处校验：ID 会落库，允许任意字符串等于允许拼错后静默回落。
	in.CommandShell = strings.TrimSpace(in.CommandShell)
	if in.CommandShell != "" && !shell.KnownID(in.CommandShell) {
		return fmt.Errorf("命令 shell%s不可用，请重新选择", quoteValue(in.CommandShell))
	}
	if err := s.store.SaveSettings(ctx, in); err != nil {
		return err
	}
	return nil
}

// Attachment 是一次发送要携带的附件。
//
// 只用作「送到磁盘的载体」：Base64Data 落盘后立即丢弃，
// 数据库与消息正文里只有文件名、MIME、体积与路径。
type Attachment struct {
	Name       string `json:"name"`
	MimeType   string `json:"mimeType"`
	Base64Data string `json:"base64Data"`
}

// Send 发起一轮对话。方法在后台执行，事件通过 Emitter 推送。
//
// 供应商与模型取自会话设置；reasoning 非空时覆盖会话级设置。
// 附件只发送清单，音频由模型按需读取。Codex 视频在入队前拒绝。
func (s *Service) Send(ctx context.Context, sessionID, content, reasoning string, files []Attachment) error {
	return s.send(ctx, sessionID, content, reasoning, "", files, false, TurnOptions{})
}

// SendQueued 发送一条消息：会话忙时进入排队，或作为「引导」插队。
//
// 引导在当前批次工具全部交回结果后追加，不取消工具或回合。
func (s *Service) SendQueued(ctx context.Context, sessionID, content, reasoning string, files []Attachment, steer bool) error {
	return s.send(ctx, sessionID, content, reasoning, "", files, steer, TurnOptions{})
}

// SendTracked 与 SendQueued 语义相同，额外带上前端生成的本地占位 id。
//
// 占位 id 会随 agent:user 回执原样返回，因此无论引导插队如何改变落库顺序，
// 前端都能把真实 id/seq 贴回正确的气泡。
func (s *Service) SendTracked(ctx context.Context, sessionID, content, reasoning, localID string,
	files []Attachment, steer bool) error {
	return s.send(ctx, sessionID, content, reasoning, localID, files, steer, TurnOptions{})
}

// TurnOptions 在入队时固定，摘要、子代理和下一轮不继承本轮的联网授权。
type TurnOptions struct {
	ExpectedUserID string             `json:"expectedUserId,omitempty"` // 重做前核对界面看到的末轮。
	WebSearch      bool               `json:"webSearch"`
	NativeTools    config.NativeTools `json:"nativeTools,omitempty"`
	Steer          bool               `json:"steer,omitempty"`      // 只在提交时使用，不传给后续回合。
	SteerRunID     uint64             `json:"steerRunId,omitempty"` // 只向发起引导时的执行追加，避免交接后误投。
}

// 显式数组（包括 []）优先于旧开关，避免兼容字段额外扩大授权。
func (o *TurnOptions) UnmarshalJSON(data []byte) error {
	type fields TurnOptions
	var wire struct {
		fields
		NativeTools json.RawMessage `json:"nativeTools"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.NativeTools != nil {
		if err := json.Unmarshal(wire.NativeTools, &wire.fields.NativeTools); err != nil {
			return err
		}
		wire.WebSearch = false
	}
	*o = TurnOptions(wire.fields)
	return nil
}

func (o TurnOptions) tools() config.NativeTools {
	if o.NativeTools == 0 && o.WebSearch {
		return config.NativeSearch
	}
	return o.NativeTools
}

func (s *Service) SendWithOptions(ctx context.Context, sessionID, content, reasoning, localID string, files []Attachment, opts TurnOptions) error {
	steer := opts.Steer
	opts.Steer = false
	return s.send(ctx, sessionID, content, reasoning, localID, files, steer, opts)
}

func (s *Service) send(ctx context.Context, sessionID, content, reasoning, localID string, files []Attachment, steer bool, opts TurnOptions) error {
	return s.sendTracked(ctx, sessionID, content, reasoning, localID, files, steer, opts, nil)
}
func (s *Service) sendTracked(ctx context.Context, sessionID, content, reasoning, localID string, files []Attachment, steer bool, opts TurnOptions, receipt *controlDelivery) error {
	content = strings.TrimSpace(content)
	if content == "" && len(files) == 0 {
		return errors.New("消息内容不能为空")
	}

	if steer && opts.SteerRunID == 0 {
		opts.SteerRunID = s.steeringRunID(sessionID)
	}
	session, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	metadata, err := inspectAttachments(files)
	if err != nil {
		return err
	}
	message := QueuedMessage{
		delivery:  receipt,
		Options:   opts,
		Content:   content,
		Reasoning: strings.TrimSpace(reasoning),
		Files:     files,
		metadata:  metadata,
		LocalID:   localID,
		Steer:     steer,
		CreatedAt: time.Now(),
	}
	if receipt != nil {
		message.scheduleID = receipt.scheduleID
	}

	// 引导沿用正在执行的模型，不检查下一轮的默认档位或工具授权。
	// 可能独立开一轮时，先按实际生效的配置校验，失败不能入队。
	var selected *turnModel
	if opts.SteerRunID != 0 {
		err = s.verifySelection(ctx, session.ProviderID, session.ModelID, message.Reasoning)
	} else {
		selected, err = s.resolveTurnModel(ctx, session, message.Reasoning, message.Options.tools())
	}
	if err != nil {
		return err
	}
	if selected != nil {
		if err := selected.codexMedia().validate(metadata); err != nil {
			return err
		}
	}
	runCtx, err := s.enqueueOrClaim(ctx, sessionID, message)
	if err != nil {
		return err
	}
	if runCtx == nil {
		return nil
	}

	// 会话空闲：同步完成「校验后的准备工作」，错误才能返回给调用方。
	if err := s.persistAndStart(ctx, runCtx, session, message, selected); err != nil {
		// 准备期间也可能收到新消息或引导，失败时继续处理队列。
		s.finishRun(sessionID, context.WithoutCancel(ctx))
		return err
	}
	return nil
}

// QueuedMessage 是一条已通过校验、等待执行的消息。
type QueuedMessage struct {
	scheduleID  string           // 不认领草稿，未消费时不能交给下一执行轮。
	delivery    *controlDelivery // 仅同步提交时回填；不得交给后续执行轮。
	continueSeq int64
	// Codex 已尝试接收的通知：除非明确拒收，后续交接只能补记到原轮，不能重新发送。
	codexTaskSeq int64
	// task 是由后端提交的不可编辑通知，不占用用户草稿 ID。
	task        *events.TaskNotice
	originID    string
	taskVersion uint64
	Options     TurnOptions
	Content     string
	Reasoning   string // 只保存显式覆盖；跟随默认时按实际开跑的会话和模型解析。
	Files       []Attachment
	metadata    []store.Attachment // 已校验的文件类型、大小，供等待项转为引导时检查
	// LocalID 是前端为这条消息生成的占位 id，落库后原样回传。
	// 引导插队会改变落库顺序，因此配对不能只依赖到达顺序。
	// 同时它也是队列里这条消息的唯一身份（尚未落库，没有真实 id）。
	LocalID string
	// 引导位于队头，按接受顺序交给当前回合。
	Steer bool
	// CreatedAt 记录原始入队时间；实际顺序以队列切片为准。
	CreatedAt time.Time
}

// 自动追加和后台通知不属于用户可见、可重排的等待项。
func (m QueuedMessage) userQueueItem() bool {
	return m.task == nil && m.scheduleID == ""
}

// enqueueOrClaim 在同一个临界区决定入队或登记新回合。入队时返回 nil。
func (s *Service) enqueueOrClaim(ctx context.Context, sessionID string, message QueuedMessage) (context.Context, error) {
	s.mu.Lock()
	run, busy := s.sessions[sessionID]
	if s.closed.Load() || (run != nil && run.deleting && message.task == nil) {
		s.mu.Unlock()
		return nil, errors.New("会话正在删除或服务已关闭")
	}
	// 数据库来源检查和入队之间也可能完成一次重做。与队列清理共用锁，避免旧回调重新入队。
	if message.task != nil && message.taskVersion != s.taskVersions[sessionID][message.originID] {
		s.mu.Unlock()
		return nil, nil
	}
	if _, held := s.held[sessionID]; held {
		if message.task == nil {
			s.mu.Unlock()
			return nil, errors.New("该会话已整体停止，请先恢复会话")
		}
		s.queue[sessionID] = append(s.queue[sessionID], message)
		s.queueRevision++
		s.mu.Unlock()
		s.emitQueue(sessionID, false)
		return nil, nil
	}
	receipt := message.delivery
	message.delivery = nil
	if receipt != nil {
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return nil, err
		}
		// 主控工具调用结束不会连带取消已发起的目标会话。
		ctx = context.WithoutCancel(ctx)
		if message.Steer && busy && run.target.RunID == 0 {
			s.mu.Unlock()
			return nil, errors.New("当前正在执行非对话操作，请使用排队")
		}
	}
	if message.Options.SteerRunID != 0 {
		if !message.Steer || run == nil || run.target.RunID != message.Options.SteerRunID {
			s.mu.Unlock()
			return nil, errSteeringTurnChanged
		}
		message.Options.SteerRunID = 0
	}
	if !busy && (len(s.queue[sessionID]) == 0 || message.scheduleID != "") {
		runCtx := s.claimRunLocked(ctx, sessionID, &message.Options, nil)
		if receipt != nil {
			receipt.Delivery = "started"
			receipt.RunID = s.sessions[sessionID].target.RunID
		}
		s.mu.Unlock()
		return runCtx, nil
	}
	if !busy && receipt != nil {
		message.Steer = false
	}
	if !busy {
		// 只有上一次任务交接失败才会留下空闲队列。下一次真实输入唤醒原队头，
		// 不让新通知或用户草稿越过它，也不靠定时器重试。
		s.claimRunLocked(ctx, sessionID, nil, nil)
		s.sessions[sessionID].continueSeq = s.queue[sessionID][0].continueSeq
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now()
	}
	if message.Steer {
		if err := s.queueSteeringLocked(sessionID, message, -1); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	} else {
		s.queue[sessionID] = append(s.queue[sessionID], message)
		if message.task != nil && len(s.queue[sessionID]) == 1 {
			s.wakeInputLocked(sessionID)
		}
	}
	if receipt != nil {
		receipt.Delivery = "queued"
		if message.Steer {
			receipt.Delivery = "appended"
			receipt.RunID = run.target.RunID
		}
	}
	s.queueRevision++
	s.mu.Unlock()
	// 先解锁再发事件：事件同步走到底层，持锁期间发会让回调里再查状态时死锁。
	s.emitQueue(sessionID, message.Steer)
	if !busy {
		s.finishRun(sessionID, context.WithoutCancel(ctx))
	}
	return nil, nil
}

// emitQueue 推送队列快照。
//
// 队列完全在内存里，切走再切回就看不到；因此每次变化都推全量快照，
// 界面不需要自己猜“还剩几条”。steer 只用于让界面区分本次变化的语义。
func (s *Service) emitQueue(sessionID string, steer bool) {
	s.mu.Lock()
	event := s.queueSnapshotLocked(sessionID)
	s.mu.Unlock()
	event.Steer = steer
	s.emitter.Emit(events.NameAgentQueued, event)
}

func (s *Service) queueSnapshotLocked(sessionID string) events.Queued {
	items, tasks := s.queuedMessagesLocked(sessionID)
	run := s.sessions[sessionID]
	var seq int64
	var target *events.SteeringTarget
	if run != nil && !run.ended {
		seq = run.activeUserSeq
		if run.target.RunID != 0 && !run.stopped && !run.sealed && !run.finalizing {
			target = new(run.target)
		}
	}
	return events.Queued{SessionID: sessionID, ActiveUserSeq: seq, SteeringTarget: target, Items: items, Tasks: tasks, Pending: len(items),
		Persistent: s.clockSnapshotLocked(sessionID),
		Running:    run != nil && (!run.ended || run.canHandOff(s.queue[sessionID])), QueueRevision: s.queueRevision}
}

// RunSnapshot 避免跨交接点分两次读出上一轮的队列和下一轮的运行状态。
func (s *Service) RunSnapshot(sessionID string) (events.Queued, *events.Compacting, []events.Retry, []events.Search) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, progress := s.runProgressLocked(sessionID)
	var searches []events.Search
	snapshot := s.queueSnapshotLocked(sessionID)
	if run := s.sessions[sessionID]; run != nil && !run.ended {
		searches = run.searches.snapshot()
		snapshot.Preview = run.preview.snapshot(sessionID, run.activeUserSeq)
		snapshot.CodexTools = slices.Clone(run.codexTools)
	}
	return snapshot, progress, append([]events.Retry(nil), s.retries[sessionID]...), searches
}

// queueAttachments 把附件转成队列快照用的元数据。
//
// **刻意不携带 DataURL**：队列每次变化都要推全量快照，
// 而一张 8MB 的图 base64 后近 11MB，几轮下来会把桥樁压垮。
// 列表只需要“带了几个附件、分别是什么”，真要编辑回显时走 QueuedDetail。
func queueAttachments(files []Attachment) []events.QueuedAttachment {
	if len(files) == 0 {
		return nil
	}
	out := make([]events.QueuedAttachment, 0, len(files))
	for _, file := range files {
		out = append(out, events.QueuedAttachment{
			Name:     file.Name,
			MimeType: file.MimeType,
			Bytes:    base64ApproxBytes(file.Base64Data),
		})
	}
	return out
}

// base64ApproxBytes 用 base64 字符串长度反推原始字节数。
//
// 只用于界面展示大小，不用于任何校验：
// 四字节编码成四字符，去掉可能的 data URL 前缀与 padding 后乘 3/4。
func base64ApproxBytes(data string) int {
	if data == "" {
		return 0
	}
	payload := data
	if index := strings.Index(payload, ","); index >= 0 {
		payload = payload[index+1:]
	}
	payload = strings.TrimRight(payload, "=")
	if payload == "" {
		return 0
	}
	return len(payload) * 3 / 4
}

// maxQueuedContentRunes 是队列项在界面上展示的正文长度上限。
//
// 队列列表只用于辨认“排队的是哪一条”，完整正文会在发送后落到气泡里；
// 不截断会让一条长消息把整个列表撑满。
const maxQueuedContentRunes = 120

// summarizeQueuedContent 把正文压成单行短文本。
func summarizeQueuedContent(content string) string {
	flat := strings.Join(strings.Fields(content), " ")
	runes := []rune(flat)
	if len(runes) <= maxQueuedContentRunes {
		return flat
	}
	return string(runes[:maxQueuedContentRunes]) + "…"
}

// persistAndStart 落库用户消息、准备历史并启动后台回合。
func (s *Service) persistAndStart(ctx, runCtx context.Context, session store.Session, message QueuedMessage, selected *turnModel) (err error) {
	sessionID := session.ID
	if selected == nil {
		// 队列不持有凭据。排队期间会话、模型默认值或预设可能已变，保存附件前重新校验。
		selected, err = s.resolveTurnModel(ctx, session, message.Reasoning, message.Options.tools())
		if err != nil {
			return err
		}
	}
	policy := selected.codexMedia()
	s.setTurnMedia(sessionID, policy)
	if err := policy.validate(message.metadata); err != nil {
		return err
	}
	batch := outgoingAttachments{service: s, sessionID: sessionID}
	persisted := false
	defer func() {
		if !persisted {
			err = errors.Join(err, batch.remove())
		}
	}()
	saved, err := batch.save(ctx, message.Files)
	if err != nil {
		return err
	}
	history, err := s.loadHistory(ctx, sessionID)
	if err != nil {
		return err
	}
	stored, err := s.store.AppendAfterTurn(ctx, store.Message{
		ID:                 uuid.NewString(),
		ScheduleDeliveryID: message.scheduleID,
		SessionID:          sessionID,
		Role:               string(schema.User),
		Content:            message.Content,
		Attachments:        saved,
	}, message.continueSeq)
	if err != nil {
		return err
	}
	persisted = true
	if message.delivery != nil {
		message.delivery.persisted = true
	}
	// 回传落库后的真实 id/seq：前端发出时只有本地占位项，
	// 没有这个回执就无法把气泡对齐到数据库里的那条消息。
	// LocalID 原样回传前端占位 id：引导插队会改变落库顺序，
	// 只靠到达顺序配对会把真实 id 配给错的用户气泡。
	receipt := events.User{
		ContinuedSeq:    message.continueSeq,
		Content:         stored.Content,
		ScheduleSources: stored.ScheduleSources,
		SessionID:       sessionID,
		MessageID:       stored.ID,
		Seq:             stored.Seq,
		LocalID:         message.LocalID,
	}
	for _, file := range stored.Attachments {
		receipt.Attachments = append(receipt.Attachments, events.UserAttachment(file))
	}
	s.setActiveInput(stored)
	s.emitter.Emit(events.NameAgentUser, receipt)
	s.emitQueue(sessionID, false)
	userMessage, err := s.toSchemaMessage(stored)
	if err != nil {
		return err
	}
	history = append(history, userMessage)

	// 首个用户消息是天然的会话标题：标题仍为默认值时自动改名，
	// 之后不再覆盖，避免用户手动改名被覆盖。
	title, err := s.autoTitle(ctx, session, message.Content)
	if err != nil {
		return err
	}

	s.launch(runCtx, session, selected.creds.Reasoning, title, history, stored, message.Options, selected)
	return nil
}

func (s *Service) setActiveInput(input store.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.sessions[input.SessionID]; run != nil {
		run.activeUserSeq = input.Seq
		if s.timeline != nil {
			s.timeline.heads.Store(input.SessionID, input.Seq)
		}
		s.queueRevision++
	}
}

// launch 在已登记的前提下启动后台回合，并在结束后拉起排队。
//
// 登记（claimRun）与启动分开：准备工作可能失败，失败时必须能回退登记，
// 否则会话会永久卡在「执行中」而没有任何人在跑。
func (s *Service) launch(runCtx context.Context, session store.Session, reasoning, title string, history []*schema.Message, input store.Message, opts TurnOptions, prepared *turnModel) {
	s.clearRetries(session.ID)
	go func() {
		s.run(runCtx, session, reasoning, title, history, input, opts, prepared)
		s.finishRun(session.ID, context.WithoutCancel(runCtx))
	}()
}

// claimRun 登记一轮即将开始的执行，返回可取消的上下文。
//
// 所有入口（发送、重新生成、压缩）都必须先过这一关：同一会话任何时候只有一轮在跑，
// 否则历史会互相覆写。
func (s *Service) claimRun(ctx context.Context, sessionID string) (context.Context, error) {
	return s.claimRunWithOptions(ctx, sessionID, nil, nil)
}

func (s *Service) claimRunWithOptions(ctx context.Context, sessionID string, opts *TurnOptions, progress *events.Compacting) (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() {
		return nil, errors.New("服务已关闭")
	}
	if _, held := s.held[sessionID]; held {
		return nil, errors.New("该会话已整体停止，请先恢复会话")
	}
	if _, busy := s.sessions[sessionID]; busy {
		return nil, errors.New("这个会话上一轮还没结束，请等它完成或先停止")
	}
	return s.claimRunLocked(ctx, sessionID, opts, progress), nil
}

// 调用方已持有 s.mu 并确认执行槽可用。
func (s *Service) claimRunLocked(ctx context.Context, sessionID string, opts *TurnOptions, progress *events.Compacting) context.Context {
	runCtx, cancel := context.WithCancel(ctx)
	s.queueRevision++
	delete(s.clocks, sessionID)
	run := &runningSession{cancel: cancel, done: make(chan struct{}), cancels: agent.NewToolCancels(), compacting: progress, activeTools: map[string]events.Tool{}}
	if opts != nil {
		run.target = events.SteeringTarget{RunID: s.queueRevision, WebSearch: opts.tools()&config.NativeSearch != 0, NativeTools: opts.tools()}
	}
	s.sessions[sessionID] = run
	return runCtx
}

// finishRun 在一轮结束后清理登记，并拉起排队的下一条。
//
// 这是「回合收尾」的唯一入口：任何占用了回合锁的操作（发送、重新生成、手动压缩）
// 结束时都必须走这里，否则排队中的消息会永久滞留——
// 压缩期间发的消息就是这样丢的（之前压缩收尾调了 releaseRun，只删登记、不取队头）。
func (s *Service) finishRun(sessionID string, base context.Context) {
	for {
		// 释放上一轮、取队头和登记下一轮必须原子交接。发快照时可重入发送，
		// 不能让它抢占刚取出的队头，也不能让引导取消到别的回合。
		s.mu.Lock()
		previous := s.sessions[sessionID]
		rejected := s.detachScheduledLocked(sessionID)
		if s.timeline != nil {
			s.timeline.heads.Delete(sessionID)
		}
		s.queueRevision++
		delete(s.sessions, sessionID)
		var next QueuedMessage
		var runCtx context.Context
		if queue := s.queue[sessionID]; s.closed.Load() || len(queue) == 0 {
			delete(s.queue, sessionID)
		} else if _, held := s.held[sessionID]; !held && previous.canHandOff(queue) {
			next = queue[0]
			if previous != nil {
				next.continueSeq = previous.continueSeq
			}
			// 手动压缩期间没有可引导的回合。首条引导接手时，不能把工具授权
			// 不同的消息一同注入；从首个不匹配项起保留原序，逐条普通排队。
			for i := 1; i < len(queue) && queue[i].Steer; i++ {
				queue[i].Steer = queue[i-1].Steer && queue[i].Options.tools() == next.Options.tools()
			}
			queue[0] = QueuedMessage{}
			s.queue[sessionID] = queue[1:]
			runCtx = s.claimRunLocked(base, sessionID, &next.Options, nil)
			s.sessions[sessionID].continueSeq = next.continueSeq
		}
		s.mu.Unlock()
		s.rejectScheduled(rejected, "当前轮已结束，未能追加")
		if previous != nil {
			previous.cancel()
			if previous.done != nil {
				close(previous.done)
			}
		}
		// 通知落库、发出回执后再移除「等待处理」，避免读取长历史时卡片消失。
		if next.task == nil {
			s.emitQueue(sessionID, false)
		}
		if runCtx == nil {
			return
		}

		if next.task != nil {
			if s.startTaskTurn(base, runCtx, sessionID, next) {
				return
			}
			continue
		}
		session, err := s.store.GetSession(base, sessionID)
		if err == nil {
			err = s.persistAndStart(base, runCtx, session, next, nil)
		}
		if err == nil {
			return
		}
		s.emitter.Emit(events.NameAgentError, events.Error{SessionID: sessionID, LocalID: next.LocalID, Message: "排队中的消息无法发送：" + err.Error()})
	}
}

func (run *runningSession) canHandOff(queue []QueuedMessage) bool {
	if len(queue) == 0 {
		return false
	}
	if run == nil || run.deferredTask == nil || queue[0].task != run.deferredTask {
		return true
	}
	// 原轮只需补记本地结果时，不阻塞已经排好的后续输入。补记本身失败
	// 时执行槽还没有轮首，不能在 finishRun 中循环重试。
	return run.activeUserSeq != 0 && queue[0].codexTaskSeq == run.activeUserSeq && queue[len(queue)-1].codexTaskSeq == 0
}

// SteerQueued 将指定的等待项转为本轮引导，工具和审批继续执行。
// 找不到对应消息时返回错误，不静默当成成功。
func (s *Service) SteerQueued(ctx context.Context, sessionID, localID string) error {
	return s.SteerQueuedWithOptions(ctx, sessionID, localID, events.SteeringTarget{})
}

// SteerQueuedWithOptions 只核对目标执行，搜索设置由该执行决定，不从客户端接收变更。
func (s *Service) SteerQueuedWithOptions(ctx context.Context, sessionID, localID string, target events.SteeringTarget) error {
	localID = strings.TrimSpace(localID)
	if localID == "" {
		return errors.New("这条排队消息缺少标识，无法引导")
	}
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}

	s.mu.Lock()
	queue := s.queue[sessionID]
	index := -1
	for i, message := range queue {
		if message.LocalID == localID {
			index = i
			break
		}
	}
	if index < 0 {
		s.mu.Unlock()
		// 已经开跑了或者根本不存在：两种情况都不该当成引导成功。
		return errors.New("这条消息已经不在队列里（可能已开始执行）")
	}
	if target.RunID != 0 {
		run := s.sessions[sessionID]
		if run == nil || run.target.RunID != target.RunID {
			s.mu.Unlock()
			return errSteeringTurnChanged
		}
	}
	if err := s.queueSteeringLocked(sessionID, queue[index], index); err != nil {
		s.mu.Unlock()
		return err
	}
	s.queueRevision++
	s.mu.Unlock()
	s.emitQueue(sessionID, true)
	return nil
}

// MoveQueued 只交换相邻的等待项，绝不打断当前回合。客户端用 localID 而非可能过期的下标定位。
func (s *Service) MoveQueued(ctx context.Context, sessionID, localID string, direction int) error {
	localID = strings.TrimSpace(localID)
	if localID == "" {
		return errors.New("这条排队消息缺少标识，无法移动")
	}
	if direction != -1 && direction != 1 {
		return errors.New("只能向上或向下移动一位")
	}
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	s.mu.Lock()
	queue := s.queue[sessionID]
	for i := range queue {
		if queue[i].LocalID != localID {
			continue
		}
		to := i + direction
		// 按队列编辑器中相邻的用户项交换，保持不可见输入的位置。
		for to >= 0 && to < len(queue) && !queue[to].userQueueItem() {
			to += direction
		}
		if to < 0 || to >= len(queue) {
			s.mu.Unlock()
			return errors.New("消息已在队首或队尾，无法继续移动")
		}
		if queue[i].Steer != queue[to].Steer {
			s.mu.Unlock()
			return errors.New("引导和普通排队消息不能交换位置")
		}
		s.queueRevision++
		queue[i], queue[to] = queue[to], queue[i]
		s.mu.Unlock()
		s.emitQueue(sessionID, false)
		return nil
	}
	s.mu.Unlock()
	return errors.New("这条消息已经不在队列里（可能已开始执行）")
}

// CancelQueued 把一条排队中的消息从队列里移除。
//
// 与 SteerQueued 的区别：那个是把消息作为本轮补充输入，
// 这个只是撤单——用户发错了、或者干脆不想发了。
//
// **队列里的每一条（含队头）都是等待态**：正在执行的那条不住在队列里
// （它已被 finishRun 取走并 persistAndStart），因此队头也能取消。
// 早前把 index==0 当成「正在执行」而拒绝，是错的。
//
// 删除后必须重推队列快照：队列是纯内存态，界面靠快照渲染，
// 不同步的话抽屉里会一直留一个已删掉的条目。
func (s *Service) CancelQueued(ctx context.Context, sessionID, localID string) error {
	localID = strings.TrimSpace(localID)
	if localID == "" {
		return errors.New("这条排队消息缺少标识，无法取消")
	}
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}

	s.mu.Lock()
	queue := s.queue[sessionID]
	index := -1
	for i, message := range queue {
		if message.LocalID == localID {
			index = i
			break
		}
	}
	if index < 0 {
		s.mu.Unlock()
		// 不在队列里：可能已经被取走开始执行了，不能当成取消成功。
		return errors.New("这条消息已经不在队列里（可能已开始执行）")
	}

	rest := make([]QueuedMessage, 0, len(queue)-1)
	rest = append(rest, queue[:index]...)
	rest = append(rest, queue[index+1:]...)
	s.queueRevision++
	s.queue[sessionID] = rest
	// 撤掉普通队首后，原先被它挡住的后台结果现在才能交给本轮。
	if index == 0 && len(rest) > 0 && rest[0].task != nil {
		s.wakeInputLocked(sessionID)
	}
	s.mu.Unlock()

	s.emitQueue(sessionID, false)
	return nil
}

// EditQueued 原地替换一条排队消息的内容与附件。
//
// 为什么是原地替换而不是「删掉再入队」：后者会把这条消息扔到队尾，
// 失去它原本的排队位置，而用户点「编辑」想改的是文字，不是排队次序。
//
// 附件按整组替换（不是增量合并）：界面上编辑时看到的就是完整草稿，
// 用户删掉的那张不应该因为「后端没收到删除信号」而复活。
// files 为空也可以：用户可能把附件全删了，只留文字。
//
// 校验与首次发送一致：正文和附件至少提供一项，替换前校验附件数据和大小，
// 否则会出现「编辑时能存进去、执行时才报错」的不一致。
func (s *Service) EditQueued(ctx context.Context, sessionID, localID, content string, files []Attachment) error {
	localID = strings.TrimSpace(localID)
	if localID == "" {
		return errors.New("这条排队消息缺少标识，无法编辑")
	}
	content = strings.TrimSpace(content)
	if content == "" && len(files) == 0 {
		return errors.New("消息内容不能为空")
	}
	session, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	metadata, err := inspectAttachments(files)
	if err != nil {
		return err
	}
	var policy codexMediaPolicy
	if len(metadata) != 0 {
		policy, err = s.selectedCodexMedia(ctx, session.ProviderID, session.ModelID)
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	queue := s.queue[sessionID]
	index := -1
	for i, message := range queue {
		if message.LocalID == localID {
			index = i
			break
		}
	}
	if index < 0 {
		s.mu.Unlock()
		return errors.New("这条消息已经不在队列里（可能已开始执行），无法编辑")
	}

	// 只换正文与附件，其余字段全部保留：
	// LocalID 是身份、CreatedAt 决定排队位置、Steer 是入队时的意图，
	// 编辑正文不应顺手改掉这三样。
	edited := queue[index]
	if run := s.sessions[sessionID]; edited.Steer && run != nil && run.target.RunID != 0 {
		policy = run.codexMedia
	}
	if err := policy.validate(metadata); err != nil {
		s.mu.Unlock()
		return err
	}
	edited.Content = content
	edited.Files = files
	edited.metadata = metadata
	s.queueRevision++
	s.queue[sessionID] = append(queue[:index], append([]QueuedMessage{edited}, queue[index+1:]...)...)
	s.mu.Unlock()

	s.emitQueue(sessionID, false)
	return nil
}

// QueuedDetail 返回一条排队消息的完整内容（含附件 base64）。
//
// 与 QueuedMessages 的分工：
//   - 快照（QueuedMessages / 事件）每次都推全量，只适合放元数据；
//   - 详情在用户点「编辑」时按需取一次，才带得动图片的 data URL。
//
// 找不到说明它已经被取走执行了，直接报错而不是返回空值：
// 返回空值会让编辑器打开一个空表单，用户一保存就把别人的消息覆盖掉。
func (s *Service) QueuedDetail(sessionID, localID string) (events.QueuedItem, error) {
	localID = strings.TrimSpace(localID)
	if localID == "" {
		return events.QueuedItem{}, errors.New("这条排队消息缺少标识，无法编辑")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range s.queue[sessionID] {
		if message.LocalID != localID {
			continue
		}
		item := events.QueuedItem{
			Steering:    message.Steer,
			WebSearch:   message.Options.tools()&config.NativeSearch != 0,
			NativeTools: message.Options.tools(),
			LocalID:     message.LocalID,
			Content:     message.Content,
		}
		for _, file := range message.Files {
			item.Attachments = append(item.Attachments, events.QueuedAttachment{
				Name:     file.Name,
				MimeType: file.MimeType,
				Bytes:    base64ApproxBytes(file.Base64Data),
				DataURL:  file.Base64Data,
			})
		}
		return item, nil
	}
	return events.QueuedItem{}, errors.New("这条消息已经不在队列里（可能已开始执行），无法编辑")
}

// PendingMessages 返回会话排队中的消息条数，供界面判断是否显示「已排队」。
func (s *Service) PendingMessages(sessionID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, message := range s.queue[sessionID] {
		if message.userQueueItem() {
			count++
		}
	}
	return count
}

// QueuedMessages 返回会话排队中的消息快照（不含正在执行的那条）。
//
// 队列只在内存里，界面切换会话后必须能查回去，否则「已排队 N 条」无从展开。
//
// emitQueue 与切换会话后的状态回读复用同一份快照逻辑。
func (s *Service) QueuedMessages(sessionID string) []events.QueuedItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, _ := s.queuedMessagesLocked(sessionID)
	return items
}

func (s *Service) queuedMessagesLocked(sessionID string) ([]events.QueuedItem, []events.TaskNotice) {
	var tasks []events.TaskNotice
	items := make([]events.QueuedItem, 0, len(s.queue[sessionID]))
	for _, message := range s.queue[sessionID] {
		if message.scheduleID != "" {
			continue
		}
		if message.task != nil {
			tasks = append(tasks, *message.task)
			continue
		}
		items = append(items, events.QueuedItem{
			Steering:    message.Steer,
			WebSearch:   message.Options.tools()&config.NativeSearch != 0,
			NativeTools: message.Options.tools(),
			LocalID:     message.LocalID,
			Content:     summarizeQueuedContent(message.Content),
			Attachments: queueAttachments(message.Files),
		})
	}
	return items, tasks
}

// SessionInteractions 汇总会话当前挂起中的审批与提问。
//
// 界面切换会话时会把面板整体卸载重建，本地 state 归零；
// 不提供这个查询入口，就会出现「回合还在阻塞，但卡片消失了」。
func (s *Service) SessionInteractions(ctx context.Context, sessionID string) (events.Interaction, error) {
	out := s.liveInteractions(sessionID)
	if len(out.Asks) != 0 || s.IsRunning(sessionID) {
		return out, nil
	}
	saved, err := s.store.SessionAsks(ctx, sessionID)
	if err != nil {
		return out, fmt.Errorf("读取会话提问失败：%w", err)
	}
	for _, item := range saved {
		if item.Answer == "" {
			out.Asks = append(out.Asks, events.Ask{SessionID: sessionID, CallID: item.CallID, RequestID: item.RequestID, Question: item.Question, Options: item.Options, Multiple: item.Multiple, Restored: true})
		}
	}
	return out, nil
}

func (s *Service) PendingInteractions(sessionID string) events.Interaction {
	out, err := s.SessionInteractions(context.Background(), sessionID)
	if err != nil {
		s.emitError(sessionID, err)
	}
	return out
}

func (s *Service) liveInteractions(sessionID string) events.Interaction {
	return events.Interaction{
		SessionID: sessionID,
		Approvals: s.approver.pendingApprovals(sessionID),
		Asks:      s.asker.list(sessionID),
	}
}

// IsRunning 返回会话是否有一轮正在执行。
//
// 界面重新挂载时必须能问到这一事实：前端本地状态在切会话时就丢了。
func (s *Service) IsRunning(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, busy := s.sessions[sessionID]
	return busy
}

// 调用者持有 s.mu，解锁后只取消当时的回合。
func (s *Service) markStoppedLocked(sessionID string) context.CancelFunc {
	run := s.sessions[sessionID]
	if run == nil || run.ended || run.finalizing || run.stopped || run.cancel == nil {
		return nil
	}
	run.stopped = true
	return run.cancel
}

// Regenerate 丢弃上一轮的全部输出并基于同一条用户消息重跑。
//
// 只重做最后一轮；首个助手片段前停止或失败时，结局保存在轮首，也允许重做。
func (s *Service) Regenerate(ctx context.Context, sessionID string) error {
	return s.RegenerateWithOptions(ctx, sessionID, TurnOptions{})
}

func (s *Service) verifyTurnOptions(ctx context.Context, session store.Session, opts TurnOptions) error {
	if opts.tools() == 0 {
		return nil
	}
	m, err := s.store.GetModel(ctx, session.ModelID)
	if err != nil {
		return err
	}
	p, err := s.store.GetProvider(ctx, session.ProviderID)
	if err != nil {
		return err
	}
	if m.ProviderID != p.ID {
		return errors.New("会话模型不属于当前供应商，请重新选择模型")
	}
	return s.validateTurnTools(ctx, config.NativeToolsFor(p.Protocol, p.BaseURL), m, opts.tools())
}

func (s *Service) validateTurnTools(ctx context.Context, target config.NativeToolTarget, m store.Model, tools config.NativeTools) error {
	if tools == 0 {
		return nil
	}
	if err := target.Validate(m.Name, tools); err != nil {
		return err
	}
	available, err := availableNativeTools(target, m, func() ([]store.ModelCapabilityPreset, error) {
		return s.store.ListModelCapabilityPresets(ctx)
	})
	if err != nil {
		return fmt.Errorf("读取模型联网工具配置失败：%w", err)
	}
	missing := tools &^ available
	if missing&config.NativeReadURL != 0 {
		return errors.New("当前模型未声明读取链接能力，请在供应商设置中启用")
	}
	if missing&config.NativeSearch != 0 {
		return errors.New("当前模型未声明联网搜索能力，请在供应商设置中启用")
	}
	return nil
}

func (s *Service) RegenerateWithOptions(ctx context.Context, sessionID string, opts TurnOptions) error {
	// 先占用执行槽，再决定裁剪边界。准备期间的发送也必须有人接手。
	runCtx, err := s.claimRunWithOptions(ctx, sessionID, &opts, nil)
	if err != nil {
		return err
	}
	launched := false
	defer func() {
		if !launched {
			s.finishRun(sessionID, context.WithoutCancel(ctx))
		}
	}()
	session, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	prepared, err := s.resolveTurnModel(ctx, session, "", opts.tools())
	if err != nil {
		return err
	}
	s.setTurnMedia(sessionID, prepared.codexMedia())
	messages, err := s.store.ListMessages(ctx, sessionID)
	if err != nil {
		return err
	}
	// 从尾部往前找最后一条用户消息，它就是重跑的起点。
	lastUser := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == string(schema.User) || messages[i].Role == store.RoleTask {
			lastUser = i
			break
		}
	}
	if lastUser < 0 {
		return errors.New("这个会话还没有提问，没有可重新生成的内容")
	}
	question := messages[lastUser]
	if opts.ExpectedUserID != "" && opts.ExpectedUserID != question.ID {
		return errors.New("最后一轮已变化，请刷新后再重新生成")
	}
	// 通知续跑的首个输入包含紧随轮首的同批结果；重做保留它们，不保留后续工具产生的结果。
	inputEnd := lastUser
	if question.Role == store.RoleTask {
		for inputEnd+1 < len(messages) && messages[inputEnd+1].Role == store.RoleTaskResult {
			inputEnd++
		}
	}
	emptyTurn := inputEnd == len(messages)-1
	if emptyTurn && !question.Stopped && !question.Continued && question.Error == "" {
		return errors.New("最后一条消息还没得到回答，没有可重新生成的内容")
	}
	boundary := question.Seq

	// 被摘要覆盖的历史不再回放原文，此时重跑会丢失这一条用户消息。
	summary, err := s.store.LoadSummary(ctx, sessionID)
	if err != nil {
		return err
	}
	if summary.CoveredUntil() >= boundary {
		return errors.New("这一轮已被压缩进程摘要覆盖，无法重新生成")
	}

	// 先验证可回放的上下文，防止准备失败时丢失已有回复。
	history, err := s.replayMessages(runCtx, sessionID, summary, messages[:inputEnd+1])
	if err != nil {
		return err
	}
	if prepared.creds.Protocol == config.ProtocolCodexCLI && question.Role == string(schema.User) {
		if err := s.checkCodexAudioReplay(question.Attachments); err != nil {
			return err
		}
		if len(history) == 0 || history[len(history)-1].Role != schema.User {
			return errors.New("无法定位需要重做的 Codex 用户消息")
		}
	}
	if err := s.initTurnModel(runCtx, sessionID, prepared); err != nil {
		return err
	}
	if err := s.store.ResetLastTurn(runCtx, sessionID, boundary, messages[inputEnd].Seq); err != nil {
		return err
	}

	s.responseSockets.Drop(sessionID)
	s.promptSnapshots.drop(sessionID)
	s.invalidateTaskOrigin(sessionID, question.ID)
	s.setActiveInput(question)
	s.emitQueue(sessionID, false)
	launched = true
	s.launch(runCtx, session, prepared.creds.Reasoning, "", history, question, opts, prepared)
	return nil
}

// autoTitle 在会话标题仍为默认值时，用首条用户消息生成标题。
//
// 返回新的标题；标题不变时返回空字符串。
func (s *Service) autoTitle(ctx context.Context, session store.Session, content string) (string, error) {
	if session.Title != "" && session.Title != DefaultTitle {
		return "", nil
	}
	title := deriveTitle(content)
	if title == "" || title == session.Title {
		return "", nil
	}
	if err := s.store.UpdateTitle(ctx, session.ID, title); err != nil {
		return "", err
	}
	return title, nil
}

// deriveTitle 从首条用户消息生成有限长度的标题。
func deriveTitle(content string) string {
	// 多行输入只看第一行，避免标题里带换行。
	line := strings.TrimSpace(strings.SplitN(content, "\n", 2)[0])
	if line == "" {
		return ""
	}
	const limit = 24
	runes := []rune(line)
	if len(runes) <= limit {
		return line
	}
	return string(runes[:limit]) + "…"
}

// Stop 取消会话中正在执行的回合，并让它记成「用户主动停止」。
func (s *Service) Stop(sessionID string) error {
	return s.stop(sessionID, "", "")
}

// StopCodexTurn 在标记停止的同一临界区核对回合和卡片；重做也会换 Codex turn ID。
func (s *Service) StopCodexTurn(sessionID, turnID, callID string) error {
	if turnID == "" || callID == "" {
		return errors.New("缺少 Codex 回合或调用标识，未停止本轮")
	}
	return s.stop(sessionID, turnID, callID)
}

func (s *Service) stop(sessionID, turnID, callID string) error {
	return s.stopActive(sessionID, turnID, callID, 0)
}
func (s *Service) stopActive(sessionID, turnID, callID string, expected uint64) error {
	// 与恢复、注册提问共用同一锁顺序。显式停止立即丢弃快照；正常退出则保留。
	if s.asker != nil {
		s.asker.mu.Lock()
		defer s.asker.mu.Unlock()
	}
	s.mu.Lock()
	run := s.sessions[sessionID]
	if expected != 0 && (run == nil || run.target.RunID != expected) {
		s.mu.Unlock()
		return errSteeringTurnChanged
	}
	if turnID != "" && (run == nil || run.codexCards[callID] != (events.CodexControl{TurnID: turnID, Action: events.CodexStopTurn})) {
		s.mu.Unlock()
		return errors.New("这次 Codex 调用已结束或状态已变化，未停止当前回合")
	}
	busy := run != nil
	cancel := s.markStoppedLocked(sessionID)
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.store != nil && s.asker != nil && !s.asker.closing && (!busy || cancel != nil) {
		cleared, err := s.store.CancelSessionAsks(context.Background(), sessionID)
		if err != nil {
			return fmt.Errorf("取消待回答问题失败：%w", err)
		}
		if cleared {
			for _, entry := range s.asker.pending {
				if entry.sessionID == sessionID {
					entry.persist = false
				}
			}
			return nil
		}
	}
	if cancel == nil {
		return errors.New("当前回合已结束或正在停止，请刷新会话状态")
	}
	return nil
}

// CancelTool 单独取消本次回合里的一次工具调用，回合本身继续。
//
// Lathe 工具取消自己的 context；Codex 命令由所属回合的协议循环核对并终止。
func (s *Service) CancelTool(sessionID, callID string) error {
	return s.cancelActiveTool(sessionID, callID, 0)
}
func (s *Service) cancelActiveTool(sessionID, callID string, expected uint64) error {
	// 原生标识必须逐字匹配；不能把另一个（含首尾空白的）ID 规范化到活动命令。
	if trimmed := strings.TrimSpace(callID); !strings.HasPrefix(trimmed, "codex:") {
		callID = trimmed
	}
	if callID == "" {
		return errors.New("这次工具调用缺少标识，无法单独取消")
	}

	s.mu.Lock()
	entry := s.sessions[sessionID]
	if entry == nil || (expected != 0 && expected != entry.target.RunID) || entry.ended || entry.finalizing || entry.stopped {
		s.mu.Unlock()
		return errors.New("本轮对话已经结束或正在停止，这次工具调用不需要再取消")
	}
	if strings.HasPrefix(callID, "codex:") {
		control := entry.codexCards[callID]
		cancels, done := entry.codexCancels, entry.done
		s.mu.Unlock()
		if control.Action != events.CodexCancel || cancels == nil {
			return errors.New("这次 Codex 命令已结束、正在取消或不支持单独取消")
		}
		return cancels.Cancel(callID, done)
	}
	defer s.mu.Unlock()
	if entry.cancels == nil || !entry.cancels.Cancel(callID) {
		return errors.New("这次工具调用已经结束，无法取消")
	}
	return nil
}

// cancelsFor 返回会话当前回合的工具取消登记表。
//
// 回合已不在时返回 nil：工具装配发生在 run() 里，此时回合必然在案；
// 返回 nil 只会让该轮工具退化成不可单独取消，而不会送错信号。
func (s *Service) cancelsFor(sessionID string) *agent.ToolCancels {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.sessions[sessionID]
	if !ok {
		return nil
	}
	return entry.cancels
}

// run 在后台驱动 Agent 并把事件写入存储与前端。
func (s *Service) run(
	ctx context.Context,
	session store.Session,
	reasoning, updatedTitle string,
	history []*schema.Message,
	input store.Message,
	opts TurnOptions,
	prepared *turnModel,
) {
	sessionID := session.ID
	userSeq := input.Seq
	runID := "run-" + uuid.NewString()
	var (
		before        store.SessionSummary
		summaryLoaded bool
		startedAt     = time.Now()
		turn          assistantTurn
		searches      *searchTurn
		usage         turnUsage
		runErr        error
		compactionErr error
		last          store.Message
		stopped       bool
	)
	steering := &steeringDelivery{service: s, id: sessionID, turn: &turn}
	runEntry := reqlog.Entry{Kind: reqlog.KindRun, SessionID: sessionID, RequestID: runID, Seq: userSeq}
	s.logRequestDiagnostic(runEntry, "run", "start", "started", nil, 0)
	defer func() {
		finalizeCtx := context.WithoutCancel(ctx)
		stopped = s.takeStopped(sessionID)
		if stopped && isCanceled(runErr) {
			runErr = nil
		}
		if message, err := s.flushAssistant(finalizeCtx, sessionID, &turn, &usage, stopped); err != nil {
			if runErr == nil {
				runErr = err
			}
		} else {
			last = message
		}
		if usage.native != nil {
			runErr = errors.Join(runErr, usage.native.finish(&usage, stopped || runErr != nil))
		}
		if last.ID == "" && stopped {
			last = s.markLastAssistantStopped(finalizeCtx, sessionID)
		}
		if last.ID == "" {
			last = turn.last
		}
		if text := errorText(runErr); text != "" {
			last = s.markLastAssistantFailed(finalizeCtx, sessionID, last, text)
		}
		// more 只是交接意向，真正的 continued 随下一条用户消息原子提交。
		if last.ID == "" && userSeq > 0 && (stopped || runErr != nil) {
			if err := s.store.SetEmptyTurnOutcome(finalizeCtx, sessionID, userSeq, stopped, false, errorText(runErr)); err != nil {
				s.emitError(sessionID, fmt.Errorf("保存本轮状态失败：%w", err))
			}
		}
		status := "ok"
		if stopped {
			status = "interrupted"
		} else if runErr != nil || ctx.Err() != nil {
			status = "error"
		}
		records := searches.finish(status)
		seq := last.Seq
		if last.ID == "" {
			seq = userSeq
		}
		if len(records) > 0 {
			if err := s.store.SetMessageSearches(finalizeCtx, sessionID, seq, records); err != nil {
				s.emitError(sessionID, fmt.Errorf("保存联网工具记录失败：%w", err))
			}
		}
		// finish 已封闭观察者；只补记未随正常助手消息写入的终态用量。
		if searches != nil && searches.failedUsage != (store.ResponseCounters{}) {
			if err := s.store.AddFailedToolUsage(finalizeCtx, sessionID, seq, searches.failedUsage); err != nil {
				s.emitError(sessionID, err)
			} else {
				s.publishUsage(finalizeCtx, sessionID, usage)
			}
		}
		s.repairDanglingToolCalls(finalizeCtx, sessionID)
		// 停止、请求失败或迭代用尽：只保存用户已提交的引导，不唤醒另一轮。
		if batch := s.takeSteering(sessionID, userSeq, true, true); len(batch) > 0 {
			batch = s.rejectUnconsumed(batch, "当前轮被停止或异常结束，未追加")
			if _, err := steering.appendInputs(finalizeCtx, userSeq, batch); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}
		s.finishCompaction(sessionID)
		s.logUsage(sessionID, usage)
		if stopped || (runErr == nil && compactionErr == nil) {
			s.clearRetries(sessionID)
		}
		s.mu.Lock()
		more := s.sessions[sessionID].canHandOff(s.queue[sessionID])
		s.queueRevision++
		revision := s.queueRevision
		persistent := s.finishClockLocked(sessionID, stopped, runErr)
		if run := s.sessions[sessionID]; run != nil {
			run.ended = true
			run.continueSeq = 0
			if more {
				run.continueSeq = last.Seq
				if last.ID == "" {
					run.continueSeq = userSeq
				}
			}
		}
		s.mu.Unlock()
		s.emitter.Emit(events.NameAgentDone, events.Done{
			TaskTurn:      input.Role == store.RoleTask,
			Persistent:    persistent,
			Searches:      records,
			QueueRevision: revision, SessionID: sessionID, UserSeq: userSeq,
			Content: turn.content.String(), Reasoning: turn.reasoning.String(), Title: updatedTitle,
			CompactionError: errorText(compactionErr), MessageID: last.ID, Seq: last.Seq,
			Stopped: stopped, More: more, Error: errorText(runErr),
		})
		var finish requestTrace
		finish.Entry = reqlog.Entry{
			Kind: reqlog.KindRun, SessionID: sessionID, RequestID: runID, Phase: "finish", Seq: last.Seq,
			Detail: fmt.Sprintf("stopped=%t promptTokens=%d completionTokens=%d contextUsed=%d durationMs=%d",
				stopped, usage.prompt, usage.completion, usage.context, time.Since(startedAt).Milliseconds()),
		}
		// 自动压缩失败由专用摘要模型记录，不套用主模型的配置和脱敏规则。
		if runErr != nil && prepared != nil && !errors.Is(runErr, agent.ErrAutoSummary) {
			finish.configure(session.ProviderID, prepared.creds)
		}
		s.recorder.Write(finish.withError(runErr))
		outcome := ""
		if stopped && runErr == nil {
			outcome = "stopped"
		}
		s.logRequestDiagnostic(runEntry, "run", "finish", outcome, runErr, time.Since(startedAt))
		if summaryLoaded {
			s.emitSummaryIfChanged(finalizeCtx, sessionID, before)
		}
	}()

	before, err := s.store.LoadSummary(ctx, sessionID)
	if err != nil {
		runErr = err
		return
	}
	summaryLoaded = true

	// 回合级日志：把本轮内所有 estimate / usage 条目归到一起。
	s.recorder.Write(reqlog.Entry{
		Kind: reqlog.KindRun, SessionID: sessionID, RequestID: runID, Phase: "start",
		Detail: fmt.Sprintf("history=%d summarizedUntil=%d", len(history), before.SummarizedUntil),
	})
	// transcript 先落盘：摘要文本会引用该路径供模型回读原始历史。
	if err := s.WriteTranscript(ctx, sessionID); err != nil {
		runErr = err
		return
	}

	workDir, err := s.effectiveWorkDir(ctx, sessionID)
	if err != nil {
		runErr = err
		return
	}
	if prepared == nil {
		prepared, err = s.resolveTurnModel(ctx, session, reasoning, opts.tools())
		if err != nil {
			runErr = err
			return
		}
	}
	if prepared.client == nil {
		if err := s.initTurnModel(ctx, sessionID, prepared); err != nil {
			runErr = err
			return
		}
	}
	defer provider.CloseModel(prepared.client)
	if prepared.clock != nil {
		prepared.clock.start()
	}
	policy, err := s.extensionPolicy(ctx, workDir)
	if err != nil {
		runErr = err
		return
	}
	mcpConnections, configErrs := s.acquireMCP(workDir, policy)
	defer s.releaseMCP(workDir, mcpConnections)
	for _, configErr := range configErrs {
		s.emitError(sessionID, configErr)
	}

	if opts.tools() != 0 || prepared.creds.Protocol == config.ProtocolCodexCLI {
		searches = &searchTurn{sessionID: sessionID, userSeq: userSeq, emitter: s.emitter}
		steering.searches = searches
		s.mu.Lock()
		if run := s.sessions[sessionID]; run != nil {
			run.searches = searches
		}
		s.mu.Unlock()
		ctx = provider.WithSearchObserver(ctx, searches.observe)
		ctx = provider.WithFailedToolUsage(ctx, searches.observeFailedUsage)
	}
	usage.video = &prepared.videoUsage
	usage.breakdown = &prepared.breakdown
	if prepared.creds.Protocol == config.ProtocolCodexCLI {
		markCodexInputs(history, 1)
		steering.codexMedia = prepared.codexMedia()
		native, err := s.bindCodex(ctx, session, input, workDir, policy, prepared, searches, steering)
		if err != nil {
			runErr = err
			return
		}
		usage.native = native
	}
	a, err := s.buildAgent(ctx, session, reasoning, workDir, mcpConnections, policy, input, prepared, searches, steering)
	if err != nil {
		runErr = err
		return
	}

	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: a, EnableStreaming: true})
	iterationCtx := ctx
	for ctx.Err() == nil {
		iter := runner.Run(iterationCtx, history)
		for {
			event, ok := iter.Next()
			if !ok {
				break
			}
			if event.Err != nil {
				// 用户主动停止不是异常：收尾已生成的内容并正常结束。
				if !isCanceled(event.Err) {
					runErr = event.Err
				}
				break
			}
			if event.Action != nil {
				if commit, ok := event.Action.CustomizedAction.(summaryCommit); ok {
					prefix := store.SummaryPrefix{TurnSeq: userSeq, PendingSeq: max(userSeq, steering.batchStartSeq), ToolSeq: usage.lastToolSeq}
					state, err := s.store.MarkAutoSummary(ctx, sessionID, commit.text, prefix)
					if err == nil {
						s.responseSockets.Drop(sessionID)
						s.logContextRange(sessionID, "commit", "auto", state)
					}
					commit.reply <- err
					continue
				}
				if boundary, ok := event.Action.CustomizedAction.(steerBoundary); ok {
					batch := s.takeSteering(sessionID, userSeq, false, false)
					inputs, err := steering.appendInputs(ctx, userSeq, batch)
					boundary <- steerReceipt{inputs, err}
					continue
				}
				if boundary, ok := event.Action.CustomizedAction.(taskBoundary); ok {
					s.receiveTaskBoundary(ctx, sessionID, userSeq, boundary)
					continue
				}
				if preview, ok := event.Action.CustomizedAction.(streamPreview); ok {
					s.previewAssistant(sessionID, userSeq, &turn, &usage, preview)
					continue
				}
			}
			// 与流式回复在同一迭代器内按顺序处理，避免上一条回复覆盖下一次估算。
			s.watchContextAction(context.WithoutCancel(ctx), sessionID, event, &usage)
			if event.Output == nil || event.Output.MessageOutput == nil {
				continue
			}
			if err := s.consumeVariant(ctx, sessionID, event.Output.MessageOutput, &turn, &usage, userSeq); err != nil {
				if !isCanceled(err) {
					runErr = err
				}
				break
			}
		}
		if runErr != nil || ctx.Err() != nil {
			return
		}
		// 最终回复也可能触发自动压缩，先完成并落库，再读取压缩期间提交的引导。
		if usage.native == nil && usage.compactAfterReply {
			usage.compactAfterReply = false
			_, compactionErr = s.compactHistory(ctx, session, reasoning, false, &usage)
			if compactionErr != nil {
				if isCanceled(compactionErr) {
					compactionErr = nil
				}
				return
			}
		}
		batch := s.takeSteering(sessionID, userSeq, true, false)
		if steering.remaining == 0 || ctx.Err() != nil {
			batch = s.rejectUnconsumed(batch, "当前轮已停止或轮数用尽，未追加")
		}
		if len(batch) == 0 {
			return
		}
		// 无工具的自然回答没有下一次 BeforeModel，复用原 Agent、计时、费用与预算。
		prior, loadErr := s.loadHistory(ctx, sessionID)
		if loadErr != nil {
			batch = s.rejectUnconsumed(batch, "当前轮读取历史失败，未追加")
		}
		inputs, writeErr := steering.appendInputs(ctx, userSeq, batch)
		if runErr = errors.Join(loadErr, writeErr); runErr != nil || ctx.Err() != nil {
			return
		}
		if steering.remaining == 0 {
			runErr = adk.ErrExceedMaxIterations
			return
		}
		history = append(prior, inputs...)
		if usage.native != nil {
			markCodexInputs(history, len(inputs))
		}
		iterationCtx = agent.WithPendingInputs(ctx, len(inputs))
	}
}

// errorText 把错误转成事件文本；nil 返回空串。
func errorText(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, adk.ErrExceedMaxIterations) {
		return "本轮已达到最大迭代次数。可发送「继续」接着处理，或在「设置」中调高「最大迭代次数」。"
	}
	if hint := modelErrorHint(err); hint != "" {
		if errors.Is(err, agent.ErrAutoSummary) {
			return agent.ErrAutoSummary.Error() + "：" + hint
		}
		return hint
	}
	return err.Error()
}

// markLastAssistantStopped 把「本回合被停止」回填到该轮最后一条助手消息。
//
// 返回被回填的消息，供 done 事件对齐 messageId/seq。
// 找不到助手消息不报错：空回合（一发就停）本来就没有助手行，
// 这时 done 不带 id，前端也不会去建一条假消息。
func (s *Service) markLastAssistantStopped(ctx context.Context, sessionID string) store.Message {
	target, err := s.lastTurnAssistant(ctx, sessionID)
	if err != nil || target.ID == "" {
		return store.Message{}
	}
	if err := s.store.SetMessageStopped(ctx, target.ID, true); err != nil {
		return store.Message{}
	}
	target.Stopped = true
	return target
}

// markLastAssistantFailed 把「这一轮失败」的文案回填到该轮最后一条助手消息。
//
// last 是本轮已落库的最后一条助手消息（可能为空）；为空时回到库里找。
// 找不到任何助手消息也不报错：空回合（一发就失败）本来就没有助手行，
// 也没有哪个气泡需要标「失败」。
func (s *Service) markLastAssistantFailed(
	ctx context.Context,
	sessionID string,
	last store.Message,
	failureText string,
) store.Message {
	// 已拿到本轮的落库行时直接用它，省一次全表扫描。
	if last.ID != "" {
		if err := s.store.SetMessageError(ctx, last.ID, failureText); err != nil {
			return last
		}
		last.Error = failureText
		return last
	}

	target, err := s.lastTurnAssistant(ctx, sessionID)
	if err != nil || target.ID == "" {
		return store.Message{}
	}
	if err := s.store.SetMessageError(ctx, target.ID, failureText); err != nil {
		return store.Message{}
	}
	target.Error = failureText
	return target
}

// lastTurnAssistant 返回「最后一轮」里最后一条助手消息，没有则返回零值。
//
// 一轮以最后一条用户消息为界：空回合（模型一个字都没吐就失败/被停）
// 这一轮根本没有助手行，此时必须什么都不返回。
// 早前从末尾往前找第一条助手消息，会把上一轮已完成的回答标成「失败」——
// 用户看到的是「刚发的一句话失败了，上一条回答也跟着变红」。
func (s *Service) lastTurnAssistant(ctx context.Context, sessionID string) (store.Message, error) {
	msgs, err := s.store.ListMessages(ctx, sessionID)
	if err != nil {
		return store.Message{}, err
	}
	for index := len(msgs) - 1; index >= 0; index-- {
		switch msgs[index].Role {
		case "user", store.RoleTask:
			return store.Message{}, nil
		case "assistant":
			return msgs[index], nil
		}
	}
	return store.Message{}, nil
}

// takeStopped 固定本轮终态；开始收尾后不再接受时钟控制。
func (s *Service) takeStopped(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.sessions[sessionID]
	if !ok {
		return false
	}
	entry.finalizing = true
	if clock := s.clocks[sessionID]; clock != nil {
		clock.closed = true
	}
	return entry.stopped
}

// 只发布预检与提交后的完整估算；Eino 的 AfterSummarize 仍是候选结果，
// 不含待发输入和工具定义，也可能因超限、取消或写库失败而不生效。
func (s *Service) watchContextAction(ctx context.Context, sessionID string, event *adk.AgentEvent, usage *turnUsage) {
	if event == nil || event.Action == nil || event.Action.CustomizedAction == nil {
		return
	}
	if estimate, ok := event.Action.CustomizedAction.(agent.EstimateEvent); ok {
		usage.context = int64(estimate.Estimated)
		if estimate.Threshold > 0 {
			usage.threshold = int64(estimate.Threshold)
		}
		s.publishUsage(ctx, sessionID, *usage)
	}
}

// repairDanglingToolCalls 为已声明但无结果的工具调用补写一条「已中断」结果。
//
// 只按出现顺序配对：助手消息里的 tool_calls 与随后的 tool 消息是用 callID 关联的，
// 因此这里只查缺失的 id，并不重写已有的任何一条。
func (s *Service) repairDanglingToolCalls(ctx context.Context, sessionID string) {
	messages, err := s.store.ListMessages(ctx, sessionID)
	if err != nil {
		s.emitError(sessionID, err)
		return
	}
	// 只允许在尾部批次追加。把历史中间缺的行补到会话末尾会制造孤立 tool。
	i := len(messages) - 1
	for i >= 0 && messages[i].Role == "tool" {
		i--
	}
	if i < 0 || messages[i].Role != "assistant" {
		return
	}
	for _, result := range pairedTools(messages[i], messages[i+1:]) {
		if result.ID != "" {
			continue
		}
		result.ID = uuid.NewString()
		if _, err := s.store.AppendMessage(ctx, result); err != nil {
			s.emitError(sessionID, fmt.Errorf("补写中断的工具结果失败：%w", err))
			return
		}
	}
}

// 调用 ID 仅在单个助手批次内配对。异常退出时遗留的历史在原位置补齐，不重写旧行。
func pairedTools(assistant store.Message, results []store.Message) []store.Message {
	pending := make(map[string]bool, len(assistant.ToolCalls))
	for _, call := range assistant.ToolCalls {
		if call.ID != "" {
			pending[call.ID] = true
		}
	}
	out := make([]store.Message, 0, len(pending))
	for _, result := range results {
		if !pending[result.ToolCallID] {
			continue
		}
		delete(pending, result.ToolCallID)
		out = append(out, result)
	}
	for _, call := range assistant.ToolCalls {
		if !pending[call.ID] {
			continue
		}
		delete(pending, call.ID)
		out = append(out, store.Message{SessionID: assistant.SessionID, Role: "tool", ToolName: call.Name, ToolCallID: call.ID, Content: interruptedToolResult})
	}
	return out
}

// interruptedToolResult 是补写的工具结果正文。
//
// 维护须知：前端 types/chat.ts 的 INTERRUPTED_TOOL_RESULT 必须与之等值。
// 历史回放靠这条固定文本把「已中止」与「完成」区分开：一旦两边飘开，
// 中止的调用会被画成成功。
//
// 文本分两段：首句是给界面的标记，后半句是给模型的语义提示。
// 界面只比对首句（marker），因此两边共同的前缀必须完全一致。
const interruptedToolResult = interruptedToolMarker + " 不要假设它已经执行完成。"

// interruptedToolMarker 是前后端共享的判定前缀。
//
// 语义：整轮被用户停止，正在执行的工具随之终止。
// 与「用户手动取消」（CancelledOutput）区分：后者只取消这一次调用、回合继续。
const interruptedToolMarker = "本轮已停止，正在进行中的工具调用被一并终止。"

// assistantTurn 累积一条助手消息的全部流式片段。
//
// 流式模式下模型以增量片段给出内容与 tool_calls，必须整条合并后再落库，
// 才能保证历史回放时 ConcatMessages 的 toolCallID 配对成立。
type assistantTurn struct {
	// 工具调用和正常流结束时会提前落库；保留本轮最后一行，供收尾回填和 done 对齐。
	last   store.Message
	chunks []*schema.Message
	output agent.TextCounter
	// 已完成的模型请求组成同一轮气泡的固定前缀，断流只撤回其后的文字。
	content, reasoning            strings.Builder
	previewText, previewReasoning strings.Builder
}

// 预览和正式输出经同一个 ADK 迭代器串行消费，避免跨工具请求乱序。
type streamPreview struct{ chunk *schema.Message }

func (s *Service) previewAssistant(sessionID string, userSeq int64, turn *assistantTurn, usage *turnUsage, preview streamPreview) {
	if chunk := preview.chunk; chunk != nil {
		if chunk.Content == "" && chunk.ReasoningContent == "" {
			return
		}
		// 主动停止时 ADK 可能不再发出正式流，保留预览供收尾落库。
		turn.previewText.WriteString(chunk.Content)
		turn.previewReasoning.WriteString(chunk.ReasoningContent)
		s.emitAssistantDelta(sessionID, userSeq, turn, usage, chunk)
		return
	}
	if turn.previewSize() == 0 {
		return
	}
	turn.discardPreview()
	s.publishDelta(events.Delta{
		SessionID: sessionID, UserSeq: userSeq, Replace: true, ContextUsed: usage.context,
		Content: turn.content.String(), Reasoning: turn.reasoning.String(),
	})
}

func (t *assistantTurn) previewSize() int {
	return t.previewText.Len() + t.previewReasoning.Len()
}

func (t *assistantTurn) discardPreview() {
	t.previewText.Reset()
	t.previewReasoning.Reset()
	t.output = agent.TextCounter{}
}

func (s *Service) emitAssistantDelta(sessionID string, userSeq int64, turn *assistantTurn, usage *turnUsage, chunk *schema.Message) {
	turn.output.Add(chunk.Content)
	turn.output.Add(chunk.ReasoningContent)
	used := usage.context + int64(turn.output.Tokens())
	if usage.native != nil {
		used = usage.native.contextUsed.Load()
	}
	s.publishDelta(events.Delta{
		SessionID: sessionID, UserSeq: userSeq, Content: chunk.Content, Reasoning: chunk.ReasoningContent,
		ContextUsed: used,
	})
}

// add 追加一个片段。
func (t *assistantTurn) add(msg *schema.Message) {
	if msg == nil {
		return
	}
	t.chunks = append(t.chunks, msg)
}

// pending 判断是否存在尚未落库的片段。
func (t *assistantTurn) pending() bool {
	return len(t.chunks) > 0
}

// consumeVariant 处理一个消息事件。
//
// 工具消息总是先冲刷尚未落库的助手消息，保证存储顺序与协议顺序一致。
//
// 落库一律使用脱离取消的上下文：用户点停止后 ctx 已经被取消，
// 拿它写库会失败，于是「已流完的助手正文 + 已拿到的工具结果」全部丢失——
// 表现就是切走再切回，那一轮的工具记录整条消失。
func (s *Service) consumeVariant(
	ctx context.Context,
	sessionID string,
	variant *adk.MessageVariant,
	turn *assistantTurn,
	usage *turnUsage,
	userSeq int64,
) error {
	storeCtx := context.WithoutCancel(ctx)
	if variant.Role == schema.Tool {
		if _, err := s.flushAssistant(storeCtx, sessionID, turn, usage, false); err != nil {
			return err
		}
		return s.consumeTool(storeCtx, sessionID, variant, usage)
	}
	return s.consumeAssistant(ctx, storeCtx, sessionID, variant, turn, usage, userSeq)
}

// consumeAssistant 处理助手消息：累积片段、推送增量、必要时立即落库。
//
// readCtx 用于读流（会被取消打断），storeCtx 用于落库（必须活过取消）。
func (s *Service) consumeAssistant(
	readCtx context.Context,
	storeCtx context.Context,
	sessionID string,
	variant *adk.MessageVariant,
	turn *assistantTurn,
	usage *turnUsage,
	userSeq int64,
) error {
	if variant.IsStreaming {
		reader := variant.MessageStream
		if reader == nil {
			return nil
		}
		reader.SetAutomaticClose()
		defer reader.Close()
		// 正式流保留协议元数据和工具参数，已预览过的文字不再次推给界面。
		previewed := turn.previewSize()
		if previewed > 0 {
			turn.discardPreview()
		}
		for {
			chunk, err := reader.Recv()
			if err != nil {
				// 流结束就是这条助手消息完整了，必须立即落库。
				//
				// 不在这里落库的话，这一轮的 tool_calls 只活在内存 turn.chunks 里：
				// 工具执行（尤其卡在审批）期间用户切走再切回，重挂载只能按库重建，
				// 而库里只有用户消息，于是工具卡片凭空消失，过上几秒才冒出来。
				// 必须先写完再返回，返回后调用方才可能去执行工具。
				if _, flushErr := s.flushAssistant(storeCtx, sessionID, turn, usage, false); flushErr != nil {
					return flushErr
				}
				return endOfStream(err)
			}
			if chunk == nil {
				continue
			}
			turn.add(chunk)
			if chunk.Content == "" && chunk.ReasoningContent == "" {
				continue
			}
			if previewed > 0 {
				previewed -= len(chunk.Content) + len(chunk.ReasoningContent)
				turn.output.Add(chunk.Content)
				turn.output.Add(chunk.ReasoningContent)
				continue
			}
			s.emitAssistantDelta(sessionID, userSeq, turn, usage, chunk)
		}
	}

	// 非流式事件本身就是一条完整消息，可以立刻落库：
	// ReAct 循环里它后面紧跟着 tool 消息，顺序不能颠倒。
	msg := variant.Message
	if msg == nil {
		return nil
	}
	turn.add(msg)
	if msg.Content != "" || msg.ReasoningContent != "" {
		s.publishDelta(events.Delta{
			SessionID: sessionID,
			UserSeq:   userSeq,
			Content:   msg.Content,
			Reasoning: msg.ReasoningContent,
		})
	}
	if _, err := s.flushAssistant(storeCtx, sessionID, turn, usage, false); err != nil {
		return err
	}
	return nil
}

// flushAssistant 合并并落库累积的助手消息。
//
// stopped 表示这一轮是被用户主动停止的；它随消息落库，
// 这样切会话/重启后仍能显示「已停止」，而不是默认成「完成」。
// 返回零值表示本轮没有需要落库的内容，调用方需自行区分。
func (s *Service) flushAssistant(
	ctx context.Context,
	sessionID string,
	turn *assistantTurn,
	usage *turnUsage,
	stopped bool,
) (store.Message, error) {
	if turn != nil && turn.previewSize() > 0 {
		// 主动停止时 ADK 可能没有交付正式流，此时只落库已展示的文字。
		turn.add(&schema.Message{Role: schema.Assistant, Content: turn.previewText.String(), ReasoningContent: turn.previewReasoning.String()})
		turn.discardPreview()
	}
	if turn == nil || !turn.pending() {
		return store.Message{}, nil
	}

	merged, err := schema.ConcatMessages(turn.chunks)
	if err != nil {
		return store.Message{}, fmt.Errorf("合并助手消息失败：%w", err)
	}
	if merged == nil {
		return store.Message{}, nil
	}
	// 模型用量属于这一条消息，随它一起落库。
	usage.collect(merged.ResponseMeta)
	if merged.Content == "" && merged.ReasoningContent == "" && len(merged.ToolCalls) == 0 {
		return store.Message{}, nil
	}

	// 写「自上次落库以来的增量」而不是当时的总和：
	// 同一回合的多次模型调用各落一行，写总和会让同一批 token 被重复计入。
	promptTokens, completionTokens, cachedTokens := usage.takePending()
	anchor, estimatedReply := agent.ContextTokenUsage(merged)
	if usage.native != nil {
		anchor = int(usage.native.contextUsed.Load())
	}
	stored, err := s.store.AppendMessage(ctx, provider.WithResponseUsage(store.Message{
		ID:               uuid.NewString(),
		SessionID:        sessionID,
		Role:             string(schema.Assistant),
		Content:          merged.Content,
		Reasoning:        merged.ReasoningContent,
		ToolCalls:        toStoreToolCalls(merged.ToolCalls),
		ResponseTail:     provider.ResponseTail(merged),
		PromptTokens:     promptTokens,
		ContextTokens:    &anchor,
		CompletionTokens: completionTokens,
		CachedTokens:     cachedTokens,
		Stopped:          stopped,
	}, merged))
	if err != nil {
		// 不清空 chunks：写失败时保留内容，调用方还能在收尾阶段重试一次。
		return store.Message{}, err
	}
	// 只有真的写进去才可以丢弃累积片段。
	turn.content.WriteString(merged.Content)
	turn.reasoning.WriteString(merged.ReasoningContent)
	turn.last = stored
	turn.chunks = nil
	turn.output = agent.TextCounter{}
	if usage.native != nil {
		// The thread observer already settled costs, even when no assistant row exists.
		usage.context = usage.native.contextUsed.Load()
		return stored, nil
	}
	beforeReply := usage.context
	source := "estimated"
	if anchor > 0 && !stopped {
		usage.context = int64(anchor)
		source = "reported"
		if estimatedReply {
			source = "mixed"
		}
	} else {
		usage.context += int64(agent.EstimateMessageTokens(merged))
	}
	if usage.breakdown != nil {
		if input := usage.breakdown.Load(); input != nil {
			b := *input
			addMessageTokens(&b, merged)
			b.SnapshotUsed, b.Source = usage.context, source
			s.saveBreakdown(ctx, sessionID, b)
		}
	}
	// 工具调用交给下一次 BeforeModel；本次请求刚压缩过且摘要本身仍超限时不重复压缩。
	usage.compactAfterReply = len(merged.ToolCalls) == 0 && beforeReply < usage.threshold && usage.context >= usage.threshold
	s.publishUsage(ctx, sessionID, *usage)
	return stored, nil
}

// turnUsage 汇总本轮模型回报的 token 用量。
type turnUsage struct {
	native     *codexProgress
	breakdown  *atomic.Pointer[store.ContextBreakdown]
	video      *sync.Map
	prompt     int64
	completion int64
	cached     int64
	// context 是当前请求的水位；模型回报后用最新值校准，不取整轮最大值。
	context           int64
	threshold         int64
	lastToolSeq       int64 // 迭代器已消费并持久化的最后一条工具结果
	compactAfterReply bool
	flushedPrompt     int64
	flushedCompletion int64
	flushedCached     int64
}

// collect 累加一条回复的用量；未回报时不做任何改动。
func (u *turnUsage) collect(meta *schema.ResponseMeta) {
	if u.native != nil || meta == nil || meta.Usage == nil {
		return
	}
	u.prompt += int64(meta.Usage.PromptTokens)
	u.completion += int64(meta.Usage.CompletionTokens)
	u.cached += int64(meta.Usage.PromptTokenDetails.CachedTokens)
}

// takePending 返回尚未入库的输入、输出和缓存 token 增量。
func (u *turnUsage) takePending() (int64, int64, int64) {
	prompt := u.prompt - u.flushedPrompt
	completion := u.completion - u.flushedCompletion
	cached := u.cached - u.flushedCached
	if prompt < 0 {
		prompt = 0
	}
	if completion < 0 {
		completion = 0
	}
	if cached < 0 {
		cached = 0
	}
	u.flushedPrompt = u.prompt
	u.flushedCompletion = u.completion
	u.flushedCached = u.cached
	return prompt, completion, cached

}

// empty 判断本轮是否没有用量信息。
func (u turnUsage) empty() bool {
	return u.prompt == 0 && u.completion == 0
}

// logUsage 在回合结束时只记录一次累计用量，不再覆盖实时水位。
func (s *Service) logUsage(sessionID string, usage turnUsage) {
	if usage.empty() {
		return
	}
	// 记录本次请求的真实用量：与估算值对照才能看出估算偏差，
	// 也才能回答「压缩为什么没触发」。
	// total 为本轮增量之和，网关未回报 total_tokens 时它仍是可用的估值。
	s.recorder.Write(reqlog.Entry{
		Kind:             reqlog.KindUsage,
		SessionID:        sessionID,
		PromptTokens:     usage.prompt,
		CompletionTokens: usage.completion,
		TotalTokens:      usage.prompt + usage.completion,
	})
}

// toStoreToolCalls 把内核的工具调用转成持久化表示。
func toStoreToolCalls(calls []schema.ToolCall) []store.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]store.ToolCall, 0, len(calls))
	for _, call := range calls {
		out = append(out, store.ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
			Replay:    provider.ToolReplay(call.Extra),
		})
	}
	return out
}

// consumeTool 处理工具结果：流式结果合并成一条消息再落库。
func (s *Service) consumeTool(ctx context.Context, sessionID string, variant *adk.MessageVariant, usage *turnUsage) error {
	if !variant.IsStreaming {
		if variant.Message == nil {
			return nil
		}
		return s.persistTool(ctx, sessionID, variant.Message, usage)
	}

	reader := variant.MessageStream
	if reader == nil {
		return nil
	}
	reader.SetAutomaticClose()
	defer reader.Close()

	var chunks []*schema.Message
	for {
		chunk, err := reader.Recv()
		if err != nil {
			if endErr := endOfStream(err); endErr != nil {
				return endErr
			}
			break
		}
		if chunk == nil {
			continue
		}
		chunks = append(chunks, chunk)
	}
	if len(chunks) == 0 {
		return nil
	}

	merged, err := schema.ConcatMessages(chunks)
	if err != nil {
		return fmt.Errorf("chat: merge tool message: %w", err)
	}
	return s.persistTool(ctx, sessionID, merged, usage)
}

// endOfStream 区分正常结束与真实错误。
func endOfStream(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// isCanceled 判断错误是否来自用户主动停止。
func isCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}

// persistTool 持久化一次工具执行结果。
//
// 工具进度已由 agent 层的回调实时推送给前端，这里不再重复发事件。
func (s *Service) persistTool(ctx context.Context, sessionID string, msg *schema.Message, usage *turnUsage) error {
	row := store.Message{
		ID:         uuid.NewString(),
		SessionID:  sessionID,
		Role:       string(schema.Tool),
		Content:    msg.Content,
		ToolName:   msg.ToolName,
		ToolCallID: msg.ToolCallID,
	}
	if usage.video != nil && msg.ToolName == media.ToolReadVideo {
		if entry, ok := usage.video.LoadAndDelete(msg.ToolCallID); ok {
			video := entry.(*schema.Message)
			usage.collect(video.ResponseMeta)
			row.PromptTokens, row.CompletionTokens, row.CachedTokens = usage.takePending()
			row = provider.WithResponseUsage(row, video)
		}
	}
	stored, err := s.store.AppendMessage(ctx, row)
	if err != nil {
		return err
	}
	usage.lastToolSeq = stored.Seq
	return nil
}

// emitToolStart 推送工具开始执行的快照。
//
// 审批弹窗会在随后弹出，因此这里先让界面出现一行「运行中」，
// 用户就能看出卡住的是哪一次调用。
// CallID 必须原样带上：前端会用它把快照对回历史里的那次调用，
// 重挂载后 Index 不再可靠。
func (s *Service) emitToolStart(ctx context.Context, sessionID string, userSeq int64, call agent.ToolCallEvent) {
	s.emitRunTool(toolStartSnapshot(sessionID, userSeq, call))
}

func toolStartSnapshot(sessionID string, userSeq int64, call agent.ToolCallEvent) events.Tool {
	return events.Tool{
		SessionID: sessionID,
		UserSeq:   userSeq,
		CallID:    call.CallID,
		Index:     call.Index,
		ToolName:  call.Name,
		Arguments: call.Arguments,
		Status:    events.ToolStatusRunning,
	}
}

// emitToolEnd 推送工具结束的快照，包含输出与结局。
func (s *Service) emitToolEnd(ctx context.Context, sessionID string, userSeq int64, call agent.ToolCallEvent) {
	s.emitRunTool(toolEndSnapshot(sessionID, userSeq, call))
}

func toolEndSnapshot(sessionID string, userSeq int64, call agent.ToolCallEvent) events.Tool {
	snapshot := events.Tool{
		SessionID:  sessionID,
		UserSeq:    userSeq,
		CallID:     call.CallID,
		Index:      call.Index,
		ToolName:   call.Name,
		Arguments:  call.Arguments,
		Content:    call.Output,
		Status:     events.ToolStatusOK,
		DurationMs: call.Duration.Milliseconds(),
	}
	switch {
	case call.Stopped:
		// 整轮被停止导致工具终止：不是工具自己的失败，也不是单次取消。
		// 快照为 interrupted，与落库的 interruptedToolResult 语义一致，
		// 这样界面当下与重挂载后看到的都是「已中断」。
		snapshot.Status = events.ToolStatusInterrupted
		snapshot.Content = ""
		snapshot.Error = ""
	case call.Err != nil || call.Failed:
		snapshot.Status = events.ToolStatusError
		snapshot.Error = toolErrorText(call)
		// 报错时 Content 留空：失败文本已以 ToolFailureMarker 前缀回传给模型，
		// 界面上只需要一处原因，两处显示同一句话只会增噪。
		snapshot.Content = ""
	case call.Cancelled:
		// 单次取消不是失败：内容就是固定文案，不必另外报错。
		snapshot.Status = events.ToolStatusCancelled
	case call.Denied:
		snapshot.Status = events.ToolStatusDenied
	}
	return snapshot
}

// toolErrorText 把一次失败的结局折成界面可读的一句原因。
//
// 工具自失败时 Err 与 Output 都有（后者是回传给模型的文本），取 Err 更短；
// 只有 Err 缺失时才用 Output，避免界面出现一张没有任何原因的失败卡片。
func toolErrorText(call agent.ToolCallEvent) string {
	if call.Err != nil {
		return call.Err.Error()
	}
	return call.Output
}

// emitSummaryIfChanged 仅在摘要边界确实前移时推送压缩事件。
//
// 摘要由中间件负责写入存储，这里只回读真实落库结果，不做任何推测。
func (s *Service) emitSummaryIfChanged(ctx context.Context, sessionID string, before store.SessionSummary) {
	after, err := s.store.LoadSummary(ctx, sessionID)
	if err != nil {
		s.emitError(sessionID, err)
		return
	}
	if after.CoveredUntil() <= before.CoveredUntil() {
		return
	}
	s.emitter.Emit(events.NameAgentSummarize, events.Summarize{
		SessionID:       sessionID,
		Summary:         after.Summary,
		SummarizedUntil: after.CoveredUntil(),
	})
}

// commandShell 读取持久化的 shell ID。
//
// 读失败不阻断本轮：shell 目录为空时工具会回落到平台默认。
// 但 shell 目录真正为空（一个都解析不到）时，bash 工具会直接报错，
// 不会静默拿一个不存在的路径去 spawn。
func (s *Service) commandShell(ctx context.Context) string {
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return ""
	}
	return settings.CommandShell
}

// ShellCatalog 返回当前平台可用的 shell 目录及生效项。
//
// 每次调用都重新探测（不缓存）：装/卸 shell 后打开设置页就应当看到真实状态。
func (s *Service) ShellCatalog(ctx context.Context) (shell.Catalog, error) {
	return shell.CatalogQuery(s.commandShell(ctx)), nil
}

// buildAgent 按会话选择的供应商与模型装配 Agent。
func (s *Service) buildAgent(ctx context.Context, session store.Session, reasoning, workDir string, mcpConnections []*mcpConnection, policy extensionPolicy, input store.Message, prepared *turnModel, searches *searchTurn, steering *steeringDelivery) (adk.Agent, error) {
	userSeq := input.Seq
	creds, model := prepared.creds, prepared.model
	native := creds.Protocol == config.ProtocolCodexCLI
	// 对话与摘要都只重试失败的模型请求，不重跑整个回合或压缩流程。
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	trace := requestTrace{Entry: reqlog.Entry{Kind: reqlog.KindRun, SessionID: session.ID, Seq: userSeq, Detail: "chat"}}
	retryPolicy := s.modelRetryPolicy(session.ID, settings)
	s.trackRequests(&retryPolicy, &trace, session.ProviderID, creds)
	onRetry := retryPolicy.OnRetry
	retryPolicy.OnRetry = func(attempt, max int, err error, wait time.Duration) {
		if searches != nil {
			searches.finish("retried")
		}
		onRetry(attempt, max, err, wait)
	}
	retryPolicy.OnPreview = func(streamCtx context.Context, chunk *schema.Message) {
		_ = adk.SendEvent(streamCtx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: streamPreview{chunk: chunk}}})
	}

	contextTokens := effectiveContextTokens(settings.ContextTokens, model.ContextWindow)
	loader := media.NewLoader()
	steering.remaining, steering.limit, steering.pending = settings.MaxIterations, contextTokens, loader.Peek
	// 工具集：内置工具 + 因项目/全局配置而生效的 MCP 工具 + read_skill
	// + 按模型能力动态注册的 read_img / read_video / read_audio。
	// shell 只读一次并同时传给前台与后台：两处各读一次会在
	// 「读完之后设置被改」的窗口里拿到不同的值，而模型只看见一份描述。
	shellID := s.commandShell(ctx)
	var agentTools []agent.Tool
	if !native {
		todos, err := s.sessionTodoList(ctx, session.ID)
		if err != nil {
			return nil, err
		}
		agentTools = tools.Builtin(tools.BuiltinOptions{
			WorkDir:             workDir,
			ShellID:             shellID,
			Todos:               todos,
			Snapshots:           s.snapshots,
			SessionID:           session.ID,
			OnTodosChanged:      func(items []tools.TodoItem) { s.emitTodos(session.ID, items) },
			TurnSeq:             userSeq,
			OnCommandDiagnostic: s.logCommandDiagnostic,
		})
	}
	prefs, err := s.sessionPreferences(ctx, session.ID)
	if err != nil {
		return nil, err
	}

	var skillList []skills.Skill
	if !native {
		var skillErrs []error
		skillList, skillErrs = s.loadSkills(workDir, policy)
		if len(skillErrs) > 0 {
			// 坏技能只跳过它自己，但必须让用户看见，不能静静失效。
			for _, skillErr := range skillErrs {
				s.emitError(session.ID, skillErr)
			}
		}
		if len(skillList) > 0 {
			agentTools = append(agentTools, skills.Tool(skillList))
		}
	}
	sections, err := s.chatInstructions(ctx, session.ID, workDir, prefs, skillList, input.Role == store.RoleTask, creds)
	if err != nil {
		return nil, err
	}
	instruction := sections.text()
	retryPolicy.Observe = s.trackBreakdown(ctx, session.ID, prepared, sections, instruction, retryPolicy.Observe)

	chatModel, extraPromptTokens := conversationModel(prepared.client, creds, retryPolicy, instruction)
	if prepared.clock != nil {
		extraPromptTokens += agent.EstimateMessageTokens(schema.UserMessage(creds.UserInstructionPrefix() + provider.TimeReminderSample()))
	}
	steering.extraPromptTokens = extraPromptTokens
	// 管理端工具：让模型自己增删改 MCP 配置与技能包（含整块导入）。
	// 它们改的是用户环境里的配置，因此全部按 PolicyWrite 走审批。
	if !native {
		agentTools = append(agentTools, s.managementTools(ctx, session.ID, policy, skillList)...)
	}

	// 后台命令：与 bash 共用审批档位与同一个 shell，但不阻塞本轮对话。
	target := s.taskTargetFor(session.ID, input.ID)
	agentTools = append(agentTools, tools.BackgroundToolsWithDiagnostics(workDir, shellID, s.processManagerFor(session.ID), target.originID, target.command, session.ID, userSeq, s.logCommandDiagnostic)...)

	// 问答选项与子代理：都是让模型能主动向「外部」请求信息或扩展算力。
	s.mu.Lock()
	askTurn := store.SessionAsk{InputID: input.ID, ModelID: session.ModelID, Reasoning: reasoning}
	if run := s.sessions[session.ID]; run != nil {
		askTurn.NativeTools = run.target.NativeTools
	}
	s.mu.Unlock()
	agentTools = append(agentTools, sessionAskTool(ctx, s.asker, session.ID, askTurn))
	if prepared.clock != nil {
		agentTools = append(agentTools, prepared.clock.tools()...)
	}
	agentTools = append(agentTools, s.subAgentTools(ctx, target, workDir, shellID, settings)...)

	// 媒体工具只根据模型声明的能力注册：不支持的模态连工具名都不会出现。
	//
	// 还要再按协议收窄：Anthropic 适配器只处理图片（ImageURL）部分，
	// 视频与音频部分它不认识，注进去只会换来一个请求失败。
	items, err := prepared.codexMedia().toolItems(input.Attachments)
	if err != nil {
		return nil, err
	}
	steering.files = &turnAttachments{files: s.files, items: items}
	mediaOptions := media.Options{
		Loader: loader, Attachments: steering.files, DeduplicateAttachments: true,
		Workspace: workspaceReader{workDir: workDir},
	}
	if native {
		// 图片用原生 view_image。音频优先用本轮原件，其他路径与普通会话一样读工作区。
		mediaOptions.Attachments = codexToolFiles{steering.files}
		mediaOptions.ValidateAudio = validateCodexAudio
		agentTools = append(agentTools, media.Tools([]string{config.CapabilityAudio}, mediaOptions)...)
	} else {
		agentTools = enabledSystemTools(agentTools, prefs)
		agentTools = append(agentTools, modelMediaTools(creds, model.Capabilities, mediaOptions, &prepared.videoUsage)...)
	}
	if input.Role == "user" {
		generated, err := s.generationTools(ctx, session.ID, workDir, steering.files)
		if err != nil {
			return nil, fmt.Errorf("读取生成工具配置：%w", err)
		}
		agentTools = append(agentTools, generated...)
	}
	for _, connection := range mcpConnections {
		enabled := func(info mcps.ToolInfo) bool { return policy.tool(connection.config, info.Name).Enabled }
		agentTools = append(agentTools, connection.registry.FilteredAgentTools(ctx, enabled)...)
	}
	var summaryTrace requestTrace
	options := agent.Options{
		NativeContext:     native,
		Model:             chatModel,
		Instruction:       instruction,
		ExtraPromptTokens: extraPromptTokens,
		MaxIterations:     settings.MaxIterations,
		ContextTokens:     contextTokens,
		TranscriptPath:    s.transcriptPath(session.ID),
		OnEstimate: func(estimateCtx context.Context, event agent.EstimateEvent) {
			// 估算来自 Agent 生产端，按 ADK 事件序列交给消费端刷新界面。
			_ = adk.SendEvent(estimateCtx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: event}})
			s.recorder.WriteContext(reqlog.ContextEntry{SessionID: session.ID, Phase: "preflight", Purpose: "chat",
				Estimate: &reqlog.ContextEstimate{BaseTokens: event.BaseTokens, Estimated: event.Estimated, Threshold: event.Threshold, Messages: event.Messages}})
			s.recorder.Write(reqlog.Entry{
				Kind:       reqlog.KindEstimate,
				SessionID:  session.ID,
				Estimated:  event.Estimated,
				Threshold:  event.Threshold,
				BaseTokens: event.BaseTokens,
				Estimator:  event.Estimator,
				Messages:   event.Messages,
				Triggered:  &event.Triggered,
			})
		},
		Tools:    agentTools,
		Approver: s.approverFor(session),
		Cancels:  s.cancelsFor(session.ID),
		// 模态内容只在本轮请求前注入，不落库、不回放。
		PendingMedia: loader.Peek,
		Middlewares: []adk.ChatModelAgentMiddleware{
			&taskDelivery{service: s, sessionID: session.ID, limit: contextTokens, pending: loader.Peek, extraPromptTokens: extraPromptTokens, native: native},
			steering,
			media.NewInjectionHandler(loader),
		},
		// 在发起压缩的 goroutine 内成对写日志，避免异步消费 Before 事件时请求已经结束。
		OnSummaryStarted: func(messages int) {
			summaryTrace = requestTrace{Entry: reqlog.Entry{Kind: reqlog.KindSummarize, SessionID: session.ID, Seq: userSeq, Phase: "before", Detail: "auto", Messages: messages}}
			s.recorder.Write(summaryTrace.Entry)
		},
		OnSummarized: commitAutoSummary,
		OnSummaryFinished: func(messages int, err error) {
			summaryTrace.Messages = messages
			s.logSummaryResult(summaryTrace, err)
			s.finishCompaction(session.ID)
		},
		// 工具进度实时推送：开始→运行中，结束→带结局与耗时。
		OnToolStart: func(callbackCtx context.Context, call agent.ToolCallEvent) {
			s.emitToolStart(callbackCtx, session.ID, userSeq, call)
		},
		OnToolEnd: func(callbackCtx context.Context, call agent.ToolCallEvent) {
			if call.Denied || call.Cancelled || call.Failed {
				provider.MarkToolFailed(prepared.client, call.CallID)
			}
			s.emitToolEnd(callbackCtx, session.ID, userSeq, call)
		},
	}
	if !native {
		options.SummaryModel = s.summaryModel(session, reasoning, settings, false, &summaryTrace)
	}
	return agent.Build(ctx, options)
}

// 普通会话与调试共用协议限制。只有普通会话会把视频子请求的用量随工具消息落库。
func modelMediaTools(creds provider.Credentials, capabilities string, opts media.Options, usage *sync.Map) []agent.Tool {
	// 主控和隔离调试没有原生 view_image，图像和音频均通过宿主工具交付。
	if creds.Protocol == config.ProtocolCodexCLI {
		opts.ValidateAudio = validateCodexAudio
		return media.Tools([]string{config.CapabilityImage, config.CapabilityAudio}, opts)
	}
	if creds.Protocol == config.ProtocolOpenAIResponses {
		opts.ValidateAudio = provider.ValidateResponseAudio
		opts.InspectVideo = func(ctx context.Context, callID, mime, focus string, data []byte) (string, error) {
			video, err := provider.ReadResponseVideo(ctx, creds, mime, focus, data)
			if video != nil && usage != nil {
				usage.Store(callID, &schema.Message{ResponseMeta: video.ResponseMeta, Extra: video.Extra})
			}
			if err != nil {
				return "", err
			}
			return video.Content, nil
		}
	}
	return media.Tools(narrowCapabilities(creds.Protocol, capabilities), opts)
}

// narrowCapabilities 按协议去掉该适配器不支持的输入模态。
//
// 只做「减去」，不新增：能力声明仍以 models.capabilities 为准，
// 这里只把协议层根本发不出去的模态过滤掉，避免注册一个注定失败的工具。
func narrowCapabilities(protocol, capabilities string) []string {
	supported := config.SplitCapabilities(capabilities)
	protocol = config.Protocol(protocol)
	if !config.IsCLI(protocol) && protocol != config.ProtocolAnthropic && protocol != config.ProtocolDeepSeekResponses {
		return supported
	}
	out := make([]string, 0, len(supported))
	for _, name := range supported {
		if name == config.CapabilityVideo || (name == config.CapabilityAudio && protocol != config.ProtocolCodexCLI) {
			continue
		}
		out = append(out, name)
	}
	return out
}

// processManagerFor 返回本会话的后台命令管理器，必要时创建。
func (s *Service) processManagerFor(sessionID string) *process.Manager {
	s.mu.Lock()
	defer s.mu.Unlock()
	if manager, ok := s.procs[sessionID]; ok {
		return manager
	}
	var manager *process.Manager
	manager = process.NewObservedManager(func(task process.Task) {
		// 首个运行快照在登记后同步发出，覆盖整体停止恰好错过登记的窗口。
		if task.Status == process.StatusRunning && (s.closed.Load() || s.sessionHeld(sessionID)) {
			if _, err := manager.RequestStop(task.ID); err != nil {
				s.emitError(sessionID, fmt.Errorf("停止后台命令失败：%w", err))
			}
			return
		}
		if !s.closed.Load() {
			s.emitter.Emit(events.NameAgentCommand, commandSnapshot(sessionID, task))
		}
	})
	s.procs[sessionID] = manager
	return manager
}

// loadSkills 读取全局与项目技能。
//
// 技能不缓存：用户编辑 SKILL.md 后应该下一轮就生效，
// 读盘开销远小于一次模型调用。
func (s *Service) loadSkills(workDir string, policy extensionPolicy) ([]skills.Skill, []error) {
	items, errs := skills.LoadConfigured(s.cfg.DataDir, workDir)
	for i, item := range items {
		items[i].Disabled = !policy.skill(item).Enabled
	}
	return skills.Active(items), errs
}

// workspaceReader 把工作区文件暴露给 read_img/read_video/read_audio。
//
// 每次读现构造一个 Browser，而不是共享一个实例：
// Browser 把「当前工作目录」固化在字段里，共享会把会话目录泄漏成全局可变状态。
// 路径边界完全复用 tools.Browser，它自己会拒绝越界路径。
type workspaceReader struct {
	workDir string
}

// ReadRaw 读取工作区内的文件并返回原始字节。
func (w workspaceReader) ReadRaw(path string) (media.RawFile, error) {
	if strings.TrimSpace(w.workDir) == "" {
		return media.RawFile{}, fmt.Errorf("会话没有工作目录，无法读取工作区文件")
	}
	file, err := tools.NewBrowser(w.workDir).ReadRaw(path)
	if err != nil {
		return media.RawFile{}, err
	}
	return media.RawFile{
		Path:      file.Path,
		MimeType:  file.MimeType,
		Data:      file.Data,
		Size:      file.Size,
		Truncated: file.Truncated,
	}, nil
}

// turnAttachments 返回本轮可被 read_* 工具读取的附件。
//
// 数据目录原件只在所属轮次可读；跨轮复用通过工作区副本，不扩大原件访问范围。
func (s *Service) turnAttachments(ctx context.Context, sessionID string, userSeq int64) *turnAttachments {
	history, err := s.store.ListMessagesAfter(ctx, sessionID, userSeq-1)
	if err != nil {
		s.emitError(sessionID, err)
		return nil
	}
	if len(history) == 0 || history[0].Seq != userSeq || history[0].Role != string(schema.User) || len(history[0].Attachments) == 0 {
		return nil
	}
	return &turnAttachments{files: s.files, items: history[0].Attachments}
}

// turnAttachments 是一次对话轮次里可供 read_* 工具读取的附件集合。
type turnAttachments struct {
	files *attachments.Store
	mu    sync.RWMutex
	items []store.Attachment
}

// Codex can deliver steering independently of the ADK tool worker.
func (t *turnAttachments) add(items []store.Attachment) {
	if len(items) == 0 {
		return
	}
	t.mu.Lock()
	t.items = append(t.items, items...)
	t.mu.Unlock()
}

// AttachmentByPath 按消息里列出的路径查附件。
//
// 同时接受存储路径与文件名：模型可能把 path 写成展示用的文件名，
// 这只是一种寻址宽容，不扩大可读范围——两者都只在本轮附件内匹配。
func (t *turnAttachments) AttachmentByPath(want string) (store.Attachment, bool) {
	want = strings.TrimSpace(want)
	if want == "" {
		return store.Attachment{}, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, item := range t.items {
		if item.Path == want || item.WorkspacePath == want {
			return item, true
		}
	}
	for _, item := range t.items {
		if item.Name == want || filepath.Base(filepath.FromSlash(item.Path)) == want {
			return item, true
		}
	}
	return store.Attachment{}, false
}

// ReadAttachmentBytes 读出附件的原始字节。
func (t *turnAttachments) ReadAttachmentBytes(item store.Attachment) ([]byte, error) {
	return t.files.Read(item)
}

func (s *Service) sessionTodoList(ctx context.Context, sessionID string) (*tools.TodoList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if list, ok := s.todos[sessionID]; ok {
		return list, nil
	}
	var items []tools.TodoItem
	if err := s.store.LoadTodos(ctx, sessionID, &items); err != nil {
		return nil, fmt.Errorf("读取会话待办失败：%w", err)
	}
	list := tools.NewSessionTodoList(items, func(next []tools.TodoItem) error {
		if !slices.ContainsFunc(next, func(t tools.TodoItem) bool { return t.Status != tools.TodoCompleted }) {
			next = []tools.TodoItem{}
		}
		if err := s.store.SaveTodos(context.Background(), sessionID, next); err != nil {
			return fmt.Errorf("保存会话待办失败：%w", err)
		}
		return nil
	})
	s.todos[sessionID] = list
	return list, nil
}

func (s *Service) emitTodos(sessionID string, items []tools.TodoItem) {
	payload := make([]events.TodoItem, 0, len(items))
	for _, item := range items {
		payload = append(payload, events.TodoItem{
			ID:         item.ID,
			Content:    item.Content,
			ActiveForm: item.ActiveForm,
			Status:     item.Status,
		})
	}
	s.emitter.Emit(events.NameAgentTodos, events.Todos{SessionID: sessionID, Items: payload})
}

// instruction 读取会话当前的基本提示词与工作区规则。
func (s *Service) instruction(ctx context.Context, sessionID string) (string, error) {
	workDir, err := s.effectiveWorkDir(ctx, sessionID)
	if err != nil {
		return "", err
	}
	return s.sessionInstruction(ctx, sessionID, Instruction, workDir)
}

// 内置规则（含当轮工具约束）→ 会话选择 → 项目约定。每轮重新读取，未选时保留原格式。
func (s *Service) sessionInstruction(ctx context.Context, sessionID, base, workDir string) (string, error) {
	prefs, err := s.store.SessionPreferences(ctx, sessionID)
	if err != nil {
		return "", err
	}
	return s.configuredInstruction(ctx, sessionID, base, workDir, prefs)
}

func (s *Service) configuredInstruction(ctx context.Context, sessionID, base, workDir string, prefs store.SessionPreferences) (string, error) {
	sections, err := s.appendSessionInstructions(ctx, sessionID, workDir, prefs, promptSections{{Text: base}})
	if err != nil {
		return "", err
	}
	return sections.text(), nil
}

// approverFor 构造绑定到具体会话的审批回调。
func (s *Service) approverFor(session store.Session) agent.Approver {
	return func(ctx context.Context, req agent.ApprovalRequest) (agent.Decision, error) {
		return s.approver.request(ctx, session.ID, session.Approval, req)
	}
}

// credentials 组合会话选择对应的供应商与模型凭据。
func (s *Service) credentials(ctx context.Context, providerID, modelID, reasoning string) (provider.Credentials, store.Model, error) {
	if strings.TrimSpace(providerID) == "" {
		return provider.Credentials{}, store.Model{}, errors.New("这个会话还没有选择供应商，请在顶部选择模型")
	}
	if strings.TrimSpace(modelID) == "" {
		return provider.Credentials{}, store.Model{}, errors.New("这个会话还没有选择模型，请在顶部选择模型")
	}
	p, err := s.store.GetProvider(ctx, providerID)
	if err != nil {
		return provider.Credentials{}, store.Model{}, err
	}
	m, err := s.store.GetModel(ctx, modelID)
	if err != nil {
		return provider.Credentials{}, store.Model{}, err
	}
	if m.ProviderID != p.ID {
		return provider.Credentials{}, store.Model{}, fmt.Errorf(
			"模型%s不属于供应商%s，请重新选择模型", quoteValue(modelID), quoteValue(providerID))
	}
	creds := provider.FromStore(p, m, reasoning)
	if config.IsCLI(p.Protocol) {
		if p.Protocol == config.ProtocolCodexCLI {
			presets, err := s.store.ListModelCapabilityPresets(ctx)
			if err != nil {
				return provider.Credentials{}, store.Model{}, fmt.Errorf("读取 Codex 模型能力库失败：%w", err)
			}
			if preset := matchModelPreset(m.Name, presets); preset != nil {
				creds.CodexInputModalities = importModalities(*preset, config.NativeToolsFor(p.Protocol, p.BaseURL))
			}
		}
		settings, err := s.store.LoadSettings(ctx)
		if err != nil {
			return provider.Credentials{}, store.Model{}, fmt.Errorf("读取命令 Shell 设置失败：%w", err)
		}
		creds.CommandShell = settings.CommandShell
		creds.CLIDataDir = s.cfg.DataDir
		if id := p.Responses.CodexAccountID; id != "" {
			creds.CodexProfile, err = cli.ResolveCodexProfile(ctx, s.store, s.cfg.DataDir, id)
			if err != nil {
				return provider.Credentials{}, store.Model{}, err
			}
		}
	}
	return creds, m, nil
}

// verifySelection 校验模型归属及本次显式指定的推理档位。
func (s *Service) verifySelection(ctx context.Context, providerID, modelID, reasoning string) error {
	creds, m, err := s.credentials(ctx, providerID, modelID, reasoning)
	if err != nil {
		return err
	}
	return s.validateModelReasoning(ctx, creds.Protocol, m.Name, reasoning)
}

// 排队、引导和编辑都要在改变队列前检查数据和大小。
func validateAttachments(files []Attachment) error {
	_, err := inspectAttachments(files)
	return err
}

func inspectAttachments(files []Attachment) ([]store.Attachment, error) {
	var metadata []store.Attachment
	for _, item := range files {
		size, err := attachments.ValidatedSize(attachments.Input(item))
		if err != nil {
			return nil, err
		}
		file := store.Attachment{Name: item.Name, MimeType: attachments.MimeType(item.Name, item.MimeType), Bytes: size}
		switch attachments.KindOf(codexAttachmentMIME(file)) {
		case config.CapabilityAudio, config.CapabilityVideo:
			metadata = append(metadata, file)
		}
	}
	return metadata, nil
}

// ReadAttachment 把一条已落库的附件读成 data URL，供界面回放缩略图。
func (s *Service) ReadAttachment(item store.Attachment) (string, error) {
	return s.files.DataURL(item)
}

// AttachmentPath 返回附件在磁盘上的绝对路径。
//
// 供界面上的「复制文件路径」与「在系统中打开」使用；
// 路径越界由 attachments 包拒绝。
func (s *Service) AttachmentPath(path string) (string, error) {
	return s.files.AbsolutePath(path)
}

func (s *Service) PlanAttachmentDownload(name, path, dataURL string) (fileops.Download, error) {
	return s.files.PlanDownload(name, path, dataURL)
}

// saveAttachments 把待发送的附件落盘，返回它们的元信息。
//
// 落盘失败时把已写入的文件删掉，不留无主附件。
func (s *Service) saveAttachments(files []Attachment) ([]store.Attachment, error) {
	if len(files) == 0 {
		return nil, nil
	}
	saved := make([]store.Attachment, 0, len(files))
	for _, item := range files {
		stored, err := s.files.Save(attachments.Input{
			Name:       item.Name,
			MimeType:   item.MimeType,
			Base64Data: item.Base64Data,
		})
		if err != nil {
			for _, done := range saved {
				err = errors.Join(err, s.files.Remove(done))
			}
			return nil, err
		}
		saved = append(saved, stored)
	}
	return saved, nil
}

// defaultSelection 返回新建会话时应继承的供应商与模型。
func (s *Service) defaultSelection(ctx context.Context) (store.Session, error) {
	preferred, err := s.DefaultSessionModel(ctx)
	if err != nil {
		return store.Session{}, err
	}
	if preferred.ModelID != "" {
		return s.resolveDefaultSessionModel(ctx, preferred)
	}
	providers, err := s.store.ListProviders(ctx)
	if err != nil {
		return store.Session{}, err
	}
	if len(providers) == 0 {
		return store.Session{}, errors.New("还没有配置任何供应商，请先在「供应商」页添加一个")
	}
	for _, p := range providers {
		models, err := s.store.ListModels(ctx, p.ID)
		if err != nil {
			return store.Session{}, err
		}
		if len(models) == 0 {
			continue
		}
		return store.Session{ProviderID: p.ID, ModelID: models[0].ID}, nil
	}
	return store.Session{}, errors.New("供应商下还没有可用模型，请在「供应商」页里展开它，用「获取远端模型」或「手动添加」加一个")
}

// transcriptPath 返回会话的完整历史落盘路径。
func (s *Service) transcriptPath(sessionID string) string {
	return filepath.Join(s.cfg.DataDir, "transcripts", sessionID+".jsonl")
}

// defaultApproval 返回新建会话使用的审批档位。
func (s *Service) defaultApproval(ctx context.Context) (string, error) {
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return "", err
	}
	return config.NormalizeApproval(settings.DefaultApproval), nil
}

// effectiveWorkDir 返回会话实际使用的工作目录。
//
// 优先取会话创建时快照的值；会话值为空（旧数据）时回落到全局默认值。
// 目录被删除不是回落的理由：工具层必须显式报错，否则模型会静默操作到另一个目录。
func (s *Service) effectiveWorkDir(ctx context.Context, sessionID string) (string, error) {
	workDir, _, err := s.workDirWithSource(ctx, sessionID)
	return workDir, err
}

// defaultWorkDir 返回新建会话使用的默认工作目录。
//
// 优先取设置里的用户指定值，未设置时回落到启动参数/进程目录，
// 两者都为空时返回空串，由工具层拒绝所有路径操作。
func (s *Service) defaultWorkDir(ctx context.Context) (string, error) {
	workDir, _, err := s.workDirWithSource(ctx, "")
	return workDir, err
}

// workDirWithSource 返回目录及其来源，供 RuntimeInfo 展示。
//
// 这是工作目录的**唯一**计算入口：新增消费方向时必须走这里，
// 否则界面与工具会看到两份不一致的值。
func (s *Service) workDirWithSource(ctx context.Context, sessionID string) (string, string, error) {
	if sessionID != "" {
		session, err := s.store.GetSession(ctx, sessionID)
		if err != nil {
			return "", "", err
		}
		if session.WorkDir != "" {
			return session.WorkDir, "session", nil
		}
	}
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return "", "", err
	}
	if settings.WorkDir != "" {
		return settings.WorkDir, "settings", nil
	}
	return s.cfg.WorkDir, s.cfg.WorkDirSource, nil
}

// effectiveContextTokens 统一计算生效的上下文上限。
//
// 设置值优先，其次模型上下文窗口；两者都没给时回落到默认阈值。
// 返回 0 会让 eino 的 TriggerCondition 在构造阶段直接报错，
// 所以“模型窗口为 0”不能当成“不压缩”，必须有一个确定的阈值。
// RuntimeInfo 也用这一函数，保证界面显示的就是真正生效的值。
func effectiveContextTokens(settingsValue, modelWindow int) int {
	if settingsValue > 0 {
		return settingsValue
	}
	if modelWindow > 0 {
		return modelWindow
	}
	return config.DefaultContextTokens
}

// RuntimeInfo 是界面可见的运行期生效状态。
type RuntimeInfo struct {
	// DataDir 用于按本地数据库隔离侧栏项目偏好。
	DataDir string `json:"dataDir"`
	// WorkDir 是工具真正使用的工作目录。
	WorkDir string `json:"workDir"`
	// WorkDirSource 说明工作目录来源：session | settings | env | default.
	WorkDirSource string `json:"workDirSource"`
	// AgentsMDInjected 表示本轮会把工作区 AGENTS.md 注入系统提示词。
	AgentsMDInjected bool `json:"agentsMDInjected"`
	// AgentsMDPath 是注入的规则文件路径。
	AgentsMDPath string `json:"agentsMDPath"`
	// AgentsMDRunes 是实际注入的规则正文的 Unicode 字符数（不含首尾空白）。
	AgentsMDRunes int                      `json:"agentsMDRunes"`
	Preferences   store.SessionPreferences `json:"preferences"`
	CodexSandbox  *CodexSandboxState       `json:"codexSandbox,omitempty"`
	RuleFiles     []RuleStatus             `json:"ruleFiles"`
	SystemTools   []string                 `json:"systemTools"`
	PolishModelID string                   `json:"polishModelId"`
	// Codex 的 ContextTokens 是传给客户端的配置总量；其余协议使用本地生效窗口。
	// CompactionThreshold 仅适用于 Lathe 管理压缩的协议。
	ContextTokens       int   `json:"contextTokens"`
	ReasoningTokens     int64 `json:"reasoningTokens,omitempty"`
	CompactionThreshold int   `json:"compactionThreshold"`
}

// RuntimeInfo 返回当前生效的运行期参数，供界面展示。
//
// 这些值需要结合工作区规则文件、设置与会话模型计算，
// 确保界面看到的就是本轮注入与压缩真正使用的值。
func (s *Service) RuntimeInfo(ctx context.Context, sessionID string) (RuntimeInfo, error) {
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return RuntimeInfo{}, err
	}

	// 目录来源必须与 effectiveWorkDir 保持一致：界面显示的必须是工具真正使用的值。
	workDir, source, err := s.workDirWithSource(ctx, sessionID)
	if err != nil {
		return RuntimeInfo{}, err
	}

	info := RuntimeInfo{
		DataDir:       s.cfg.DataDir,
		WorkDir:       workDir,
		WorkDirSource: source,
		ContextTokens: effectiveContextTokens(settings.ContextTokens, 0),
	}
	// Native Codex owns auto-compaction. Its reported usable window is not the configured total.
	native := false
	if sessionID != "" {
		session, err := s.store.GetSession(ctx, sessionID)
		if err != nil {
			return RuntimeInfo{}, err
		}
		if session.ProviderID != "" {
			p, err := s.store.GetProvider(ctx, session.ProviderID)
			// 保留旧会话的历史与上下文信息；发起推理时由 credentials 明确报错。
			if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrProviderRetired) {
				return RuntimeInfo{}, err
			}
			native = p.Protocol == config.ProtocolCodexCLI
			if native {
				info.ContextTokens = 0 // 未选模型时不使用 Lathe 的全局压缩设置。
				enabled, err := s.store.CodexSandboxEnabled(ctx, session.ID, session.ProviderID)
				if err != nil {
					return RuntimeInfo{}, fmt.Errorf("读取 Codex 沙箱设置失败：%w", err)
				}
				info.CodexSandbox = &CodexSandboxState{ProviderID: session.ProviderID, Enabled: enabled}
			}
		}
		model, err := s.store.GetModel(ctx, session.ModelID)
		if err == nil {
			if native {
				info.ContextTokens = model.ContextWindow
				input, err := s.store.CodexInput(ctx, sessionID)
				if err != nil {
					return RuntimeInfo{}, err
				}
				if input.ID != "" {
					b, err := s.store.CodexCheckpoint(ctx, input, false)
					if err != nil {
						return RuntimeInfo{}, err
					}
					if b.ModelID == model.ID {
						info.ReasoningTokens = b.Reasoning
					}
				}
			} else {
				info.ContextTokens = effectiveContextTokens(settings.ContextTokens, model.ContextWindow)
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return RuntimeInfo{}, err
		}
	}
	if !native {
		info.CompactionThreshold = agent.CompactionThreshold(info.ContextTokens)
	}

	info.Preferences, err = s.sessionPreferences(ctx, sessionID)
	if err != nil {
		return RuntimeInfo{}, err
	}
	info.PolishModelID, err = s.effectivePolishModel(ctx, info.Preferences)
	if err != nil {
		return RuntimeInfo{}, err
	}
	if !native {
		info.SystemTools = slices.Clone(configurableTools)
	}
	rows, rules, err := s.resolveRules(info.Preferences, workDir)
	if err != nil {
		return RuntimeInfo{}, err
	}
	info.RuleFiles = rows
	info.Preferences.Rules = make([]store.InstructionFile, len(rows))
	for i, r := range rows {
		info.Preferences.Rules[i] = r.InstructionFile
		if r.Kind == "project" {
			info.AgentsMDPath = r.Path
		}
	}
	info.AgentsMDInjected = len(rules) != 0
	info.AgentsMDRunes = utf8.RuneCountInString(rules.text())
	return info, nil
}

// loadHistory 读取会话历史，并在存在摘要时把它放在历史最前面。
func (s *Service) loadHistory(ctx context.Context, sessionID string) ([]*schema.Message, error) {
	history, _, err := s.historySnapshot(ctx, sessionID)
	return history, err
}

func (s *Service) historySnapshot(ctx context.Context, sessionID string) ([]*schema.Message, int64, error) {
	summary, err := s.store.LoadSummary(ctx, sessionID)
	if err != nil {
		return nil, 0, err
	}
	messages, err := s.store.ListMessagesAfter(ctx, sessionID, summary.CoveredUntil())
	if err != nil {
		return nil, 0, err
	}
	through := summary.CoveredUntil()
	if len(messages) > 0 {
		through = messages[len(messages)-1].Seq
	}
	history, err := s.replayMessages(ctx, sessionID, summary, messages)
	return history, through, err
}

func (s *Service) replayMessages(ctx context.Context, sessionID string, summary store.SessionSummary, messages []store.Message) ([]*schema.Message, error) {
	history := make([]*schema.Message, 0, len(messages)+1)
	through := summary.CoveredUntil()
	if summary.Summary != "" {
		handoff := agent.ReplayedSummary(agent.SummaryForSession(summary.Summary, s.transcriptPath(sessionID)))
		if through > summary.SummarizedUntil {
			// 轮内交接沿用 Eino 的 user 角色。后续即使紧接助手/工具批次也有合法轮首，
			// 不需要把已压缩的提问或工具原文再拼回来。
			handoff.Role = schema.User
		}
		history = append(history, handoff)
	}
	// 只有历史确实带签名时才查询当前协议；旧库和普通文本回放不增加查询。
	var protocol string
	for pos, msg := range messages {
		if msg.Seq <= through || msg.Role == "tool" {
			continue
		}
		converted, err := s.toSchemaMessage(msg)
		if err != nil {
			return nil, err
		}
		// 数据库每个结果一行，协议中同批结果只占一条带来源说明的输入。
		if msg.Role == store.RoleTaskResult && pos > 0 && messages[pos-1].Seq > through &&
			(messages[pos-1].Role == store.RoleTask || messages[pos-1].Role == store.RoleTaskResult) {
			history[len(history)-1].Content += "\n\n" + converted.Content
			continue
		}
		if converted.Role == schema.Assistant && (len(msg.ResponseTail) != 0 || slices.ContainsFunc(msg.ToolCalls, func(call store.ToolCall) bool { return call.Replay != nil })) {
			if protocol == "" {
				session, err := s.store.GetSession(ctx, sessionID)
				if err != nil {
					return nil, err
				}
				protocol, err = s.providerProtocol(ctx, session.ProviderID)
				if err != nil {
					return nil, err
				}
			}
			provider.RestoreAssistantReplay(protocol, converted, msg)
		}
		history = append(history, converted)
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			end := pos + 1
			for end < len(messages) && messages[end].Role == "tool" {
				end++
			}
			for _, result := range pairedTools(msg, messages[pos+1:end]) {
				tool := schema.ToolMessage(result.Content, result.ToolCallID, schema.WithToolName(result.ToolName))
				history = append(history, tool)
			}
		}
	}
	s.logContextRange(sessionID, "replay", "", summary)
	return history, nil
}

// toSchemaMessage 把持久化消息还原为内核消息。
//
// 带附件的用户消息仍然是一条纯文本消息：正文不内联 base64，
// 而是在末尾追加一行附件清单（文件名、MIME、大小），
// 并把每个文件的路径写成 read_img / read_video / read_audio 可用的取值。
// 真正的模态内容由 media 中间件在本轮请求前注入。
func (s *Service) toSchemaMessage(msg store.Message) (*schema.Message, error) {
	switch schema.RoleType(msg.Role) {
	case schema.User, store.RoleSteer:
		m := schema.UserMessage(withAttachmentList(msg.Content, msg.Attachments))
		if len(msg.Attachments) > 0 {
			m.Extra = map[string]any{"lathe.nativeAttachments": attachmentList(msg.Content, msg.Attachments, codexNativeAttachments)}
		}
		return m, nil
	case store.RoleTask, store.RoleTaskResult:
		content, err := taskInput(msg)
		if err != nil {
			return nil, err
		}
		return schema.UserMessage(content), nil
	case schema.Assistant:
		assistant := schema.AssistantMessage(msg.Content, toSchemaToolCalls(msg.ToolCalls))
		// 只从有效前缀之后的请求恢复锚点，不用工具文本的本地估算反推 usage 是否可信。
		if msg.ContextTokens != nil {
			if *msg.ContextTokens > 0 {
				assistant.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: *msg.ContextTokens}}
			}
		} else if msg.PromptTokens > 0 {
			assistant.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{
				PromptTokens: int(msg.PromptTokens), CompletionTokens: int(msg.CompletionTokens),
			}}
		}
		return assistant, nil
	case schema.Tool:
		return schema.ToolMessage(msg.Content, msg.ToolCallID, schema.WithToolName(msg.ToolName)), nil
	default:
		return schema.SystemMessage(msg.Content), nil
	}
}

// withAttachmentList 在正文末尾追加本轮附件清单。
//
// 只写元数据：文件名、MIME、大小、路径，以及可调用的工具名。
// 回放只从元数据还原路径，绝不内联附件内容或为旧消息虚构工作区路径。
func withAttachmentList(content string, items []store.Attachment) string {
	return attachmentList(content, items, toolAttachments)
}

type attachmentMode int

const (
	toolAttachments attachmentMode = iota
	codexNativeAttachments
	codexIsolatedAttachments
)

func attachmentList(content string, items []store.Attachment, mode attachmentMode) string {
	if mode != toolAttachments {
		items = slices.DeleteFunc(slices.Clone(items), func(item store.Attachment) bool {
			return attachments.KindOf(codexAttachmentMIME(item)) == config.CapabilityVideo
		})
	}
	if len(items) == 0 {
		return content
	}

	var b strings.Builder
	b.WriteString(content)
	if strings.TrimSpace(content) != "" {
		b.WriteString("\n\n")
	}
	switch mode {
	case codexNativeAttachments:
		b.WriteString("附件（仅元数据；路径相对会话工作目录，后续轮次可复用。文本用原生文件工具，图片用 view_image，音频用 read_audio）：\n")
	case codexIsolatedAttachments:
		b.WriteString("附件（仅元数据；路径均相对会话工作目录。文本按提供的工具读取，图片用 read_img，音频用 read_audio，只读本次附件，原样传入 path）：\n")
	default:
		b.WriteString("附件（普通文件仅提供元数据，文本可用 read 读取；.lathe/attachments/ 下的路径相对会话工作目录，后续轮次可复用；图片、音频和视频按当前模型能力用对应工具读取）：\n")
	}
	for _, item := range items {
		name := item.Name
		if strings.TrimSpace(name) == "" {
			name = filepath.Base(filepath.FromSlash(item.Path))
		}
		fmt.Fprintf(&b, "- %s（%s，%s）", name, item.MimeType, humanSize(item.Bytes))
		if mode != toolAttachments && attachments.KindOf(codexAttachmentMIME(item)) == config.CapabilityAudio {
			if item.WorkspacePath == "" {
				b.WriteString("，没有工作区副本，如需读取请用户重新发送\n")
				continue
			}
			fmt.Fprintf(&b, "，path=%s，工具=%s\n", item.WorkspacePath, media.ToolReadAudio)
			continue
		}
		tool := toolNameForMime(item.MimeType)
		if mode == codexNativeAttachments {
			tool = ""
		}
		if item.WorkspacePath != "" {
			fmt.Fprintf(&b, "，path=%s", item.WorkspacePath)
			if tool != "" {
				fmt.Fprintf(&b, "，工具=%s", tool)
			}
		} else if tool != "" {
			fmt.Fprintf(&b, "，path=%s，工具=%s（旧附件，仅原轮次可用，后续读取请重新发送）", item.Path, tool)
		} else {
			b.WriteString("，没有工作区副本，如需读取请用户重新发送")
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// toolNameForMime 返回打开该类型附件应使用的工具名。
func toolNameForMime(mimeType string) string {
	switch attachments.KindOf(mimeType) {
	case config.CapabilityImage:
		return media.ToolReadImage
	case config.CapabilityVideo:
		return media.ToolReadVideo
	case config.CapabilityAudio:
		return media.ToolReadAudio
	default:
		return ""
	}
}

// humanSize 把字节数写成易读名字。
func humanSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	if bytes < unit*unit {
		return fmt.Sprintf("%.1f KB", float64(bytes)/unit)
	}
	return fmt.Sprintf("%.1f MB", float64(bytes)/(unit*unit))
}

// toSchemaToolCalls 把持久化的工具调用还原为内核表示。
//
// 回放历史时若丢掉 tool_calls，随后的 tool 消息将无法配对，
// 上游模型接口会直接以协议错误拒绝请求。
func toSchemaToolCalls(calls []store.ToolCall) []schema.ToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]schema.ToolCall, 0, len(calls))
	for _, call := range calls {
		out = append(out, schema.ToolCall{
			ID:   call.ID,
			Type: "function",
			Function: schema.FunctionCall{
				Name:      call.Name,
				Arguments: call.Arguments,
			},
		})
	}
	return out
}

// WriteTranscript 把会话消息写入 jsonl，供摘要文本引用回读。
func (s *Service) WriteTranscript(ctx context.Context, sessionID string) error {
	messages, err := s.store.ListMessages(ctx, sessionID)
	if err != nil {
		return err
	}

	path := s.transcriptPath(sessionID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("chat: create transcript dir: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("chat: open transcript: %w", err)
	}
	defer file.Close()

	encoder := json.NewEncoder(file)
	for _, msg := range messages {
		if err := encoder.Encode(msg); err != nil {
			return fmt.Errorf("chat: write transcript: %w", err)
		}
	}
	return nil
}

// emitError 推送错误事件。
func (s *Service) emitError(sessionID string, err error) {
	s.emitter.Emit(events.NameAgentError, events.Error{
		SessionID: sessionID,
		Message:   err.Error(),
	})

}

// LogMicrophoneDiagnostic 仅供桌面宿主复用当前数据目录的诊断日志，不是前端绑定。
func (s *Service) LogMicrophoneDiagnostic(entry reqlog.DiagnosticEntry) {
	entry.Kind = "microphone"
	s.recorder.WriteDiagnostic(entry)
}

// logCommandDiagnostic 只记录命令的阶段、状态和关联标识，不接收命令正文、
// 工具参数或命令输出，保证诊断日志不能变成工作区内容的副本。
func (s *Service) logCommandDiagnostic(_ context.Context, event tools.CommandDiagnostic) {
	var code *int
	if event.Phase == "exit" {
		code = &event.ExitCode
	}
	s.recorder.WriteDiagnostic(reqlog.DiagnosticEntry{
		Kind:         "command",
		Background:   event.Background,
		Phase:        event.Phase,
		SessionID:    event.SessionID,
		TurnSeq:      event.TurnSeq,
		ToolCallID:   event.ToolCallID,
		RequestID:    event.RequestID,
		Outcome:      event.Outcome,
		DurationMs:   event.Duration.Milliseconds(),
		ExitCode:     code,
		TimeoutMs:    event.Timeout.Milliseconds(),
		TreeAttached: &event.TreeAttached,
		ErrorCode:    event.ErrorCode,
	})
}

func (s *Service) modelRetryPolicy(sessionID string, settings store.Settings) provider.RetryPolicy {
	policy := requestRetryPolicy(settings)
	policy.OnRetry = func(attempt, max int, err error, wait time.Duration) {
		s.emitRetry(sessionID, attempt, max, err, wait)
	}
	policy.OnRecovered = func() {
		s.clearRetries(sessionID)
		s.emitter.Emit(events.NameAgentRetryOK, events.RetryOK{SessionID: sessionID})
	}
	return policy
}

func requestRetryPolicy(settings store.Settings) provider.RetryPolicy {
	return provider.RetryPolicy{
		Max:   settings.RetryMax,
		Delay: time.Duration(settings.RetryDelayMs) * time.Millisecond,
	}
}

// SessionRetries 返回独立快照，切换面板不会中断后台请求或丢失失败详情。
func (s *Service) SessionRetries(sessionID string) []events.Retry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]events.Retry(nil), s.retries[sessionID]...)
}

func (s *Service) clearRetries(sessionID string) {
	s.mu.Lock()
	delete(s.retries, sessionID)
	s.mu.Unlock()
}

// emitRetry 推送一次「请求失败、即将重试」。
func (s *Service) emitRetry(sessionID string, attempt, max int, cause error, wait time.Duration) {
	reason := "请求失败"
	if cause != nil {
		reason = errorText(cause)
	}
	item := events.Retry{
		SessionID:   sessionID,
		Attempt:     attempt,
		MaxAttempts: max,
		Error:       reason,
		DelayMs:     wait.Milliseconds(),
		At:          time.Now().UnixMilli(),
	}
	s.mu.Lock()
	if attempt == 1 {
		delete(s.retries, sessionID)
	}
	s.retries[sessionID] = append(s.retries[sessionID], item)
	s.mu.Unlock()
	s.emitter.Emit(events.NameAgentRetry, item)
}
