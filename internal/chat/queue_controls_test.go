package chat

import (
	"context"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/events"
)

// Check every one-step move for all permutations of queues of one to four items.
func TestMoveQueuedPermutations(t *testing.T) {
	ctx := context.Background()
	service, st, emitter, modelID := newTestService(t)
	session := newSession(t, st, modelID)
	run, release, err := service.beginRun(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var check func([]QueuedMessage, int)
	check = func(q []QueuedMessage, start int) {
		if start < len(q) {
			for i := start; i < len(q); i++ {
				q[start], q[i] = q[i], q[start]
				check(q, start+1)
				q[start], q[i] = q[i], q[start]
			}
			return
		}
		for i, msg := range q {
			for _, d := range []int{-2, -1, 0, 1, 2} {
				service.queue[session.ID] = append([]QueuedMessage(nil), q...)
				want := append([]QueuedMessage(nil), q...)
				valid := (d == 1 || d == -1) && i+d >= 0 && i+d < len(q)
				if valid {
					want[i], want[i+d] = want[i+d], want[i]
				}
				count := len(emitter.payloads)
				err := service.MoveQueued(ctx, session.ID, msg.LocalID, d)
				if (err == nil) != valid || !reflect.DeepEqual(service.queue[session.ID], want) {
					t.Fatalf("queue %v move %s %d: %v, got %v", q, msg.LocalID, d, err, service.queue[session.ID])
				}
				if run.Err() != nil || service.sessions[session.ID].stopped {
					t.Fatal("reordering stopped the current turn")
				}
				if !valid {
					if len(emitter.payloads) != count {
						t.Fatal("rejected move emitted a snapshot")
					}
					continue
				}
				if len(emitter.payloads) != count+1 {
					t.Fatal("missing queue event")
				}
				ev, ok := emitter.payloads[count].(events.Queued)
				if !ok || ev.Steer || ev.Pending != len(q) || ev.SessionID != session.ID || !reflect.DeepEqual(ev.Items, service.QueuedMessages(session.ID)) {
					t.Fatalf("invalid snapshot: %+v", ev)
				}
				for j, m := range want {
					if ev.Items[j].LocalID != m.LocalID {
						t.Fatalf("row %d has wrong id", j)
					}
				}
			}
		}
	}
	var q []QueuedMessage
	for i := 0; i < 4; i++ {
		q = append(q, QueuedMessage{LocalID: fmt.Sprint(i), Content: "相同正文", Reasoning: fmt.Sprint(i), CreatedAt: time.Unix(int64(i), 0), Files: []Attachment{{Name: fmt.Sprint(i) + ".png", MimeType: "image/png"}}, Options: TurnOptions{WebSearch: i%2 == 0}})
		check(q, 0)
	}
	for _, id := range []string{"", "  ", "already-consumed"} {
		if service.MoveQueued(ctx, session.ID, id, 1) == nil {
			t.Fatalf("accepted stale id %q", id)
		}
	}
	if service.MoveQueued(ctx, "missing-session", "0", 1) == nil {
		t.Fatal("missing session accepted")
	}
}

func TestDirectSteerAndReorderExecution(t *testing.T) {
	ctx := context.Background()
	service, st, bus, session := newApprovalTurn(t, ctx)
	if err := service.SendTracked(ctx, session.ID, "执行中", "", "initial", nil, false); err != nil {
		t.Fatal(err)
	}
	bus.waitFor(t, events.NameAgentApproval)
	for _, id := range []string{"a", "b", "c"} {
		if err := service.SendTracked(ctx, session.ID, id, "", id, nil, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.MoveQueued(ctx, session.ID, "c", -1); err != nil {
		t.Fatal(err)
	}
	if err := service.MoveQueued(ctx, session.ID, "a", 1); err != nil {
		t.Fatal(err)
	}
	if err := service.EditQueued(ctx, session.ID, "a", "edited", nil); err != nil {
		t.Fatal(err)
	}
	if err := service.CancelQueued(ctx, session.ID, "b"); err != nil {
		t.Fatal(err)
	}
	if err := service.SendTracked(ctx, session.ID, "   ", "", "bad", nil, true); err == nil {
		t.Fatal("empty steering must be rejected")
	}
	if _, ended := bus.find(events.NameAgentDone); ended || len(service.PendingInteractions(session.ID).Approvals) != 1 {
		t.Fatal("move/edit/cancel/invalid steer interrupted pending approval")
	}
	if err := service.SendWithOptions(ctx, session.ID, "引导", "", "first", nil, TurnOptions{Steer: true}); err != nil {
		t.Fatal(err)
	}
	if len(service.PendingInteractions(session.ID).Approvals) != 1 {
		t.Fatal("引导不能取消审批")
	}
	if _, ok := bus.find(events.NameAgentDone); ok {
		t.Fatal("引导不应提前结束回合")
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		for _, a := range service.PendingInteractions(session.ID).Approvals {
			_ = service.ResolveApproval(ctx, a.RequestID, false, false, "离线测试拒绝")
		}
		if last, ok := bus.last(events.NameAgentUser); ok && last.(events.User).LocalID == "a" && !service.IsRunning(session.ID) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if service.IsRunning(session.ID) {
		service.Stop(session.ID)
		waitIdleSession(t, service, session.ID)
		t.Fatal("queue did not drain")
	}
	first := bus.waitFor(t, events.NameAgentDone).(events.Done)
	if first.Stopped || !first.More || first.Error != "" {
		t.Fatalf("unwanted first outcome: %+v", first)
	}
	var ids, receipts, contents []string
	bus.mu.Lock()
	for _, e := range bus.events {
		if e.name == events.NameAgentUser {
			ids = append(ids, e.payload.(events.User).LocalID)
			receipts = append(receipts, e.payload.(events.User).Content)
		}
	}
	bus.mu.Unlock()
	rows, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Role == "user" || row.Role == "steer" {
			contents = append(contents, row.Content)
		}
	}
	if !reflect.DeepEqual(receipts, contents) {
		t.Fatalf("receipt=%v stored=%v", receipts, contents)
	}
	if !reflect.DeepEqual(ids, []string{"initial", "first", "c", "a"}) || !reflect.DeepEqual(contents, []string{"执行中", "引导", "c", "edited"}) || service.PendingMessages(session.ID) != 0 {
		t.Fatalf("ids=%v persisted=%v", ids, contents)
	}
	if service.MoveQueued(ctx, session.ID, "a", -1) == nil {
		t.Fatal("accepted a processed row")
	}
}

func TestSteerSearchAndAttachmentOptions(t *testing.T) {
	ctx := context.Background()
	service, st, _, modelID := newTestService(t)
	session := newSession(t, st, modelID)
	run, release, err := service.beginRun(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	opts := TurnOptions{Steer: true, WebSearch: true}
	if err := service.SendTracked(ctx, session.ID, "old", "", "old", nil, false); err != nil {
		t.Fatal(err)
	}
	if err := service.SendWithOptions(ctx, session.ID, "denied", "", "denied", nil, opts); err == nil {
		t.Fatal("accepted unsupported search")
	}
	if err := service.SendTracked(ctx, session.ID, "", "", "invalid", []Attachment{{MimeType: "text/plain"}}, true); err == nil {
		t.Fatal("accepted unsupported file")
	}
	if run.Err() != nil || service.PendingMessages(session.ID) != 1 {
		t.Fatal("invalid steer disturbed queue")
	}
	m, err := st.GetModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,audio,web_search"
	if err := st.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	files := []Attachment{{Name: "clip.wav", MimeType: "audio/wav", Base64Data: "UklGRgAAAABXQVZFZm10IA=="}}
	if err := service.SendWithOptions(ctx, session.ID, "", "", "audio", files, opts); err != nil {
		t.Fatal(err)
	}
	if run.Err() != nil {
		t.Fatal("valid steer cancelled the turn")
	}
	q := service.queue[session.ID]
	if len(q) != 2 || q[0].LocalID != "audio" || !reflect.DeepEqual(q[0].Files, files) || q[0].Options != (TurnOptions{WebSearch: true}) || q[1].Options != (TurnOptions{}) {
		t.Fatalf("wrong queued options: %+v", q)
	}
}

// Re-enter SendTracked exactly when the last waiting row has been taken, before its user receipt.
type handoffEmitter struct {
	*eventBus
	duringHandoff func()
}

func (e *handoffEmitter) Emit(name string, payload any) {
	e.eventBus.Emit(name, payload)
	if name == events.NameAgentQueued && payload.(events.Queued).Pending == 0 && e.duringHandoff != nil {
		callback := e.duringHandoff
		e.duringHandoff = nil
		callback()
	}
}

func TestSteerDuringQueueHandoff(t *testing.T) {
	ctx := context.Background()
	service, st, bus, session := newApprovalTurn(t, ctx)
	if _, err := service.claimRun(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.SendTracked(ctx, session.ID, "first", "", "a", nil, false); err != nil {
		t.Fatal(err)
	}
	service.emitter = &handoffEmitter{eventBus: bus, duringHandoff: func() {
		if !service.IsRunning(session.ID) {
			t.Error("queue head not reserved")
		}
		state, _, _, _ := service.RunSnapshot(session.ID)
		if state.ActiveUserSeq != 0 || state.SteeringTarget == nil || state.SteeringTarget.WebSearch {
			t.Errorf("wrong target before user receipt: %+v", state)
		}
		// 本轮模型未声明联网能力。即使下一轮的开关为开，也只追加文本。
		if err := service.SendWithOptions(ctx, session.ID, "second", "", "b", nil, TurnOptions{Steer: true, WebSearch: true}); err != nil {
			t.Error(err)
		}
	}}
	service.finishRun(session.ID, ctx)
	bus.waitFor(t, events.NameAgentApproval)
	service.Stop(session.ID)
	waitIdleSession(t, service, session.ID)
	rows, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	for _, r := range rows {
		if r.Role == "user" || r.Role == "steer" {
			prompts = append(prompts, r.Content)
		}
	}
	if !reflect.DeepEqual(prompts, []string{"first", "second"}) || rows[0].Stopped || rows[0].Continued || rows[1].Role != "steer" {
		t.Fatalf("handoff lost or reordered messages: %+v", rows)
	}
	if err, ok := bus.find(events.NameAgentError); ok {
		t.Fatalf("handoff error: %v", err)
	}
}

type queueHook func(string, any)

func (f queueHook) Emit(name string, payload any) { f(name, payload) }

func TestClearMessagesHandsOffConcurrentSend(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	id := newSession(t, db, modelID).ID
	appendMessage(t, db, id, "u", "user", "old")
	var sent atomic.Bool
	s.emitter = queueHook(func(name string, _ any) {
		if name == events.NameAgentUsage && sent.CompareAndSwap(false, true) {
			if err := s.SendTracked(ctx, id, "new", "", "queued", nil, false); err != nil {
				t.Error(err)
			}
		}
		// Stop after the receipt, before a model request can start.
		if name == events.NameAgentUser {
			s.Stop(id)
		}
	})
	if err := s.ClearMessages(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	rows, err := db.ListMessages(ctx, id)
	if err != nil || len(rows) != 1 || rows[0].Content != "new" || s.PendingMessages(id) != 0 {
		t.Fatalf("rows=%+v pending=%d err=%v", rows, s.PendingMessages(id), err)
	}
}

func TestCancelLastQueuedDuringDone(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	session := newSession(t, db, modelID)
	id := session.ID
	user := appendMessage(t, db, id, "u", "user", "one")
	run, err := s.claimRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SendTracked(ctx, id, "waiting", "", "q", nil, false); err != nil {
		t.Fatal(err)
	}
	before, _, _, _ := s.RunSnapshot(id)
	if !before.Running || before.Pending != 1 {
		t.Fatalf("initial snapshot %+v", before)
	}
	s.emitter = queueHook(func(n string, p any) {
		if n == events.NameAgentDone {
			done := p.(events.Done)
			if !done.More || done.QueueRevision <= before.QueueRevision {
				t.Fatalf("done %+v", done)
			}
			if err := s.CancelQueued(ctx, id, "q"); err != nil {
				t.Fatal(err)
			}
			after, _, _, _ := s.RunSnapshot(id)
			if after.Running || after.Pending != 0 || after.QueueRevision <= done.QueueRevision {
				t.Fatalf("stale snapshot %+v", after)
			}
		}
	})
	s.Stop(id)
	s.run(run, session, "", "", nil, user, TurnOptions{}, nil)
	s.finishRun(id, ctx)
	rows, err := db.ListMessages(ctx, id)
	if err != nil || len(rows) != 1 || rows[0].Continued || !rows[0].Stopped {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}

func TestRejectedSteerKeepsCurrentTurn(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	id := newSession(t, db, model).ID
	run, err := s.claimRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.finishRun(id, ctx)
	for _, file := range []Attachment{
		{Name: "bad.png", MimeType: "image/png"},
		{Name: "bad.png", MimeType: "image/png", Base64Data: "invalid!"},
		{Name: "empty.png", MimeType: "image/png", Base64Data: "data:image/png;base64,"},
		{Name: "empty.pdf", MimeType: "application/pdf", Base64Data: "data:application/pdf;base64,"},
	} {
		err = s.SendWithOptions(ctx, id, "steer", "", "bad", []Attachment{file}, TurnOptions{Steer: true})
		if err == nil || run.Err() != nil || s.PendingMessages(id) != 0 {
			t.Fatalf("file=%s err=%v run=%v pending=%d", file.Name, err, run.Err(), s.PendingMessages(id))
		}
	}
}
