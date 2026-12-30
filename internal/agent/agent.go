// Package agent 负责把 eino 的 ChatModelAgent 与压缩中间件装配成可运行的 Agent。
package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"

	"lathe/internal/config"
)

// Options 是装配 Agent 所需的参数。
type Options struct {
	// NativeContext leaves context budgeting and compaction to a persistent agent runtime.
	NativeContext bool
	// Model 是支持工具调用的聊天模型。
	Model model.ToolCallingChatModel
	// SummaryModel 用于生成历史摘要，通常与 Model 相同。
	SummaryModel model.BaseChatModel
	// Instruction 是系统提示词。
	Instruction string
	// ExtraPromptTokens 是只在供应商边界附加的固定指令开销，真实 usage 已含这部分。
	ExtraPromptTokens int
	// MaxIterations 限制单轮对话内的模型调用轮数。
	MaxIterations int
	// ContextTokens 是有效上下文上限，达到 95% 即触发历史压缩。
	ContextTokens int
	// OnEstimate 在每次模型请求前发布当前水位，供界面与日志使用。
	OnEstimate func(context.Context, EstimateEvent)
	// PendingMedia 只读本轮工具已加载、下个中间件才会注入的媒体块。
	PendingMedia func(callID string) []schema.MessageInputPart
	// TranscriptPath 是完整历史落盘文件路径，会写进摘要文本供模型回读。
	TranscriptPath string
	// OnSummarized 在历史压缩完成后被调用，用于先落库再让摘要生效。
	// 未设置时只清理内存历史，不做持久化。
	OnSummarized func(ctx context.Context, summary string) error
	// OnSummaryStarted 在真正调用压缩中间件前报告参与摘要的历史条数。
	OnSummaryStarted func(messages int)
	// OnSummaryFinished 在自动压缩完成（含持久化）或失败、取消时收尾。
	OnSummaryFinished func(messages int, err error)
	// Tools 是暴露给模型的工具。
	Tools []Tool
	// Approver 在需要人工确认的工具执行前被调用。
	// 未设置时，所有需要确认的工具都会被拒绝。
	Approver Approver
	// OnToolStart 在工具开始执行（含审批之前）被调用，用于让界面立即展示「运行中」。
	OnToolStart func(ctx context.Context, call ToolCallEvent)
	// OnToolEnd 在工具结束（含被拒、报错、被取消）后被调用，承载最终状态与耗时。
	OnToolEnd func(ctx context.Context, call ToolCallEvent)
	// Cancels 记录本轮正在执行的工具调用，供界面按 callID 单独取消。
	// 未设置时工具不可单独取消（整轮停止仍然有效）。
	Cancels *ToolCancels
	// Middlewares 是额外的 ChatModelAgentMiddleware，按传入顺序在压缩中间件之后挂载。
	//
	// 用它挂「本轮上下文维系」类中间件（如多模态注入），
	// 而不是把具体业务写进本包：agent 只负责装配，不理解模态。
	Middlewares []adk.ChatModelAgentMiddleware
}

// EstimateEvent 描述一次压缩估算的结果。
//
// 压缩是否执行由中间件按同一组值自己决定。
type EstimateEvent struct {
	// Estimated 是本次估算出的上下文 token。
	Estimated int
	// Threshold 是生效的压缩阈值。
	Threshold int
	// BaseTokens 是估算起点：0 表示没拿到真实水位、退化为全量估算。
	BaseTokens int
	// Estimator 是估算口径说明。
	Estimator string
	// Messages 是参与估算的消息条数。
	Messages int
	// Triggered 表示本次估算达到压缩阈值。
	Triggered bool
}

// ToolCallEvent 描述一次工具调用的开始或结束。
//
// CallID 是模型给出的调用标识，来自 compose.GetToolCallID(ctx)：
// ToolsNode 在执行每个调用前就把它写进了 context。
// **start 与 end 必须按 CallID 配对**；Index 只是同一轮内的分配顺序，
// 前端重挂载后无法据此认回历史里的某次调用（曾因此把一次调用画成两个气泡）。
// 取不到时（自建调用、非 ToolsNode 路径）CallID 为空串，Index 仍可用于兜底展示。
type ToolCallEvent struct {
	// CallID 是模型给的调用标识，空串表示框架未提供。
	CallID    string
	Index     int
	Name      string
	Arguments string
	// Output 是回传给模型的文本结果（含拒绝说明）。
	Output string
	// Denied 表示被审批拒绝，工具未真正执行。
	Denied bool
	// Cancelled 表示这次调用被用户单独取消，Output 为固定的 CancelledOutput。
	// 与「整轮被停止」区分：后者是 Stopped。
	Cancelled bool
	// Stopped 表示整轮对话被用户停止，这次调用随之终止。
	//
	// 与 Cancelled 区分：Cancelled 只止住这一次调用、回合继续；
	// Stopped 是整轮结束，后续不再有模型输出。
	Stopped bool
	// Err 是工具返回的错误，非空时界面把这次调用画成「失败」。
	//
	// 注意：Err 非空**不再意味着整轮中断**。可自纠的工具失败会以
	// ToolFailureMarker 开头的文本作为 Output 回传给模型，回合继续；
	// 只有审批机制自身出错才让 Err 伴随返回值上抛。具体见 Failed。
	Err error
	// Failed 表示这次调用失败了（Err 非空时通常为真）。
	//
	// 与 Stopped / Cancelled 区分：Failed 是工具自身的失败，回合继续；
	// 后两者是用户动手，且语义分属两套（见各自说明）。
	Failed bool
	// Duration 是本工具从开始到结束的耗时。
	Duration time.Duration
}

// 工具执行策略。
const (
	// PolicyRead 表示只读工具，永不询问用户。
	PolicyRead = "read"
	// PolicyWrite 表示会修改工作区，按会话审批模式决定是否询问。
	PolicyWrite = "write"
	// PolicyExec 表示执行命令，始终需要用户确认（除非审批模式为 full-auto）。
	PolicyExec = "exec"
)

// ToolFailureMarker 是「工具自身失败」结果文本的固定前缀。
//
// 工具失败不再中断整轮：文本回传给模型，让它自己纠正参数或换路径。
// 落库后历史回放靠这个前缀把该次调用重新画成「失败」而不是「完成」，
// 因此前端 types/chat.ts 的 TOOL_FAILURE_RESULT 必须与本常量等值。
const ToolFailureMarker = "工具执行失败："

// toolFailureOutput 把工具返回的错误整理成回传给模型的文本。
//
// 保留原始原因（模型据此判断是参数写错、路径越界还是文件不存在），
// 并明确提醒不要重复完全相同的调用，避免它把同一处错误重试到迭代上限。
func toolFailureOutput(toolName string, err error) string {
	return fmt.Sprintf("%s%s\n原因：%v\n请先检查参数与路径再决定是否重试，不要重复完全相同的调用。",
		ToolFailureMarker, toolName, err)
}

// CancelledOutput 是「工具被用户单独取消」时固定回传的文本。
//
// 前后端共用这一语义：前端在卡片上展示「已取消」，模型拿到同一句话
// 能知道这不是自己写错参数，而是用户主动制止，不必重试同一个调用。
// 前端常量见 types/chat.ts 的 CANCELLED_TOOL_RESULT，改一侧必须改另一侧。
const CancelledOutput = "用户手动取消"

// ToolCancels 登记「本轮正在执行」的工具调用，用于按 callID 单独取消。
//
// 生命周期绑在一轮对话上：由宿主每轮新建一个交给 Options.Cancels，
// 回合结束随登记一起丢弃。这样键只需要 callID，不必拼会话前缀——
// 拼前缀的写法会在会话切换时留下上一轮的残留项。
type ToolCancels struct {
	mu      sync.Mutex
	entries map[string]context.CancelFunc
}

// NewToolCancels 构造一个空的取消登记表。
func NewToolCancels() *ToolCancels {
	return &ToolCancels{entries: make(map[string]context.CancelFunc)}
}

// Register 登记一次正在执行的工具调用，返回注销函数。
//
// 注销必须由调用方在工具结束时执行：否则用户点取消会命中一次已经结束的调用，
// 表现为「点了取消却什么也没发生」。
func (c *ToolCancels) Register(callID string, cancel context.CancelFunc) func() {
	c.mu.Lock()
	c.entries[callID] = cancel
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		delete(c.entries, callID)
		c.mu.Unlock()
	}
}

// Cancel 取消一次正在执行的工具调用，返回是否命中。
func (c *ToolCancels) Cancel(callID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	cancel, ok := c.entries[callID]
	if !ok {
		return false
	}
	// 与注销互斥，保证命中时取消信号先于结果结算。这里只发信号，不等工具退出。
	delete(c.entries, callID)
	cancel()
	return true
}

type Tool struct {
	Name        string
	Description string
	// Params 是参数的 JSON Schema，nil 表示无参数。
	Params *jsonschema.Schema
	// Policy 是执行策略，空值等同 PolicyRead。
	Policy string
	// Optional paid-tool destination for display and scoping always-allow decisions.
	ApprovalTarget string
	ApprovalScope  string
	// Run 接收模型给出的 JSON 参数并返回文本结果。
	Run func(ctx context.Context, arguments string) (string, error)
}

// ApprovalRequest 描述一次待确认的工具调用。
type ApprovalRequest struct {
	ToolName  string
	Arguments string
	// Policy 是该工具的执行策略。
	Policy string
	Target string
	Scope  string
	// Once 要求逐次人工确认，不使用或创建会话级授权。
	Once bool
}

// Decision 是用户对一次工具调用的裁决。
type Decision struct {
	// Approved 为 false 时工具不会执行。
	Approved bool
	// AlwaysAllow 表示本会话内同类工具不再询问。
	AlwaysAllow bool
	// Reason 是拒绝原因，会作为工具结果回传给模型。
	Reason string
}

// Approver 请求用户裁决一次工具调用。
type Approver func(ctx context.Context, req ApprovalRequest) (Decision, error)

// Build 装配并返回一个 ChatModelAgent。
func Build(ctx context.Context, opts Options) (adk.Agent, error) {
	if opts.Model == nil {
		return nil, errors.New("agent: model is required")
	}
	if opts.SummaryModel == nil {
		opts.SummaryModel = opts.Model
	}
	if opts.MaxIterations <= 0 {
		opts.MaxIterations = config.DefaultMaxIterations
	}

	toolsConfig, err := buildToolsConfig(opts, newToolCallTracker())
	if err != nil {
		return nil, err
	}
	handlers := make([]adk.ChatModelAgentMiddleware, 0, len(opts.Middlewares)+1)
	if !opts.NativeContext {
		// 自动压缩还要拼回待发问题和媒体，不能在 Eino 生成候选摘要时提前持久化。
		candidate := opts
		candidate.OnSummarized = nil
		summarizeHandler, err := newSummarizeHandler(ctx, candidate, true)
		if err != nil {
			return nil, err
		}

		// 先估算并压缩，再将原始媒体注入主模型请求。
		summarizeHandler, err = automaticSummary(summarizeHandler, opts)
		if err != nil {
			return nil, err
		}
		handlers = append(handlers, summarizeHandler)
	}
	handlers = append(handlers, opts.Middlewares...)

	a, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          "assistant",
		Description:   "通用对话助手",
		Instruction:   opts.Instruction,
		Model:         opts.Model,
		ToolsConfig:   toolsConfig,
		MaxIterations: opts.MaxIterations,
		Handlers:      handlers,
	})
	if err != nil {
		return nil, fmt.Errorf("agent: build chat model agent: %w", err)
	}
	return a, nil
}

// newSummarizeHandler 构造历史压缩中间件。
//
// emitInternalEvents 必须由调用方决定：
// eino 的内部事件走 adk.TypedSendEvent，只能在 ChatModelAgent 的 Run()/Resume()
// 执行上下文里发送；手动压缩（agent.Compact）直接调 Summarize，不在该上下文内，
// 打开它会让每次 /compact 都报
// "must be called within a ChatModelAgent Run() or Resume() execution context"。
func newSummarizeHandler(ctx context.Context, opts Options, emitInternalEvents bool) (adk.ChatModelAgentMiddleware, error) {
	threshold := CompactionThreshold(opts.ContextTokens)
	cfg := &summarization.Config{
		Model:              opts.SummaryModel,
		UserInstruction:    summaryInstruction,
		Trigger:            &summarization.TriggerCondition{ContextTokens: max(1, threshold-1)},
		Finalize:           summaryFinalizer(opts.TranscriptPath),
		EmitInternalEvents: emitInternalEvents,
	}
	// 自建估算器：框架默认的 chars/4 对中文低估约 4 倍，
	// 会让真实已到窗口边缘的会话永远触发不了压缩。详见 tokens.go。
	cfg.TokenCounter = newCountingFunc(opts)
	if opts.OnSummarized != nil {
		cfg.Callback = summaryCallback(opts.OnSummarized)
	}

	handler, err := summarization.New(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("agent: build summarization handler: %w", err)
	}
	return handler, nil
}

// newCountingFunc 构造压缩中间件用的 token 计数函数。
//
// 把「估算 + 回调」抽在一处：测试与生产走同一份逻辑，
// 也不会因为以后新增入口而漏掉日志上报。
func newCountingFunc(opts Options) summarization.TokenCounterFunc {
	threshold := CompactionThreshold(opts.ContextTokens)

	return func(ctx context.Context, input *summarization.TokenCounterInput) (int, error) {
		estimated, base := estimateWithOverhead(input, opts.PendingMedia, opts.ExtraPromptTokens)
		// 日志在这里记：这是每次模型请求前唯一的估算点，
		// 记下值才能事后回答「为什么没压缩」。
		if opts.OnEstimate != nil {
			opts.OnEstimate(ctx, EstimateEvent{
				Estimated:  estimated,
				Threshold:  threshold,
				BaseTokens: base,
				Estimator:  estimatorHint(base),
				Messages:   messageCount(input),
				Triggered:  estimated >= threshold,
			})
		}
		return estimated, nil
	}
}

// messageCount 返回输入里的消息条数，供日志记录。
func messageCount(input *summarization.TokenCounterInput) int {
	if input == nil {
		return 0
	}
	return len(input.Messages)
}

// CompactionThreshold 向上取整至首个达到窗口 95% 的整数，避免浮点误差。
func CompactionThreshold(window int) int {
	if window <= 0 {
		window = config.DefaultContextTokens
	}
	return window - window/20
}

// summaryCallback 把中间件生成的摘要交给宿主在内存替换前落库。
//
// 回调返回错误会向上传播，从而阻止「摘要已生效但未落库」的不一致。
func summaryCallback(onSummarized func(ctx context.Context, summary string) error) summarization.CallbackFunc {
	return func(ctx context.Context, before, after adk.ChatModelAgentState) error {
		summary, ok := newMessageContent(before.Messages, after.Messages)
		if !ok {
			return nil
		}
		return onSummarized(ctx, summary)
	}
}

// newMessageContent 返回 after 相对 before 新增的最后一条消息内容。
//
// 中间件把摘要作为新的 user 消息追加在历史末尾，因此这里取最后一条新增消息。
func newMessageContent(before, after []*schema.Message) (string, bool) {
	existing := make(map[*schema.Message]struct{}, len(before))
	for _, msg := range before {
		existing[msg] = struct{}{}
	}
	for i := len(after) - 1; i >= 0; i-- {
		if _, ok := existing[after[i]]; ok {
			continue
		}
		return after[i].Content, true
	}
	return "", false
}

// NewToolsNode 供自行编排模型请求的调用方复用 Agent 的工具声明、审批、调用 ID 和错误处理。
func NewToolsNode(ctx context.Context, opts Options) (*compose.ToolsNode, []*schema.ToolInfo, error) {
	cfg, err := buildToolsConfig(opts, newToolCallTracker())
	if err != nil {
		return nil, nil, err
	}
	infos := make([]*schema.ToolInfo, 0, len(opts.Tools))
	for _, t := range cfg.ToolsNodeConfig.Tools {
		info, err := t.Info(ctx)
		if err != nil {
			return nil, nil, err
		}
		infos = append(infos, info)
	}
	node, err := compose.NewToolNode(ctx, &cfg.ToolsNodeConfig)
	return node, infos, err
}

// buildToolsConfig 把自定义工具转成 eino 的工具配置。
func buildToolsConfig(opts Options, tracker *toolCallTracker) (adk.ToolsConfig, error) {
	if len(opts.Tools) == 0 {
		return adk.ToolsConfig{}, nil
	}

	baseTools := make([]tool.BaseTool, 0, len(opts.Tools))
	for _, t := range opts.Tools {
		baseTool, err := newInvokableTool(t, opts, tracker)
		if err != nil {
			return adk.ToolsConfig{}, err
		}
		baseTools = append(baseTools, baseTool)
	}
	return adk.ToolsConfig{
		ToolsNodeConfig: compose.ToolsNodeConfig{Tools: baseTools},
	}, nil
}

// toolCallTracker 给同一轮内的工具调用分配自增序号。
//
// 模型可以并行发起多个工具，它们在各自 goroutine 里执行，
// 这里只保证序号唯一，不假定 start/end 的时序。
//
// 序号不是配对依据（配对走 CallID）：它只用于界面排序与兜底展示。
type toolCallTracker struct {
	mu   sync.Mutex
	next int
}

func newToolCallTracker() *toolCallTracker {
	return &toolCallTracker{}
}

// allocate 返回下一个序号。
func (t *toolCallTracker) allocate() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	index := t.next
	t.next++
	return index
}

// InvokeOnce 让应用中显式发起的单次工具操作走与 Agent 相同的审批和错误边界。
func InvokeOnce(ctx context.Context, t Tool, args string, approve Approver) (ToolCallEvent, error) {
	var result ToolCallEvent
	opts := Options{Approver: approve, OnToolEnd: func(_ context.Context, e ToolCallEvent) { result = e }}
	wrapped, err := newInvokableTool(t, opts, newToolCallTracker())
	if err != nil {
		return result, err
	}
	_, err = wrapped.InvokableRun(ctx, args)
	return result, err
}

// newInvokableTool 把带 JSON Schema 的函数包装成 InvokableTool。
func newInvokableTool(t Tool, opts Options, tracker *toolCallTracker) (tool.InvokableTool, error) {
	if t.Name == "" {
		return nil, errors.New("agent: tool name is required")
	}
	if t.Run == nil {
		return nil, fmt.Errorf("agent: tool %q has no run func", t.Name)
	}
	return &invokableTool{
		tool:     t,
		approver: opts.Approver,
		cancels:  opts.Cancels,
		tracker:  tracker,
		onStart:  opts.OnToolStart,
		onEnd:    opts.OnToolEnd,
	}, nil
}

// invokableTool 是 Tool 的 eino 适配层。
//
// 审批拦截放在这里：所有工具调用都必须经过 InvokableRun，
// 这是唯一能保证「策略一定生效」的收口点。
// 进度事件也在这里发出，因此被拒、报错、成功三种结局都能被界面展示。
type invokableTool struct {
	tool     Tool
	approver Approver
	cancels  *ToolCancels
	tracker  *toolCallTracker
	onStart  func(ctx context.Context, call ToolCallEvent)
	onEnd    func(ctx context.Context, call ToolCallEvent)
}

// Info 返回工具的元信息。
func (i *invokableTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	info := &schema.ToolInfo{
		Name: i.tool.Name,
		Desc: i.tool.Description,
	}
	if i.tool.Params != nil {
		info.ParamsOneOf = schema.NewParamsOneOfByJSONSchema(i.tool.Params)
	}
	return info, nil
}

// InvokableRun 执行工具。
//
// 每次调用都有自己的可取消 context，并以 callID 登记在 Cancels 里：
// 用户点「取消」时只中止这一次调用，同一轮里并行的其它工具照常跑完。
func (i *invokableTool) InvokableRun(parentCtx context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	event := ToolCallEvent{
		// callID 由 ToolsNode 在执行前写入 context；取不到就是空串。
		CallID:    compose.GetToolCallID(parentCtx),
		Index:     i.tracker.allocate(),
		Name:      i.tool.Name,
		Arguments: argumentsInJSON,
	}
	// 必须先登记再发 running。收尾时先注销，确保此后取消不会再命中。
	ctx, cancel := context.WithCancelCause(parentCtx)
	defer cancel(nil)
	start := time.Now()
	out, err := i.invoke(ctx, cancel, &event)

	// 等待后台任务等工具在收到 Done 后仍可能返回快照和 nil。
	// 注销后统一检查取消原因，覆盖普通结果，也不向模型暴露 context 错误。
	switch {
	case context.Cause(ctx) == errToolCancelled:
		event.Cancelled = true
		event.Denied, event.Err = false, nil
		out, err = CancelledOutput, nil
	case parentCtx.Err() != nil:
		event.Stopped = true
		event.Denied, event.Err = false, parentCtx.Err()
		out, err = "", parentCtx.Err()
	case err != nil:
		// 审批机制故障需要上抛，工具自身的错误则只写入事件并回传文本。
		event.Err = err
	}
	event.Failed = event.Err != nil && !event.Stopped
	event.Output = out
	event.Duration = time.Since(start)
	if i.onEnd != nil {
		i.onEnd(parentCtx, event)
	}
	return out, err
}

// errToolCancelled 只用于标识界面发起的单次取消，不直接传给模型。
var errToolCancelled = errors.New("agent: tool call cancelled by user")

type toolUnregisterKey struct{}

// FinishToolCall 在将任务移交给独立后台执行前关闭单次取消窗口。
// 注销与 Cancel 共用登记表锁；已被接受的取消必须在移交前生效。停止整轮不算单次取消。
func FinishToolCall(ctx context.Context) (cancelled bool) {
	if unregister, ok := ctx.Value(toolUnregisterKey{}).(func()); ok {
		unregister()
	}
	return context.Cause(ctx) == errToolCancelled
}

// invoke 在同一个可取消区间内执行审批与工具，返回前注销调用。
func (i *invokableTool) invoke(ctx context.Context, cancel context.CancelCauseFunc, event *ToolCallEvent) (string, error) {
	if i.cancels != nil && event.CallID != "" {
		unregister := sync.OnceFunc(i.cancels.Register(event.CallID, func() { cancel(errToolCancelled) }))
		defer unregister()
		ctx = context.WithValue(ctx, toolUnregisterKey{}, unregister)
	}
	if i.onStart != nil {
		i.onStart(ctx, *event)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	denied, rejection, err := i.authorize(ctx, event.Arguments)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if denied {
		event.Denied = true
		return rejection, nil
	}
	out, err := i.tool.Run(ctx, event.Arguments)
	if err != nil {
		// 让模型看到工具失败原因并自行调整，避免 ToolsNode 中断整轮。
		event.Err = err
		return toolFailureOutput(i.tool.Name, err), nil
	}
	return out, nil
}

// authorize 在工具执行前按策略请求人工确认。
//
// 返回 denied 为真时，rejection 是应回传给模型的拒绝说明。
func (i *invokableTool) authorize(ctx context.Context, arguments string) (bool, string, error) {
	policy := i.tool.Policy
	if policy == "" || policy == PolicyRead {
		return false, "", nil
	}
	if i.approver == nil {
		return false, "", fmt.Errorf("tool %q requires approval but no approver is configured", i.tool.Name)
	}

	decision, err := i.approver(ctx, ApprovalRequest{
		ToolName:  i.tool.Name,
		Arguments: arguments,
		Policy:    policy,
		Target:    i.tool.ApprovalTarget,
		Scope:     i.tool.ApprovalScope,
	})
	if err != nil {
		return false, "", fmt.Errorf("agent: request approval for %q: %w", i.tool.Name, err)
	}
	if decision.Approved {
		return false, "", nil
	}

	reason := decision.Reason
	if reason == "" {
		reason = "用户拒绝了这次操作"
	}
	return true, fmt.Sprintf(
		"用户拒绝执行工具 %q：%s。不要重复同样的调用，改用其他方式或先询问用户。",
		i.tool.Name, reason), nil
}
