// Package events 定义推送给前端的事件载荷。
//
// 前端不接触 eino 类型，只消费这里的结构。
package events

import "lathe/internal/config"

// 事件名，与前端订阅保持一一对应。
const (
	NameControlBackground     = "control:background"
	NameControlWindowHidden   = "control:window-hidden"
	NameControlHistoryChanged = "control:history-changed"
	NameCLIChecked            = "cli:checked"
	NameAgentDelta            = "agent:delta"
	NameAgentUser             = "agent:user"
	NameAgentCommand          = "agent:command"
	NameAgentTask             = "agent:task"
	NameAgentSubagent         = "agent:subagent"
	NameSubagentDebug         = "subagent:debug"
	NameAgentTool             = "agent:tool"
	NameAgentSearch           = "agent:search"
	NameAgentDone             = "agent:done"
	NameAgentError            = "agent:error"
	NameGenerationWarning     = "generation:warning"
	NameAgentSummarize        = "agent:summarize"
	NameAgentApproval         = "agent:approval"
	NameAgentApprovalClosed   = "agent:approval-closed"
	NameAgentUsage            = "agent:usage"
	NameAgentTodos            = "agent:todos"
	// NameAgentAsk 是一次带选项的提问，等待用户选择后才继续。
	NameAgentAsk = "agent:ask"
	// NameAgentCompacting 表示压缩已开始（自动或手动），供界面展示进度。
	NameAgentCompacting = "agent:compacting"
	// NameAgentQueued 表示消息已进入排队或作为引导插队，等当前回合结束后执行。
	NameAgentQueued = "agent:queued"
	// NameAgentRetry 表示一次模型请求失败，即将在 delayMs 后重试。
	//
	// 它是「当前这一轮」的状态：成功或最终失败后不再发送，
	// 下一次重试属于新的一轮，抽屉随之重建。
	NameAgentRetry = "agent:retry"
	// NameAgentRetryOK 表示重试后请求成功，界面据此销毁重试抽屉。
	NameAgentRetryOK = "agent:retry-ok"
)

// 工具调用的状态取值。
const (
	// ToolStatusRunning 表示已开始执行（含等待审批）。
	ToolStatusRunning = "running"
	// ToolStatusOK 表示执行完成。
	ToolStatusOK = "ok"
	// ToolStatusDenied 表示被用户拒绝，未真正执行。
	ToolStatusDenied = "denied"
	// ToolStatusError 表示这一次调用失败了，回合仍然继续。
	//
	// 失败文本（以 agent.ToolFailureMarker 开头）会作为工具结果回传给模型，
	// 让它自行纠正参数；它不再意味着整轮被中断。
	ToolStatusError = "error"
	// ToolStatusInterrupted 表示本轮被停止或失败，这次调用没有拿到结果。
	//
	// 与 denied 区分：denied 是用户明确拒绝，interrupted 是回合被中止。
	ToolStatusInterrupted = "interrupted"
	// ToolStatusCancelled 表示用户单独取消了这一次工具调用，回合继续跑。
	//
	// 与 interrupted 区分：interrupted 是整轮不再继续，cancelled 只止住这一次调用，
	// 模型会拿到「用户手动取消」并自行继续。
	ToolStatusCancelled = "cancelled"
)

// Search 是一次模型请求内原生搜索的累计快照，同一 ID 的新版本替换上一份。
type Search struct {
	SessionID string       `json:"sessionId"`
	UserSeq   int64        `json:"userSeq"`
	Search    SearchRecord `json:"search"`
}

// CodexControl 只描述当前卡片的可用操作，不向界面暴露终端进程标识。
type CodexControl struct {
	TurnID string `json:"turnId"`
	Action string `json:"action"`
}

const (
	CodexCancel     = "cancel"
	CodexCancelling = "cancelling"
	CodexStopTurn   = "stopTurn"
)

// SearchRecord 随消息保存，不含会话标识和供应商原始对象。
type SearchRecord struct {
	ID    string        `json:"id"`
	Codex *CodexControl `json:"codex,omitempty"`
	// Segment 是首次发起检索时本轮已有的引导数；分支重排消息序号不影响它。
	Segment   int          `json:"segment"`
	Revision  int          `json:"revision"`
	Status    string       `json:"status"` // running / ok / error / interrupted / retried
	Steps     []SearchStep `json:"steps,omitempty"`
	Pages     []SearchLink `json:"pages,omitempty"`
	Citations []SearchLink `json:"citations,omitempty"`
	Error     string       `json:"error,omitempty"`
}

type SearchStep struct {
	Kind  string `json:"kind"` // search / open_page / find_in_page / read_link
	Query string `json:"query,omitempty"`
	URL   string `json:"url,omitempty"`
}

type SearchLink struct {
	Title string `json:"title"`
	URL   string `json:"url"`

	// RefIDs 仅含能明确关联此 URL 的正文引用标识；旧记录及无标识来源留空。
	RefIDs []string `json:"refIds,omitempty"`
}

// Delta 是模型输出的增量文本。
type Delta struct {
	Revision uint64 `json:"revision,omitempty"`
	// Replace 用已完成请求的前缀替换当前回合的临时正文和思考，保留工具卡片。
	Replace   bool   `json:"replace,omitempty"`
	SessionID string `json:"sessionId"`
	// UserSeq 标识发起本轮生成的用户消息，用于前端跨回合关联实时事件。
	UserSeq int64  `json:"userSeq,omitempty"`
	Content string `json:"content"`
	// Reasoning 是模型返回的思考内容（若供应商支持）。
	Reasoning string `json:"reasoning,omitempty"`
	// ContextUsed 为流式生成中的临时估算，最终由 Usage 校准。
	ContextUsed int64 `json:"contextUsed,omitempty"`
}

// SteeringBoundary 标记轮内输入到达时已经发出的内容。文字位置按前端的 UTF-16
// 码元计算，工具按第一次出现计数。零值也表示有效分界。
type SteeringBoundary struct {
	Content   int `json:"content"`
	Reasoning int `json:"reasoning"`
	Tools     int `json:"tools"`
	Searches  int `json:"searches"`
}

// AssistantSegment 只含上次引导后已确认的助手文字。切回会话时可能漏收部分预览，
// 在下一次引导处补全这一段，无需反复发送整轮前缀。
type AssistantSegment struct {
	Content   string `json:"content"`
	Reasoning string `json:"reasoning"`
}

// User 报告用户消息已落库。
//
// 前端发出消息时只能先放一个本地占位项（无真实 id/seq），
// 没有这个回执就无法写库操作（评价、删除、分支）并为「还没落库」误拒。
type User struct {
	ScheduleSources []ScheduleSource `json:"scheduleSources,omitempty"`
	// 非零时是当前轮内的真实用户引导，不是下一轮轮首。
	InTurnSeq      int64             `json:"inTurnSeq,omitempty"`
	Preceding      *AssistantSegment `json:"preceding,omitempty"`
	SteeringBefore *SteeringBoundary `json:"steeringBefore,omitempty"`
	CreatedAt      int64             `json:"createdAt,omitempty"`
	// ContinuedSeq 非零表示前一轮已与本条提问一起成功提交接续标记。
	ContinuedSeq int64  `json:"continuedSeq,omitempty"`
	SessionID    string `json:"sessionId"`
	// MessageID 是用户消息落库后的真实 id。
	MessageID string `json:"messageId"`
	// Seq 是该消息的持久序号。
	Seq int64 `json:"seq"`
	// LocalID 是前端发送时生成的占位 id，原样回传。
	//
	// 引导插队会改变落库顺序，因此前端不能只按到达顺序认领回执。
	// 空值表示调用方没有提供占位 id（例如重新生成）。
	LocalID string `json:"localId,omitempty"`
	// 队列可编辑，切换会话后也可能不再有本地草稿。回执以落库正文和附件元数据为准。
	Content     string           `json:"content"`
	Attachments []UserAttachment `json:"attachments,omitempty"`
}

type UserAttachment struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	MimeType      string `json:"mimeType"`
	Path          string `json:"path"`
	WorkspacePath string `json:"workspacePath,omitempty"`
	Bytes         int64  `json:"bytes"`
}

// TaskNotice 是一条后台任务终态。排队快照只带元数据，落库后的 Task 才带输出。
type TaskNotice struct {
	ID         string `json:"id"`
	OriginID   string `json:"originId,omitempty"` // 发起任务的轮首消息 ID，仅供界面定位
	Kind       string `json:"kind"`               // command | subagent
	Name       string `json:"name"`               // 命令或子代理名称
	Status     string `json:"status"`             // success | failed | stopped
	ExitCode   *int   `json:"exitCode,omitempty"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt"`
}

// Subagent 是后台子代理的有界累计快照，不是主会话消息。按 ID 和 Revision 整份替换，
// 因而重试撤回、切换会话时晚到的查询以及并发工具的乱序事件不需要重放增量。
type Subagent struct {
	SessionID    string `json:"sessionId"`
	OriginID     string `json:"originId"`
	AgentID      string `json:"agentId,omitempty"` // 逐代理调试使用，不代替运行 ID。
	ID           string `json:"id"`
	Revision     uint64 `json:"revision"`
	Name         string `json:"name"`
	Prompt       string `json:"prompt,omitempty"`
	Status       string `json:"status"` // running | success | failed | stopped
	StartedAt    int64  `json:"startedAt"`
	FinishedAt   int64  `json:"finishedAt,omitempty"`
	Content      string `json:"content,omitempty"`
	Reasoning    string `json:"reasoning,omitempty"`
	Tools        []Tool `json:"tools,omitempty"`
	OmittedTools int    `json:"omittedTools,omitempty"`
	Retry        int    `json:"retry,omitempty"`
	Error        string `json:"error,omitempty"`
	MessageID    string `json:"messageId,omitempty"` // 已落库时只在对应通知行显示
	Removed      bool   `json:"removed,omitempty"`
}

// Task 标识已落库、即将由主模型处理的通知，与用户输入回执分开。
// Command 为进程内快照，不是任务结果回执，不会触发模型请求。
type Command struct {
	SessionID  string `json:"sessionId"`
	OriginID   string `json:"originId"`
	Revision   uint64 `json:"revision"`
	ID         string `json:"id"`
	Command    string `json:"command"`
	ShellID    string `json:"shellId"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exitCode"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt"`
	Output     string `json:"output"`
}

type Task struct {
	// InTurnSeq 非零时只更新指定轮次内的结果，不创建新的输入和助手占位。
	InTurnSeq    int64      `json:"inTurnSeq,omitempty"`
	SessionID    string     `json:"sessionId"`
	MessageID    string     `json:"messageId"`
	Seq          int64      `json:"seq"`
	ContinuedSeq int64      `json:"continuedSeq,omitempty"`
	Task         TaskNotice `json:"task"`
	Content      string     `json:"content"`
}

// Tool 是一次工具调用的状态快照。
//
// 同一次调用会发两次：开始时 Status 为 running（无输出），
// 结束后再发一次带输出与结局的快照。
//
// **配对依据是 CallID，不是 Index**：前端重挂载后只能拿历史里的
// tool_call id 去认回设备上的那一卡，Index 会从 0 重新分配。
type Tool struct {
	SessionID string `json:"sessionId"`
	// UserSeq 标识发起本轮工具调用的用户消息。
	UserSeq int64 `json:"userSeq,omitempty"`
	// CallID 是模型给出的工具调用标识，与消息里 toolCalls[].id 同源。
	// 空串表示框架未提供（自建调用），此时只能按 Index 展示。
	CallID string        `json:"callId,omitempty"`
	Codex  *CodexControl `json:"codex,omitempty"`
	// Index 是本轮内的工具调用分配序号，仅用于排序与兜底。
	Index int `json:"index"`
	// ToolName 是工具名。
	ToolName string `json:"toolName"`
	// Arguments 是模型给出的原始 JSON 参数，开始时就已可用。
	Arguments string `json:"arguments,omitempty"`
	// Content 是回传给模型的文本结果，running 阶段为空。
	Content string `json:"content,omitempty"`
	// Status 取值 running / ok / denied / error / interrupted / cancelled。
	Status string `json:"status"`
	// DurationMs 是本工具的耗时，running 阶段为 0。
	DurationMs int64 `json:"durationMs,omitempty"`
	// Error 是工具失败的原因，仅 Status 为 error 时非空。
	//
	// 它只描述「这一次调用失败了」：失败文本已作为工具结果回传给模型，
	// 回合会继续，界面不应据此判定整轮已终结。
	Error string `json:"error,omitempty"`
}

// Done 标记一轮对话正常结束。
type Done struct {
	// TaskTurn 表示本轮由后台结果自动发起，不应再次播报为用户会话完成。
	TaskTurn      bool                 `json:"taskTurn,omitempty"`
	Persistent    *PersistentReasoning `json:"persistent,omitempty"`
	Searches      []SearchRecord       `json:"searches,omitempty"`
	QueueRevision uint64               `json:"queueRevision"`
	Reasoning     string               `json:"reasoning"`
	// 回答已成功落库后，独立报告回合末自动摘要的失败。
	CompactionError string `json:"compactionError,omitempty"`
	SessionID       string `json:"sessionId"`
	// UserSeq 标识本次完成事件所属的用户消息，避免并发/排队回合共享前端流指针。
	UserSeq int64  `json:"userSeq,omitempty"`
	Content string `json:"content"`
	// Title 是本轮更新后的会话标题，空表示标题未变。
	Title string `json:"title,omitempty"`
	// MessageID 是最后一条助手消息落库后的真实 id。
	//
	// 前端在流式期间只能拿到自己生成的占位 id，评价与分支必须用落库 id，
	// 因此结束后必须把真实 id 回传，否则写库必然找不到记录。
	MessageID string `json:"messageId,omitempty"`
	// Seq 是同一条消息的持久序号，前端用它填充分支边界。
	Seq int64 `json:"seq,omitempty"`
	// Stopped 表示本轮是被用户主动停止的。
	//
	// 前端不能在本地记这个状态：切走再切回时局部变量早已不存在，
	// 只有后端事实才能让「已停止」跨会话切换成立。
	Stopped bool `json:"stopped,omitempty"`
	// More 表示本轮结束后队列里还有下一条要接着执行。
	//
	// 只有普通排队消息或尚未投递的后台结果才会接力；引导不发中间 done。
	// 若不带这个标志，前端会把整个回合结算掉（气泡标「完成」、停止按钮消失、
	// streamId 清空），紧接着下一条的 delta 又新建一个气泡——
	// 用户看到的就是「先完成了，然后又冒出回复」。
	More bool `json:"more,omitempty"`
	// Error 是本轮以报错结束时的错误文本，空表示正常完成。
	//
	// 它与 Content 同属一条事件：已生成的内容先落库，然后一起发出。
	// 不能拆成 done + agent:error 两个事件——前端会各自建一个气泡，
	// 同一轮就变成「一段正文 + 一个错误卡」两张。
	Error string `json:"error,omitempty"`
}

// SteeringTarget 标识可接收引导的这一次执行。重做会复用轮首序号，但不会复用 RunID。
type SteeringTarget struct {
	RunID       uint64             `json:"runId"`
	WebSearch   bool               `json:"webSearch"`
	NativeTools config.NativeTools `json:"nativeTools,omitempty"`
}

// PersistentReasoning 随队列快照和结束回执交接。只暴露本轮时钟，不包含回放 ID、密文或工具内容。
type PersistentReasoning struct {
	SessionID string `json:"sessionId"`
	RunID     uint64 `json:"runId"`
	Status    string `json:"status"`   // running / tools / finishing / stopping / completed / stopped / failed / expired
	Deadline  string `json:"deadline"` // 客户端计算的本轮 UTC 预算截止点。
	Reason    string `json:"reason"`   // turn_start / automatic / manual
}

// Queued 报告排队状态变化（含消息入队、开始执行、清空）。
type Queued struct {
	Persistent *PersistentReasoning `json:"persistent,omitempty"`
	// ActiveUserSeq 为 0 表示尚无执行中的轮首，即使交接期间 Running 为真。
	ActiveUserSeq int64 `json:"activeUserSeq"`
	// 仅 RunSnapshot 回读时附加；普通队列广播不携带正文或工具输出。
	Preview        *Delta          `json:"preview,omitempty"`
	CodexTools     []Tool          `json:"codexTools,omitempty"`
	SteeringTarget *SteeringTarget `json:"steeringTarget,omitempty"`
	QueueRevision  uint64          `json:"queueRevision"`
	Running        bool            `json:"running"`
	SessionID      string          `json:"sessionId"`
	// Pending 是当前会话等待执行的消息总数。
	Pending int `json:"pending"`
	// Steer 为真表示事件来自引导入队，不是停止指令。
	Steer bool `json:"steer"`
	// Items 是队列的快照（按排队顺序，不含执行中的消息）。
	//
	// 前端要在输入区上方展示可展开的排队列表，就需要看到每条的内容，
	// 只给一个数字无法渲染。队列是内存态，跨挂载会丢，因此每次变化都推全量快照。
	// Tasks 是当前轮结束后待处理的通知，不是可编辑的用户草稿。
	Tasks []TaskNotice `json:"tasks,omitempty"`
	Items []QueuedItem `json:"items,omitempty"`
}

// QueuedItem 是队列中的一条消息快照。
type QueuedItem struct {
	Steering    bool               `json:"steering,omitempty"`
	WebSearch   bool               `json:"webSearch,omitempty"`
	NativeTools config.NativeTools `json:"nativeTools,omitempty"`
	// LocalID 是前端发送时生成的占位 id，用于把列表项与气泡对应起来。
	// 队列里存的都是尚未落库的消息，因此这里就是它的唯一身份。
	LocalID string `json:"localId,omitempty"`
	// Content 是消息正文（已截断到界面展示所需长度）。
	Content string `json:"content"`
	// Running 为真表示这一条正在执行（队列头）。
	//
	// 实际上总是 false：正在执行的那条不在队列里（finishRun 已把它取走）。
	// 保留字段只为兼容旧客户端，新增逻辑不得依赖它。
	Running bool `json:"running,omitempty"`
	// Attachments 是这条消息的附件元数据。
	//
	// 不带 base64：队列抽屉只要能让用户认出“带了哪张图”，
	// 真正编辑时再去详情里取完整内容，避免每次队列变化都搬运几 MB。
	Attachments []QueuedAttachment `json:"attachments,omitempty"`
}

// QueuedAttachment 是队列里一条消息的附件元数据。
//
// DataURL 为空是常态：只有界面真的要展示缩略图时才需要它。
type QueuedAttachment struct {
	Name     string `json:"name,omitempty"`
	MimeType string `json:"mimeType"`
	Bytes    int    `json:"bytes,omitempty"`
	// DataURL 是完整的 data URL，仅在需要回显时提供。
	DataURL string `json:"dataUrl,omitempty"`
}

// Interaction 报告一个挂起中的用户交互（审批或提问）。
//
// 前端在切换会话时会把面板整体卸载重建，本地 state 归零；
// 不提供查询入口就会出现「切走再切回，审批/提问卡片消失，而回合仍在阻塞」。
type Interaction struct {
	SessionID string `json:"sessionId"`
	// Approvals 是该会话全部挂起中的审批请求，按发起顺序。
	Approvals []Approval `json:"approvals,omitempty"`
	// Asks 是该会话全部挂起中的提问请求，按发起顺序。
	Asks []Ask `json:"asks,omitempty"`
}

// Error 报告一次失败。
type Error struct {
	LocalID   string `json:"localId,omitempty"`
	SessionID string `json:"sessionId"`
	Message   string `json:"message"`
}

// Summarize 报告历史压缩结果。
type Summarize struct {
	SessionID string `json:"sessionId"`
	Summary   string `json:"summary"`
	// SummarizedUntil 是被摘要覆盖的最大消息序号。
	SummarizedUntil int64 `json:"summarizedUntil"`
}

// Compacting 只推送状态和字符数，不包含摘要或推理原文。
type Compacting struct {
	Native           bool   `json:"native,omitempty"`
	Attempt          int    `json:"attempt"` // 实际发出的请求序号，首次为 1
	AttemptStartedAt int64  `json:"attemptStartedAt"`
	WaitingRetry     bool   `json:"waitingRetry"`
	ReasoningRunes   int    `json:"reasoningRunes"`
	Sync             bool   `json:"sync"`
	SessionID        string `json:"sessionId"`
	// Manual 为真表示用户主动 /compact 触发。
	Manual    bool   `json:"manual"`
	Model     string `json:"model"`
	StartedAt int64  `json:"startedAt"`
	Runes     int    `json:"runes"`
	Finished  bool   `json:"finished"`
}

// Retry 是一次模型请求失败后的重试通知。
//
// 它描述的是「当前这一轮」正在发生的重试，不是历史累积：
// 成功后推 RetryOK，下一次失败属于新的一轮。
type Retry struct {
	SessionID string `json:"sessionId"`
	// Attempt 是第几次重试（从 1 开始）。
	Attempt int `json:"attempt"`
	// MaxAttempts 是本轮允许的最大重试次数，供界面显示「x / y」。
	MaxAttempts int `json:"maxAttempts"`
	// Error 是触发重试的错误原文。
	Error string `json:"error"`
	// DelayMs 是本次重试前的等待毫秒数。
	DelayMs int64 `json:"delayMs"`
	// At 是事件产生时间（毫秒），供界面排序与展示。
	At int64 `json:"at"`
}

// RetryOK 表示重试后的请求已成功，界面应销毁重试抽屉。
type RetryOK struct {
	SessionID string `json:"sessionId"`
}

// Ask 是一次带选项的提问请求。
type Ask struct {
	Restored  bool   `json:"restored,omitempty"`
	SessionID string `json:"sessionId"`
	// CallID 用于单独取消工具时移除对应的提问。
	CallID string `json:"callId,omitempty"`
	// RequestID 用于回传用户的选择，不允许前端自行生成。
	RequestID string   `json:"requestId"`
	Question  string   `json:"question"`
	Options   []string `json:"options,omitempty"`
	// Multiple 为真时，前端可选择多个预设选项；回答文本是 JSON 数组。
	Multiple bool `json:"multiple,omitempty"`
}

// ApprovalClosed 按请求而非模型生成的调用 ID 撤下已裁决或取消的审批。
type ApprovalClosed struct {
	SessionID string `json:"sessionId"`
	RequestID string `json:"requestId"`
}

// Approval 请求用户裁决一次工具调用。
type Approval struct {
	Once         bool   `json:"once,omitempty"`
	SessionID    string `json:"sessionId"`
	SubagentName string `json:"subagentName,omitempty"`
	// CallID 用于单独取消工具时移除对应的审批。
	CallID string `json:"callId,omitempty"`
	// RequestID 用于把裁决回传给后端，不允许前端自行生成。
	RequestID string `json:"requestId"`
	ToolName  string `json:"toolName"`
	// Arguments 是模型给出的原始 JSON 参数，供用户判断影响面。
	Arguments string `json:"arguments"`
	// Policy 是工具的执行策略：write 或 exec。
	Policy string `json:"policy"`
}

// CodexTokens 是线程累计或最近一次请求的快照。缓存和推理是明细，不另加到总量。
type CodexTokens struct {
	Input      int64 `json:"inputTokens"`
	Output     int64 `json:"outputTokens"`
	Cached     int64 `json:"cachedInputTokens"`
	CacheWrite int64 `json:"cacheWriteInputTokens"`
	Reasoning  int64 `json:"reasoningOutputTokens"`
	Total      int64 `json:"totalTokens"`
}

// Usage 报告本轮模型回报的 token 用量。
type Usage struct {
	ModelContextWindow       int64  `json:"modelContextWindow,omitempty"`
	TotalCachedTokens        int64  `json:"totalCachedTokens"`
	ReasoningTokens          int64  `json:"reasoningTokens,omitempty"`
	TotalCacheWriteTokens    *int64 `json:"totalCacheWriteTokens,omitempty"`
	TotalWebSearchRequests   *int64 `json:"totalWebSearchRequests,omitempty"`
	TotalWebFetchRequests    *int64 `json:"totalWebFetchRequests,omitempty"`
	TotalImageSearchRequests *int64 `json:"totalImageSearchRequests,omitempty"`
	SessionID                string `json:"sessionId"`
	PromptTokens             int64  `json:"promptTokens"`
	CompletionTokens         int64  `json:"completionTokens"`
	// TotalPromptTokens 与 TotalCompletionTokens 是会话累计值。
	TotalPromptTokens     int64 `json:"totalPromptTokens"`
	TotalCompletionTokens int64 `json:"totalCompletionTokens"`
	// ContextUsed 是最近有效请求用量加新增内容的估算。
	//
	// 与 TotalPromptTokens 的区别：后者是历史累加，压缩后不会回落；
	// 界面只看这个值才能看出压缩的真实效果。
	ContextUsed int64 `json:"contextUsed"`
}

// TodoItem 是一条待办，用于在界面上展示进度。
type TodoItem struct {
	ID         string `json:"id"`
	Content    string `json:"content"`
	ActiveForm string `json:"activeForm"`
	Status     string `json:"status"`
}

// Todos 推送会话当前的待办清单。
type Todos struct {
	SessionID string     `json:"sessionId"`
	Items     []TodoItem `json:"items"`
}

// ScheduleSource 标识一次后台投递，不能从用户输入的文本推断。
type ScheduleSource struct {
	TaskID     string `json:"taskId"`
	Name       string `json:"name"`
	RunID      string `json:"runId"`
	DeliveryID string `json:"deliveryId"`
}
