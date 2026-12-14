// Package agent 负责把 eino 的 ChatModelAgent 与压缩中间件装配成可运行的 Agent。
package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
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
	// Model 是支持工具调用的聊天模型。
	Model model.ToolCallingChatModel
	// SummaryModel 用于生成历史摘要，通常与 Model 相同。
	SummaryModel model.BaseChatModel
	// Instruction 是系统提示词。
	Instruction string
	// MaxIterations 限制单轮对话内的模型调用轮数。
	MaxIterations int
	// ContextTokens 是触发历史压缩的 token 阈值。
	ContextTokens int
	// TranscriptPath 是完整历史落盘文件路径，会写进摘要文本供模型回读。
	TranscriptPath string
	// OnSummarized 在历史压缩完成后被调用，用于先落库再让摘要生效。
	// 未设置时只清理内存历史，不做持久化。
	OnSummarized func(ctx context.Context, summary string) error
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
	cancel, ok := c.entries[callID]
	c.mu.Unlock()
	if !ok {
		return false
	}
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
	// Run 接收模型给出的 JSON 参数并返回文本结果。
	Run func(ctx context.Context, arguments string) (string, error)
}

// ApprovalRequest 描述一次待确认的工具调用。
type ApprovalRequest struct {
	ToolName  string
	Arguments string
	// Policy 是该工具的执行策略。
	Policy string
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
	opts.ContextTokens = contextTokenTrigger(opts.ContextTokens)

	toolsConfig, err := buildToolsConfig(opts, newToolCallTracker())
	if err != nil {
		return nil, err
	}
	summarizeHandler, err := newSummarizeHandler(ctx, opts, true)
	if err != nil {
		return nil, err
	}

	// 压缩排在最前：先压缩再注入模态，避免刚注入的大段内容被再次计入阀值判断。
	handlers := make([]adk.ChatModelAgentMiddleware, 0, len(opts.Middlewares)+1)
	handlers = append(handlers, summarizeHandler)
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
	cfg := &summarization.Config{
		Model:   opts.SummaryModel,
		Trigger: &summarization.TriggerCondition{ContextTokens: contextTokenTrigger(opts.ContextTokens)},
		// 框架只会把该路径写进摘要文本，transcript 由宿主负责落盘。
		TranscriptFilePath: opts.TranscriptPath,
		EmitInternalEvents: emitInternalEvents,
	}
	if opts.OnSummarized != nil {
		cfg.Callback = summaryCallback(opts.OnSummarized)
	}

	handler, err := summarization.New(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("agent: build summarization handler: %w", err)
	}
	return handler, nil
}

// contextTokenTrigger 把未设置或非法的阈值收敛成默认值。
//
// eino 的 TriggerCondition 要求 token 阈值与消息条数阈值至少一个为正，
// 传 0 会在 construction 阶段直接报错；因此兜底必须放在构造点，
// 让 Build 与 Compact 两条入口共用同一处规则，避免新增入口时漏掉。
func contextTokenTrigger(given int) int {
	if given <= 0 {
		return config.DefaultContextTokens
	}
	return given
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
	if i.onStart != nil {
		i.onStart(parentCtx, event)
	}
	start := time.Now()

	ctx, cancelled, unregister := i.cancellable(parentCtx, event.CallID)
	defer unregister()

	// end 统一结算耗时并上报结果，保证无论哪条分支退出都会配对。
	//
	// failed 与 err 是两件事：failed 表示「这一次调用失败了」，err 非空时
	// 界面画成失败卡片；而回合是否继续由返回值决定，两者不再绑定。
	end := func(denied, wasCancelled, wasStopped, failed bool, output string, err error) {
		if i.onEnd == nil {
			return
		}
		event.Failed = failed
		event.Denied = denied
		event.Cancelled = wasCancelled
		event.Stopped = wasStopped
		event.Output = output
		event.Err = err
		event.Duration = time.Since(start)
		i.onEnd(parentCtx, event)
	}

	denied, rejection, err := i.authorize(ctx, argumentsInJSON)
	if err != nil {
		if cancelled() {
			// 审批挂起期间被单次取消：和「工具执行中被取消」是同一件事。
			end(false, true, false, false, CancelledOutput, nil)
			return CancelledOutput, nil
		}
		if parentCtx.Err() != nil {
			// 整轮被停止：不是失败，也不能回取消文案。
			end(false, false, true, false, "", parentCtx.Err())
			return "", parentCtx.Err()
		}
		// 审批机制自身出错（登记表缺失、回调故障）：模型无从纠正，只能中断。
		end(false, false, false, true, "", err)
		return "", err
	}
	if denied {
		// 拒绝作为工具结果回传给模型，让它自行调整策略，而不是中断整轮对话。
		end(true, false, false, false, rejection, nil)
		return rejection, nil
	}

	out, err := i.tool.Run(ctx, argumentsInJSON)
	if err != nil {
		if cancelled() {
			// 取消不是工具失败：回固定文案让模型知道是用户动手了，不必重试。
			// 固定文案而不是把底层 context 错误透给模型：后者会让模型以为
			// 自己的参数写错了，反复换写法重试同一个调用。
			end(false, true, false, false, CancelledOutput, nil)
			return CancelledOutput, nil
		}
		if parentCtx.Err() != nil {
			// 整轮被停止：把错误原样传出，让上层按「已中止」收尾并补写工具结果。
			// 这里不能回固定文案：那会把「整轮停了」写成「用户取消了这一次」，
			// 而且会作为一条正常结果落库，让原本该显示「已中断」的卡片变成「完成」。
			end(false, false, true, false, "", err)
			return "", err
		}
		// 工具自身的失败绝大多数是模型能自己纠正的（参数 JSON 写坏、路径越界、
		// 文件不存在）。作为工具结果回传让它重试，代价只是多一轮模型调用；
		// 若在这里上抛 error，eino 的 ToolsNode 会让整轮报废——
		// 用户看到的就是「一个参数写错，整段回答消失」。
		failure := toolFailureOutput(i.tool.Name, err)
		end(false, false, false, true, failure, err)
		return failure, nil
	}
	end(false, false, false, false, out, nil)
	return out, nil
}

// cancellable 给一次调用建可取消 context 并登记到本轮登记表。
//
// 返回的 cancelled 只报告「是否由界面取消」，与父上下文的取消分开：
// 整轮停止要去落库「已中断」，单次取消要回固定文案，两者语义不同。
func (i *invokableTool) cancellable(
	parent context.Context, callID string,
) (context.Context, func() bool, func()) {
	if i.cancels == nil || callID == "" {
		// 没有登记表或拿不到 callID：退化成只能整轮停止，不做假装可取消。
		return parent, func() bool { return false }, func() {}
	}
	var flag atomic.Bool
	ctx, cancel := context.WithCancel(parent)
	unregister := i.cancels.Register(callID, func() {
		flag.Store(true)
		cancel()
	})
	return ctx, flag.Load, func() {
		// 注销必须早于 cancel：否则界面上的取消按钮会命中已经收尾的调用。
		unregister()
		cancel()
	}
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
