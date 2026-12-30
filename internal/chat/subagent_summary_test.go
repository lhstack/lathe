package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
	"lathe/internal/subagent"
)

// 同一会话中保留一个正在压缩的子任务，另两个任务按各自模型窗口执行。
func TestSubAgentSummaryUsesOwnModel(t *testing.T) {
	t.Run("native", func(t *testing.T) { checkSubAgentSummary(t, config.InstructionNative, "system") })
	t.Run("default", func(t *testing.T) { checkSubAgentSummary(t, "", "developer") })
}

func checkSubAgentSummary(t *testing.T, mode, wantRole string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, db, _, parentModel := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	id := newSession(t, db, parentModel).ID
	appendMessage(t, db, id, "parent-u", "user", "主会话问题")
	appendMessage(t, db, id, "parent-a", "assistant", "主会话回复")
	if _, err := db.MarkSummarized(ctx, id, "主会话原摘要"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	settings, err := db.LoadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 1
	started := make(chan struct{})
	const resume = "【当前回合恢复指令】"
	long := strings.Repeat("界", 8192) + "末尾✅"
	type child struct {
		model            store.Model
		usage, override  int
		chats, summaries atomic.Int32
	}
	runs := map[string]*child{
		"narrow": {model: store.Model{ContextWindow: 40000, MaxOutputTokens: 12000, Reasoning: "high"}, usage: 39000},
		"wide":   {model: store.Model{ContextWindow: 128000, MaxOutputTokens: 16000, Reasoning: "low"}, usage: 72000},
		"stop":   {model: store.Model{ContextWindow: 128000, MaxOutputTokens: 14000, Reasoning: "medium"}, usage: 39000, override: 40000},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model     string
			Stream    bool
			Reasoning string `json:"reasoning_effort"`
			Output    int    `json:"max_completion_tokens"`
			Messages  []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 || !req.Stream || runs[req.Model] == nil || r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected child request: model=%q path=%q stream=%v err=%v", req.Model, r.URL.Path, req.Stream, err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		run := runs[req.Model]
		if req.Reasoning != run.model.Reasoning || req.Output != run.model.MaxOutputTokens {
			t.Errorf("%s: reasoning=%q, output=%d", req.Model, req.Reasoning, req.Output)
		}
		if req.Messages[0].Role != wantRole {
			t.Errorf("%s: first role=%q, want %q", req.Model, req.Messages[0].Role, wantRole)
		}
		for _, msg := range req.Messages[1:] {
			if msg.Role == "developer" || msg.Role == "system" {
				t.Errorf("%s: duplicate instruction in history", req.Model)
			}
		}
		last := req.Messages[len(req.Messages)-1]
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(last.Content, "精简交接文档") {
			n := run.summaries.Add(1)
			if req.Model == "stop" && n == 1 {
				close(started)
				select {
				case <-r.Context().Done():
				case <-ctx.Done():
				}
				return
			}
			for _, msg := range req.Messages {
				if strings.Contains(msg.Content, resume) || strings.Contains(msg.Content, "残缺片段") {
					t.Error("temporary instruction or failed attempt leaked into summary input")
				}
			}
			target, body, finish := "8192 个字符", "第二次交接", "stop"
			switch n {
			case 1:
				body, finish = "残缺片段", "length"
			case 2:
				target, body = "4096 个字符", long
			}
			if req.Model != "narrow" || n > 3 || !strings.Contains(last.Content, target) {
				t.Errorf("unexpected summary: model=%s request=%d target=%s", req.Model, n, target)
			}
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":%q},"finish_reason":%q}]}`+"\n\n", body, finish)
		} else {
			n := run.chats.Add(1)
			if req.Messages[0].Content != "专属指令："+req.Model {
				t.Errorf("%s chat %d missing own instruction (first role=%q)", req.Model, n, req.Messages[0].Role)
			}
			if req.Model == "narrow" && n > 1 {
				want := long
				if n == 3 {
					want = "第二次交接"
				}
				if !strings.Contains(last.Content, want) || strings.Count(last.Content, resume) != 1 {
					t.Errorf("chat %d: missing handoff or resume", n)
				}
			} else if n == 2 && last.Role != "tool" {
				t.Error("wide model should receive its tool result without compaction")
			}
			if n == 1 || (n == 2 && req.Model == "narrow") {
				fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"read-%d","type":"function","function":{"name":"read","arguments":"{\"path\":\".\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":%d,"completion_tokens":10,"total_tokens":%d}}`+"\n\n", n, run.usage-10, run.usage)
			} else {
				io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"子任务完成"},"finish_reason":"stop"}]}`+"\n\n")
			}
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	defer s.subagents.StopAll()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "parent", Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL + "/parent"}); err != nil {
		t.Fatal(err)
	}
	p, err := db.CreateProvider(ctx, store.Provider{
		ID: "children", Name: "children", Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL, APIKey: "local-test",
		Responses: config.ResponsesOptions{InstructionMode: mode},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range runs {
		run.model.ID, run.model.Name, run.model.ProviderID = name, name, p.ID
		if _, err := db.CreateModel(ctx, run.model); err != nil {
			t.Fatal(err)
		}
	}
	start := func(name string) (*subagent.Progress, <-chan subagent.Task) {
		cfg := settings
		cfg.ContextTokens = runs[name].override
		def := store.SubAgent{Name: name, ModelID: name, ProviderID: p.ID, Instruction: "专属指令：" + name}
		req := subagent.Request{SessionID: id, AgentName: name, Prompt: "检查当前目录"}
		return s.subagents.Start(ctx, req, func(runCtx context.Context, progress *subagent.Progress) (string, error) {
			return s.runSubAgent(runCtx, def, dir, "", req.Prompt, cfg, progress)
		}, func(events.Subagent) {})
	}
	stopping, stopped := start("stop")
	select {
	case <-started:
	case task := <-stopped:
		t.Fatalf("explicit context override did not start compaction: %s %s", task.Status, task.Error)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, narrow := start("narrow")
	_, wide := start("wide")
	for _, done := range []<-chan subagent.Task{narrow, wide} {
		select {
		case task := <-done:
			if task.Status != subagent.StatusOK || strings.TrimSpace(task.Result) != "子任务完成" {
				t.Fatalf("unexpected child result: status=%s err=%s size=%d", task.Status, task.Error, len(task.Result))
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := s.subagents.Stop(stopping.ID()); err != nil {
		t.Fatal(err)
	}
	select {
	case task := <-stopped:
		if task.Status != subagent.StatusStopped {
			t.Fatalf("stop: %s %s", task.Status, task.Error)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for name, want := range map[string][2]int32{"narrow": {3, 3}, "wide": {2, 0}, "stop": {1, 1}} {
		run := runs[name]
		if got := [2]int32{run.chats.Load(), run.summaries.Load()}; got != want {
			t.Errorf("%s chat/summary requests: got %v want %v", name, got, want)
		}
	}
	doc, err := db.LoadSummary(ctx, id)
	if err != nil || doc.Summary != "主会话原摘要" || doc.SummarizedUntil != 2 || len(bus.names()) != 0 {
		t.Fatalf("parent summary or events changed: err=%v events=%v", err, bus.names())
	}
}
