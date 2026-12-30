package chat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

func TestTurnNativeToolJSON(t *testing.T) {
	for input, want := range map[string]config.NativeTools{
		`{"webSearch":true}`:                            config.NativeSearch,
		`{"webSearch":true,"nativeTools":[]}`:           0,
		`{"webSearch":true,"nativeTools":["read_url"]}`: config.NativeReadURL,
		`{"nativeTools":["read_url","web_search"]}`:     config.NativeReadURL | config.NativeSearch,
	} {
		var opts TurnOptions
		if err := json.Unmarshal([]byte(input), &opts); err != nil || opts.tools() != want {
			t.Errorf("%s: %+v, %v", input, opts, err)
		}
	}
	var opts TurnOptions
	if err := json.Unmarshal([]byte(`{"steer":true,"steerRunId":9,"expectedUserId":"a","nativeTools":["read_url"]}`), &opts); err != nil || !opts.Steer || opts.SteerRunID != 9 || opts.ExpectedUserID != "a" || opts.tools() != config.NativeReadURL {
		t.Fatalf("steering options: %+v, %v", opts, err)
	}
	for _, input := range []string{`{"nativeTools":["unknown"]}`, `{"nativeTools":null}`, `{"nativeTools":1}`} {
		if err := json.Unmarshal([]byte(input), &opts); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestCodexSearchRequiresDeclarationAndTurnConsent(t *testing.T) {
	if !config.DesktopCLI {
		t.Skip("CLI models are desktop-only")
	}
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	t.Cleanup(s.Close)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "Codex", Protocol: config.ProtocolCodexCLI, Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthOfficial}}); err != nil {
		t.Fatal(err)
	}
	session := newSession(t, db, modelID)
	m, err := db.GetModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionNativeTools(ctx, session.ID, config.NativeSearch); err == nil {
		t.Fatal("undeclared search accepted")
	}
	m.Capabilities = "text,web_search"
	if err := s.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	if saved, err := db.GetSession(ctx, session.ID); err != nil || saved.WebSearch {
		t.Fatal("model declaration changed the session", err)
	}
	if err := s.SetSessionWebSearch(ctx, session.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionNativeTools(ctx, session.ID, config.NativeReadURL); err == nil {
		t.Fatal("Codex does not provide a separate read_url tool")
	}
	target := config.NativeToolsFor(config.ProtocolCodexCLI, "")
	m, err = db.GetModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	if caps, err := ModelCapabilities(target, m, nil); err != nil || !config.HasCapability(caps, config.CapabilityWebSearch) {
		t.Fatalf("saved declaration: %q, %v", caps, err)
	}
	for _, rules := range []config.NativeToolMap{"", `{"openai-responses":["web_search"]}`, `{"codex-cli":[]}`} {
		m.NativeTools = rules
		if err := s.validateTurnTools(ctx, target, m, config.NativeSearch); err == nil {
			t.Fatal("accepted stale or cross-protocol permission", rules)
		}
	}
	if ValidateCLIModel(target.Protocol, "bad id", 0, "text,web_search") == nil || ValidateCLIModel(target.Protocol, "model", 0, "text,web_search,video") == nil || ValidateCLIModel(config.ProtocolClaudeCLI, "model", 0, "text,web_search") == nil {
		t.Fatal("search skipped CLI validation")
	}
}

// 走主 Agent、真实 SDK 的 SSE、引导、排队、历史回放与 SQLite，不访问公网。
func TestDeepSeekNativeToolSnapshots(t *testing.T) {
	ctx := t.Context()
	s, db, _, _ := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	const id = "native-session"
	const search, read = config.NativeSearch, config.NativeReadURL
	var calls atomic.Int32
	var duringFirst func()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := gjson.ParseBytes(raw)
		n := calls.Add(1)
		if r.URL.Path != "/responses" || !body.Get("stream").Bool() || body.Get("model").String() != config.DeepSeekFlash {
			t.Errorf("wrong endpoint or model: %s %s", r.URL.Path, body.Get("model"))
		}
		// 引导不会把下一轮勾选的搜索加进当前执行。排队时的搜索也不跟随随后保存的偏好。
		if body.Get(`tools.#(name=="read").type`).String() != "function" {
			t.Errorf("request %d: built-in read is missing", n)
		}
		if tool := body.Get(`tools.#(name=="glob")`); tool.Get("type").String() != "function" || tool.Get("parameters.properties.pattern.type").String() != "string" {
			t.Errorf("request %d: built-in glob schema is missing: %s", n, tool.Raw)
		}
		if body.Get(`tools.#(name=="find")`).Exists() {
			t.Errorf("request %d: reserved name find must not be sent as a tool or alias", n)
		}
		want := map[int32]string{1: "deepseek_read_url", 2: "deepseek_read_url", 3: "deepseek_web_search", 4: "deepseek_read_url"}
		native := body.Get(`tools.#(type!="function")#`).Array()
		if expected := want[n]; expected == "" {
			if len(native) != 0 {
				t.Errorf("request %d inherited native tools: %v", n, native)
			}
		} else if len(native) != 1 || native[0].Get("type").String() != expected {
			t.Errorf("request %d: wrong native tools %v", n, native)
		}
		if n == 1 {
			duringFirst()
		}
		if n == 2 && !strings.Contains(string(raw), "guidance!") {
			t.Error("steering input missing")
		}
		if n >= 2 && !strings.Contains(string(raw), "opaque-test-page") {
			t.Errorf("request %d lost the page replay", n)
		}
		output, counters := "", "{}"
		if n == 1 {
			output = `{"type":"web_search_call","id":"fetch","kind":"read_link","status":"completed","action":{"type":"open_page","url":"https://example.org/doc"},"page":{"url":"https://example.org/doc","title":"测试"},"signature":"opaque-test-page"},`
			counters = `{"tool_fetch":2,"tool_image_search":0}`
		} else if n == 3 {
			counters = `{"tool_search":3}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[%s{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer-%d"}]}],"usage":{"input_tokens":100,"output_tokens":3,"total_tokens":103,"server_tool_use":%s}}}`+"\n\n", output, n, counters)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "native", Protocol: config.ProtocolDeepSeekResponses, BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	model, err := db.CreateModel(ctx, store.Model{ID: "flash", ProviderID: "p1", Name: config.DeepSeekFlash, ContextWindow: 64000, Capabilities: "text,web_search"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSession(ctx, store.Session{ID: id, Title: "工具测试", ProviderID: "p1", ModelID: model.ID, WorkDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionNativeTools(ctx, id, read); err == nil {
		t.Fatal("saved undeclared read_url")
	}
	if err := s.SendWithOptions(ctx, id, "unauthorized", "", "", nil, TurnOptions{NativeTools: read}); err == nil {
		t.Fatal("sent undeclared read_url")
	}
	model.Capabilities = "text,web_search,read_url"
	if err := s.UpdateModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	duringFirst = func() {
		state, _, _, _ := s.RunSnapshot(id)
		if state.SteeringTarget == nil || state.SteeringTarget.NativeTools != read || state.SteeringTarget.WebSearch {
			t.Errorf("bad steering target: %+v", state.SteeringTarget)
			return
		}
		if err := s.SendWithOptions(ctx, id, "guidance!", "", "g", nil, TurnOptions{Steer: true, SteerRunID: state.SteeringTarget.RunID, NativeTools: search}); err != nil {
			t.Error(err)
		}
		if err := s.SendWithOptions(ctx, id, "later!", "", "q", nil, TurnOptions{NativeTools: search}); err != nil {
			t.Error(err)
		}
		if err := s.SetSessionNativeTools(ctx, id, read); err != nil {
			t.Error(err)
		}
		if detail, err := s.QueuedDetail(id, "q"); err != nil || detail.NativeTools != search || !detail.WebSearch {
			t.Errorf("queue snapshot: %+v, %v", detail, err)
		}
	}
	if err := s.SendWithOptions(ctx, id, "read!", "", "first", nil, TurnOptions{NativeTools: read}); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	if calls.Load() != 3 {
		done, _ := bus.last(events.NameAgentDone)
		t.Fatalf("requests: %d, last: %+v", calls.Load(), done)
	}
	payload, _ := bus.last(events.NameAgentUsage)
	u, ok := payload.(events.Usage)
	if !ok || u.TotalWebSearchRequests == nil || *u.TotalWebSearchRequests != 3 || u.TotalWebFetchRequests == nil || *u.TotalWebFetchRequests != 2 || u.TotalImageSearchRequests == nil || *u.TotalImageSearchRequests != 0 {
		t.Fatalf("usage: %+v", payload)
	}
	rows, err := db.ListMessages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	public, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(public), "opaque-test-page") || !strings.Contains(string(public), "read_link") {
		t.Fatalf("invalid public history: %v", err)
	}
	if err := s.RegenerateWithOptions(ctx, id, TurnOptions{NativeTools: read}); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	if err := s.Send(ctx, id, "plain!", "", nil); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	if calls.Load() != 5 {
		t.Fatalf("requests: %d", calls.Load())
	}
}

func TestDeepSeekFailedNativeUsage(t *testing.T) {
	for _, terminal := range []string{"incomplete", "failed"} {
		t.Run(terminal, func(t *testing.T) {
			ctx := t.Context()
			s, db, _, _ := newTestService(t)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if terminal == "incomplete" {
					io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"partial answer"}`+"\n\n")
				}
				fmt.Fprintf(w, `data: {"type":"response.%s","response":{"status":"%s","error":{"code":"server_error","message":"interrupted"},"incomplete_details":{"reason":"max_output_tokens"},"usage":{"server_tool_use":{"tool_search":0,"tool_fetch":2,"tool_image_search":3}}}}`+"\n\n", terminal, terminal)
			}))
			id := setupDeepSeekSearch(t, s, db, server)
			opts := TurnOptions{NativeTools: config.NativeSearch}
			if err := s.SendWithOptions(ctx, id, "test", "", "q", nil, opts); err != nil {
				t.Fatal(err)
			}
			for i := range 2 {
				if i == 1 {
					if err := s.RegenerateWithOptions(ctx, id, opts); err != nil {
						t.Fatal(err)
					}
				}
				waitIdleSession(t, s, id)
				counts, err := db.UsageTotals(ctx, id)
				if err != nil || calls.Load() != int32(i+1) || counts.WebFetchRequests == nil || *counts.WebFetchRequests != 2 || counts.ImageSearchRequests == nil || *counts.ImageSearchRequests != 3 || counts.WebSearchRequests == nil || *counts.WebSearchRequests != 0 {
					t.Fatalf("attempt %d: unexpected totals %+v, %v", i, counts, err)
				}
			}
		})
	}
}

func setupDeepSeekSearch(t *testing.T, s *Service, db *store.Store, server *httptest.Server) string {
	t.Helper()
	ctx := t.Context()
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	s.emitter = newEventBus()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "native", Protocol: config.ProtocolDeepSeekResponses, BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	model, err := db.CreateModel(ctx, store.Model{ID: "flash", ProviderID: "p1", Name: config.DeepSeekFlash, ContextWindow: 64000, Capabilities: "text,web_search"})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.RetryMax = t.TempDir(), 0
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	return newSession(t, db, model.ID).ID
}

// 失败发生在首个助手片段前，已提交的引导在失败收尾时才追加到轮首之后。
func TestRegenerateDeepSeekFailureBeforeFirstDelta(t *testing.T) {
	for _, guide := range []bool{false, true} {
		t.Run(fmt.Sprintf("steer=%t", guide), func(t *testing.T) {
			ctx := t.Context()
			s, db, _, _ := newTestService(t)
			var calls atomic.Int32
			var id string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || strings.Contains(string(body), "guidance-probe") {
					t.Errorf("unexpected steering input or read failure: %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch calls.Add(1) {
				case 1:
					if guide {
						if err := s.SendTracked(ctx, id, "guidance-probe", "", "guide", nil, true); err != nil {
							t.Error(err)
						}
					}
					io.WriteString(w, `data: {"type":"response.web_search_call.in_progress","output_index":0}`+"\n\n")
					io.WriteString(w, `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"previous failure"},"usage":{"server_tool_use":{"tool_search":2,"tool_fetch":3,"tool_image_search":0}}}}`+"\n\n")
				case 2:
					io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"regenerated-answer"}]}],"usage":{"input_tokens":100,"output_tokens":3,"total_tokens":103,"server_tool_use":{"tool_search":1}}}}`+"\n\n")
				default:
					t.Error("unexpected extra request")
					http.Error(w, "no further calls expected", http.StatusBadRequest)
				}
			}))
			id = setupDeepSeekSearch(t, s, db, server)
			opts := TurnOptions{NativeTools: config.NativeSearch}
			if err := s.SendWithOptions(ctx, id, "test", "", "q", nil, opts); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			rows, err := db.ListMessages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) < 1 || (!guide && len(rows) != 1) || (guide && (len(rows) != 2 || rows[1].Role != store.RoleSteer)) {
				t.Fatalf("unexpected failure history: %+v", rows)
			}
			head := rows[0]
			if head.Role != "user" || head.Error == "" || len(head.Searches) == 0 || head.WebSearchRequests == nil || *head.WebSearchRequests != 2 ||
				head.WebFetchRequests == nil || *head.WebFetchRequests != 3 || head.ImageSearchRequests == nil || *head.ImageSearchRequests != 0 {
				t.Fatalf("missing failure on turn head: %+v", head)
			}
			opts.ExpectedUserID = head.ID
			if err := s.RegenerateWithOptions(ctx, id, opts); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			rows, err = db.ListMessages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			u, err := db.UsageTotals(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 2 || len(rows) != 2 || rows[0].ID != head.ID || rows[0].Content != head.Content ||
				rows[1].Role != "assistant" || rows[1].Content != "regenerated-answer" || rows[1].Error != "" {
				t.Fatalf("redo: rows=%+v calls=%d", rows, calls.Load())
			}
			if rows[0].Error != "" || len(rows[0].Searches) != 0 || rows[0].ResponseCounters != (store.ResponseCounters{}) {
				t.Errorf("old outcome retained: %+v", rows[0])
			}
			if u.WebSearchRequests == nil || *u.WebSearchRequests != 1 || u.WebFetchRequests != nil || u.ImageSearchRequests != nil {
				t.Errorf("usage should include only the new answer: %+v", u)
			}
		})
	}
}

// 同一次 Responses 请求的并行调用按 output_index 回填。第一段有增量，
// 第二段只在 done 中出现，最后的总结只在终态出现，不能截在过渡句。
func TestDeepSeekNativeMultipleItems(t *testing.T) {
	ctx := t.Context()
	s, db, _, _ := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	var calls atomic.Int32
	const first = `{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"现在进行第二次搜索。"}]}`
	const second = `{"type":"message","id":"m2","role":"assistant","content":[{"type":"output_text","text":"第二项结论。"}]}`
	const last = `{"type":"message","id":"m3","role":"assistant","content":[{"type":"output_text","text":"综合结论。","annotations":[{"type":"url_citation","url":"https://example.org/1","title":"来源一"}]}]}`
	const thinking = `{"type":"reasoning","id":"r1","content":[{"type":"reasoning_text","text":"推理一"}]}`
	const more = `{"type":"reasoning","id":"r2","content":[{"type":"reasoning_text","text":"推理二"}]}`
	search := func(i int) string {
		return fmt.Sprintf(`{"type":"web_search_call","id":"s%d","kind":"deep_search","status":"completed","action":{"type":"search","queries":["相同查询","补充查询"],"sources":[{"type":"url","url":"https://example.org/%d"}]}}`, i, i)
	}
	fetch := func(i int) string {
		return fmt.Sprintf(`{"type":"web_search_call","id":"f%d","kind":"read_link","status":"completed","action":{"type":"open_page","url":"https://example.org/%d"},"signature":"opaque-%d"}`, i, i, i)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		item := func(event string, i int, raw string) {
			fmt.Fprintf(w, `data: {"type":"response.output_item.%s","output_index":%d,"item":%s}`+"\n\n", event, i, raw)
		}
		io.WriteString(w, `data: {"type":"response.reasoning_text.delta","output_index":0,"delta":"推理一"}`+"\n\n")
		item("done", 0, thinking)
		item("done", 1, search(1))
		io.WriteString(w, `data: {"type":"response.output_text.delta","output_index":2,"delta":"现在进行第二次搜索。"}`+"\n\n")
		item("done", 2, first)
		item("added", 3, search(2))
		io.WriteString(w, `data: {"type":"response.web_search_call.completed","output_index":3}`+"\n\n")
		item("done", 3, search(2))
		item("done", 4, second)
		item("added", 5, fetch(3))
		item("added", 6, fetch(4))
		item("done", 6, fetch(4))
		item("done", 5, fetch(3))
		// 终态重复其它项但省去了 m2，必须保留回放顺序。
		output := []string{thinking, search(1), first, search(2), fetch(3), fetch(4), more, last}
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[%s],"usage":{"input_tokens":100,"output_tokens":8,"total_tokens":108,"server_tool_use":{"tool_search":4,"tool_fetch":2}}}}`+"\n\n", strings.Join(output, ","))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(s.Close)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "native", Protocol: config.ProtocolDeepSeekResponses, BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	model, err := db.CreateModel(ctx, store.Model{ID: "flash", ProviderID: "p1", Name: config.DeepSeekFlash, ContextWindow: 64000, Capabilities: "text,web_search,read_url"})
	if err != nil {
		t.Fatal(err)
	}
	id := newSession(t, db, model.ID).ID
	if err := s.SendWithOptions(ctx, id, "分段联网", "", "", nil, TurnOptions{NativeTools: config.NativeSearch | config.NativeReadURL}); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	payload, _ := bus.last(events.NameAgentDone)
	done, ok := payload.(events.Done)
	const want = "现在进行第二次搜索。第二项结论。综合结论。"
	if !ok || done.Error != "" || done.Content != want || calls.Load() != 1 {
		t.Errorf("requests=%d, done=%+v", calls.Load(), payload)
	}
	rows, err := db.ListMessages(ctx, id)
	if err != nil || len(rows) != 2 {
		t.Fatalf("history: %d %v", len(rows), err)
	}
	row := rows[1]
	if row.Content != want || !strings.Contains(row.Reasoning, "推理二") || len(row.ResponseTail) != 9 || row.WebSearchRequests == nil || *row.WebSearchRequests != 4 || row.WebFetchRequests == nil || *row.WebFetchRequests != 2 {
		t.Errorf("content=%q reasoning=%q replay=%d counters=%+v", row.Content, row.Reasoning, len(row.ResponseTail), row.ResponseCounters)
	}
	for _, records := range [][]events.SearchRecord{done.Searches, row.Searches} {
		if len(records) != 4 || len(records[0].Steps) != 2 || len(records[0].Citations) != 1 || records[0].ID == records[1].ID || len(records[2].Steps) != 1 || records[2].Steps[0].Kind != "read_link" || records[2].Steps[0].URL != "https://example.org/3" || records[3].Status != "ok" {
			t.Fatalf("search records: %+v", records)
		}
	}
}

func TestNativeToolsFollowProtocolInSameSession(t *testing.T) {
	ctx := t.Context()
	s, db, _, _ := newTestService(t)
	t.Cleanup(s.Close)
	requests := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		requests <- gjson.GetBytes(body, "tools.#.type").String()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
	}))
	defer server.Close()
	change := func(protocol string) {
		t.Helper()
		if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "native", Protocol: protocol, BaseURL: server.URL}); err != nil {
			t.Fatal(err)
		}
	}
	change(config.ProtocolDeepSeekResponses)
	if err := s.CreateModelCapabilityPreset(ctx, store.ModelCapabilityPreset{ModelID: "route-test", Label: "Route", ContextWindow: 64000, Capabilities: "text", NativeTools: `{"deepseek-responses":["read_url"],"openai-responses":["web_search"]}`}); err != nil {
		t.Fatal(err)
	}
	models, err := s.SyncModels(ctx, "p1", []string{"route-test"})
	if err != nil {
		t.Fatal(err)
	}
	var model store.Model
	for _, item := range models {
		if item.Name == "route-test" {
			model = item
		}
	}
	const id = "switch-protocol"
	if _, err := db.CreateSession(ctx, store.Session{ID: id, ProviderID: "p1", ModelID: model.ID, WorkDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	check := func(selected config.NativeTools, want string) {
		t.Helper()
		if err := s.SendWithOptions(ctx, id, "hello", "", "", nil, TurnOptions{NativeTools: selected}); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, s, id)
		select {
		case types := <-requests:
			if !strings.Contains(types, `"`+want+`"`) || strings.Contains(types, "deepseek_") != (selected == config.NativeReadURL) || strings.Contains(types, "web_search") != (selected == config.NativeSearch) {
				t.Fatalf("tools: %s, want %s", types, want)
			}
		default:
			t.Fatal("missing request")
		}
	}
	check(config.NativeReadURL, "deepseek_read_url")
	change(config.ProtocolOpenAIResponses)
	if err := s.SetSessionNativeTools(ctx, id, config.NativeReadURL); err == nil {
		t.Fatal("old protocol tool accepted")
	}
	check(config.NativeSearch, "web_search")
	model.Capabilities = "text"
	if err := s.UpdateModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	change(config.ProtocolDeepSeekResponses)
	check(config.NativeReadURL, "deepseek_read_url")
	change(config.ProtocolOpenAIResponses)
	if err := s.SetSessionNativeTools(ctx, id, config.NativeSearch); err == nil {
		t.Fatal("explicit empty selection was overwritten by preset")
	}
}
