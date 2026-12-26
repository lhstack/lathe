package chat

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mockmodel"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestSubagentDebugStreamingAndMediaIsolation(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	const audio = "UklGRgAAAABXQVZFZm10IA=="
	var requests atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		body := string(raw)
		for _, forbidden := range []string{"parent-only", "read_attachment", "list_background_tasks", "run_subagent", "web_search", `"name":"bash"`, `"name":"read_video"`, `"name":"read_img"`, `"name":"grep"`} {
			if strings.Contains(body, forbidden) {
				t.Errorf("request %d unexpectedly contains %s", n, forbidden)
			}
		}
		if !strings.Contains(body, "专用调试提示") || !strings.Contains(body, "note.txt") || !gjson.Get(body, `tools.#(name=="read_audio")`).Exists() || strings.Contains(body, audio) != (n == 2) {
			t.Errorf("wrong debug prompt, tool list or injection on request %d", n)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"audio_1","name":"read_audio","arguments":"{\"path\":\"input.wav\"}"}]}}`+"\n\n")
			return
		}
		if n != 2 || gjson.Get(body, `input.#(type=="function_call_output").output.#(type=="input_audio").audio_url`).String() != "data:audio/wav;base64,"+audio {
			t.Error("media was not injected in the matching tool result")
		}
		io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","delta":"调试推理"}`+"\n\n")
		io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"第一段"}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"第二段"}`+"\n\n")
		io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"第一段第二段"}]}]}}`+"\n\n")
	}))
	defer server.Close()
	defer s.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIResponses, BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	m, err := db.GetModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,audio,web_search"
	if err := db.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	session, err := s.CreateSession(ctx, "parent", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := session.ID
	if _, err := db.AppendMessage(ctx, store.Message{ID: "original", Role: "user", SessionID: id, Content: "parent-only"}); err != nil {
		t.Fatal(err)
	}
	def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "debugger", Instruction: "专用调试提示", ProviderID: "p1", ModelID: modelID})
	if err != nil {
		t.Fatal(err)
	}
	req := SubagentDebugRequest{AgentID: def.ID, Prompt: "请听附件", Files: []Attachment{
		{Name: "input.wav", MimeType: "audio/wav", Base64Data: audio}, {Name: "note.txt", Base64Data: "YQ=="},
	}}
	if _, err := s.StartSubagentDebug(ctx, id, SubagentDebugRequest{AgentID: "missing", Prompt: "test"}); err == nil {
		t.Fatal("unknown agent accepted")
	}
	// 既没有勾选目标，也关闭了主助手的委派入口。子代理本身仍须遵守 grep 的停用设置。
	if err := db.SetSessionPreferences(ctx, id, store.SessionPreferences{DisabledTools: []string{"run_subagent", "grep"}}); err != nil {
		t.Fatal(err)
	}
	start, err := s.StartSubagentDebug(ctx, id, req)
	if err != nil {
		t.Fatal(err)
	}
	partial := waitForDebug(t, bus, start.ID, "running", "第一段")
	if start.AgentID != def.ID || partial.AgentID != def.ID {
		t.Fatal("debug start and stream must identify the selected agent")
	}
	if partial.Reasoning != "调试推理" || len(partial.Tools) != 1 || partial.Tools[0].CallID != "audio_1" || partial.Tools[0].Status != "ok" || strings.Contains(partial.Tools[0].Content, audio) {
		t.Fatalf("incomplete debug stream: %+v", partial)
	}
	views, err := s.SubagentDebugRuns(ctx, id)
	if err != nil || len(views) != 1 || views[0].Content != partial.Content || len(s.SubagentRuns(id)) != 0 {
		t.Fatalf("debug snapshot isolation: %+v, %v", views, err)
	}
	if views[0].AgentID != def.ID {
		t.Fatal("debug history lost its agent ID")
	}
	close(release)
	last := waitForDebug(t, bus, start.ID, "success", "第一段第二段")
	checkDebugCleanup(t, s, session.WorkDir)
	removed, err := s.DeleteSubagentDebugRuns(ctx, id, def.ID, []string{start.ID})
	if err != nil || len(removed) != 1 || !removed[0].Removed || removed[0].ID != start.ID || removed[0].Revision <= last.Revision {
		t.Fatalf("delete completed run: %+v, %v", removed, err)
	}
	if views, err := s.SubagentDebugRuns(ctx, id); err != nil || len(views) != 0 {
		t.Fatalf("deleted debug history reappeared: %+v, %v", views, err)
	}
	if defs, enabled, err := s.SessionSubAgents(ctx, id); err != nil || len(defs) != 1 || defs[0].ID != def.ID || len(enabled) != 0 {
		t.Fatalf("debug changed agent or selection: %+v, %v, %v", defs, enabled, err)
	}
	if tools := s.subAgentTools(ctx, s.taskTargetFor(id, "original"), session.WorkDir, "", store.Settings{}); len(tools) != 0 {
		t.Fatal("manual debug exposed an unchecked agent to normal chat")
	}
	rows, err := db.ListMessages(ctx, id)
	if err != nil || len(rows) != 1 || rows[0].ID != "original" || requests.Load() != 2 {
		t.Fatalf("parent changed: rows=%d requests=%d err=%v", len(rows), requests.Load(), err)
	}
	for _, name := range bus.names() {
		if name != events.NameSubagentDebug {
			t.Errorf("unexpected parent event %q", name)
		}
	}
}

func TestSubagentDebugCancellationAndApproval(t *testing.T) {
	t.Run("cancel", func(t *testing.T) { checkDebugApproval(t, false) })
	t.Run("delete session", func(t *testing.T) { checkDebugApproval(t, true) })
}

func checkDebugApproval(t *testing.T, deleteSession bool) {
	t.Helper()
	ctx := t.Context()
	s, db, _, m := newTestService(t)
	defer s.Close()
	bus := newEventBus()
	s.emitter = bus
	s.approver = newApprovalRequester(bus, db)
	other := newSession(t, db, m)
	session, err := s.CreateSession(ctx, "debug", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionApproval(ctx, session.ID, config.ApprovalSuggest); err != nil {
		t.Fatal(err)
	}
	p, err := db.CreateProvider(ctx, store.Provider{ID: "mock-p", Name: provider.MockProviderName, BaseURL: config.DefaultBaseURL})
	if err != nil {
		t.Fatal(err)
	}
	model, err := db.CreateModel(ctx, store.Model{ID: "mock-m", ProviderID: p.ID, Name: mockmodel.ApprovalName, ContextWindow: config.DefaultContextTokens})
	if err != nil {
		t.Fatal(err)
	}
	def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "runner", ProviderID: p.ID, ModelID: model.ID, AllowBash: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionSubAgents(ctx, session.ID, []string{def.ID}); err != nil {
		t.Fatal(err)
	}
	req := SubagentDebugRequest{AgentID: def.ID, Files: []Attachment{{Name: "a.txt", Base64Data: "YQ=="}}}
	start, err := s.StartSubagentDebug(ctx, session.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	approval := bus.waitFor(t, events.NameAgentApproval).(events.Approval)
	if approval.SessionID != session.ID || approval.SubagentName != def.Name || approval.ToolName != "bash" {
		t.Fatalf("wrong approval: %+v", approval)
	}
	if _, err := s.StartSubagentDebug(ctx, session.ID, req); err == nil {
		t.Fatal("concurrent debug accepted")
	}
	if views, err := s.SubagentDebugRuns(ctx, other.ID); err != nil || len(views) != 0 {
		t.Fatalf("cross-session snapshot: %v %v", views, err)
	}
	if s.StopSubagentDebug(ctx, other.ID, start.ID) == nil || s.StopSubagentTask(ctx, session.ID, start.ID) == nil {
		t.Fatal("debug cancellable from another session or ordinary task route")
	}
	if _, err := s.DeleteSubagentDebugRuns(ctx, session.ID, def.ID, []string{start.ID}); err == nil || !strings.Contains(err.Error(), "运行") {
		t.Fatalf("deleting an active debug should require cancellation first: %v", err)
	}
	if deleteSession {
		s.mu.Lock()
		done := s.debugDone[session.ID]
		s.mu.Unlock()
		if err := s.DeleteSession(ctx, session.ID); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("deleting the session did not stop debug")
		}
		checkDebugCleanup(t, s, session.WorkDir)
		if len(s.PendingInteractions(session.ID).Approvals) != 0 {
			t.Fatal("deleted session retained approval")
		}
		for _, progress := range s.debugSubagents.Runs(session.ID) {
			if _, visible := progress.Snapshot(); visible {
				t.Fatal("deleted session retained visible debug history")
			}
		}
		if _, err := s.StartSubagentDebug(ctx, session.ID, req); err == nil {
			t.Fatal("debug started in deleted session")
		}
		return
	}
	if err := s.StopSubagentDebug(ctx, session.ID, start.ID); err != nil {
		t.Fatal(err)
	}
	waitForDebug(t, bus, start.ID, "stopped", "")
	if _, err := s.DeleteSubagentDebugRuns(ctx, other.ID, def.ID, []string{start.ID}); err == nil {
		t.Fatal("another session deleted the stopped debug")
	}
	if _, err := s.DeleteSubagentDebugRuns(ctx, session.ID, def.ID, []string{start.ID}); err != nil {
		t.Fatalf("delete stopped debug: %v", err)
	}
	if ids, err := db.ListSessionSubAgents(ctx, session.ID); err != nil || len(ids) != 1 || ids[0] != def.ID {
		t.Fatalf("debug changed the enabled list: %v, %v", ids, err)
	}
	checkDebugCleanup(t, s, session.WorkDir)
	if rows, err := db.ListMessages(ctx, session.ID); err != nil || len(rows) != 0 || len(s.PendingInteractions(session.ID).Approvals) != 0 {
		t.Fatalf("cancelled debug leaked messages or pending approval: %v", err)
	}
}

func waitForDebug(t *testing.T, bus *eventBus, id, status, content string) events.Subagent {
	t.Helper()
	var last events.Subagent
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if event, ok := bus.last(events.NameSubagentDebug); ok {
			last = event.(events.Subagent)
			if last.ID == id && last.Status == status && (content == "" || last.Content == content) {
				return last
			}
			if last.Status == "failed" {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("debug status %s content %q not received; last=%+v", status, content, last)
	return events.Subagent{}
}

func checkDebugCleanup(t *testing.T, s *Service, workDir string) {
	t.Helper()
	if copies, err := os.ReadDir(filepath.Join(workDir, ".lathe", "attachments")); err != nil || len(copies) != 0 {
		t.Fatalf("temporary workspace attachments left: %d, err=%v", len(copies), err)
	}
	files, err := os.ReadDir(filepath.Join(s.cfg.DataDir, "attachments"))
	if err != nil || len(files) != 0 {
		t.Fatalf("temporary attachments left: %d, err=%v", len(files), err)
	}
}
