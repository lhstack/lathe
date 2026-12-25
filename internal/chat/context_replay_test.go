package chat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/reqlog"
	"lathe/internal/store"
)

// 真实绑定工具、执行 read 和 SDK 序列化；只用临时文件、隔离数据库和本地网关。
func contextGateway(t *testing.T, protocol string, limit int, handler http.HandlerFunc) (*Service, string, string) {
	t.Helper()
	s, db, _, model := newTestService(t)
	s.emitter = newEventBus()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	ctx := t.Context()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: protocol, BaseURL: server.URL + "/main"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateProvider(ctx, store.Provider{ID: "sum", Name: "summary", Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL + "/summary", APIKey: "gateway-private-key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateModel(ctx, store.Model{ID: "m-sum", ProviderID: "sum", Name: "test-summary"}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.ContextTokens, settings.RetryMax = t.TempDir(), limit, 0
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, db, model).ID
	if err := s.SetSessionCompactionModel(ctx, id, "sum", "m-sum"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionCompactionSync(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	return s, id, settings.WorkDir
}

func writeContextReads(w http.ResponseWriter, protocol string, batch, count, prompt int) {
	var calls []string
	for i := 0; i < count; i++ {
		args := fmt.Sprintf(`{"path":"fixture-%d-%d.txt"}`, batch, i)
		// 不同助手批次故意复用调用 ID。
		if protocol == config.ProtocolOpenAIResponses {
			calls = append(calls, fmt.Sprintf(`{"type":"function_call","id":"fc_%d","call_id":"call_%d","name":"read","arguments":%q}`, i, i, args))
		} else {
			calls = append(calls, fmt.Sprintf(`{"index":%d,"id":"call_%d","type":"function","function":{"name":"read","arguments":%q}}`, i, i, args))
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if protocol == config.ProtocolOpenAIResponses {
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[%s],"usage":{"input_tokens":%d,"output_tokens":10,"total_tokens":%d}}}`+"\n\n", strings.Join(calls, ","), prompt, prompt+10)
		return
	}
	fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[%s]},"finish_reason":"tool_calls"}]}`+"\n\n", strings.Join(calls, ","))
	// usage 在工具首包之后才到达，诊断不能把首包当作流尾。
	fmt.Fprintf(w, `data: {"choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":10,"total_tokens":%d}}`+"\n\ndata: [DONE]\n\n", prompt, prompt+10)
}

func writeContextAnswer(w http.ResponseWriter, protocol, text string, prompt int) {
	w.Header().Set("Content-Type", "text/event-stream")
	if protocol == config.ProtocolOpenAIResponses {
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":%d,"output_tokens":10,"total_tokens":%d,"input_tokens_details":{"cached_tokens":30,"cache_write_tokens":7}}}}`+"\n\n", text, prompt, prompt+10)
		return
	}
	usage := ""
	if prompt > 0 {
		usage = fmt.Sprintf(`,"usage":{"prompt_tokens":%d,"completion_tokens":10,"total_tokens":%d}`, prompt, prompt+10)
	}
	fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":%q},"finish_reason":"stop"}]%s}`+"\n\ndata: [DONE]\n\n", text, usage)
}

func checkContextDone(t *testing.T, s *Service, id string) {
	t.Helper()
	waitIdleSession(t, s, id)
	if payload, _ := s.emitter.(*eventBus).last(events.NameAgentDone); payload == nil || payload.(events.Done).Error != "" || payload.(events.Done).Stopped {
		t.Fatalf("unexpected outcome: %+v", payload)
	}
}

func TestContextReplayWire(t *testing.T) {
	for _, tc := range []struct{ mode, protocol string }{
		{"next", config.ProtocolOpenAIResponses}, {"steer", config.ProtocolOpenAIChat},
		{"manual", config.ProtocolOpenAIChat}, {"turn-end", config.ProtocolOpenAIResponses},
		{"missing-usage", config.ProtocolOpenAIChat},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx := t.Context()
			var main, compact atomic.Int32
			var steer func()
			complete := tc.mode == "manual" || tc.mode == "turn-end"
			s, id, dir := contextGateway(t, tc.protocol, 100000, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Input, Messages json.RawMessage
					Stream          bool
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				body := string(req.Messages) + string(req.Input)
				if r.URL.Path == "/summary/chat/completions" {
					n := int(compact.Add(1))
					if req.Stream || n > 3 || strings.Contains(body, "当前回合恢复指令") {
						t.Errorf("unexpected summary %d", n)
					}
					for batch := 1; batch <= 2; batch++ {
						if got := strings.Count(body, fmt.Sprintf("PRIVATE-RESULT-%d-", batch)); (n == batch && got != 2) || (n != batch && got != 0) {
							t.Errorf("summary %d has %d results from batch %d", n, got, batch)
						}
					}
					if n > 1 && strings.Count(body, fmt.Sprintf("PRIVATE-HANDOFF-%d", n-1)) != 1 || (n == 3) != strings.Contains(body, "PRIVATE-FINAL") {
						t.Errorf("summary %d missing prior handoff or wrong final answer", n)
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"PRIVATE-HANDOFF-%d"},"finish_reason":"stop"}],"usage":{"prompt_tokens":456,"completion_tokens":12,"total_tokens":468}}`, n)
					return
				}
				n := int(main.Add(1))
				if !req.Stream || strings.Contains(body, "PRIVATE-RESULT-") || strings.Contains(body, "fixture-") || (n > 1 && strings.Contains(body, "PRIVATE-QUESTION")) {
					t.Errorf("main %d replayed compressed input", n)
				}
				if n > 1 && strings.Count(body, fmt.Sprintf("PRIVATE-HANDOFF-%d", compact.Load())) != 1 {
					t.Errorf("main %d missing latest handoff", n)
				}
				switch n {
				case 1, 2:
					writeContextReads(w, tc.protocol, n, 2, 94990)
				case 3:
					prompt := 7500
					switch tc.mode {
					case "steer":
						steer()
					case "turn-end":
						prompt = 94990
					case "missing-usage":
						prompt = 0
					}
					writeContextAnswer(w, tc.protocol, "PRIVATE-FINAL", prompt)
				default:
					if n > 5 || strings.Count(body, "PRIVATE-NEXT") != 1 || strings.Contains(body, "当前回合恢复指令") || strings.Contains(body, "PRIVATE-FINAL") == complete {
						t.Errorf("wrong post-summary request %d", n)
					}
					writeContextAnswer(w, tc.protocol, "ok", 1000)
				}
			})
			for i := 1; i <= 2; i++ {
				for j := 0; j < 2; j++ {
					data := fmt.Sprintf("PRIVATE-RESULT-%d-%d", i, j) + strings.Repeat("文", 2700)
					if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("fixture-%d-%d.txt", i, j)), []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			steer = func() {
				if err := s.SendTracked(ctx, id, "PRIVATE-NEXT", "", "guide", nil, true); err != nil {
					t.Error(err)
				}
			}
			if err := s.Send(ctx, id, "PRIVATE-QUESTION", "", nil); err != nil {
				t.Fatal(err)
			}
			checkContextDone(t, s, id)
			b, err := s.ContextBreakdown(ctx, id)
			if err != nil || b.CapturedAt == 0 || b.SnapshotUsed <= 0 {
				t.Fatalf("missing paired context snapshot: %+v %v", b, err)
			}
			switch tc.mode {
			case "missing-usage":
				if b.Source != "estimated" {
					t.Fatalf("unreported usage labeled as real: %+v", b)
				}
			case "next", "manual":
				if b.Source != "reported" || b.SnapshotUsed != 7510 {
					t.Fatalf("model usage should not add cached tokens twice: %+v", b)
				}
			}
			state, err := s.store.LoadSummary(ctx, id)
			if err != nil || tc.mode != "turn-end" && (state.SummarizedUntil != 0 || state.CoveredUntil() != 7) {
				t.Fatalf("first turn state=%+v err=%v", state, err)
			}
			if err := s.Regenerate(ctx, id); err == nil || !strings.Contains(err.Error(), "摘要覆盖") {
				t.Fatalf("regeneration must not cut through a handoff: %v", err)
			}
			rows, err := s.store.ListMessages(ctx, id)
			if err != nil || len(rows) < 8 || !strings.Contains(rows[2].Content, "PRIVATE-RESULT-1-") || !strings.Contains(rows[6].Content, "PRIVATE-RESULT-2-") || rows[7].Content != "PRIVATE-FINAL" {
				t.Fatalf("lost raw history, rows=%d err=%v", len(rows), err)
			}
			if tc.mode == "manual" {
				if _, err := s.Compact(ctx, id); err != nil {
					t.Fatal(err)
				}
				b, err := s.ContextBreakdown(ctx, id)
				if err != nil || b.Source != "summary" || b.SnapshotUsed != int64(b.System) || b.System <= 0 || b.Assistant != 0 || b.Tools != 0 {
					t.Fatalf("stale breakdown after summary: %+v %v", b, err)
				}
			}
			if tc.mode != "steer" {
				if err := s.Send(ctx, id, "PRIVATE-NEXT", "", nil); err != nil {
					t.Fatal(err)
				}
				checkContextDone(t, s, id)
			}
			wantSummaries := int32(2)
			if complete {
				wantSummaries++
			}
			if main.Load() != 4 || compact.Load() != wantSummaries {
				t.Fatalf("main=%d summaries=%d", main.Load(), compact.Load())
			}
			if tc.mode == "next" {
				if err := s.Regenerate(ctx, id); err != nil {
					t.Fatal(err)
				}
				checkContextDone(t, s, id)
				if main.Load() != 5 {
					t.Fatal("missing regeneration request")
				}
			}
			checkContextLog(t, s, tc.mode, int(main.Load()), int(compact.Load()))
		})
	}
}

func readContextLog(t *testing.T, s *Service) []reqlog.ContextEntry {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(s.cfg.DataDir, "logs", "context-*.log"))
	if err != nil || len(files) == 0 {
		t.Fatalf("context logs: %v %v", files, err)
	}
	var entries []reqlog.ContextEntry
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"PRIVATE-", "fixture-", "test-key", "gateway-private-key", "call_0", "transcripts", "Authorization", "prompt_cache_key"} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("context log leaked %q", forbidden)
			}
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var entry reqlog.ContextEntry
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatal(err)
			}
			entries = append(entries, entry)
		}
	}
	return entries
}

func checkContextLog(t *testing.T, s *Service, mode string, main, compact int) {
	t.Helper()
	pending := map[string]reqlog.ContextEntry{}
	var chats, summaries, commits, results int
	for _, entry := range readContextLog(t, s) {
		switch entry.Phase {
		case "request":
			pending[entry.RequestID] = entry
			if entry.RequestID == "" || entry.Attempt != 1 || entry.Input == nil || entry.Estimate == nil || entry.Stream == nil {
				t.Fatalf("bad attempt %+v", entry)
			}
			if entry.Purpose == "chat" {
				if len(entry.Input.FunctionTools) != entry.Input.ToolDefinitions {
					t.Fatalf("function tool names/count mismatch: names=%v count=%d", entry.Input.FunctionTools, entry.Input.ToolDefinitions)
				}
				var hasRead bool
				for _, name := range entry.Input.FunctionTools {
					hasRead = hasRead || name == "read"
				}
				if !hasRead {
					t.Fatalf("chat attempt is missing the registered read tool: %v", entry.Input.FunctionTools)
				}
				chats++
				if !*entry.Stream || entry.Input.Tool != 0 || entry.Input.SystemBytes == 0 || entry.Input.ToolDefinitionBytes == 0 {
					t.Fatalf("chat input=%+v", entry.Input)
				}
				if chats == 4 {
					want := 0
					if mode == "next" || mode == "steer" {
						want = 7510
					}
					if entry.Estimate.BaseTokens != want || entry.Estimate.Estimated >= 95000 {
						t.Fatalf("post-summary estimate=%+v, want base %d", entry.Estimate, want)
					}
				}
			} else {
				summaries++
				if *entry.Stream || summaries <= 2 && (entry.Input.Tool != 2 || entry.Input.ToolArgumentsBytes == 0 || entry.Input.ToolResultBytes < 5400) {
					t.Fatalf("summary input=%+v", entry.Input)
				}
			}
		case "result":
			request, ok := pending[entry.RequestID]
			if !ok || request.Purpose != entry.Purpose || entry.Outcome != "ok" || entry.Usage == nil {
				t.Fatalf("unpaired usage %+v", entry)
			}
			delete(pending, entry.RequestID)
			results++
			if (entry.Purpose != "chat" && entry.Usage.PromptTokens != 456) ||
				(entry.Purpose == "chat" && chats <= 2 && entry.Usage.PromptTokens != 94990) ||
				(mode == "next" && chats == 3 && (entry.Usage.CachedTokens != 30 || entry.Usage.CacheWriteTokens != 7)) {
				t.Fatalf("wrong single-request usage %+v", entry.Usage)
			}
		case "commit":
			commits++
			if entry.Range == nil || commits < 3 && entry.Range.CoveredUntil != int64(1+commits*3) {
				t.Fatalf("wrong committed range %+v", entry.Range)
			}
		}
	}
	if chats != main || summaries != compact || commits != compact || results != main+compact || len(pending) != 0 {
		t.Fatalf("diagnostics: chats=%d summaries=%d commits=%d results=%d pending=%d", chats, summaries, commits, results, len(pending))
	}
}

// 唯一差异是供应商回报比本地估算少一个 token。两种情况均应锚定到最新请求。
func TestContextAnchorOneTokenBelowToolEstimate(t *testing.T) {
	for _, delta := range []int{0, -1} {
		t.Run(fmt.Sprint(delta), func(t *testing.T) {
			var calls, prompt atomic.Int32
			s, id, dir := contextGateway(t, config.ProtocolOpenAIChat, 32000, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/main/chat/completions" {
					t.Error("unexpected compaction")
					w.WriteHeader(400)
					return
				}
				if calls.Add(1) == 1 {
					writeContextReads(w, config.ProtocolOpenAIChat, 1, 10, 100)
					return
				}
				var req struct {
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				count, total := 0, 0
				for _, msg := range req.Messages {
					if msg.Role == "tool" {
						count++
						total += agent.EstimateMessageTokens(schema.ToolMessage(msg.Content, "id"))
					}
				}
				if count != 10 || total < 28000 || total >= 30200 {
					t.Errorf("wrong tool batch: count=%d estimate=%d", count, total)
				}
				prompt.Store(int32(total + delta))
				writeContextAnswer(w, config.ProtocolOpenAIChat, "ok", total+delta)
			})
			for i := 0; i < 10; i++ {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("fixture-1-%d.txt", i)), []byte(strings.Repeat("界", 2850)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, text := range []string{"run", "next"} {
				if err := s.Send(t.Context(), id, text, "", nil); err != nil {
					t.Fatal(err)
				}
				checkContextDone(t, s, id)
			}
			var latest logEntry
			for _, e := range readRequestLog(t, s) {
				if e.Kind == "estimate" {
					latest = e
				}
			}
			if calls.Load() != 3 || latest.BaseTokens != int(prompt.Load())+10 || latest.Estimated != latest.BaseTokens+1 {
				t.Fatalf("prompt=%d next estimate=%+v", prompt.Load(), latest)
			}
		})
	}
}

func TestContextSummaryRetryAttempts(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"PRIVATE-truncated"},"finish_reason":"length"}],"usage":{"prompt_tokens":88,"completion_tokens":20,"total_tokens":108}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "PRIVATE-success", 66)
	})
	if err := s.SetSessionCompactionSync(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 1
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, s.store, id, "u", "user", "PRIVATE-question")
	appendMessage(t, s.store, id, "a", "assistant", "PRIVATE-answer")
	if _, err := s.Compact(ctx, id); err != nil {
		t.Fatal(err)
	}
	var log []reqlog.ContextEntry
	for _, entry := range readContextLog(t, s) {
		if entry.Phase == "request" || entry.Phase == "result" {
			log = append(log, entry)
		}
	}
	if len(log) != 4 || log[0].RequestID == log[2].RequestID {
		t.Fatalf("expected two attempts: %+v", log)
	}
	for i, outcome := range []string{"failed", "ok"} {
		start, end := log[i*2], log[i*2+1]
		if start.Phase != "request" || start.Purpose != "manual" || start.Stream == nil || !*start.Stream || start.Attempt != i+1 ||
			end.RequestID != start.RequestID || end.Outcome != outcome || end.Usage == nil || end.Usage.PromptTokens != []int{88, 66}[i] {
			t.Fatalf("attempt %d: %+v %+v usage=%+v", i+1, start, end, end.Usage)
		}
	}
}

func TestContextFailedResponsesUsage(t *testing.T) {
	s, id, _ := contextGateway(t, config.ProtocolOpenAIResponses, 100000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":800,"output_tokens":150,"total_tokens":950,"input_tokens_details":{"cached_tokens":95,"cache_write_tokens":50}}}}`+"\n\n")
	})
	if err := s.Send(t.Context(), id, "PRIVATE-question", "", nil); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	for _, entry := range readContextLog(t, s) {
		if entry.Phase == "result" {
			u := entry.Usage
			if entry.Outcome != "failed" || u == nil || !u.Reported || u.PromptTokens != 800 || u.CompletionTokens != 150 || u.CachedTokens != 95 || u.CacheWriteTokens != 50 {
				t.Fatalf("wrong failed usage: %+v %+v", entry, u)
			}
			return
		}
	}
	t.Fatal("missing failed usage")
}

func TestContextPendingSteeringBatch(t *testing.T) {
	ctx := t.Context()
	var guide func()
	var chats, summaries atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var content string
		for _, m := range req.Messages {
			content += m.Content
		}
		if r.URL.Path == "/summary/chat/completions" {
			summaries.Add(1)
			if strings.Contains(content, "PRIVATE-guide") || !strings.Contains(content, "PRIVATE-answer") {
				t.Error("pending guidance was summarized or earlier reply was skipped")
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"PRIVATE-handoff"},"finish_reason":"stop"}]}`)
			return
		}
		if chats.Add(1) == 1 {
			guide()
			// 94999：自然回答没有触发回合末压缩，追加两条引导后才触发预检。
			writeContextAnswer(w, config.ProtocolOpenAIChat, "PRIVATE-answer", 94989)
			return
		}
		if strings.Count(content, "PRIVATE-handoff") != 1 || strings.Contains(content, "PRIVATE-answer") ||
			strings.Count(content, "PRIVATE-guide-1") != 1 || strings.Count(content, "PRIVATE-guide-2") != 1 {
			t.Error("expected handoff plus both original inputs")
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "ok", 1000)
	})
	guide = func() {
		for _, text := range []string{"PRIVATE-guide-1", "PRIVATE-guide-2"} {
			if err := s.SendTracked(ctx, id, text, "", text, nil, true); err != nil {
				t.Error(err)
			}
		}
	}
	for _, text := range []string{"first", "next"} {
		if err := s.Send(ctx, id, text, "", nil); err != nil {
			t.Fatal(err)
		}
		checkContextDone(t, s, id)
	}
	state, err := s.store.LoadSummary(ctx, id)
	if err != nil || state.CoveredUntil() != 2 || state.SummarizedUntil != 0 || chats.Load() != 3 || summaries.Load() != 1 {
		t.Fatalf("steering state: %+v %v chats=%d summaries=%d", state, err, chats.Load(), summaries.Load())
	}
}
