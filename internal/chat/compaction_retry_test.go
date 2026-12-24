package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/reqlog"
	"lathe/internal/store"
)

func TestCompactionUsesGlobalRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		automatic bool
		retryMax  int
		failures  int
	}{
		{name: "manual beyond 20", retryMax: 21, failures: 21},
		{name: "automatic", automatic: true, retryMax: 2, failures: 1},
		{name: "disabled", retryMax: 0, failures: 1},
		{name: "exhausted", retryMax: 1, failures: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			service, st, _, modelID := newTestService(t)
			bus := newEventBus()
			service.emitter = bus
			var summaryCalls, streamCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Stream bool              `json:"stream"`
					Tools  []json.RawMessage `json:"tools"`
				}
				if r.URL.Path != "/v1/messages" || json.NewDecoder(r.Body).Decode(&body) != nil {
					http.Error(w, "unexpected Anthropic request", http.StatusBadRequest)
					return
				}
				if !body.Stream {
					t.Error("摘要平台只支持流式请求")
					http.Error(w, "stream required", http.StatusBadRequest)
					return
				}
				if len(body.Tools) > 0 {
					streamCalls.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, anthropicChatTestStream)
					return
				}
				if int(summaryCalls.Add(1)) <= tc.failures {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(524)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"origin_response_timeout","message":"Cloudflare 524"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, strings.Replace(anthropicChatTestStream, `"text":"ok"`, `"text":"测试摘要"`, 1))
			}))
			t.Cleanup(server.Close)

			if err := st.UpdateProvider(ctx, store.Provider{
				ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolAnthropic,
			}); err != nil {
				t.Fatal(err)
			}
			settings, err := service.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir = t.TempDir()
			settings.ContextTokens = 64000
			settings.RetryMax = tc.retryMax
			settings.RetryDelayMs = 1
			if err := service.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			for i := range 12 {
				suffix := strconv.Itoa(i)
				appendMessage(t, st, session.ID, "u"+suffix, "user", strings.Repeat("history ", 2600))
				appendMessage(t, st, session.ID, "a"+suffix, "assistant", "回答")
			}

			wantSuccess := tc.failures <= tc.retryMax
			if tc.automatic {
				if err := service.Send(ctx, session.ID, "继续", "", nil); err != nil {
					t.Fatal(err)
				}
				waitIdleSession(t, service, session.ID)
				payload, _ := bus.last(events.NameAgentDone)
				done, ok := payload.(events.Done)
				if !ok || done.Error != "" || done.Content != "ok" || streamCalls.Load() != 1 {
					t.Fatalf("自动压缩后应继续对话且只请求一次流：done=%+v, streamCalls=%d, events=%v", payload, streamCalls.Load(), bus.names())
				}
			} else if _, err := service.Compact(ctx, session.ID); wantSuccess {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "524") {
				t.Fatalf("摘要失败应返回最后一次 524：%v", err)
			}

			wantRetries := min(tc.failures, tc.retryMax)
			if got := int(summaryCalls.Load()); got != 1+wantRetries {
				t.Fatalf("摘要请求次数 = %d, want %d", got, 1+wantRetries)
			}
			if wantRetries > 0 {
				payload, _ := bus.last(events.NameAgentRetry)
				retry, ok := payload.(events.Retry)
				if !ok || retry.SessionID != session.ID || retry.Attempt != wantRetries || retry.MaxAttempts != tc.retryMax || retry.DelayMs != 1 || !strings.Contains(retry.Error, "524") {
					t.Fatalf("重试事件未反映全局设置或原始错误：%+v", payload)
				}
			} else if _, ok := bus.find(events.NameAgentRetry); ok {
				t.Fatal("重试关闭后不应发重试事件")
			}
			if _, ok := bus.find(events.NameAgentRetryOK); ok != wantSuccess {
				t.Fatalf("摘要恢复事件 = %v, want %v", ok, wantSuccess)
			}
			wantRecords := wantRetries
			if wantSuccess {
				wantRecords = 0
			}
			if got := len(service.SessionRetries(session.ID)); got != wantRecords {
				t.Fatalf("retry snapshot after compaction: %d, want %d", got, wantRecords)
			}
			if tc.automatic && wantSuccess {
				state, err := st.GetSession(ctx, session.ID)
				if err != nil || state.ContextUsed != 2 {
					t.Fatalf("post-compaction usage reset: %d, %v", state.ContextUsed, err)
				}
			}
			summary, err := st.LoadSummary(ctx, session.ID)
			if err != nil || (summary.SummarizedUntil > 0) != wantSuccess || (summary.Summary != "") != wantSuccess {
				t.Fatalf("只有摘要成功后才能更新压缩边界和正文：%+v, err=%v", summary, err)
			}
		})
	}
}

func TestResponsesCompactionFailureKeepsSummary(t *testing.T) {
	for _, mode := range []string{"stop-during-wait", "exhausted", "exhausted-sync"} {
		t.Run(mode, func(t *testing.T) {
			testResponsesCompactionFailure(t, mode == "stop-during-wait", mode == "exhausted-sync")
		})
	}
}

func testResponsesCompactionFailure(t *testing.T, stop, synchronous bool) {
	t.Helper()
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	id := newSession(t, db, modelID).ID
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := calls.Add(1)
		var body struct {
			Stream bool            `json:"stream"`
			Input  json.RawMessage `json:"input"`
		}
		if r.URL.Path != "/responses" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Stream == synchronous {
			t.Error("unexpected Responses request")
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		targets := [...]string{"8192 个字符", "4096 个字符"}
		if input := string(body.Input); strings.Count(input, "精简交接文档") != 1 || attempt > int32(len(targets)) || !strings.Contains(input, targets[attempt-1]) {
			t.Errorf("wrong summary instruction or target on attempt %d", attempt)
		}
		if synchronous {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"残缺摘要"}]}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","delta":"思考"}

data: {"type":"response.reasoning_text.delta","output_index":0,"delta":"重复的推理"}

data: {"type":"response.output_text.delta","delta":"残缺"}

data: {"type":"response.output_text.delta","delta":"摘要"}

data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}

`)
	}))
	defer server.Close()
	defer s.Stop(id)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIResponses}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionCompactionSync(ctx, id, synchronous); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.RetryMax, settings.RetryDelayMs = t.TempDir(), 1, 1
	if stop {
		settings.RetryDelayMs = 5000
	}
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, db, id, "u0", "user", "旧问题")
	appendMessage(t, db, id, "a0", "assistant", "旧回答")
	if until, err := db.MarkSummarized(ctx, id, "旧摘要"); err != nil || until != 2 {
		t.Fatalf("initial boundary=%d err=%v", until, err)
	}
	appendMessage(t, db, id, "u", "user", "历史问题")
	appendMessage(t, db, id, "a", "assistant", "历史回答")

	if !stop {
		_, err := s.Compact(ctx, id)
		if err == nil || !strings.Contains(err.Error(), "max_output_tokens") || !strings.Contains(err.Error(), "推理") {
			t.Fatalf("expected output limit hint, got %v", err)
		}
		if calls.Load() != 2 || len(s.SessionRetries(id)) != 1 {
			t.Fatalf("calls=%d retries=%+v", calls.Load(), s.SessionRetries(id))
		}
	} else {
		result := make(chan error, 1)
		go func() {
			_, err := s.Compact(ctx, id)
			result <- err
		}()
		deadline := time.Now().Add(3 * time.Second)
		for {
			if calls.Load() == 1 && len(s.SessionRetries(id)) == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("摘要没有进入等待重试：calls=%d retries=%+v", calls.Load(), s.SessionRetries(id))
			}
			time.Sleep(time.Millisecond)
		}
		if p := s.SessionCompaction(id); p == nil || !p.WaitingRetry || p.Attempt != 1 || p.ReasoningRunes != 2 || p.Runes != 4 {
			t.Errorf("waiting must retain all preview counts: %+v", p)
		}
		s.Stop(id)
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("停止压缩返回 %v，想要 context.Canceled", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("停止后压缩没有结束")
		}
		if calls.Load() != 1 || len(s.SessionRetries(id)) != 0 {
			t.Fatalf("停止后请求数=%d 重试记录=%+v", calls.Load(), s.SessionRetries(id))
		}
	}
	if busy, progress := s.RunProgress(id); busy || progress != nil {
		t.Fatalf("stale progress: busy=%v progress=%+v", busy, progress)
	}
	summary, err := db.LoadSummary(ctx, id)
	if err != nil || summary.SummarizedUntil != 2 || summary.Summary != "旧摘要" {
		t.Fatalf("压缩失败后旧摘要或边界被改动：%+v, %v", summary, err)
	}
}

const anthropicChatTestStream = `event: message_start
data: {"type":"message_start","message":{"id":"reply","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`

// Responses 可以在只返回推理、或返回了一半正文后报告超限。只看重试事件
// 无法证明后续请求真的到达了网关，也无法证明流结束前就有可见的进度。
func TestResponsesCompactionRetryProgress(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	deviceID := testDeviceID(t, s)
	id := newSession(t, db, modelID).ID
	bus := newEventBus()
	s.emitter = bus
	var calls atomic.Int32
	finish := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream   bool              `json:"stream"`
			Input    json.RawMessage   `json:"input"`
			Tools    []json.RawMessage `json:"tools"`
			CacheKey string            `json:"prompt_cache_key"`
		}
		if r.URL.Path != "/responses" || json.NewDecoder(r.Body).Decode(&body) != nil || !body.Stream {
			t.Error("unexpected request")
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if len(body.Tools) > 0 {
			if body.CacheKey != promptCacheKey(deviceID, id, "chat") {
				t.Errorf("unexpected chat cache key: %q", body.CacheKey)
			}
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
			return
		}
		attempt := int(calls.Add(1))
		if body.CacheKey != promptCacheKey(deviceID, id, "summary") {
			t.Errorf("summary attempt %d: unexpected cache key %q", attempt, body.CacheKey)
		}
		if !strings.Contains(string(body.Input), "secret-history") || strings.Contains(string(body.Input), "pending question") {
			t.Error("wrong summary input")
		}
		targets := [...]string{"8192 个字符", "4096 个字符", "2048 个字符"}
		if attempt > len(targets) || !strings.Contains(string(body.Input), targets[attempt-1]) {
			t.Errorf("attempt %d did not shorten the summary target", attempt)
		}
		if strings.Count(string(body.Input), "精简交接文档") != 1 || strings.Contains(string(body.Input), "未完成的摘要") {
			t.Errorf("attempt %d must use a single handoff instruction without partial output", attempt)
		}
		p := s.SessionCompaction(id)
		if p == nil || p.Attempt != attempt || p.WaitingRetry || p.Runes != 0 || p.ReasoningRunes != 0 || p.AttemptStartedAt < p.StartedAt {
			t.Errorf("attempt %d did not start fresh: %+v", attempt, p)
		}
		// 网关可能只发推理正文，也可能为同一项同时发推理正文和推理摘要。
		io.WriteString(w, `data: {"type":"response.reasoning_text.delta","output_index":0,"delta":"推理"}`+"\n\n")
		if attempt == 3 {
			io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"推理中"}`+"\n\n")
		}
		io.WriteString(w, `data: {"type":"response.reasoning_text.delta","output_index":0,"delta":"中"}`+"\n\n")
		if attempt < 3 {
			if attempt == 2 {
				io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"未完成的摘要"}`+"\n\n")
			}
			io.WriteString(w, `data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`+"\n\n")
			return
		}
		io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"新摘要"}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed"}}`+"\n\n")
	}))
	defer server.Close()
	defer s.Stop(id)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIResponses}); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.WorkDir, cfg.ContextTokens, cfg.RetryMax, cfg.RetryDelayMs = t.TempDir(), 64000, 2, 1
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, db, id, "u", "user", "secret-history")
	if _, err := db.AppendMessage(ctx, store.Message{ID: "a", SessionID: id, Role: "assistant", Content: "answer", PromptTokens: 62000}); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, id, "pending question", "", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		p := s.SessionCompaction(id)
		if p != nil && p.Attempt == 3 && p.ReasoningRunes == 3 && p.Runes == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no live progress: %+v, calls=%d, events=%v", p, calls.Load(), bus.names())
		}
		time.Sleep(time.Millisecond)
	}
	retries := s.SessionRetries(id)
	if len(retries) != 2 || !strings.Contains(retries[1].Error, "max_output_tokens") || !strings.Contains(retries[1].Error, "推理") {
		t.Fatalf("unexpected retries: %+v", retries)
	}
	close(finish)
	waitIdleSession(t, s, id)
	done, _ := bus.last(events.NameAgentDone)
	if calls.Load() != 3 || done == nil || done.(events.Done).Content != "ok" || len(s.SessionRetries(id)) != 0 || s.SessionCompaction(id) != nil {
		t.Fatalf("calls=%d done=%+v", calls.Load(), done)
	}
	summary, err := db.LoadSummary(ctx, id)
	if err != nil || summary.SummarizedUntil != 2 || !strings.Contains(summary.Summary, "新摘要") || strings.Contains(summary.Summary, "未完成") || strings.Contains(summary.Summary, "推理中") {
		t.Fatalf("invalid summary: %+v, %v", summary, err)
	}
	var waits []events.Compacting
	bus.mu.Lock()
	for _, event := range bus.events {
		if p, ok := event.payload.(events.Compacting); ok && p.WaitingRetry {
			waits = append(waits, p)
		}
	}
	bus.mu.Unlock()
	if len(waits) != 2 || waits[0].Attempt != 1 || waits[0].Runes != 0 || waits[0].ReasoningRunes != 3 ||
		waits[1].Attempt != 2 || waits[1].Runes != len([]rune("未完成的摘要")) || waits[1].ReasoningRunes != 3 {
		t.Fatalf("each wait must keep its own text and reasoning counts: %+v", waits)
	}
	var requests, retriesLogged int
	for _, entry := range requestLogEntries(t, s) {
		if entry.Kind != reqlog.KindSummarize {
			continue
		}
		switch entry.Phase {
		case "request":
			requests++
			if entry.Attempt != requests {
				t.Errorf("request: %+v", entry)
			}
		case "retry":
			retriesLogged++
			if entry.Attempt != retriesLogged || entry.Err != "max_output_tokens" {
				t.Errorf("retry: %+v", entry)
			}
		}
	}
	if requests != 3 || retriesLogged != 2 {
		t.Fatalf("requests=%d retries=%d", requests, retriesLogged)
	}
}
