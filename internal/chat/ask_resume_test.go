package chat

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/store"
	"lathe/internal/tools"
)

func TestSessionAskRestartsAndContinues(t *testing.T) {
	for _, mode := range []string{"close", "host-cancel-before-close", "live-answer", "cancel-one", "stop", "personal"} {
		t.Run(mode, func(t *testing.T) { testResumeAsks(t, mode) })
	}
}

func testResumeAsks(t *testing.T, mode string) {
	ctx := t.Context()
	resume := make(chan struct{})
	var requests atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"q-one","type":"function","function":{"name":"ask_user","arguments":"{\"question\":\"选择\",\"options\":[\"A\",\"B\"],\"multiple\":true}"}},{"index":1,"id":"q-two","type":"function","function":{"name":"ask_user","arguments":"{\"question\":\"补充\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		if mode == "personal" {
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
		}
		outputs := map[string]string{}
		for _, msg := range gjson.GetBytes(body, "messages").Array() {
			if msg.Get("role").Str == "tool" {
				outputs[msg.Get("tool_call_id").Str] = msg.Get("content").Str
			}
		}
		first := outputs["q-one"] == `用户的回答：["A","B"]`
		if mode == "cancel-one" {
			first = strings.Contains(outputs["q-one"], "取消")
		}
		if len(outputs) != 2 || !first || outputs["q-two"] != "用户的回答：其他" {
			t.Error("missing paired answers", outputs)
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "续答成功", 20)
	})
	s.asker.emitter = s.emitter
	hostCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := s.Send(hostCtx, id, "请提问", "", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(s.PendingInteractions(id).Asks) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := s.PendingInteractions(id).Asks; len(got) != 2 {
		t.Fatal("missing live questions", got)
	}
	live := s.PendingInteractions(id).Asks
	if live[0].CallID == "q-two" {
		live[0], live[1] = live[1], live[0]
	}
	switch mode {
	case "live-answer":
		if err := s.ResolveAsk(ctx, live[0].RequestID, `["A","B"]`); err != nil {
			t.Fatal(err)
		}
	case "cancel-one":
		if err := s.CancelTool(id, "q-one"); err != nil {
			t.Fatal(err)
		}
		for len(s.PendingInteractions(id).Asks) > 1 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
	case "stop":
		if err := s.Stop(id); err != nil {
			t.Fatal(err)
		}
	case "host-cancel-before-close":
		cancel()
		for s.IsRunning(id) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if s.IsRunning(id) {
			t.Fatal("host cancellation did not end the turn")
		}
	}
	s.Close()
	restart := func() (*Service, *eventBus) {
		bus := newEventBus()
		svc := NewService(s.store, bus, s.cfg)
		t.Cleanup(svc.Close)
		return svc, bus
	}
	next, _ := restart()
	saved := next.PendingInteractions(id).Asks
	if mode == "stop" {
		if len(saved) != 0 || requests.Load() != 1 {
			t.Fatal("stopped turn was restored", saved)
		}
		return
	}
	if mode != "live-answer" && mode != "cancel-one" {
		if len(saved) != 2 || !saved[0].Restored {
			t.Fatal("missing recovered questions", saved)
		}
		if saved[0].CallID == "q-two" {
			saved[0], saved[1] = saved[1], saved[0]
		}
		if !saved[0].Multiple || len(saved[0].Options) != 2 || saved[0].Question != "选择" {
			t.Fatal(saved)
		}
		if err := next.ResolveAsk(ctx, saved[0].RequestID, `["A","B"]`); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 1 || len(next.PendingInteractions(id).Asks) != 1 || next.IsRunning(id) {
		t.Fatal("partial answer started execution")
	}
	if err := next.ResolveAsk(ctx, live[0].RequestID, "second"); err == nil {
		t.Fatal("duplicate accepted")
	}
	next.Close()
	final, bus := restart()
	left := final.PendingInteractions(id).Asks
	if len(left) != 1 || left[0].CallID != "q-two" {
		t.Fatal(left)
	}
	if mode == "personal" {
		// 目标会话必须在主控工具返回、其调用上下文被释放之后仍能续答。
		d := controlDispatch{service: final}
		args := controlArgs{SessionID: id, RequestID: left[0].RequestID, Action: "answer", Text: "其他"}
		toolCtx, finishTool := context.WithCancel(ctx)
		_, err := d.executePersonal(toolCtx, "session_answer", args)
		finishTool()
		close(resume)
		if err != nil {
			t.Fatal(err)
		}
	} else if err := final.ResolveAsk(ctx, left[0].RequestID, "其他"); err != nil {
		t.Fatal(err)
	}
	bus.wait(t)
	final.Close()
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 || len(rows) != 5 || rows[1].Stopped || rows[4].Content != "续答成功" {
		for _, row := range rows {
			t.Log(row.Role, row.ToolName, row.Content, row.Stopped)
		}
		t.Fatal("unexpected replay", requests.Load())
	}
	group, err := s.store.SessionAsks(ctx, id)
	if err != nil || len(group) != 0 {
		t.Fatal(group, err)
	}
}

func TestSessionTodoSnapshotAndClear(t *testing.T) {
	s, db, _, model := newTestService(t)
	ctx := t.Context()
	session := newSession(t, db, model)
	list, err := s.sessionTodoList(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	tool := tools.TodoTool(list, nil)
	if _, err := tool.Run(ctx, `{"todos":[{"id":"a","content":"第一步","status":"completed"},{"id":"b","content":"第二步","active_form":"进行中","status":"in_progress"}]}`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	next := NewService(db, newEventBus(), s.cfg)
	defer next.Close()
	items, err := next.SessionTodos(ctx, session.ID)
	if err != nil || len(items) != 2 || items[1].ActiveForm != "进行中" {
		t.Fatal(items, err)
	}
	list, err = next.sessionTodoList(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := list.Replace([]tools.TodoItem{{ID: "b", Content: "结束", Status: tools.TodoCompleted}}); err != nil {
		t.Fatal(err)
	}
	if err := db.LoadTodos(ctx, session.ID, &items); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	if err := list.Replace([]tools.TodoItem{{ID: "b", Content: "继续", Status: tools.TodoPending}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSessionAsks(ctx, session.ID, []store.SessionAsk{{RequestID: "ask-remaining", Question: "问题"}}); err != nil {
		t.Fatal(err)
	}
	if err := next.ClearMessages(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if len(next.PendingInteractions(session.ID).Asks) != 0 || len(next.TodoList(session.ID)) != 0 {
		t.Fatal("clear left progress")
	}
}

func TestSessionAskCancellation(t *testing.T) {
	s, db, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, db, model).ID
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	group := []store.SessionAsk{{RequestID: "ask-test", InputID: "a", CallID: "tool", Question: "问题"}}
	if err := db.SaveSessionAsks(ctx, id, group); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(id); err != nil {
		t.Fatal(err)
	}
	if got := s.PendingInteractions(id); len(got.Asks) != 0 {
		t.Fatal(got)
	}
	if err := s.ResolveAsk(ctx, "ask-test", "test"); err == nil || !strings.Contains(err.Error(), "结束") {
		t.Fatal(err)
	}
}

func TestSessionAskConcurrentPartialAndStop(t *testing.T) {
	s, db, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, db, model).ID
	ctx := t.Context()
	group := []store.SessionAsk{{RequestID: "ask-a"}, {RequestID: "ask-b"}, {RequestID: "ask-c"}}
	if err := db.SaveSessionAsks(ctx, id, group); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for _, q := range group[:2] {
		go func() { done <- s.ResolveAsk(ctx, q.RequestID, q.RequestID) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got := s.PendingInteractions(id).Asks; len(got) != 1 || got[0].RequestID != "ask-c" {
		t.Fatal(got)
	}
	if err := s.Stop(id); err != nil {
		t.Fatal(err)
	}
	if got := s.PendingInteractions(id).Asks; len(got) != 0 {
		t.Fatal(got)
	}
}
