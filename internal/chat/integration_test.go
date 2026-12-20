package chat

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mockmodel"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// eventBus 记录事件并允许按名字等待，用于端到端验证一轮完整对话。
type eventBus struct {
	mu     sync.Mutex
	events []recordedEvent
	done   chan struct{}
	once   sync.Once
}

type recordedEvent struct {
	name    string
	payload any
}

func newEventBus() *eventBus {
	return &eventBus{done: make(chan struct{})}
}

func (b *eventBus) Emit(name string, payload any) {
	b.mu.Lock()
	b.events = append(b.events, recordedEvent{name: name, payload: payload})
	b.mu.Unlock()
	if name == events.NameAgentDone || name == events.NameAgentError {
		b.once.Do(func() { close(b.done) })
	}
}

// wait 等待本轮结束，超时即失败。
func (b *eventBus) wait(t *testing.T) {
	t.Helper()
	select {
	case <-b.done:
	case <-time.After(20 * time.Second):
		t.Fatal("timeout waiting for agent:done or agent:error")
	}
}

// names 返回收到的事件名序列。
func (b *eventBus) names() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, 0, len(b.events))
	for _, e := range b.events {
		out = append(out, e.name)
	}
	return out
}

// find 返回指定事件名的第一个载荷。
func (b *eventBus) find(name string) (any, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.events {
		if e.name == name {
			return e.payload, true
		}
	}
	return nil, false
}

// last 返回指定事件名的最后一个载荷（同一工具会先后发 running 与结束快照）。
func (b *eventBus) last(name string) (any, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := len(b.events) - 1; i >= 0; i-- {
		if b.events[i].name == name {
			return b.events[i].payload, true
		}
	}
	return nil, false
}

// waitFor 等待出现指定事件并返回其载荷。
func (b *eventBus) waitFor(t *testing.T, name string) any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if payload, ok := b.find(name); ok {
			return payload
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for event %q, got %v", name, b.names())
	return nil
}

// TestSendWithMockProviderPersistsToolPairing 端到端验证离线模型的一轮对话。
//
// 覆盖：流式增量、工具执行、assistant/tool 配对落库、token 用量、会话标题。
func TestSendWithMockProviderPersistsToolPairing(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-mock", ProviderID: p.ID, Name: provider.MockModelName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	workDir := t.TempDir()
	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: workDir})

	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	if err := service.Send(ctx, session.ID, "列一下工作目录", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	bus.wait(t)

	if payload, ok := bus.find(events.NameAgentError); ok {
		t.Fatalf("agent:error = %+v", payload)
	}

	// 存储侧：assistant 必须带 tool_calls，随后的 tool 消息必须配对。
	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var assistantIdx, toolIdx = -1, -1
	for i, m := range msgs {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 && assistantIdx < 0 {
			assistantIdx = i
		}
		if m.Role == "tool" && toolIdx < 0 {
			toolIdx = i
		}
	}
	if assistantIdx < 0 || toolIdx < 0 {
		t.Fatalf("messages = %+v, want an assistant with tool_calls and a tool result", msgs)
	}
	if assistantIdx > toolIdx {
		t.Fatalf("assistant index %d after tool index %d, want assistant first", assistantIdx, toolIdx)
	}
	if got, want := msgs[toolIdx].ToolCallID, msgs[assistantIdx].ToolCalls[0].ID; got != want {
		t.Fatalf("tool_call_id = %q, want %q", got, want)
	}

	// 用量：mock 模型会回报 token，累计值必须落库。
	usage, err := st.UsageTotals(ctx, session.ID)
	if err != nil {
		t.Fatalf("usage totals: %v", err)
	}
	if usage.PromptTokens <= 0 || usage.CompletionTokens <= 0 {
		t.Fatalf("usage = %+v, want positive totals", usage)
	}
	if _, ok := bus.find(events.NameAgentUsage); !ok {
		t.Fatalf("events = %v, want agent:usage", bus.names())
	}

	// 标题：默认标题应被首条用户消息替换。
	updated, err := st.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if updated.Title == DefaultTitle || updated.Title == "" {
		t.Fatalf("session title = %q, want derived title", updated.Title)
	}
	if _, ok := bus.find(events.NameAgentTool); !ok {
		t.Fatalf("events = %v, want agent:tool", bus.names())
	}
}

// 离线模型先调用工具再生成回答，恰好需要两次迭代。改设置应作用于已有会话的下一轮。
func TestMaxIterationsAppliesOnNextTurn(t *testing.T) {
	ctx := t.Context()
	_, st, _, modelID := newTestService(t)
	if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: provider.MockProviderName, BaseURL: config.DefaultBaseURL}); err != nil {
		t.Fatal(err)
	}
	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})
	session := newSession(t, st, modelID)
	settings, err := service.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{1, 2} {
		settings.MaxIterations = limit
		if err := service.SaveSettings(ctx, settings); err != nil {
			t.Fatal(err)
		}
		if err := service.Send(ctx, session.ID, "读取目录", "", nil); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, service, session.ID)
		payload, _ := bus.last(events.NameAgentDone)
		done, ok := payload.(events.Done)
		if !ok || done.Stopped {
			t.Fatalf("limit=%d, done=%+v, events=%v", limit, payload, bus.names())
		}
		if limit == 1 && (!strings.Contains(done.Error, "最大迭代次数") || strings.Contains(done.Error, "NodeRunError")) {
			t.Fatalf("达到上限时应给出中文提示，实际为 %q", done.Error)
		}
		if limit == 2 && (done.Error != "" || !strings.Contains(done.Content, mockmodel.New().Answer)) {
			t.Fatalf("提高上限后应能完成回答，实际为 %+v", done)
		}
	}
}

// TestMockFailureKeepsTurnAlive 端到端验证「工具失败不中断整轮」。
//
// mock-failure 首轮发出一个参数写坏的 read（不是合法 JSON）。
// 工具失败必须以文本回传，让模型在下一轮给出收尾回答：
// 若失败上抛 error，这一轮就只有一张失败卡片，没有最终回答。
func TestMockFailureKeepsTurnAlive(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-fail", ProviderID: p.ID, Name: mockmodel.FailureName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})

	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	if err := service.Send(ctx, session.ID, "改一下 main.go", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	bus.wait(t)
	waitIdleSession(t, service, session.ID)

	// 关键：本轮不能以 agent:error 收场。
	if payload, ok := bus.find(events.NameAgentError); ok {
		t.Fatalf("工具失败不该中断整轮，agent:error = %+v", payload)
	}
	if _, ok := bus.find(events.NameAgentDone); !ok {
		t.Fatalf("events = %v, want agent:done", bus.names())
	}

	// 工具快照必须是失败，并且带得上原因。
	// 取最后一个：同一次调用先发 running，再发结束快照。
	payload, ok := bus.last(events.NameAgentTool)
	if !ok {
		t.Fatalf("events = %v, want agent:tool", bus.names())
	}
	tool, ok := payload.(events.Tool)
	if !ok {
		t.Fatalf("tool payload = %T, want events.Tool", payload)
	}
	if tool.Status != events.ToolStatusError {
		t.Fatalf("Status = %q, want %q", tool.Status, events.ToolStatusError)
	}
	if !strings.Contains(tool.Error, "合法的 JSON") {
		t.Fatalf("Error = %q, want the parse failure reason", tool.Error)
	}

	// 落库侧：失败文本作为工具结果存下，且其后还有一条收尾回答。
	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var (
		toolContent string
		lastRole    string
	)
	for _, msg := range msgs {
		if msg.Role == "tool" {
			toolContent = msg.Content
		}
		lastRole = msg.Role
	}
	if !strings.HasPrefix(toolContent, agent.ToolFailureMarker) {
		t.Fatalf("tool content = %q, want prefix %q", toolContent, agent.ToolFailureMarker)
	}
	if lastRole != "assistant" {
		t.Fatalf("last role = %q, want assistant（模型拿到失败文本后要给出回答）", lastRole)
	}
}

// TestMockPlanEmitsTodos 验证并行工具调用与待办推送。
//
// mock-plan 同时调用 todo_write 与 list_dir：前者发 agent:todos，
// 后者发 agent:tool，两者都必须在同一轮里出现。
func TestMockPlanEmitsTodos(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-plan", ProviderID: p.ID, Name: mockmodel.PlanName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})

	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	if err := service.Send(ctx, session.ID, "列个计划", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	bus.wait(t)

	if payload, ok := bus.find(events.NameAgentError); ok {
		t.Fatalf("agent:error = %+v", payload)
	}

	payload, ok := bus.find(events.NameAgentTodos)
	if !ok {
		t.Fatalf("events = %v, want agent:todos", bus.names())
	}
	todos, ok := payload.(events.Todos)
	if !ok {
		t.Fatalf("todos payload = %T, want events.Todos", payload)
	}
	if len(todos.Items) != 2 {
		t.Fatalf("todos = %+v, want 2 items", todos.Items)
	}
	if todos.Items[1].Status != "in_progress" {
		t.Fatalf("todos = %+v, want second item in_progress", todos.Items)
	}

	// 内存里的清单必须与推送内容一致，切换会话后才能正确回填。
	if got := service.TodoList(session.ID); len(got) != 2 {
		t.Fatalf("TodoList = %+v, want 2 items", got)
	}
	if _, ok := bus.find(events.NameAgentTool); !ok {
		t.Fatalf("events = %v, want agent:tool from list_dir", bus.names())
	}
}

// TestApprovalDenialBecomesToolResult 验证需审批的工具在默认模式下会阻断并等用户裁决。
//
// 拒绝不是宿主错误：理由必须作为工具结果回传模型，本轮对话正常结束。
func TestApprovalDenialBecomesToolResult(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-approve", ProviderID: p.ID, Name: mockmodel.ApprovalName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})

	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	if err := service.Send(ctx, session.ID, "跑一条命令", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}

	payload := bus.waitFor(t, events.NameAgentApproval)
	request, ok := payload.(events.Approval)
	if !ok {
		t.Fatalf("approval payload = %T, want events.Approval", payload)
	}
	if request.ToolName != "bash" {
		t.Fatalf("approval tool = %q, want run_command", request.ToolName)
	}
	if err := service.ResolveApproval(ctx, request.RequestID, false, false, "测试拒绝"); err != nil {
		t.Fatalf("resolve approval: %v", err)
	}
	bus.wait(t)

	// 审批拒绝必须留下审计记录，便于「任务」页回顾。
	approvals, err := service.ListApprovals(ctx, session.ID, 10)
	if err != nil {
		t.Fatalf("list approvals: %v", err)
	}
	if len(approvals) != 1 {
		t.Fatalf("approvals = %d, want 1", len(approvals))
	}
	if approvals[0].Approved {
		t.Fatal("recorded approval should be rejected")
	}
	if approvals[0].ToolName != "bash" || approvals[0].Reason != "测试拒绝" {
		t.Fatalf("approval = %+v, want run_command / 测试拒绝", approvals[0])
	}

	if payload, ok := bus.find(events.NameAgentError); ok {
		t.Fatalf("agent:error = %+v", payload)
	}

	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var sawRejection bool
	for _, m := range msgs {
		if m.Role == "tool" && strings.Contains(m.Content, "用户拒绝执行工具") {
			sawRejection = true
		}
	}
	if !sawRejection {
		t.Fatalf("messages = %+v, want a rejection tool result", msgs)
	}
}

// TestFullAutoSkipsApproval 验证 full-auto 模式下不再询问用户直接执行。
func TestFullAutoSkipsApproval(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-approve", ProviderID: p.ID, Name: mockmodel.ApprovalName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})

	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}
	if err := service.SetSessionApproval(ctx, session.ID, config.ApprovalFullAuto); err != nil {
		t.Fatalf("set approval: %v", err)
	}

	if err := service.Send(ctx, session.ID, "跑一条命令", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	bus.wait(t)

	if _, ok := bus.find(events.NameAgentApproval); ok {
		t.Fatalf("events = %v, want no agent:approval in full-auto", bus.names())
	}
	if payload, ok := bus.find(events.NameAgentError); ok {
		t.Fatalf("agent:error = %+v", payload)
	}
}

// TestCancelToolKeepsTurnRunning 端到端验证「单独取消一次工具调用」。
//
// 关键点（缺一个就会退化成错误行为）：
//  1. 取消后本轮继续，模型拿到固定文案，agent:done 不带 error；
//  2. 取消快照是 cancelled 而不是 error；
//  3. 取消文案随工具结果落库，历史回放才能画出「已取消」。
func TestCancelToolKeepsTurnRunning(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-approve", ProviderID: p.ID, Name: mockmodel.ApprovalName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})
	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	if err := service.Send(ctx, session.ID, "跑一条命令", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}

	// 工具开始执行（此时正卡在审批上）会先推一条 running 快照，callID 就在里面。
	payload := bus.waitFor(t, events.NameAgentTool)
	started, ok := payload.(events.Tool)
	if !ok {
		t.Fatalf("tool payload = %T, want events.Tool", payload)
	}
	if started.Status != events.ToolStatusRunning {
		t.Fatalf("first tool event status = %q, want running", started.Status)
	}
	if started.CallID == "" {
		t.Fatal("running 快照没有 callID：界面无法指名取消")
	}

	approval := bus.waitFor(t, events.NameAgentApproval).(events.Approval)
	pending := service.PendingInteractions(session.ID)
	if approval.CallID != started.CallID || len(pending.Approvals) != 1 || pending.Approvals[0].CallID != started.CallID {
		t.Fatalf("审批事件和重挂载快照应指向 %s，实际为 %+v / %+v", started.CallID, approval, pending)
	}
	if err := service.CancelTool(session.ID, started.CallID); err != nil {
		t.Fatalf("CancelTool: %v", err)
	}
	bus.wait(t)
	// done 之后还有摘要检查和队列收尾，等后台退出再清理临时数据库。
	waitIdleSession(t, service, session.ID)
	if pending := service.PendingInteractions(session.ID); len(pending.Approvals) != 0 {
		t.Fatalf("取消后仍有挂起的审批: %+v", pending.Approvals)
	}

	if payload, ok := bus.find(events.NameAgentError); ok {
		t.Fatalf("agent:error = %+v，单次取消不应结束整轮", payload)
	}
	// done 事件不得带 error：拆出一条错误会让界面多画一张失败卡。
	donePayload, ok := bus.find(events.NameAgentDone)
	if !ok {
		t.Fatalf("events = %v, want agent:done", bus.names())
	}
	done, ok := donePayload.(events.Done)
	if !ok {
		t.Fatalf("done payload = %T, want events.Done", donePayload)
	}
	if done.Error != "" {
		t.Fatalf("done.Error = %q，单次取消不是失败", done.Error)
	}
	if done.Stopped {
		t.Fatal("单次取消不是停止整轮：done.Stopped 必须为 false")
	}

	var sawCancelled bool
	bus.mu.Lock()
	recorded := append([]recordedEvent(nil), bus.events...)
	bus.mu.Unlock()
	for _, e := range recorded {
		tool, ok := e.payload.(events.Tool)
		if !ok {
			continue
		}
		if tool.Status == events.ToolStatusCancelled {
			sawCancelled = true
			if tool.Content != agent.CancelledOutput {
				t.Fatalf("cancelled content = %q, want %q", tool.Content, agent.CancelledOutput)
			}
			if tool.Error != "" {
				t.Fatalf("cancelled error = %q, want empty", tool.Error)
			}
		}
	}
	if !sawCancelled {
		t.Fatalf("events = %v, want a cancelled tool snapshot", bus.names())
	}

	// 落库侧：工具结果必须是那句固定文案，否则回放会被画成「完成」。
	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var sawStored bool
	for _, m := range msgs {
		if m.Role == "tool" && m.Content == agent.CancelledOutput {
			sawStored = true
		}
	}
	if !sawStored {
		t.Fatalf("messages = %+v, want a tool result equal to %q", msgs, agent.CancelledOutput)
	}
}

// TestStopPersistsStreamedAssistant 端到端验证「点了停止，切走再切回，记录还在」。
//
// 根因（真实取证：库里只剩 seq=21 的用户提问，没有任何 assistant 行）：
// run() 在 iter.Next() 报取消时直接 return，turn 里已流式的片段从未落库，
// 界面重挂载后回放历史自然看不到它。
// 这里让工具卡在审批上，此时助手正文已经流完，再停止整轮。
func TestStopPersistsStreamedAssistant(t *testing.T) {
	ctx := context.Background()
	service, st, bus, session := newApprovalTurn(t, ctx)
	if err := service.Send(ctx, session.ID, "跑一条命令", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	// 等到审批挂起：这说明模型已经流完「我先看一下工作目录。」并发了工具调用。
	bus.waitFor(t, events.NameAgentApproval)
	service.Stop(session.ID)
	bus.wait(t)

	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var userCount, assistantCount int
	var stoppedAssistant bool
	for _, m := range msgs {
		switch m.Role {
		case "user":
			userCount++
		case "assistant":
			assistantCount++
			if m.Continued {
				t.Fatal("手动停止不应变成接续")
			}
			if m.Stopped {
				stoppedAssistant = true
			}
		}
	}
	if userCount != 1 {
		t.Fatalf("user messages = %d, want 1", userCount)
	}
	if assistantCount == 0 {
		t.Fatalf("messages = %+v，停止后已流式的内容必须落库，否则切回会话记录消失", msgs)
	}
	if !stoppedAssistant {
		t.Fatalf("messages = %+v, want 至少一条 assistant 带 stopped 标记", msgs)
	}

	// 未拿到结果的 tool_call 必须被补写结果，否则下一轮历史会被上游拒掉。
	var toolResults int
	for _, m := range msgs {
		if m.Role == "tool" {
			toolResults++
		}
	}
	if toolResults == 0 {
		t.Fatalf("messages = %+v, want 被打断的 tool_call 补写结果", msgs)
	}
}

// TestStopDuringToolExecutionKeepsRecord 端到端验证「工具执行中停止」的记录保留。
//
// 现象（用户报告）：工具跑着的时候点停止，工具显示失败，切走再切回，
// 那条工具记录整条消失。这里用 full-auto + mock-approval 真跑一条 powershell
// 命令，在收到 running 事件后立即停止，再去库里核对。
func TestStopDuringToolExecutionKeepsRecord(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-approve", ProviderID: p.ID, Name: mockmodel.ApprovalName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})
	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}
	// full-auto：不弹审批，让命令真的跑起来，才谈得上「执行中停止」。
	if err := service.SetSessionApproval(ctx, session.ID, config.ApprovalFullAuto); err != nil {
		t.Fatalf("set approval: %v", err)
	}

	if err := service.Send(ctx, session.ID, "跑一条命令", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	// 等工具进入 running：此时 powershell 正在启动/执行。
	bus.waitFor(t, events.NameAgentTool)
	service.Stop(session.ID)
	bus.wait(t)
	t.Logf("events: %v", bus.names())
	if payload, ok := bus.find(events.NameAgentError); ok {
		t.Logf("agent:error = %+v", payload)
	}

	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	var assistantWithCalls, toolRows int
	for _, m := range msgs {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			assistantWithCalls++
		}
		if m.Role == "tool" {
			toolRows++
		}
	}
	t.Logf("messages: %d, assistant(with tool_calls)=%d, tool=%d", len(msgs), assistantWithCalls, toolRows)
	for _, m := range msgs {
		t.Logf("  seq=%d role=%s stopped=%v name=%s callID=%s content=%q",
			m.Seq, m.Role, m.Stopped, m.ToolName, m.ToolCallID, truncateForLog(m.Content))
	}
	if assistantWithCalls == 0 {
		t.Fatal("执行中停止后，带 tool_calls 的助手消息必须落库（否则工具卡整条消失）")
	}
	if toolRows == 0 {
		t.Fatal("执行中停止后，被打断的工具调用必须补写结果")
	}
}

// truncateForLog 截断日志里的长正文，避免刷屏。
func truncateForLog(s string) string {
	runes := []rune(s)
	if len(runes) <= 60 {
		return s
	}
	return string(runes[:60]) + "…"
}

// TestApprovalThenOutputArrives 复现「审批通过后没有输出，切会话回来才有」。
//
// 关键：审批通过后工具要真的执行、模型要拿到结果继续输出。
// 若这条链断了，界面会停在「审批卡消失 + 没有下文」，而库里其实有内容。
func TestApprovalThenOutputArrives(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-approve", ProviderID: p.ID, Name: mockmodel.ApprovalName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})
	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	if err := service.Send(ctx, session.ID, "跑一条命令", "", nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := bus.waitFor(t, events.NameAgentApproval)
	request, ok := payload.(events.Approval)
	if !ok {
		t.Fatalf("approval payload = %T", payload)
	}
	// 批准：之后必须有最终回答的 delta 与 done。
	if err := service.ResolveApproval(ctx, request.RequestID, true, false, ""); err != nil {
		t.Fatalf("resolve approval: %v", err)
	}
	bus.wait(t)

	t.Logf("events: %v", bus.names())
	// 审批之后必须还有 delta：没有 delta 意味着界面永远长不出正文。
	var deltasAfterApproval int
	seenApproval := false
	for _, e := range bus.events {
		if e.name == events.NameAgentApproval {
			seenApproval = true
			continue
		}
		if seenApproval && e.name == events.NameAgentDelta {
			deltasAfterApproval++
		}
	}
	if deltasAfterApproval == 0 {
		t.Fatalf("events = %v：审批通过后没有任何 delta，界面不会有输出", bus.names())
	}

	msgs, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatalf("list messages: %v", err)
	}
	for _, m := range msgs {
		t.Logf("  seq=%d role=%s content=%q", m.Seq, m.Role, truncateForLog(m.Content))
	}
	var sawToolOK bool
	for _, m := range msgs {
		if m.Role == "tool" && m.Content != "" {
			sawToolOK = true
		}
	}
	if !sawToolOK {
		t.Fatal("审批通过后工具结果必须落库")
	}
	// 最后一条必须是助手正文：工具跑完模型要继续说话。
	last := msgs[len(msgs)-1]
	if last.Role != "assistant" || strings.TrimSpace(last.Content) == "" {
		t.Fatalf("最后一条 = %+v，审批通过后应当有最终回答", last)
	}
}

func newApprovalTurn(t *testing.T, ctx context.Context) (*Service, *store.Store, *eventBus, store.Session) {
	t.Helper()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	p, err := st.CreateProvider(ctx, store.Provider{
		ID: "p-mock", Name: provider.MockProviderName,
		BaseURL: config.DefaultBaseURL, APIKey: "",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	model, err := st.CreateModel(ctx, store.Model{
		ID: "m-approve", ProviderID: p.ID, Name: mockmodel.ApprovalName,
		ContextWindow: config.DefaultContextTokens,
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	bus := newEventBus()
	service := NewService(st, bus, &config.Config{DataDir: t.TempDir(), WorkDir: t.TempDir()})
	session, err := service.CreateSession(ctx, "", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := service.SetSessionModel(ctx, session.ID, p.ID, model.ID, ""); err != nil {
		t.Fatalf("set session model: %v", err)
	}

	return service, st, bus, session
}

func TestRegenerateAfterEmptyFailure(t *testing.T) {
	ctx := context.Background()
	service, st, bus, session := newApprovalTurn(t, ctx)
	user := appendMessage(t, st, session.ID, "u1", "user", "重试之前失败的提问")
	if err := st.SetEmptyTurnOutcome(ctx, session.ID, user.Seq, false, false, "首字前失败"); err != nil {
		t.Fatal(err)
	}
	if err := service.Regenerate(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	request := bus.waitFor(t, events.NameAgentApproval).(events.Approval)
	if err := service.ResolveApproval(ctx, request.RequestID, false, false, "不用执行"); err != nil {
		t.Fatal(err)
	}
	done := bus.waitFor(t, events.NameAgentDone).(events.Done)
	waitIdleSession(t, service, session.ID)
	rows, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) < 2 || rows[0].ID != user.ID || rows[0].Error != "" || rows[0].Continued || rows[0].Stopped || done.Error != "" || done.UserSeq != user.Seq || done.MessageID != rows[len(rows)-1].ID {
		t.Fatalf("unexpected regenerated turn: %+v / %+v", rows, done)
	}
}

// 通过真实队列引导和正常排队两条路径，比较实时 done 与分页历史、分支里的状态。
func TestQueuedTurnStatusSurvivesReload(t *testing.T) {
	for _, steer := range []bool{true, false} {
		name := "queue"
		if steer {
			name = "steer"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			service, st, bus, session := newApprovalTurn(t, ctx)
			if err := service.Send(ctx, session.ID, "第一轮", "", nil); err != nil {
				t.Fatal(err)
			}
			approval := bus.waitFor(t, events.NameAgentApproval).(events.Approval)
			if err := service.SendTracked(ctx, session.ID, "接续", "", "queued", nil, false); err != nil {
				t.Fatal(err)
			}
			if steer {
				if err := service.SteerQueued(ctx, session.ID, "queued"); err != nil {
					t.Fatal(err)
				}
				if pending := service.PendingInteractions(session.ID).Approvals; len(pending) != 1 || pending[0].RequestID != approval.RequestID {
					t.Fatal("引导使原审批失效")
				}
			}
			if err := service.ResolveApproval(ctx, approval.RequestID, false, false, "不用执行"); err != nil {
				t.Fatal(err)
			}
			if steer {
				// 离线模型可能对新输入再次请求审批，仍须用户独立裁决。
				deadline := time.Now().Add(5 * time.Second)
				for service.IsRunning(session.ID) && time.Now().Before(deadline) {
					for _, a := range service.PendingInteractions(session.ID).Approvals {
						if a.RequestID != approval.RequestID {
							if err := service.ResolveApproval(ctx, a.RequestID, false, false, "第二次独立裁决"); err != nil {
								t.Fatal(err)
							}
						}
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			done := bus.waitFor(t, events.NameAgentDone).(events.Done)
			// 下一轮可能停在审批；等它取走队列项再结束，避免后台 goroutine 持有测试库。
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if last, ok := bus.last(events.NameAgentUser); ok && last.(events.User).Seq > done.UserSeq {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			service.Stop(session.ID)
			waitIdleSession(t, service, session.ID)
			if last, ok := bus.last(events.NameAgentUser); !ok || last.(events.User).Seq <= done.UserSeq {
				t.Fatal("下一轮没有真正启动")
			}
			if done.More == steer || done.Stopped || done.Error != "" || done.MessageID == "" || done.Seq <= done.UserSeq {
				t.Fatalf("done: %+v", done)
			}
			page, err := st.ListMessagesPage(ctx, session.ID, 0, 80)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, row := range page.Messages {
				if row.ID == done.MessageID {
					found = true
					if row.Seq != done.Seq || row.Stopped != done.Stopped || row.Continued != done.More || row.Error != done.Error {
						t.Fatalf("history=%+v, done=%+v", row, done)
					}
				} else if row.Continued {
					t.Fatalf("unrelated message marked continued: %+v", row)
				}
			}
			if !found {
				t.Fatal("missing final assistant row")
			}
			branch, err := st.BranchSession(ctx, session.ID, "branch", "分支", done.Seq)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := st.ListMessages(ctx, branch.ID)
			if err != nil {
				t.Fatal(err)
			}
			last := len(rows) - 1
			if steer {
				if last < 4 || rows[2].Role != "tool" || len(rows[1].ToolCalls) != 1 || rows[2].ToolCallID != rows[1].ToolCalls[0].ID || rows[3].Role != "steer" || rows[3].Content != "接续" {
					t.Fatalf("分支内须先有完整工具结果，再有引导: %+v", rows)
				}
			}
			if last < 0 || rows[last].Role != "assistant" || rows[last].Seq != done.Seq || rows[last].Continued != done.More || rows[last].Stopped {
				t.Fatalf("branch: %+v", rows)
			}
		})
	}
}
