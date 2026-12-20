package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/process"
	"lathe/internal/store"
)

// 只在本地测试网关中构造一次工具调用。让命令等待测试方写入信号，
// 不能用固定 sleep 猜测引导与进程启动、退出的先后关系。
func commandTestStream(name, command string) string {
	args, _ := json.Marshal(map[string]string{"command": command})
	partial, _ := json.Marshal(string(args))
	stream := strings.Replace(anthropicChatTestStream, `"type":"text","text":""`,
		`"type":"tool_use","id":"waiting-command","name":"`+name+`","input":{}`, 1)
	stream = strings.Replace(stream, `"type":"text_delta","text":"ok"`,
		`"type":"input_json_delta","partial_json":`+string(partial), 1)
	return strings.Replace(stream, "end_turn", "tool_use", 1)
}

func gatedCommand() string {
	if runtime.GOOS == "windows" {
		return `Set-Content started 1; Write-Output 'waiting'; while (!(Test-Path release)) { Start-Sleep -Milliseconds 20 }; Get-Content release`
	}
	return `echo 1 > started; echo waiting; while [ ! -f release ]; do sleep 0.02; done; cat release`
}

func TestSteerAtFinalReplyKeepsBudget(t *testing.T) {
	for _, tc := range []struct {
		name         string
		limit, calls int
	}{{"resume", 2, 2}, {"limit", 1, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var submit func()
			s, bus, session, calls := newTaskSession(t, func(n int, body string) string {
				if n == 1 {
					submit()
				} else if n != 2 || strings.Count(body, "follow-up!") != 1 || !strings.Contains(body, `"assistant"`) {
					t.Error("continued request lost the prior reply or guidance")
				}
				return anthropicChatTestStream
			})
			id := session.ID
			settings, err := s.store.LoadSettings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.MaxIterations = tc.limit
			if err := s.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			submit = func() {
				if err := s.SendTracked(ctx, id, "follow-up!", "", "guide", nil, true); err != nil {
					t.Error(err)
				}
			}
			if err := s.Send(ctx, id, "start", "", nil); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			done := bus.waitFor(t, events.NameAgentDone).(events.Done)
			rows, err := s.store.ListMessages(ctx, id)
			if err != nil || len(rows) != tc.calls+2 || rows[2].Role != store.RoleSteer || done.Stopped || done.More || int(calls.Load()) != tc.calls || (done.Error != "") != (tc.limit == 1) {
				t.Fatalf("completion: %+v calls=%d rows=%d err=%v", done, calls.Load(), len(rows), err)
			}
		})
	}
}

func TestSteerAfterParallelToolsAndCompaction(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	id := newSession(t, db, model).ID
	settings, err := db.LoadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.ContextTokens, settings.WorkDir = 100000, t.TempDir()
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionCompactionSync(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	var main, summaries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Stream   bool
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) == 0 {
			t.Errorf("request: %v", err)
			http.Error(w, "invalid request", 400)
			return
		}
		if !request.Stream {
			if summaries.Add(1) != 1 {
				t.Error("unexpected extra summary")
			}
			if err := s.SendTracked(ctx, id, "during-summary!", "", "guide", nil, true); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"已读取两次目录"},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if main.Add(1) == 1 {
			io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"one","type":"function","function":{"name":"read","arguments":"{\"path\":\".\"}"}},{"index":1,"id":"two","type":"function","function":{"name":"read","arguments":"{\"path\":\".\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":94990,"completion_tokens":10,"total_tokens":95000}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		last := request.Messages[len(request.Messages)-1]
		if last.Role != "user" || last.Content != "during-summary!" {
			t.Error("missing guidance after summary")
		}
		io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"收到引导"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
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
	rows, err := db.ListMessages(ctx, id)
	if err != nil || main.Load() != 2 || summaries.Load() != 1 || len(rows) != 6 || rows[2].Role != "tool" || rows[3].Role != "tool" || rows[2].ToolCallID == rows[3].ToolCallID || rows[4].Role != store.RoleSteer || rows[5].Content != "收到引导" {
		t.Fatalf("unexpected order after compaction: main=%d summaries=%d rows=%d err=%v", main.Load(), summaries.Load(), len(rows), err)
	}
}

func TestSteerThenExplicitStopDoesNotRestart(t *testing.T) {
	ctx := t.Context()
	s, db, bus, session := newApprovalTurn(t, ctx)
	if err := s.Send(ctx, session.ID, "start", "", nil); err != nil {
		t.Fatal(err)
	}
	bus.waitFor(t, events.NameAgentApproval)
	if err := s.SendTracked(ctx, session.ID, "correction", "", "guide", nil, true); err != nil {
		t.Fatal(err)
	}
	s.Stop(session.ID)
	waitIdleSession(t, s, session.ID)
	rows, err := db.ListMessages(ctx, session.ID)
	done := bus.waitFor(t, events.NameAgentDone).(events.Done)
	if err != nil || len(rows) != 4 || rows[2].Role != "tool" || rows[3].Role != store.RoleSteer || !done.Stopped || done.More || done.Error != "" {
		t.Fatalf("stopped with pending steering: %+v rows=%d err=%v", done, len(rows), err)
	}
}

func TestBackgroundCommandSnapshotsAreDisplayOnly(t *testing.T) {
	ctx := t.Context()
	s, bus, session, requests := newTaskSession(t, func(int, string) string { return anthropicChatTestStream })
	id := session.ID
	origin := appendMessage(t, s.store, id, "origin", "user", "run")
	snapshots := make(chan events.Command, 16)
	s.emitter = queueHook(func(name string, payload any) {
		bus.Emit(name, payload)
		if name == events.NameAgentCommand {
			snapshots <- payload.(events.Command)
		}
	})
	manager := s.processManagerFor(id)
	for _, command := range []string{gatedCommand(), "echo quick"} {
		final := make(chan process.Task, 1)
		started, err := manager.StartForOrigin(ctx, session.WorkDir, "", command, origin.ID, func(task process.Task) { final <- task })
		if err != nil {
			t.Fatal(err)
		}
		first := true
		stopping := false
		var last events.Command
		timeout := time.After(5 * time.Second)
		for last.FinishedAt == 0 {
			select {
			case <-timeout:
				t.Fatal("missing live command event")
			case snap := <-snapshots:
				if snap.SessionID != id || snap.OriginID != origin.ID || snap.ID != started.ID || (first && snap.Status != process.StatusRunning) || (!first && snap.Revision <= last.Revision) {
					t.Fatalf("out of order or misrouted event: %+v", snap)
				}
				first, last = false, snap
				if snap.Status == process.StatusRunning && strings.Contains(snap.Output, "waiting") && !stopping {
					list, err := s.BackgroundTasks(ctx, id)
					if err != nil || len(list) != 1 || list[0].OriginID != origin.ID || list[0].ID != snap.ID || list[0].Output != snap.Output {
						t.Fatalf("restore: %+v %v", list, err)
					}
					if err := s.StopBackgroundTask(ctx, id, snap.ID); err != nil {
						t.Fatal(err)
					}
					stopping = true
				}
			}
		}
		select {
		case <-timeout:
			t.Fatal("missing terminal callback")
		case task := <-final:
			if task.Status != last.Status || task.Revision != last.Revision || task.ManualStop != stopping || (stopping && task.Status != process.StatusStopped) || (!stopping && task.Status != process.StatusOK) {
				t.Fatalf("callback and snapshot disagree: %+v %+v", task, last)
			}
		}
	}
	if requests.Load() != 0 || !busTaskCount(bus.names(), 0) || s.PendingMessages(id) != 0 {
		t.Fatal("display event woke the model")
	}
}

func TestSteerWaitsForRunningBash(t *testing.T) {
	ctx := t.Context()
	const first, second, result = "guide-first!", "guide-second!", "completed-normally!"
	s, bus, session, calls := newTaskSession(t, func(n int, request string) string {
		if n == 1 {
			return commandTestStream("bash", gatedCommand())
		}
		output, a, b := strings.Index(request, result), strings.Index(request, first), strings.Index(request, second)
		if n != 2 || output < 0 || a <= output || b <= a || strings.Count(request, first) != 1 || strings.Count(request, second) != 1 {
			t.Errorf("request %d: tool result and steering missing, duplicated or out of order (%d, %d, %d)", n, output, a, b)
		}
		return anthropicChatTestStream
	})
	id := session.ID
	if err := s.Send(ctx, id, "run command", "", nil); err != nil {
		t.Fatal(err)
	}
	defer s.Stop(id)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := os.Stat(filepath.Join(session.WorkDir, "started"))
		if err == nil {
			break
		}
		if !os.IsNotExist(err) || !s.IsRunning(id) || time.Now().After(deadline) {
			t.Fatalf("bash did not start: %v, events=%v", err, bus.names())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.SendTracked(ctx, id, first, "", "a", nil, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SteerQueued(ctx, id, "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.SendTracked(ctx, id, second, "", "b", nil, true); err != nil {
		t.Fatal(err)
	}
	q, _, _, _ := s.RunSnapshot(id)
	if !q.Running || len(q.Items) != 2 || !q.Items[0].Steering || !q.Items[1].Steering || calls.Load() != 1 {
		t.Fatalf("steering did not wait for tool: %+v", q)
	}
	signal := filepath.Join(session.WorkDir, "signal")
	if err := os.WriteFile(signal, []byte(result), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(signal, filepath.Join(session.WorkDir, "release")); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil || len(rows) != 6 || rows[2].Role != "tool" || rows[2].ToolCallID != "waiting-command" || !strings.Contains(rows[2].Content, result) || rows[3].Role != store.RoleSteer || rows[3].Content != first || rows[4].Role != store.RoleSteer || rows[4].Content != second || rows[5].Role != "assistant" {
		t.Fatalf("expected paired output, two guides, and final reply; rows=%+v err=%v", rows, err)
	}
	history, err := s.loadHistory(ctx, id)
	if err != nil || len(history) != 6 || history[3].Role != "user" || history[4].Role != "user" {
		t.Fatalf("invalid replay: err=%v, rows=%d", err, len(history))
	}
	done := bus.waitFor(t, events.NameAgentDone).(events.Done)
	if done.Stopped || done.More || done.Error != "" || done.UserSeq != rows[0].Seq || calls.Load() != 2 {
		t.Fatalf("turn was stopped or restarted: %+v", done)
	}
	bus.mu.Lock()
	defer bus.mu.Unlock()
	var ids []string
	ends := 0
	for _, event := range bus.events {
		if event.name == events.NameAgentDone {
			ends++
		}
		if notice, ok := event.payload.(events.User); ok && notice.InTurnSeq == done.UserSeq {
			ids = append(ids, notice.LocalID)
		}
	}
	if ends != 1 || !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("done events: %d, steering receipts: %v", ends, ids)
	}
}
