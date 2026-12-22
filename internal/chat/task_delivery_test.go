package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/process"
	"lathe/internal/store"
	"lathe/internal/subagent"
)

func TestTaskDeliveryRespectsBudgetStopAndUserOrder(t *testing.T) {
	ctx := t.Context()
	s, bus, session, _ := newTaskSession(t, func(int, string) string { return anthropicChatTestStream })
	id := session.ID
	origin := appendMessage(t, s.store, id, "u", "user", "检查")
	runCtx, err := s.claimRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	s.setActiveInput(origin)
	target := s.taskTargetFor(id, origin.ID)
	target.command(process.Task{ID: "first", Command: "test", Status: process.StatusOK, Output: "one!"})
	if err := s.SendTracked(ctx, id, "先处理问题", "", "draft", nil, false); err != nil {
		t.Fatal(err)
	}
	target.subagent(subagent.Task{ID: "second", AgentName: "review", Status: subagent.StatusOK, Result: "two!"})
	stopped, stop := context.WithCancel(runCtx)
	stop()
	if _, input, err := s.appendTaskResults(stopped, id, origin.Seq, nil, 10000); !errors.Is(err, context.Canceled) || input != nil {
		t.Fatalf("cancelled boundary: %v", err)
	}
	if _, input, err := s.appendTaskResults(runCtx, id, origin.Seq, nil, 1); err != nil || input != nil {
		t.Fatalf("oversized task must wait intact: %v", err)
	}
	q, _, _, _ := s.RunSnapshot(id)
	if len(q.Tasks) != 2 || len(q.Items) != 1 || !busTaskCount(bus.names(), 0) {
		t.Fatal("stop or insufficient budget acknowledged a result")
	}
	_, input, err := s.appendTaskResults(runCtx, id, origin.Seq, nil, 10000)
	if err != nil || input == nil || !strings.Contains(input.Content, "one!") || strings.Contains(input.Content, "two!") {
		t.Fatalf("delivery crossed a queued user message: %v", err)
	}
	if s.hasReadyTask(id) || !busTaskCount(bus.names(), 1) {
		t.Fatal("draft should now be first")
	}
	appendMessage(t, s.store, id, "a", "assistant", "处理完毕")
	s.finishRun(id, ctx)
	waitIdleSession(t, s, id)
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil || len(rows) != 7 || rows[1].Role != store.RoleTaskResult || rows[3].Content != "先处理问题" || rows[5].Role != store.RoleTask || rows[5].Content != "two!" || !busTaskCount(bus.names(), 2) {
		t.Fatalf("wrong FIFO handoff: rows=%d err=%v", len(rows), err)
	}
}

func TestTaskDeliveryRestoresUncommittedHead(t *testing.T) {
	ctx := t.Context()
	s, bus, session, calls := newTaskSession(t, func(n int, request string) string {
		if n != 1 || strings.Count(request, "pending-one!") != 1 || strings.Count(request, "pending-two!") != 1 {
			t.Errorf("expected both results once on recovery, request=%d", n)
		}
		return anthropicChatTestStream
	})
	id := session.ID
	origin := appendMessage(t, s.store, id, "u", "user", "检查")
	appendMessage(t, s.store, id, "a", "assistant", "等待任务")
	first := QueuedMessage{task: &events.TaskNotice{ID: "first", OriginID: origin.ID, Kind: "command", Status: process.StatusOK}, originID: origin.ID, Content: "pending-one!"}
	runCtx, err := s.enqueueOrClaim(ctx, id, first)
	if err != nil || runCtx == nil {
		t.Fatalf("claim: %v", err)
	}
	interrupted, cancel := context.WithCancel(runCtx)
	cancel()
	if s.startTaskTurn(ctx, interrupted, id, first) {
		t.Fatal("cancelled handoff must not launch a turn")
	}
	s.finishRun(id, ctx)
	q, _, _, _ := s.RunSnapshot(id)
	if q.Running || len(q.Tasks) != 1 || q.Tasks[0].ID != "first" || calls.Load() != 0 || !busTaskCount(bus.names(), 0) {
		t.Fatalf("cancelled handoff was lost or immediately relaunched: %+v", q)
	}
	s.taskTargetFor(id, origin.ID).subagent(subagent.Task{ID: "second", AgentName: "review", Status: subagent.StatusOK, Result: "pending-two!"})
	waitIdleSession(t, s, id)
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil || len(rows) != 5 || rows[2].Content != "pending-one!" || rows[3].Content != "pending-two!" || calls.Load() != 1 || !busTaskCount(bus.names(), 2) {
		t.Fatalf("recovery: rows=%d calls=%d err=%v", len(rows), calls.Load(), err)
	}
}

func TestTaskDeliveryRegenerateBatch(t *testing.T) {
	ctx := t.Context()
	s, bus, session, calls := newTaskSession(t, func(n int, request string) string {
		for _, text := range []string{"first-report!", "second-report!"} {
			if strings.Count(request, text) != 1 {
				t.Errorf("request %d missing or repeated %s", n, text)
			}
		}
		return anthropicChatTestStream
	})
	id := session.ID
	origin := appendMessage(t, s.store, id, "u", "user", "检查")
	appendMessage(t, s.store, id, "a", "assistant", "等待结果")
	if _, err := s.claimRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	target := s.taskTargetFor(id, origin.ID)
	target.command(process.Task{ID: "cmd", Status: process.StatusOK, Output: "first-report!"})
	target.subagent(subagent.Task{ID: "sub", Status: subagent.StatusOK, Result: "second-report!"})
	s.finishRun(id, ctx)
	waitIdleSession(t, s, id)
	if err := s.Regenerate(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil || len(rows) != 5 || rows[2].Role != store.RoleTask || rows[3].Role != store.RoleTaskResult || rows[4].Content != "ok" || calls.Load() != 2 || !busTaskCount(bus.names(), 2) {
		t.Fatalf("unexpected replay: rows=%d calls=%d err=%v", len(rows), calls.Load(), err)
	}
}

// 工具之后、压缩之后都是同一个模型边界。请求失败后的重试不得再次发回执或重做工具。
func TestTaskDeliveryBeforeNextModel(t *testing.T) {
	for _, compact := range []bool{false, true} {
		t.Run(fmt.Sprintf("compact=%t", compact), func(t *testing.T) {
			ctx := t.Context()
			s, db, _, modelID := newTestService(t)
			bus := newEventBus()
			s.emitter = bus
			id := newSession(t, db, modelID).ID
			settings, err := db.LoadSettings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.RetryMax, settings.RetryDelayMs, settings.ContextTokens, settings.WorkDir = 1, 1, 100000, t.TempDir()
			if err := s.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionCompactionSync(ctx, id, true); err != nil {
				t.Fatal(err)
			}
			publish := func() {
				rows, err := db.ListMessages(ctx, id)
				if err != nil || len(rows) == 0 {
					t.Error("missing origin")
					return
				}
				target := s.taskTargetFor(id, rows[0].ID)
				var wg sync.WaitGroup
				for i := range 10 {
					wg.Go(func() {
						target.subagent(subagent.Task{ID: fmt.Sprintf("sub-%d", i), AgentName: "review", Result: fmt.Sprintf("report-%02d!", i), Status: subagent.StatusOK})
					})
				}
				wg.Wait()
				target.command(process.Task{ID: "cmd", Status: process.StatusOK, Command: "test", Output: "cmd-finished!"})
			}
			var main, summaries atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Stream   bool
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
					t.Errorf("invalid request: %v", err)
					http.Error(w, "bad request", 400)
					return
				}
				if !req.Stream {
					if !compact || summaries.Add(1) != 1 {
						t.Error("unexpected summary")
					}
					publish()
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"已读目录"},"finish_reason":"stop"}]}`)
					return
				}
				n := main.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 {
					used := 95000
					if !compact {
						publish()
						used = 1000
					}
					fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"read-one","type":"function","function":{"name":"read","arguments":"{\"path\":\".\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":%d,"completion_tokens":10,"total_tokens":%d}}`+"\n\ndata: [DONE]\n\n", used-10, used)
					return
				}
				last := req.Messages[len(req.Messages)-1]
				if n > 3 || last.Role != "user" || strings.Count(last.Content, "cmd-finished!") != 1 || strings.Contains(last.Content, "originId") {
					t.Errorf("request %d missing combined task input", n)
				}
				for i := range 10 {
					if strings.Count(last.Content, fmt.Sprintf("report-%02d!", i)) != 1 {
						t.Errorf("request %d: report %d absent or duplicated", n, i)
					}
				}
				if n == 2 {
					http.Error(w, "retry once", http.StatusServiceUnavailable)
					return
				}
				io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"已汇总"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			defer s.Close()
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL}); err != nil {
				t.Fatal(err)
			}
			if err := s.Send(ctx, id, "检查", "", nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			names := bus.names()
			if main.Load() != 3 || (summaries.Load() == 1) != compact || !busTaskCount(names, 11) || slices.Index(names, events.NameAgentTask) >= slices.Index(names, events.NameAgentDone) {
				t.Fatalf("requests=%d summaries=%d events=%v", main.Load(), summaries.Load(), names)
			}
			for _, name := range []string{events.NameAgentUser, events.NameAgentDone} {
				if len(slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n != name })) != 1 {
					t.Fatalf("extra turn: %s", name)
				}
			}
			rows, err := db.ListMessages(ctx, id)
			if err != nil || len(rows) != 15 || rows[2].Role != "tool" || rows[2].ToolCallID != "read-one" || rows[14].Content != "已汇总" {
				t.Fatalf("unexpected tool/result order: rows=%d err=%v", len(rows), err)
			}
			for _, row := range rows[3:14] {
				if row.Role != store.RoleTaskResult || row.Task == nil || row.Task.OriginID != rows[0].ID {
					t.Fatal("split turn or lost origin")
				}
			}
			history, err := s.loadHistory(ctx, id)
			notice := 3 // user + assistant + tool
			if compact {
				notice = 1 // 工具已压缩，之后投递的任务批次仍需单独回放。
			}
			if err != nil || len(history) != notice+2 || history[notice].Role != "user" ||
				strings.Count(history[notice].Content, "report-") != 10 || strings.Count(history[notice].Content, "cmd-finished!") != 1 ||
				history[notice+1].Content != "已汇总" {
				t.Fatalf("replay: %v messages=%d", err, len(history))
			}
			if compact && (history[0].Role != "user" || !strings.Contains(history[0].Content, "已读目录")) {
				t.Fatal("compressed tool batch was not replaced by a user-role handoff")
			}
		})
	}
}
