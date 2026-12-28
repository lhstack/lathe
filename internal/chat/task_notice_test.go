package chat

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/process"
	"lathe/internal/store"
	"lathe/internal/subagent"
)

// 用本地 SSE 测试服务跑真实模型适配器、工具、队列与持久化，不依赖凭据或外网。
func newTaskSession(t *testing.T, reply func(int, string) string) (*Service, *eventBus, store.Session, *atomic.Int32) {
	t.Helper()
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, reply(int(calls.Add(1)), string(body)))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolAnthropic}); err != nil {
		t.Fatal(err)
	}
	session, err := db.CreateSession(ctx, store.Session{ID: "source", Title: "原会话", ProviderID: "p1", ModelID: model,
		WorkDir: t.TempDir(), Approval: config.ApprovalFullAuto})
	if err != nil {
		t.Fatal(err)
	}
	return s, bus, session, &calls
}

func TestBackgroundCommandNotifiesBusySession(t *testing.T) {
	ctx := t.Context()
	// 首轮的第二次模型调用等命令结束，确保终态到达时主模型尚未交出执行槽。
	ready := make(chan struct{}, 1)
	s, bus, session, calls := newTaskSession(t, func(n int, request string) string {
		if strings.Contains(request, "check_background_task") || strings.Contains(request, "check_subagent_task") {
			t.Error("unexpected polling tool")
		}
		switch n {
		case 1:
			stream := strings.Replace(anthropicChatTestStream, `"type":"text","text":""`,
				`"type":"tool_use","id":"cmd1","name":"run_command_background","input":{}`, 1)
			stream = strings.Replace(stream, `"type":"text_delta","text":"ok"`,
				`"type":"input_json_delta","partial_json":"{\"command\":\"echo task-output\"}"`, 1)
			return strings.Replace(stream, "end_turn", "tool_use", 1)
		case 2:
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Error("notification missing while model busy")
			}
		case 3:
			if !strings.Contains(request, "后台任务通知") || !strings.Contains(request, "task-output") || strings.Contains(request, "originId") {
				t.Error("missing automatic result in model input")
			}
		}
		return anthropicChatTestStream
	})
	other, err := s.store.CreateSession(ctx, store.Session{ID: "other", WorkDir: session.WorkDir, ProviderID: session.ProviderID, ModelID: session.ModelID})
	if err != nil {
		t.Fatal(err)
	}
	s.emitter = queueHook(func(name string, payload any) {
		bus.Emit(name, payload)
		if q, ok := payload.(events.Queued); ok && len(q.Tasks) > 0 {
			if q.Pending != 0 || len(q.Items) != 0 || !q.Running || q.SessionID != session.ID {
				t.Errorf("task leaked into draft queue: %+v", q)
			}
			select {
			case ready <- struct{}{}:
			default:
			}
		}
	})
	if err := s.Send(ctx, session.ID, "请在后台运行测试", "", nil); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, session.ID)
	rows, err := s.ListMessages(ctx, session.ID)
	if err != nil || len(rows) != 6 || calls.Load() != 3 {
		t.Fatalf("rows=%+v calls=%d events=%v err=%v", rows, calls.Load(), bus.names(), err)
	}
	if rows[1].Role != "assistant" || rows[2].Role != "tool" || !rows[3].Continued || rows[3].Content != "ok" ||
		rows[4].Role != store.RoleTask || rows[4].Task == nil || rows[4].Task.OriginID != rows[0].ID || rows[4].Task.Status != process.StatusOK ||
		rows[4].Task.ExitCode == nil || *rows[4].Task.ExitCode != 0 || rows[4].Content != "task-output" || rows[5].Content != "ok" {
		t.Fatalf("bad turn ordering: %+v", rows)
	}
	payload, ok := bus.find(events.NameAgentTask)
	if !ok || payload.(events.Task).MessageID != rows[4].ID || payload.(events.Task).ContinuedSeq != rows[3].Seq {
		t.Fatalf("task receipt: %+v", payload)
	}
	if names := bus.names(); slices.Index(names, events.NameAgentTask) <= slices.Index(names, events.NameAgentDone) || !busTaskCount(names, 1) {
		t.Fatalf("unexpected receipt order: %v", names)
	}
	first, firstOK := bus.find(events.NameAgentDone)
	last, lastOK := bus.last(events.NameAgentDone)
	if !firstOK || !lastOK || first.(events.Done).TaskTurn || !last.(events.Done).TaskTurn {
		t.Fatal("only the automatic follow-up should carry taskTurn")
	}
	if rows, err := s.ListMessages(ctx, other.ID); err != nil || len(rows) != 0 || s.IsRunning(other.ID) {
		t.Fatalf("same-directory session received result: %+v %v", rows, err)
	}
}

func busTaskCount(names []string, want int) bool {
	count := 0
	for _, name := range names {
		if name == events.NameAgentTask {
			count++
		}
	}
	return count == want
}

func TestSubagentNotificationHandoff(t *testing.T) {
	for _, mode := range []string{"background", "timeout", "foreground", "stop"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			started, release := make(chan struct{}), make(chan struct{})
			s, bus, session, calls := newTaskSession(t, func(n int, request string) string {
				if n == 1 && mode != "foreground" {
					close(started)
					select {
					case <-release:
					case <-time.After(5 * time.Second):
						t.Error("subagent start blocked")
					}
				}
				if n == 2 && mode == "stop" && !strings.Contains(request, manualTaskCancellation) {
					t.Error("主模型没有收到手动取消原因")
				}
				if n == 2 && !strings.Contains(request, "后台任务通知") {
					t.Error("wakeup missing task result")
				}
				return anthropicChatTestStream
			})
			origin := appendMessage(t, s.store, session.ID, "u1", "user", "委派任务")
			appendMessage(t, s.store, session.ID, "a1", "assistant", "已安排")
			def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "helper", ProviderID: session.ProviderID, ModelID: session.ModelID})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionSubAgents(ctx, session.ID, []string{def.ID}); err != nil {
				t.Fatal(err)
			}
			settings, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			target := taskTarget{service: s, sessionID: session.ID, originID: origin.ID}
			tools := s.subAgentTools(ctx, target, session.WorkDir, "", settings)
			parent, cancel := context.WithCancel(ctx)
			defer cancel()
			var result string
			for _, tool := range tools {
				if tool.Name == "check_subagent_task" || strings.Contains(tool.Description, "check_subagent_task") {
					t.Fatal("polling tool still registered")
				}
				if tool.Name == "run_subagent" {
					result, err = tool.Run(parent, fmt.Sprintf(`{"name":"helper","prompt":"test","background":%t,"wait_seconds":1}`, mode == "background" || mode == "stop"))
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			if mode == "foreground" {
				if len(s.SubagentRuns(session.ID)) != 0 || slices.Contains(bus.names(), events.NameAgentSubagent) {
					t.Fatal("foreground completion must not create a background card")
				}
				if !strings.HasSuffix(result, "\nok") || s.IsRunning(session.ID) || !busTaskCount(bus.names(), 0) || calls.Load() != 1 {
					t.Fatalf("foreground task was delivered twice: %s %v", result, bus.names())
				}
				return
			}
			cancel() // 原回合已经结束，子代理仍须通知并唤醒。
			tasks := s.subagents.List()
			if len(tasks) != 1 || !strings.Contains(result, tasks[0].ID) {
				t.Fatalf("task not started: %s", result)
			}
			live := s.SubagentRuns(session.ID)
			if len(live) != 1 || live[0].ID != tasks[0].ID || live[0].OriginID != origin.ID || live[0].Status != subagent.StatusRunning {
				t.Fatalf("missing background snapshot after handoff: %+v", live)
			}
			if mode == "stop" {
				// 先让子代理请求进入模拟网关，才能把后续一次请求明确归给主会话。
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("子代理请求未到达测试网关")
				}
				other := newSession(t, s.store, session.ModelID)
				if err := s.StopSubagentTask(ctx, other.ID, tasks[0].ID); err == nil {
					t.Fatal("other session cancelled subagent")
				}
				if err := s.StopSubagentTask(ctx, session.ID, tasks[0].ID); err != nil {
					t.Fatal(err)
				}
				if err := s.StopSubagentTask(ctx, session.ID, tasks[0].ID); err == nil {
					t.Fatal("duplicate cancellation was accepted")
				}
			}
			close(release)
			payload := bus.waitFor(t, events.NameAgentTask).(events.Task)
			waitIdleSession(t, s, session.ID)
			if payload.Task.ID != tasks[0].ID || payload.Task.OriginID != origin.ID || payload.Task.Kind != "subagent" || !busTaskCount(bus.names(), 1) {
				t.Fatalf("unexpected notification: %+v %v", payload, bus.names())
			}
			if mode == "stop" {
				if payload.Task.Status != subagent.StatusStopped || payload.Content != manualTaskCancellation || calls.Load() != 2 {
					t.Fatalf("stop notice=%+v requests=%d, want one subagent request and one parent wakeup", payload, calls.Load())
				}
			} else if payload.Content != "ok" || payload.Task.Status != subagent.StatusOK || calls.Load() != 2 {
				t.Fatalf("wrong result: %+v calls=%d", payload, calls.Load())
			}
			if _, ok := bus.find(events.NameAgentUser); ok {
				t.Fatal("task must not create a user receipt")
			}
			rows, err := s.ListMessages(ctx, session.ID)
			if err != nil || len(rows) != 4 || rows[2].Role != store.RoleTask || rows[3].Role != "assistant" || rows[3].Content != "ok" {
				t.Fatalf("no automatic reply: %+v %v", rows, err)
			}
			finished := s.SubagentRuns(session.ID)
			if len(finished) != 1 || finished[0].ID != live[0].ID || finished[0].Status != payload.Task.Status ||
				finished[0].Revision <= live[0].Revision || finished[0].MessageID != payload.MessageID {
				t.Fatalf("terminal snapshot not attached to its receipt: %+v", finished)
			}
			if err := s.ClearMessages(ctx, session.ID); err != nil {
				t.Fatal(err)
			}
			removed, ok := bus.last(events.NameAgentSubagent)
			if !ok || !removed.(events.Subagent).Removed || len(s.SubagentRuns(session.ID)) != 0 {
				t.Fatalf("clear left stale subagent progress: %+v", removed)
			}
		})
	}
}

func TestBackgroundCommandCancellationSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test command requires POSIX tail")
	}
	for _, mode := range []string{"manual", "tool", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, bus, session, calls := newTaskSession(t, func(_ int, request string) string {
				if !strings.Contains(request, manualTaskCancellation) {
					t.Error("manual cancellation missing from model input")
				}
				return anthropicChatTestStream
			})
			origin := appendMessage(t, s.store, session.ID, "u", "user", "后台运行")
			appendMessage(t, s.store, session.ID, "a", "assistant", "已启动")
			other, err := s.store.CreateSession(ctx, store.Session{ID: "other", Title: "其他会话", ProviderID: session.ProviderID, ModelID: session.ModelID, WorkDir: session.WorkDir})
			if err != nil {
				t.Fatal(err)
			}
			target := s.taskTargetFor(session.ID, origin.ID)
			manager := s.processManagerFor(session.ID)
			t.Cleanup(manager.StopAll)
			finished := make(chan process.Task, 1)
			task, err := manager.StartWithNotify(ctx, t.TempDir(), "", "exec tail -f /dev/null", func(result process.Task) {
				target.command(result)
				finished <- result
			})
			if err != nil {
				t.Fatal(err)
			}
			if seen, err := s.BackgroundTasks(ctx, other.ID); err != nil || len(seen) != 0 {
				t.Fatalf("another session can see command: %+v %v", seen, err)
			}
			if err := s.StopBackgroundTask(ctx, other.ID, task.ID); err == nil {
				t.Fatal("another session stopped the command")
			}
			switch mode {
			case "manual":
				err = s.StopBackgroundTask(ctx, session.ID, task.ID)
			case "tool":
				_, err = manager.RequestStop(task.ID)
			case "cleanup":
				manager.StopAll()
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.StopBackgroundTask(ctx, session.ID, task.ID); err == nil {
				t.Fatal("duplicate stop changed cancellation source")
			}
			select {
			case result := <-finished:
				if result.Status != process.StatusStopped || result.ManualStop != (mode == "manual") {
					t.Fatalf("unexpected result: %+v", result)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("command did not stop")
			}
			waitIdleSession(t, s, session.ID)
			want := 0
			if mode == "manual" {
				want = 1
				notice := bus.waitFor(t, events.NameAgentTask).(events.Task)
				if notice.Task.ID != task.ID || notice.Task.OriginID != origin.ID || notice.Task.Status != process.StatusStopped || !strings.HasSuffix(notice.Content, manualTaskCancellation) {
					t.Fatalf("wrong stop notice: %+v", notice)
				}
			}
			if !busTaskCount(bus.names(), want) || int(calls.Load()) != want {
				t.Fatalf("events=%v calls=%d, want %d wakeups", bus.names(), calls.Load(), want)
			}
		})
	}
}

func TestSubagentNonManualStopDoesNotWakeSession(t *testing.T) {
	for _, mode := range []string{"tool", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, bus, session, calls := newTaskSession(t, func(int, string) string { return anthropicChatTestStream })
			origin := appendMessage(t, s.store, session.ID, "u", "user", "启动子代理")
			progress, done := s.subagents.Start(ctx, subagent.Request{SessionID: session.ID, OriginID: origin.ID, AgentName: "helper"}, func(ctx context.Context, _ *subagent.Progress) (string, error) {
				<-ctx.Done()
				return "", ctx.Err()
			}, s.emitSubagent)
			t.Cleanup(s.subagents.StopAll)
			if err := s.StopSubagentTask(ctx, session.ID, progress.ID()); err == nil {
				t.Fatal("foreground task accepted a sidebar stop")
			}
			progress.Show()
			progress.Retry(3)
			if mode == "cleanup" {
				s.subagents.StopAll()
			} else if err := s.stopBackgroundSubagent(session.ID, progress.ID(), false); err != nil {
				t.Fatal(err)
			}
			if err := s.StopSubagentTask(ctx, session.ID, progress.ID()); err == nil {
				t.Fatal("manual stop overwrote an automatic stop")
			}
			select {
			case result := <-done:
				if result.ManualStop || result.Status != subagent.StatusStopped {
					t.Fatalf("wrong stop reason: %+v", result)
				}
				s.taskTargetFor(session.ID, origin.ID).subagent(result)
			case <-time.After(3 * time.Second):
				t.Fatal("subagent did not stop")
			}
			if !busTaskCount(bus.names(), 0) || calls.Load() != 0 {
				t.Fatalf("automatic stop woke parent: %v", bus.names())
			}
		})
	}
}

func TestTaskNotificationSkipsClearedOrDeletedOrigin(t *testing.T) {
	ctx := t.Context()
	s, bus, session, calls := newTaskSession(t, func(int, string) string { return anthropicChatTestStream })
	origin := appendMessage(t, s.store, session.ID, "u1", "user", "old")
	target := taskTarget{service: s, sessionID: session.ID, originID: origin.ID}
	if err := s.ClearMessages(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, s.store, session.ID, "u2", "user", "new") // seq 被复用。
	target.command(process.Task{ID: "cmd", Status: process.StatusFailed, Output: "failed"})
	if err := s.DeleteSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	target.subagent(subagent.Task{ID: "sa", Status: subagent.StatusOK, Result: "late"})
	if calls.Load() != 0 || s.IsRunning(session.ID) || !busTaskCount(bus.names(), 0) || slices.Contains(bus.names(), events.NameAgentError) {
		t.Fatalf("stale task sent: %v", bus.names())
	}
}

// 模拟重做占用执行槽后、历史裁剪成功前到达的通知。旧结果不能触发新回合，
// 其他来源的通知仍然要和用户草稿按原顺序交接。
func TestQueuedResultsDuringRegeneration(t *testing.T) {
	ctx := t.Context()
	s, bus, session, calls := newTaskSession(t, func(int, string) string { return anthropicChatTestStream })
	id := session.ID
	first := appendMessage(t, s.store, id, "first", "user", "早先的问题")
	appendMessage(t, s.store, id, "a1", "assistant", "已启动")
	last := appendMessage(t, s.store, id, "last", "user", "重做这轮")
	appendMessage(t, s.store, id, "a2", "assistant", "原回答")
	earlier, old := s.taskTargetFor(id, first.ID), s.taskTargetFor(id, last.ID)
	if _, err := s.claimRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	old.command(process.Task{ID: "stale", Status: process.StatusOK})
	if err := s.SendTracked(ctx, id, "先发", "", "before", nil, false); err != nil {
		t.Fatal(err)
	}
	earlier.command(process.Task{ID: "keep", Status: process.StatusOK})
	old.subagent(subagent.Task{ID: "stale-child", AgentName: "helper", Status: subagent.StatusOK})
	if err := s.SendTracked(ctx, id, "后发", "", "after", nil, false); err != nil {
		t.Fatal(err)
	}
	before, _, _, _ := s.RunSnapshot(id)
	if !before.Running || before.ActiveUserSeq != 0 || len(before.Tasks) != 3 || before.Pending != 2 {
		t.Fatalf("unexpected preparation snapshot: %+v", before)
	}
	s.invalidateTaskOrigin(id, last.ID)
	after, _, _, _ := s.RunSnapshot(id)
	if after.QueueRevision <= before.QueueRevision || len(after.Tasks) != 1 || after.Tasks[0].ID != "keep" || after.Tasks[0].OriginID != first.ID || after.Pending != 2 {
		t.Fatalf("unexpected updated queue: %+v", after)
	}
	s.finishRun(id, ctx)
	waitIdleSession(t, s, id)
	rows, err := s.ListMessages(ctx, id)
	if err != nil || len(rows) != 10 || rows[4].Content != "先发" || rows[6].Task == nil || rows[6].Task.ID != "keep" || rows[8].Content != "后发" || calls.Load() != 3 || !busTaskCount(bus.names(), 1) {
		t.Fatalf("wrong delivery order: rows=%+v calls=%d err=%v", rows, calls.Load(), err)
	}
}

func TestTaskNotificationsAndQueuedMessagesShareOneSlot(t *testing.T) {
	ctx := t.Context()
	s, bus, session, calls := newTaskSession(t, func(int, string) string { return anthropicChatTestStream })
	id := session.ID
	// 在回执与 done 的同步回调中读取快照，观察下一条尚未落库的交接窗口。
	s.emitter = queueHook(func(name string, payload any) {
		bus.Emit(name, payload)
		switch ev := payload.(type) {
		case events.Task:
			snapshot, _, _, _ := s.RunSnapshot(id)
			active := ev.InTurnSeq
			if active == 0 {
				active = ev.Seq
			}
			if !snapshot.Running || snapshot.ActiveUserSeq != active {
				t.Errorf("task %d not active: %+v", ev.Seq, snapshot)
			}
		case events.Done:
			snapshot, _, _, _ := s.RunSnapshot(id)
			if snapshot.ActiveUserSeq != 0 || snapshot.Running != ev.More {
				t.Errorf("finished input %d still active or wrong handoff: %+v", ev.UserSeq, snapshot)
			}
		}
	})
	origin := appendMessage(t, s.store, id, "u", "user", "开始")
	appendMessage(t, s.store, id, "a", "assistant", "处理中")
	turn, err := s.claimRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SendTracked(ctx, id, "先发", "", "first", nil, false); err != nil {
		t.Fatal(err)
	}
	target := taskTarget{service: s, sessionID: id, originID: origin.ID}
	var group sync.WaitGroup
	group.Go(func() {
		target.command(process.Task{ID: "cmd", Command: "test", Status: process.StatusFailed, ExitCode: 7, Output: strings.Repeat("长", 20000) + "错误信息\n"})
	})
	group.Go(func() {
		target.subagent(subagent.Task{ID: "sub", AgentName: "helper", Status: subagent.StatusFailed, Error: "模型不可用"})
	})
	group.Wait()
	if err := s.SendTracked(ctx, id, "后发", "", "last", nil, false); err != nil {
		t.Fatal(err)
	}
	if err := s.MoveQueued(ctx, id, "last", -1); err != nil {
		t.Fatal(err)
	}
	q, _, _, _ := s.RunSnapshot(id)
	if turn.Err() != nil || calls.Load() != 0 || len(q.Tasks) != 2 || len(q.Items) != 2 || q.Items[0].LocalID != "last" || s.PendingMessages(id) != 2 {
		t.Fatalf("unexpected pending tasks: %+v", q)
	}
	s.finishRun(id, ctx)
	waitIdleSession(t, s, id)
	rows, err := s.ListMessages(ctx, id)
	if err != nil || len(rows) != 9 || rows[2].Content != "后发" || rows[7].Content != "先发" || calls.Load() != 3 || !busTaskCount(bus.names(), 2) {
		t.Fatalf("wrong handoff: %v calls=%d err=%v", bus.names(), calls.Load(), err)
	}
	if rows[4].Role != store.RoleTask || rows[5].Role != store.RoleTaskResult || rows[6].Content != "ok" {
		t.Fatal("two adjacent results must share one turn and one answer")
	}
	for i, task := range q.Tasks {
		row := rows[4+i]
		if row.Task == nil || row.Task.ID != task.ID || row.Task.Status != "failed" {
			t.Fatalf("wrong task/reply pair: %+v", row.Task)
		}
		if task.ID == "cmd" && (!strings.HasSuffix(row.Content, "错误信息") || len([]rune(row.Content)) > 16500 || row.Task.ExitCode == nil || *row.Task.ExitCode != 7) {
			t.Fatal("command notification must contain bounded output and exit code")
		}
		if task.ID == "sub" && row.Content != "模型不可用" {
			t.Fatal("missing failure reason")
		}
	}
}

// 由真实工具调用进入取消登记表，区分单次取消与停止父回合。
func TestForegroundSubagentCancellation(t *testing.T) {
	for _, mode := range []string{"tool", "parent"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			started, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			finish := func() { releaseOnce.Do(func() { close(release) }) }
			defer finish()
			s, bus, session, calls := newTaskSession(t, func(n int, _ string) string {
				switch n {
				case 1:
					stream := strings.Replace(anthropicChatTestStream, `"type":"text","text":""`, `"type":"tool_use","id":"child-call","name":"run_subagent","input":{}`, 1)
					stream = strings.Replace(stream, `"type":"text_delta","text":"ok"`, `"type":"input_json_delta","partial_json":"{\"name\":\"helper\",\"prompt\":\"inspect\"}"`, 1)
					return strings.Replace(stream, "end_turn", "tool_use", 1)
				case 2:
					close(started)
					select {
					case <-release:
					case <-time.After(8 * time.Second):
						t.Error("parent failed to release foreground tool")
					}
				}
				return anthropicChatTestStream
			})
			def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "helper", ProviderID: session.ProviderID, ModelID: session.ModelID})
			if err != nil {
				t.Fatal(err)
			}
			if err = s.SetSessionSubAgents(ctx, session.ID, []string{def.ID}); err != nil {
				t.Fatal(err)
			}
			if err = s.Send(ctx, session.ID, "检查", "", nil); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("child not started")
			}
			snapshot, _, _, _ := s.RunSnapshot(session.ID)
			if !snapshot.Running || snapshot.ActiveUserSeq != 1 {
				t.Fatalf("active session: %+v", snapshot)
			}
			if mode == "parent" {
				s.Stop(session.ID)
			} else if err = s.CancelTool(session.ID, "child-call"); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, session.ID)
			finish()
			if mode == "parent" {
				notice := bus.waitFor(t, events.NameAgentTask).(events.Task)
				waitIdleSession(t, s, session.ID)
				if notice.Task.Status != subagent.StatusOK || !busTaskCount(bus.names(), 1) {
					t.Fatalf("parent stop must hand off once: %+v %v", notice, bus.names())
				}
				return
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && s.subagents.List()[0].Status == subagent.StatusRunning {
				time.Sleep(time.Millisecond)
			}
			child := s.subagents.List()[0]
			rows, err := s.ListMessages(ctx, session.ID)
			if err != nil || len(rows) != 4 || rows[2].Content != agent.CancelledOutput || rows[3].Content != "ok" || child.Status != subagent.StatusStopped || calls.Load() != 3 || !busTaskCount(bus.names(), 0) || slices.Contains(bus.names(), events.NameAgentSubagent) {
				t.Fatalf("cancelled child: status=%s requests=%d events=%v rows=%+v err=%v", child.Status, calls.Load(), bus.names(), rows, err)
			}
		})
	}
}

func TestRegenerateDiscardsOnlyReplacedTaskResults(t *testing.T) {
	ctx := t.Context()
	s, bus, session, calls := newTaskSession(t, func(int, string) string { return anthropicChatTestStream })
	id := session.ID
	first := appendMessage(t, s.store, id, "first", "user", "较早的任务")
	appendMessage(t, s.store, id, "a1", "assistant", "已启动")
	question := appendMessage(t, s.store, id, "last", "user", "重做这轮")
	appendMessage(t, s.store, id, "a2", "assistant", "旧回复")
	earlier, old := s.taskTargetFor(id, first.ID), s.taskTargetFor(id, question.ID)
	release := make(chan struct{})
	progress, done := s.subagents.Start(ctx, subagent.Request{SessionID: id, OriginID: question.ID, AgentName: "helper"}, func(ctx context.Context, _ *subagent.Progress) (string, error) {
		select {
		case <-release:
			return "old_result", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}, s.emitSubagent)
	progress.Show()
	if err := s.Regenerate(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	close(release)
	old.subagent(<-done)
	old.command(process.Task{ID: "old-command", Status: process.StatusOK})
	waitIdleSession(t, s, id)
	rows, err := s.ListMessages(ctx, id)
	if err != nil || len(rows) != 4 || rows[3].Content != "ok" || calls.Load() != 1 || len(s.SubagentRuns(id)) != 0 || !busTaskCount(bus.names(), 0) {
		t.Fatalf("stale result after regenerate: rows=%+v events=%v err=%v", rows, bus.names(), err)
	}
	latest := s.taskTargetFor(id, question.ID)
	earlier.command(process.Task{ID: "earlier", Status: process.StatusOK})
	latest.command(process.Task{ID: "latest", Status: process.StatusOK})
	waitIdleSession(t, s, id)
	rows, err = s.ListMessages(ctx, id)
	if err != nil || len(rows) != 8 || rows[4].Task == nil || rows[4].Task.ID != "earlier" || rows[6].Task == nil || rows[6].Task.ID != "latest" || calls.Load() != 3 {
		t.Fatalf("lost valid task: %+v %v", rows, err)
	}
}
