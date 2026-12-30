package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

type subagentEvents chan any

func (ch subagentEvents) Emit(name string, payload any) {
	switch name {
	case events.NameAgentSubagent, events.NameSubagentDebug, events.NameAgentTask, events.NameAgentDone, events.NameAgentError,
		events.NameAgentDelta, events.NameAgentTool, events.NameAgentQueued, events.NameAgentRetry:
		ch <- payload
	}
}

// 用本机 SSE 驱动真实父子模型、工具和队列。首字之后不放行服务端，直到绑定能读回该字。
func TestSessionRunStateSubagentStream(t *testing.T) {
	app, db := newTestApp(t)
	ch := make(subagentEvents, 128)
	app.webEvents = ch
	resume := make(chan struct{}, 1)
	var mainRequests, childRequests atomic.Int32
	const instruction = "审查指令-42：仅报告有依据的问题。\n结论格式：{\"result\":\"...\"}"
	const completed = `data: {"type":"response.completed","response":{"status":"completed"}}` + "\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var request struct {
			Model, Instructions string
			Input               []struct{ Role, Content string }
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Error(err)
			return
		}
		for _, item := range request.Input {
			if item.Role == "system" || item.Role == "developer" {
				t.Errorf("%s leaked %s instruction into input", request.Model, item.Role)
			}
		}
		if request.Model == "parent" {
			if !strings.HasPrefix(request.Instructions, chat.Instruction) {
				t.Error("missing main instructions")
			}
			if strings.Contains(string(body), "审查指令-42") {
				t.Error("child system prompt leaked to parent")
			}
			switch mainRequests.Add(1) {
			case 1:
				io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_parent","call_id":"parent_call","name":"run_subagent","arguments":"{\"name\":\"reviewer\",\"prompt\":\"检查文件\",\"background\":true}"}]}}`+"\n\n")
			case 2, 3:
				io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"主回复"}`+"\n\n"+completed)
			default:
				t.Error("unexpected parent request")
			}
			return
		}
		if request.Instructions != instruction || len(request.Input) == 0 || request.Input[0].Role != "user" ||
			request.Input[0].Content != "检查文件" || strings.Count(string(body), "审查指令-42") != 1 {
			t.Errorf("unexpected child messages: %+v", request.Input)
		}
		switch childRequests.Add(1) {
		case 1:
			io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"首段"}`+"\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			case <-time.After(6 * time.Second):
				t.Error("subagent did not expose its preview before EOF")
				return
			}
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_child","call_id":"child_call","name":"glob","arguments":"{\"pattern\":\"*.go\"}"}]}}`+"\n\n")
		case 2:
			io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"应撤回"}

data: {"type":"error","code":"upstream_http2_stream_error","message":"stream failed"}

`)
		case 3:
			io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","delta":"可见推理"}

data: {"type":"response.output_text.delta","delta":"结论"}

`+completed)
		default:
			t.Error("unexpected child request")
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(app.service.Close)
	native := config.ResponsesOptions{InstructionMode: config.InstructionNative}
	parent, err := app.CreateProviderWithOptions("parent-provider", server.URL, "test", "parent", config.ProtocolOpenAIResponses, native)
	if err != nil {
		t.Fatal(err)
	}
	session, err := app.CreateSession("test", t.TempDir())
	if err != nil || session.ProviderID != parent.ID {
		t.Fatalf("parent session: %v", err)
	}
	child, err := app.CreateProviderWithOptions("child-provider", server.URL, "test", "child", config.ProtocolOpenAIResponses, native)
	if err != nil {
		t.Fatal(err)
	}
	def, err := app.SaveSubAgent(store.SubAgent{Name: "reviewer", ProviderID: child.ID, ModelID: child.Models[0].ID, Instruction: instruction})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.SetSessionSubAgents(session.ID, []string{def.ID}); err != nil {
		t.Fatal(err)
	}
	settings, err := app.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 1
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if err := app.SendMessage(session.ID, "委派", "", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(12 * time.Second)
	var preview, retried, idle bool
	var taskID, originID, messageID string
	var receipts int
	for !idle {
		select {
		case <-deadline:
			t.Fatalf("no handoff: preview=%t requests=%d/%d", preview, mainRequests.Load(), childRequests.Load())
		case frame := <-ch:
			switch v := frame.(type) {
			case events.Subagent:
				if v.Content == "首段" && !preview && v.Status == "running" {
					state, err := app.SessionRunState(session.ID)
					if err != nil || len(state.Subagents) != 1 || state.Subagents[0].Content != v.Content || v.OriginID == "" {
						t.Fatalf("missing live snapshot: %+v %v", state, err)
					}
					other, err := app.SessionRunState("other")
					if err != nil || len(other.Subagents) != 0 {
						t.Fatal("snapshot leaked to another session")
					}
					preview, taskID, originID = true, v.ID, v.OriginID
					resume <- struct{}{}
				}
				if v.Retry == 1 {
					retried = true
				}
			case events.Task:
				receipts++
				if v.Task.ID != taskID || v.Content != "首段结论" || v.Task.Status != "success" {
					t.Fatalf("invalid conclusion: %+v", v)
				}
				messageID = v.MessageID
			case events.Queued:
				idle = receipts > 0 && !v.Running
			case events.Retry, events.Error:
				t.Fatalf("unexpected parent event: %+v", v)
			case events.Tool:
				if v.ToolName != "run_subagent" {
					t.Fatalf("unexpected parent tool: %+v", v)
				}
			case events.Delta:
				if v.Content != "主回复" {
					t.Fatalf("unexpected parent output: %+v", v)
				}
			case events.Done:
				if v.Error != "" {
					t.Fatal(v.Error)
				}
			}
		}
	}
	state, err := app.SessionRunState(session.ID)
	if err != nil || len(state.Subagents) != 1 || !retried || receipts != 1 || mainRequests.Load() != 3 {
		t.Fatalf("unexpected state after handoff: %+v receipts=%d retried=%t err=%v", state, receipts, retried, err)
	}
	v := state.Subagents[0]
	if v.Status != "success" || v.MessageID != messageID || v.Content != "首段结论" || v.Reasoning != "可见推理" ||
		len(v.Tools) != 1 || v.Tools[0].CallID != "child_call" || v.Tools[0].ToolName != "glob" || v.Tools[0].Status != "ok" || v.Tools[0].Content == "" {
		t.Fatalf("incorrect final snapshot: %+v", v)
	}
	rows, err := db.ListMessages(t.Context(), session.ID)
	if err != nil || len(rows) != 6 || rows[0].ID != originID || rows[4].ID != messageID || rows[4].Content != v.Content {
		t.Fatalf("unexpected main history: %+v, %v", rows, err)
	}
	for _, row := range rows {
		if strings.Contains(row.Content, "应撤回") || strings.Contains(row.Reasoning, "可见推理") {
			t.Fatal("progress persisted in main conversation")
		}
	}
	if err := app.DeleteMessage(session.ID, rows[1].ID); err != nil {
		t.Fatal(err)
	}
	if state, err := app.SessionRunState(session.ID); err != nil || len(state.Subagents) != 0 {
		t.Fatalf("deleted origin left a snapshot: %+v %v", state, err)
	}
}
