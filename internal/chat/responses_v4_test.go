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
	"lathe/internal/provider"
	"lathe/internal/store"
)

// 真实 ADK 的工具续调、下轮从 SQLite 重放，以及单独的托管视频请求。
func TestResponsesV4VideoPersistentCacheAndUsage(t *testing.T) {
	ctx := t.Context()
	s, st, _, modelID := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	var calls, uploads, reads, deletes atomic.Int32
	const audioVideo = "c2FtcGxlLW1wNA=="
	const clock = `{"type":"reasoning_deadline","id":"rd_1","reason":"activated","deadline":"2026-12-22T10:00:00Z"},{"type":"reasoning","id":"rs_1","encrypted_content":"opaque","summary":[]},{"type":"message","phase":"commentary","content":[{"type":"output_text","text":"正在检查"}]},{"type":"clock_call","id":"cc_1","call_id":"clock_1"},{"type":"clock_call_output","id":"co_1","call_id":"clock_1","output":"2026-12-21T10:00:00Z"},{"type":"current_time_reminder","id":"tr_1","current_time":"2026-12-21T10:00:01Z"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing authorization")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /files":
			uploads.Add(1)
			file, header, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			defer file.Close()
			data, _ := io.ReadAll(file)
			if string(data) != "sample-mp4" || header.Filename != "clip.mp4" || r.FormValue("purpose") != "user_data" || r.FormValue("expires_after[seconds]") != "3600" || r.FormValue("expires_after[anchor]") != "created_at" {
				t.Errorf("upload: %s %s %v", data, header.Filename, r.MultipartForm.Value)
			}
			io.WriteString(w, `{"id":"file-temp"}`)
			return
		case "DELETE /files/file-temp":
			deletes.Add(1)
			io.WriteString(w, `{"id":"file-temp","deleted":true}`)
			return
		case "POST /responses":
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			return
		}
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		if req.Get("store").Raw != "false" || req.Get("previous_response_id").Exists() || strings.Contains(string(body), audioVideo) {
			t.Error("unsafe request")
		}
		if req.Get(`tools.#(type=="video_read")`).Exists() {
			reads.Add(1)
			if req.Get(`tools.#(name=="clock")`).Exists() || strings.Contains(string(body), "The task deadline is ") {
				t.Error("video subrequest inherited client clock")
			}
			if req.Get("tools.#").Int() != 1 || req.Get("tools.0.execution").String() != "server" || req.Get("input.0.content.0.type").String() != "input_video_reference" || req.Get("input.0.content.0.execution").String() != "server" || req.Get("input.0.content.0.file_id").String() != "file-temp" || req.Get("input.0.content.1.text").String() != "time?" {
				t.Errorf("bad video inspection: %s", body)
			}
			io.WriteString(w, `{"id":"resp_video","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"only-in-turn"}]}],"usage":{"input_tokens":50,"output_tokens":2,"input_tokens_details":{"cache_write_tokens":5}}}`)
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if req.Get(`tools.#(name=="clock").type`).String() != "namespace" || req.Get("reasoning.effort").String() != "disabled" || req.Get("reasoning.experimental").Exists() || req.Get(`tools.#(name=="read_video").async`).Exists() {
			t.Errorf("persistent reasoning: %s", req.Get("reasoning"))
		}
		if req.Get("prompt_cache_options.ttl").String() != "30m" || !req.Get("prompt_cache_key").Exists() || strings.Count(string(body), `"prompt_cache_breakpoint"`) > 3 {
			t.Error("missing cache settings or excess breakpoints")
		}
		previous := req.Get("prompt_cache_options.comparison_response_id").String()
		if (n == 1 && previous != "") || (n > 1 && previous != fmt.Sprintf("resp_%d", n-1)) {
			t.Errorf("request %d comparison %q", n, previous)
		}
		if n == 1 {
			user := req.Get(`input.#(role=="user").content.0`)
			if user.Get("prompt_cache_breakpoint.mode").String() != "explicit" {
				t.Errorf("missing full prompt boundary: %s", user)
			}
			_, tail, _ := strings.Cut(user.Get("text").String(), "path=")
			path, _, _ := strings.Cut(tail, "，工具=")
			if path == "" {
				t.Error("missing video path")
				return
			}
			args, _ := json.Marshal(map[string]string{"path": path, "focus": "time?"})
			fn, _ := json.Marshal(map[string]string{"type": "function_call", "name": "read_video", "call_id": "call_v", "arguments": string(args), "id": "fc_1"})
			fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[%s,%s],\"usage\":{\"input_tokens\":100,\"output_tokens\":4,\"input_tokens_details\":{\"cached_tokens\":0,\"cache_write_tokens\":80,\"cache_write_tokens_details\":{\"ttl_30m_tokens\":80,\"ttl_12h_tokens\":0}}}}}\n\n", clock, fn)
			return
		}
		var types []string
		for _, it := range req.Get("input").Array() {
			if phase := it.Get("phase").String(); phase != "" {
				types = append(types, phase)
			} else if typ := it.Get("type").String(); typ != "" {
				types = append(types, typ)
			}
		}
		sequence := strings.Join(types, ",")
		if !strings.Contains(sequence, "reasoning,commentary,function_call,function_call_output") || strings.Contains(sequence, "clock_call") || strings.Contains(sequence, "reasoning_deadline") || strings.Contains(sequence, "current_time_reminder") || req.Get(`input.#(phase=="commentary").content`).String() != "正在检查" {
			t.Errorf("request %d replay: %v", n, types)
		}
		if strings.Contains(string(body), "only-in-turn") != (n == 2) || strings.Contains(string(body), "file-temp") || deletes.Load() != 1 {
			t.Errorf("request %d: media isolation/cleanup", n)
		}
		if n == 2 {
			if !req.Get(`input.#(type=="function_call_output").output.1.prompt_cache_breakpoint`).Exists() {
				t.Error("missing tool breakpoint")
			}
			io.WriteString(w, `data: {"type":"response.web_search_call.searching"}

data: {"type":"response.web_search_call.completed"}

data: {"type":"response.output_text.delta","delta":"ok"}

data: {"type":"response.completed","response":{"id":"resp_2","status":"completed","output":[{"type":"current_time_reminder","id":"tr_2","current_time":"2026-12-21T10:01:00Z"},{"type":"reasoning","id":"rs_2","encrypted_content":"opaque-final","summary":[]},{"type":"message","phase":"final_answer","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":200,"output_tokens":10,"input_tokens_details":{"cached_tokens":75,"cache_write_tokens":20,"cache_write_tokens_details":{"ttl_30m_tokens":20,"ttl_12h_tokens":0}}},"tool_usage":{"web_search":{"num_requests":3}},"prompt_cache_diagnostics":{"type":"cache_miss","reason":"input_changed","cache_missed_tokens":25,"comparison_reusable_tokens":100}}}

`)
			return
		}
		if !strings.Contains(sequence, "function_call_output,reasoning,final_answer") || req.Get(`input.#(phase=="final_answer").content`).String() != "ok" || req.Get(`input.#(id=="rs_2").encrypted_content`).String() != "opaque-final" {
			t.Errorf("missing persistent final turn: %v", types)
		}
		io.WriteString(w, `data: {"type":"response.completed","response":{"id":"resp_3","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
	}))
	defer server.Close()
	if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIResponses, Responses: config.ResponsesOptions{CacheTTL: "30m", Diagnostics: true}}); err != nil {
		t.Fatal(err)
	}
	m, err := st.GetModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,video,web_search"
	if err := st.UpdateModel(ctx, m); err != nil {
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
	session := newSession(t, st, modelID)
	files := []Attachment{{Name: "private.mp4", MimeType: "video/mp4", Base64Data: audioVideo}}
	for _, text := range []string{"read video", "follow up"} {
		if err := s.SendWithOptions(ctx, session.ID, text, config.ReasoningPersistent, "", files, TurnOptions{WebSearch: true}); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, s, session.ID)
		payload, _ := bus.last(events.NameAgentDone)
		if done, ok := payload.(events.Done); !ok || done.Error != "" || !strings.HasSuffix(done.Content, "ok") {
			t.Fatalf("turn: %+v", payload)
		}
		files = nil
	}
	if calls.Load() != 3 || uploads.Load() != 1 || reads.Load() != 1 || deletes.Load() != 1 {
		t.Fatalf("main %d upload %d inspect %d delete %d", calls.Load(), uploads.Load(), reads.Load(), deletes.Load())
	}
	history, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(history)
	for _, sensitive := range []string{audioVideo, "only-in-turn", "opaque", "file-temp", "resp_2", "clock_1", "tr_2", "final_answer"} {
		if strings.Contains(string(b), sensitive) {
			t.Errorf("leaked %s", sensitive)
		}
	}
	if _, err := st.BranchSession(ctx, session.ID, "copy", "copy", history[len(history)-1].Seq); err != nil {
		t.Fatal(err)
	}
	totals, err := st.UsageTotalsAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if totals.PromptTokens != 350 || totals.CompletionTokens != 16 || totals.CachedTokens != 75 || totals.CacheInputTokens != 300 || totals.CacheWriteTokens == nil || *totals.CacheWriteTokens != 105 || totals.CacheWrite30m == nil || *totals.CacheWrite30m != 100 || totals.CacheWrite12h == nil || *totals.CacheWrite12h != 0 || totals.WebSearchRequests == nil || *totals.WebSearchRequests != 3 {
		raw, _ := json.Marshal(totals)
		t.Fatalf("unexpected usage %s", raw)
	}
	rows, err := st.UsageBySession(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].CacheDiagnostic == nil || rows[0].CacheDiagnostic.Reason != "input_changed" || *rows[0].CacheDiagnostic.MissedTokens != 25 || *rows[0].CacheDiagnostic.ReusableTokens != 100 || *rows[0].WebSearchRequests != 3 || rows[1].WebSearchRequests != nil || rows[1].CacheDiagnostic != nil {
		t.Fatalf("rows: %+v", rows)
	}
	payload, _ := bus.last(events.NameAgentUsage)
	if u, ok := payload.(events.Usage); !ok || u.TotalWebSearchRequests == nil || *u.TotalWebSearchRequests != 3 || u.TotalCacheWriteTokens == nil || *u.TotalCacheWriteTokens != 105 {
		t.Fatalf("usage: %+v", payload)
	}
}

func TestResponsesReasoningDeadlineHint(t *testing.T) {
	err := fmt.Errorf("failed: %w", provider.ErrResponsesReasoningDeadline)
	if code := requestErrorCode(err); code != "reasoning_deadline_exceeded" {
		t.Fatalf("wrong deadline code %s", code)
	}
	if hint := errorText(err); !strings.Contains(hint, "24 小时") || strings.Contains(hint, "max_output_tokens") {
		t.Fatalf("wrong deadline hint %s", hint)
	}
}
