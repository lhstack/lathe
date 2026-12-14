package chat

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/store"
)

func TestShouldAskByMode(t *testing.T) {
	cases := []struct {
		mode   string
		policy string
		want   bool
	}{
		// suggest：写与执行都要问，只读不问。
		{config.ApprovalSuggest, agent.PolicyRead, false},
		{config.ApprovalSuggest, agent.PolicyWrite, true},
		{config.ApprovalSuggest, agent.PolicyExec, true},

		// auto-edit：文件编辑放行，命令仍要问。
		{config.ApprovalAutoEdit, agent.PolicyRead, false},
		{config.ApprovalAutoEdit, agent.PolicyWrite, false},
		{config.ApprovalAutoEdit, agent.PolicyExec, true},

		// full-auto：全部放行。
		{config.ApprovalFullAuto, agent.PolicyRead, false},
		{config.ApprovalFullAuto, agent.PolicyWrite, false},
		{config.ApprovalFullAuto, agent.PolicyExec, false},

		// 空值按 suggest 处理，不能因为缺省而静默放行。
		{"", agent.PolicyExec, true},
		{"", agent.PolicyWrite, true},
	}

	for _, c := range cases {
		if got := shouldAsk(c.mode, c.policy); got != c.want {
			t.Errorf("shouldAsk(%q, %q) = %v, want %v", c.mode, c.policy, got, c.want)
		}
	}
}

func TestApprovalRequesterSkipsReadTools(t *testing.T) {
	emitter := &recordingEmitter{}
	r := newTestRequester(t, emitter)
	defer r.reset()

	decision, err := r.request(context.Background(), "s1", config.ApprovalSuggest, agent.ApprovalRequest{
		ToolName: "read",
		Policy:   agent.PolicyRead,
	})
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if !decision.Approved {
		t.Fatal("read tools should be approved without asking")
	}
	if len(emitter.names) != 0 {
		t.Fatalf("emitted %v, want no approval event", emitter.names)
	}
}

func TestApprovalRequesterBlocksUntilResolved(t *testing.T) {
	emitter := &recordingEmitter{}
	r := newTestRequester(t, emitter)
	defer r.reset()

	type result struct {
		decision agent.Decision
		err      error
	}
	done := make(chan result, 1)
	go func() {
		decision, err := r.request(context.Background(), "s1", config.ApprovalSuggest,
			agent.ApprovalRequest{ToolName: "bash", Policy: agent.PolicyExec})
		done <- result{decision: decision, err: err}
	}()

	// 等审批事件出现，取出 requestID。
	requestID := waitForApproval(t, r)
	if err := r.resolve(context.Background(), requestID, agent.Decision{Approved: true}); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	got := <-done
	if got.err != nil {
		t.Fatalf("request: %v", got.err)
	}
	if !got.decision.Approved {
		t.Fatal("decision should be approved")
	}
	if len(emitter.names) != 1 || emitter.names[0] != "agent:approval" {
		t.Fatalf("emitted %v, want [agent:approval]", emitter.names)
	}
}

func TestApprovalRequesterHonorsAlwaysAllow(t *testing.T) {
	emitter := &recordingEmitter{}
	r := newTestRequester(t, emitter)
	defer r.reset()

	done := make(chan struct{})
	go func() {
		defer close(done)
		decision, err := r.request(context.Background(), "s1", config.ApprovalSuggest,
			agent.ApprovalRequest{ToolName: "write", Policy: agent.PolicyWrite})
		if err != nil {
			t.Errorf("request: %v", err)
			return
		}
		if !decision.Approved {
			t.Error("first request should be approved")
		}
	}()

	requestID := waitForApproval(t, r)
	if err := r.resolve(context.Background(), requestID, agent.Decision{Approved: true, AlwaysAllow: true}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	<-done

	// 第二次同类工具调用应直接放行，不再发事件。
	decision, err := r.request(context.Background(), "s1", config.ApprovalSuggest,
		agent.ApprovalRequest{ToolName: "write", Policy: agent.PolicyWrite})
	if err != nil {
		t.Fatalf("second request: %v", err)
	}
	if !decision.Approved {
		t.Fatal("second request should be auto-approved")
	}
	if len(emitter.names) != 1 {
		t.Fatalf("emitted %v, want only the first approval", emitter.names)
	}
}

func TestApprovalRequesterReleasedOnCancel(t *testing.T) {
	emitter := &recordingEmitter{}
	r := newTestRequester(t, emitter)
	defer r.reset()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := r.request(ctx, "s1", config.ApprovalSuggest,
			agent.ApprovalRequest{ToolName: "bash", Policy: agent.PolicyExec})
		done <- err
	}()

	waitForApproval(t, r)
	cancel()

	err := <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	r.mu.Lock()
	pending := len(r.pending)
	r.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending = %d, want 0 after cancel", pending)
	}
}

func TestResolveUnknownRequestFails(t *testing.T) {
	emitter := &recordingEmitter{}
	r := newTestRequester(t, emitter)
	if err := r.resolve(context.Background(), "missing", agent.Decision{Approved: true}); err == nil {
		t.Fatal("resolving unknown request should fail")
	}
}

func TestApprovalRequesterScopesAlwaysAllowPerSession(t *testing.T) {
	emitter := &recordingEmitter{}
	r := newTestRequester(t, emitter)
	defer r.reset()

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := r.request(context.Background(), "s1", config.ApprovalSuggest,
			agent.ApprovalRequest{ToolName: "write", Policy: agent.PolicyWrite}); err != nil {
			t.Errorf("request: %v", err)
		}
	}()

	requestID := waitForApproval(t, r)
	if err := r.resolve(context.Background(), requestID, agent.Decision{Approved: true, AlwaysAllow: true}); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	<-done

	// 另一个会话仍应弹审批，不能被 A 会话的放行静默带过。
	blocked := make(chan struct{})
	go func() {
		defer close(blocked)
		if _, err := r.request(context.Background(), "s2", config.ApprovalSuggest,
			agent.ApprovalRequest{ToolName: "write", Policy: agent.PolicyWrite}); err != nil {
			t.Errorf("request: %v", err)
		}
	}()

	secondID := waitForApproval(t, r)
	if err := r.resolve(context.Background(), secondID, agent.Decision{Approved: false, Reason: "另一个会话"}); err != nil {
		t.Fatalf("resolve second: %v", err)
	}
	<-blocked

	if len(emitter.names) != 2 {
		t.Fatalf("emitted %v, want two approval events", emitter.names)
	}
}

func TestForgetSessionClearsOnlyTargetSession(t *testing.T) {
	r := newTestRequester(t, &recordingEmitter{})
	r.alwaysAllow[allowKey("s1", "write")] = struct{}{}
	r.alwaysAllow[allowKey("s2", "write")] = struct{}{}

	r.forgetSession("s1")

	if _, ok := r.alwaysAllow[allowKey("s1", "write")]; ok {
		t.Fatal("session s1 should be cleared")
	}
	if _, ok := r.alwaysAllow[allowKey("s2", "write")]; !ok {
		t.Fatal("session s2 should be preserved")
	}
}

// newTestRequester 构造带临时数据库的审批请求器。
//
// 审批裁决会写审计记录，所以必须注入真实的 Store。
func newTestRequester(t *testing.T, emitter Emitter) *approvalRequester {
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
	return newApprovalRequester(emitter, st)
}

// waitForApproval 等待挂起请求出现并返回其 ID。
func waitForApproval(t *testing.T, r *approvalRequester) string {
	t.Helper()
	for i := 0; i < 500; i++ {
		r.mu.Lock()
		for id := range r.pending {
			r.mu.Unlock()
			return id
		}
		r.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	t.Fatal("approval request never appeared")
	return ""
}

func TestIsValidApprovalMode(t *testing.T) {
	for _, mode := range append(config.ApprovalModes(), "") {
		if !config.IsValidApprovalMode(mode) {
			t.Errorf("mode %q should be valid", mode)
		}
	}
	if config.IsValidApprovalMode("yolo") {
		t.Error("unknown mode should be invalid")
	}
	if got := config.NormalizeApproval(""); got != config.ApprovalSuggest {
		t.Errorf("NormalizeApproval(\"\") = %q, want suggest", got)
	}
}

func TestSetSessionApprovalValidatesInput(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	newSession(t, st, modelID)

	if err := service.SetSessionApproval(ctx, "s1", "yolo"); err == nil {
		t.Fatal("invalid approval mode should fail")
	} else if !strings.Contains(err.Error(), "审批档位") {
		t.Fatalf("err = %v, want invalid approval mode", err)
	}

	if err := service.SetSessionApproval(ctx, "s1", config.ApprovalFullAuto); err != nil {
		t.Fatalf("set approval: %v", err)
	}
	session, err := st.GetSession(ctx, "s1")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if session.Approval != config.ApprovalFullAuto {
		t.Fatalf("approval = %q, want %q", session.Approval, config.ApprovalFullAuto)
	}
}
