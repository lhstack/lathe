package chat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
)

// 不只等 running（它早于审批和进程启动），等临时目录里的命令真正开始后再发取消。
func TestRunningCommandCancellation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wholeTurn bool
		status    string
		result    string
		requests  int32
	}{
		{"one", false, events.ToolStatusCancelled, agent.CancelledOutput, 2},
		{"turn", true, events.ToolStatusInterrupted, interruptedToolResult, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const callID = "PRIVATE-call-id"
			args, err := json.Marshal(map[string]string{"command": "echo PRIVATE-output; " + gatedCommand()})
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			s, id, dir := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":"bash","arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", callID, args)
					return
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(body), agent.CancelledOutput) {
					t.Error("model did not receive the cancellation result")
				}
				writeContextAnswer(w, config.ProtocolOpenAIChat, "PRIVATE-continued", 10)
			})
			if err := s.SetSessionApproval(t.Context(), id, config.ApprovalFullAuto); err != nil {
				t.Fatal(err)
			}
			if err := s.Send(t.Context(), id, "PRIVATE-question", "", nil); err != nil {
				t.Fatal(err)
			}
			defer s.Stop(id)
			bus := s.emitter.(*eventBus)
			deadline := time.Now().Add(8 * time.Second)
			for {
				_, err := os.Stat(filepath.Join(dir, "started"))
				if err == nil {
					break
				}
				if !os.IsNotExist(err) || !s.IsRunning(id) || time.Now().After(deadline) {
					t.Fatalf("command not started: %v; events %v", err, bus.names())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if tc.wholeTurn {
				err = s.Stop(id)
			} else {
				err = s.CancelTool(id, callID)
			}
			if err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			done := bus.waitFor(t, events.NameAgentDone).(events.Done)
			last, ok := bus.last(events.NameAgentTool)
			if !ok || last.(events.Tool).Status != tc.status || done.Error != "" || done.Stopped != tc.wholeTurn || requests.Load() != tc.requests {
				t.Fatalf("tool=%+v done=%+v requests=%d", last, done, requests.Load())
			}
			messages, err := s.store.ListMessages(t.Context(), id)
			if err != nil || len(messages) < 3 || messages[2].Role != "tool" || messages[2].ToolCallID != callID || messages[2].Content != tc.result {
				t.Fatalf("unexpected stored tool result: %+v, %v", messages, err)
			}
			if messages[1].Stopped != tc.wholeTurn || done.UserSeq != messages[0].Seq || done.MessageID == "" {
				t.Fatalf("stopped or identity mismatch: %+v", done)
			}
			if q, _, _, _ := s.RunSnapshot(id); q.Running || q.ActiveUserSeq != 0 {
				t.Fatalf("stale state: %+v", q)
			}
			var phases []string
			var request, fingerprint string
			for _, e := range readDiagnostics(t, s) {
				if e.Kind != "command" {
					continue
				}
				if len(phases) == 0 {
					request, fingerprint = e.RequestID, e.ToolCallID
				}
				if e.SessionID != id || e.TurnSeq != done.UserSeq || e.Background || request == "" || fingerprint == "" || e.RequestID != request || e.ToolCallID != fingerprint {
					t.Fatalf("invalid command correlation: %+v", e)
				}
				if e.Phase == "exit" && e.Outcome != "cancelled" {
					t.Fatal(e)
				}
				phases = append(phases, e.Phase)
			}
			if strings.Join(phases, ",") != "start,tree_bind,wait,cancel,tree_cleanup,exit" {
				t.Fatal(phases)
			}
		})
	}
}
