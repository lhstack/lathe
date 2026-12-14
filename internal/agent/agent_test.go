package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
)

// toolEventRecorder 记录工具进度事件，便于断言配对关系。
type toolEventRecorder struct {
	mu     sync.Mutex
	starts []ToolCallEvent
	ends   []ToolCallEvent
}

func (r *toolEventRecorder) onStart(_ context.Context, call ToolCallEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starts = append(r.starts, call)
}

func (r *toolEventRecorder) onEnd(_ context.Context, call ToolCallEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ends = append(r.ends, call)
}

// newToolUnderTest 构造一个经过适配层的工具，可选地要求审批。
func newToolUnderTest(
	t *testing.T,
	name string,
	policy string,
	approver Approver,
	recorder *toolEventRecorder,
	run func(ctx context.Context, arguments string) (string, error),
) *invokableTool {
	return newToolWithCancels(t, name, policy, approver, nil, recorder, run)
}

// newToolWithCancels 同 newToolUnderTest，但可以带上取消登记表。
func newToolWithCancels(
	t *testing.T,
	name string,
	policy string,
	approver Approver,
	cancels *ToolCancels,
	recorder *toolEventRecorder,
	run func(ctx context.Context, arguments string) (string, error),
) *invokableTool {
	t.Helper()
	built, err := newInvokableTool(
		Tool{Name: name, Policy: policy, Run: run},
		Options{Approver: approver, Cancels: cancels, OnToolStart: recorder.onStart, OnToolEnd: recorder.onEnd},
		newToolCallTracker(),
	)
	if err != nil {
		t.Fatalf("new invokable tool: %v", err)
	}
	typed, ok := built.(*invokableTool)
	if !ok {
		t.Fatalf("tool type = %T, want *invokableTool", built)
	}
	return typed
}

// TestToolEmitsStartAndEnd 验证成功路径的事件配对。
func TestToolEmitsStartAndEnd(t *testing.T) {
	recorder := &toolEventRecorder{}
	under := newToolUnderTest(t, "read", PolicyRead, nil, recorder,
		func(context.Context, string) (string, error) { return "内容", nil })

	out, err := under.InvokableRun(context.Background(), `{"path":"a.txt"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out != "内容" {
		t.Fatalf("out = %q, want 内容", out)
	}

	if len(recorder.starts) != 1 || len(recorder.ends) != 1 {
		t.Fatalf("starts = %d, ends = %d, want 1 each", len(recorder.starts), len(recorder.ends))
	}
	start, end := recorder.starts[0], recorder.ends[0]
	if start.Index != end.Index {
		t.Fatalf("index mismatch: start %d, end %d", start.Index, end.Index)
	}
	// 开始时界面需要参数来展示「在做什么」，此时还没有输出。
	if start.Arguments != `{"path":"a.txt"}` || start.Output != "" {
		t.Fatalf("start = %+v, want arguments only", start)
	}
	if end.Output != "内容" || end.Denied || end.Err != nil {
		t.Fatalf("end = %+v, want successful output", end)
	}
}

// TestToolEmitsEndOnDenial 验证被拒时也上报结束事件，且标记为 denied。
func TestToolEmitsEndOnDenial(t *testing.T) {
	recorder := &toolEventRecorder{}
	denier := func(context.Context, ApprovalRequest) (Decision, error) {
		return Decision{Approved: false, Reason: "不允许"}, nil
	}
	executed := false
	under := newToolUnderTest(t, "bash", PolicyExec, denier, recorder,
		func(context.Context, string) (string, error) {
			executed = true
			return "", nil
		})

	out, err := under.InvokableRun(context.Background(), `{"command":"rm -rf /"}`)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if executed {
		t.Fatal("denied tool must not execute")
	}
	if len(recorder.ends) != 1 {
		t.Fatalf("ends = %d, want 1", len(recorder.ends))
	}
	end := recorder.ends[0]
	if !end.Denied {
		t.Fatalf("end = %+v, want denied", end)
	}
	// 拒绝说明必须回传给模型，作为它下一轮的输入。
	if end.Output != out || out == "" {
		t.Fatalf("out = %q, end.Output = %q, want the rejection text", out, end.Output)
	}
}

// TestToolFailureIsReturnedToModel 验证工具报错不再中断整轮。
//
// 工具自身的失败（参数 JSON 写坏、路径越界、文件不存在）绝大多数是模型
// 自己能纠正的：把它当文本回传，回合继续；若上抛 error，eino 的 ToolsNode
// 会让整轮报废，用户看到的就是「一个参数写错，整段回答消失」。
func TestToolFailureIsReturnedToModel(t *testing.T) {
	recorder := &toolEventRecorder{}
	under := newToolUnderTest(t, "write", PolicyWrite, nil, recorder,
		func(context.Context, string) (string, error) {
			return "", errors.New("磁盘只读")
		})

	// 审批返回 nil 表示放行；这里直接用允许的 approver。
	allow := func(context.Context, ApprovalRequest) (Decision, error) {
		return Decision{Approved: true}, nil
	}
	under.approver = allow

	out, err := under.InvokableRun(context.Background(), `{"path":"a.txt"}`)
	if err != nil {
		t.Fatalf("run error = %v, want nil（失败要回传模型，不该中断整轮）", err)
	}
	if !strings.HasPrefix(out, ToolFailureMarker) {
		t.Fatalf("out = %q, want prefix %q", out, ToolFailureMarker)
	}
	if !strings.Contains(out, "磁盘只读") {
		t.Fatalf("out = %q, want the underlying reason", out)
	}
	if len(recorder.ends) != 1 {
		t.Fatalf("ends = %d, want 1", len(recorder.ends))
	}
	end := recorder.ends[0]
	if !end.Failed || end.Err == nil || end.Denied || end.Output != out {
		t.Fatalf("end = %+v, want failed with the same output", end)
	}
}

// TestToolCarriesCallIDFromContext 验证框架给的 callID 会随事件带出。
//
// 这是前端「重挂载后认回已有卡片」的唯一依据：
// 一旦这里丢了 callID，前端就退回按 index 配对，
// 同一轮又会再画成两个气泡。
func TestToolCarriesCallIDFromContext(t *testing.T) {
	recorder := &toolEventRecorder{}
	sawCallID := ""
	under := newToolUnderTest(t, "read", PolicyRead, nil, recorder,
		func(ctx context.Context, _ string) (string, error) {
			// 工具自身能看到的 callID 必须与上报给界面的那个一致。
			sawCallID = compose.GetToolCallID(ctx)
			return "内容", nil
		})

	// 走真实 ToolsNode：callID 由它写进 context，而不是测试自己塞。
	node, err := compose.NewToolNode(context.Background(), &compose.ToolsNodeConfig{
		Tools: []tool.BaseTool{under},
	})
	if err != nil {
		t.Fatalf("new tool node: %v", err)
	}
	const wantCallID = "call_test_1"
	_, err = node.Invoke(context.Background(), schema.AssistantMessage("", []schema.ToolCall{
		{
			ID:       wantCallID,
			Type:     "function",
			Function: schema.FunctionCall{Name: "read", Arguments: `{"path":"a.txt"}`},
		},
	}))
	if err != nil {
		t.Fatalf("invoke tool node: %v", err)
	}

	if sawCallID != wantCallID {
		t.Fatalf("tool saw callID %q, want %q", sawCallID, wantCallID)
	}
	if len(recorder.starts) != 1 || len(recorder.ends) != 1 {
		t.Fatalf("starts = %d, ends = %d, want 1 each", len(recorder.starts), len(recorder.ends))
	}
	if recorder.starts[0].CallID != wantCallID || recorder.ends[0].CallID != wantCallID {
		t.Fatalf("start.CallID = %q, end.CallID = %q, want %q",
			recorder.starts[0].CallID, recorder.ends[0].CallID, wantCallID)
	}
}

// TestToolCallTrackerAllocatesUniqueIndexes 并行场景下序号必须唯一。
func TestToolCallTrackerAllocatesUniqueIndexes(t *testing.T) {
	tracker := newToolCallTracker()
	const n = 64
	seen := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seen <- tracker.allocate()
		}()
	}
	wg.Wait()
	close(seen)

	unique := make(map[int]struct{}, n)
	for index := range seen {
		if _, ok := unique[index]; ok {
			t.Fatalf("duplicate index %d", index)
		}
		unique[index] = struct{}{}
	}
	if len(unique) != n {
		t.Fatalf("unique = %d, want %d", len(unique), n)
	}
}

// TestCancelToolStopsThatRunWithFixedOutput 验证单次取消：
// 工具收到取消后不再继续跑，并且回传给模型的是固定文案而不是 context 错误。
//
// 固定文案很重要：模型看到 "context canceled" 会以为是自己的参数有问题、
// 换个写法再试一次；看到「用户手动取消」才知道是人介入决策。
func TestCancelToolStopsThatRunWithFixedOutput(t *testing.T) {
	recorder := &toolEventRecorder{}
	cancels := NewToolCancels()
	started := make(chan struct{})
	under := newToolWithCancels(t, "bash", PolicyRead, nil, cancels, recorder,
		func(ctx context.Context, _ string) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		})

	node, err := compose.NewToolNode(context.Background(), &compose.ToolsNodeConfig{
		Tools: []tool.BaseTool{under},
	})
	if err != nil {
		t.Fatalf("new tool node: %v", err)
	}

	const wantCallID = "call_cancel_1"
	type result struct {
		out []*schema.Message
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := node.Invoke(context.Background(), schema.AssistantMessage("", []schema.ToolCall{
			{
				ID:       wantCallID,
				Type:     "function",
				Function: schema.FunctionCall{Name: "bash", Arguments: `{"command":"sleep 60"}`},
			},
		}))
		done <- result{out: out, err: err}
	}()

	<-started
	if !cancels.Cancel(wantCallID) {
		t.Fatal("cancel returned false, want true for a running call")
	}

	got := <-done
	if got.err != nil {
		t.Fatalf("invoke tool node: %v", got.err)
	}
	if len(got.out) != 1 {
		t.Fatalf("tool node returned %d messages, want 1", len(got.out))
	}
	if !strings.Contains(got.out[0].Content, CancelledOutput) {
		t.Fatalf("tool result = %q, want it to contain %q", got.out[0].Content, CancelledOutput)
	}
	if len(recorder.ends) != 1 {
		t.Fatalf("ends = %d, want 1", len(recorder.ends))
	}
	end := recorder.ends[0]
	if !end.Cancelled {
		t.Fatalf("end.Cancelled = false, want true")
	}
	if end.Output != CancelledOutput {
		t.Fatalf("end.Output = %q, want %q", end.Output, CancelledOutput)
	}
	if end.Err != nil {
		t.Fatalf("end.Err = %v, want nil (cancellation is not a failure)", end.Err)
	}
}

// running 一发出就可以取消，不能再弹审批或执行有副作用的工具。
func TestCancelToolAtStartSkipsApprovalAndExecution(t *testing.T) {
	cancels := NewToolCancels()
	recorder := &toolEventRecorder{}
	under := newToolWithCancels(t, "bash", PolicyExec, func(context.Context, ApprovalRequest) (Decision, error) {
		t.Error("取消后不应再请求审批")
		return Decision{Approved: true}, nil
	}, cancels, recorder, func(context.Context, string) (string, error) {
		t.Error("取消后不应再执行工具")
		return "完成", nil
	})
	under.onStart = func(_ context.Context, call ToolCallEvent) {
		if !cancels.Cancel(call.CallID) {
			t.Error("running 事件到达时无法取消")
		}
	}
	node, err := compose.NewToolNode(t.Context(), &compose.ToolsNodeConfig{Tools: []tool.BaseTool{under}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := node.Invoke(t.Context(), schema.AssistantMessage("", []schema.ToolCall{
		{ID: "call_start", Type: "function", Function: schema.FunctionCall{Name: "bash", Arguments: `{}`}},
	}))
	if err != nil || len(out) != 1 || out[0].Content != CancelledOutput {
		t.Fatalf("out = %+v, err = %v, want cancelled", out, err)
	}
	if len(recorder.ends) != 1 || !recorder.ends[0].Cancelled {
		t.Fatalf("结束事件 = %+v", recorder.ends)
	}
}

// 等待后台任务的工具可能在 ctx.Done() 后仍返回快照和 nil，取消必须优先。
func TestCancelToolOverridesSnapshotAndLeavesSiblingRunning(t *testing.T) {
	cancels := NewToolCancels()
	recorder := &toolEventRecorder{}
	under := newToolWithCancels(t, "check_background_task", PolicyRead, nil, cancels, recorder,
		func(ctx context.Context, _ string) (string, error) {
			if compose.GetToolCallID(ctx) == "first" {
				if !cancels.Cancel("first") || ctx.Err() == nil {
					t.Error("运行中的调用没有收到取消信号")
				}
				return "还在运行", nil
			}
			return "正常结果", ctx.Err()
		})
	under.onEnd = func(ctx context.Context, call ToolCallEvent) {
		if cancels.Cancel(call.CallID) {
			t.Errorf("结束事件到达时仍能取消 %s", call.CallID)
		}
		recorder.onEnd(ctx, call)
	}
	node, err := compose.NewToolNode(t.Context(), &compose.ToolsNodeConfig{Tools: []tool.BaseTool{under}})
	if err != nil {
		t.Fatal(err)
	}
	fn := schema.FunctionCall{Name: "check_background_task", Arguments: `{}`}
	out, err := node.Invoke(t.Context(), schema.AssistantMessage("", []schema.ToolCall{
		{ID: "first", Type: "function", Function: fn},
		{ID: "second", Type: "function", Function: fn},
	}))
	if err != nil || len(out) != 2 || out[0].Content != CancelledOutput || out[1].Content != "正常结果" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
	if len(recorder.ends) != 2 {
		t.Fatalf("结束事件 = %+v", recorder.ends)
	}
	for _, end := range recorder.ends {
		if end.Cancelled != (end.CallID == "first") || end.Stopped || end.Failed || end.Err != nil {
			t.Errorf("取消状态不正确: %+v", end)
		}
	}
}

// TestCancelAfterFinishReportsMiss 验证注销语义：
// 工具结束后必须从登记表里消失，否则界面上的取消按钮会命中一次已收尾的调用。
func TestCancelAfterFinishReportsMiss(t *testing.T) {
	recorder := &toolEventRecorder{}
	cancels := NewToolCancels()
	under := newToolWithCancels(t, "read", PolicyRead, nil, cancels, recorder,
		func(context.Context, string) (string, error) { return "内容", nil })

	node, err := compose.NewToolNode(context.Background(), &compose.ToolsNodeConfig{
		Tools: []tool.BaseTool{under},
	})
	if err != nil {
		t.Fatalf("new tool node: %v", err)
	}
	const callID = "call_done_1"
	if _, err := node.Invoke(context.Background(), schema.AssistantMessage("", []schema.ToolCall{
		{
			ID:       callID,
			Type:     "function",
			Function: schema.FunctionCall{Name: "read", Arguments: `{"path":"a.txt"}`},
		},
	})); err != nil {
		t.Fatalf("invoke tool node: %v", err)
	}

	if cancels.Cancel(callID) {
		t.Fatal("cancel returned true after the call finished, want false")
	}
}

// TestToolFailureDoesNotAbortToolsNode 用真实 ToolsNode 盯住「失败不中断整轮」。
//
// eino 的 ToolsNode 只要工具返回 error 就会让整个节点失败，
// 而节点失败等于本轮报废。工具失败必须以文本形式作为结果返回，
// 模型才能在下一轮看到原因并自己纠错。
func TestToolFailureDoesNotAbortToolsNode(t *testing.T) {
	recorder := &toolEventRecorder{}
	under := newToolWithCancels(t, "edit", PolicyRead, nil, nil, recorder,
		func(context.Context, string) (string, error) {
			return "", errors.New("参数不是合法的 JSON")
		})

	node, err := compose.NewToolNode(context.Background(), &compose.ToolsNodeConfig{
		Tools: []tool.BaseTool{under},
	})
	if err != nil {
		t.Fatalf("new tool node: %v", err)
	}

	out, err := node.Invoke(context.Background(), schema.AssistantMessage("", []schema.ToolCall{
		{
			ID:       "call_fail_1",
			Type:     "function",
			Function: schema.FunctionCall{Name: "edit", Arguments: `{"path":`},
		},
	}))
	if err != nil {
		t.Fatalf("invoke tool node: %v（工具失败不该让节点报错）", err)
	}
	if len(out) != 1 {
		t.Fatalf("tool node returned %d messages, want 1", len(out))
	}
	if !strings.HasPrefix(out[0].Content, ToolFailureMarker) {
		t.Fatalf("tool result = %q, want prefix %q", out[0].Content, ToolFailureMarker)
	}
	if len(recorder.ends) != 1 || !recorder.ends[0].Failed {
		t.Fatalf("ends = %+v, want one failed end", recorder.ends)
	}
}

// TestCancelledResultSurvivesRoundTrip 校验「单次取消」的落库语义：
// 回传给模型的固定文案必须能被下一轮识别出来。
//
// 这条约束是双向的：前端 types/chat.ts 的 CANCELLED_TOOL_RESULT 用同一句话
// 判定历史里的这次调用该画成「已取消」而不是「完成」。
func TestCancelledResultSurvivesRoundTrip(t *testing.T) {
	if CancelledOutput == "" {
		t.Fatal("CancelledOutput 不能为空：它就是回传给模型的那句话")
	}
	if strings.Contains(CancelledOutput, "context") {
		t.Fatalf("CancelledOutput = %q，不应把底层 context 错误透给模型", CancelledOutput)
	}
}

// TestStopDuringToolRunIsNotCancelled 验证「整轮停止」不会被当成「单次取消」。
//
// 两者的文案与落库语义完全不同：
//   - 单次取消：回 CancelledOutput，且作为正常结果落库（回合继续）；
//   - 整轮停止：回 error 让上层按中断收尾，不能写成「用户手动取消」。
//
// 混用的后果是：用户点了停止，历史里那条工具却写着「用户手动取消」，
// 模型也会以为只是被制止了这一次，下一步还想接着干。
func TestStopDuringToolRunIsNotCancelled(t *testing.T) {
	recorder := &toolEventRecorder{}
	cancels := NewToolCancels()
	started := make(chan struct{})
	under := newToolWithCancels(t, "bash", PolicyRead, nil, cancels, recorder,
		func(ctx context.Context, _ string) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		})

	node, err := compose.NewToolNode(context.Background(), &compose.ToolsNodeConfig{
		Tools: []tool.BaseTool{under},
	})
	if err != nil {
		t.Fatalf("new tool node: %v", err)
	}

	// 父上下文取消 = 整轮停止（不是单次取消）。
	runCtx, stopRun := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := node.Invoke(runCtx, schema.AssistantMessage("", []schema.ToolCall{
			{
				ID:       "call_stop_1",
				Type:     "function",
				Function: schema.FunctionCall{Name: "bash", Arguments: `{"command":"sleep 60"}`},
			},
		}))
		done <- err
	}()

	<-started
	stopRun()
	if err := <-done; err == nil {
		t.Fatal("整轮停止时工具节点应当返回错误，让上层按中断收尾")
	}
	if len(recorder.ends) != 1 {
		t.Fatalf("ends = %d, want 1", len(recorder.ends))
	}
	end := recorder.ends[0]
	if end.Cancelled {
		t.Fatal("整轮停止不能被标成单次取消")
	}
	if !end.Stopped {
		t.Fatal("整轮停止必须带 Stopped 标记")
	}
	if end.Output != "" {
		t.Fatalf("end.Output = %q, want empty（停止不该回「用户手动取消」）", end.Output)
	}
}
