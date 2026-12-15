package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"lathe/internal/config"
	"lathe/internal/events"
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
					Stream bool `json:"stream"`
				}
				if r.URL.Path != "/v1/messages" || json.NewDecoder(r.Body).Decode(&body) != nil {
					http.Error(w, "unexpected Anthropic request", http.StatusBadRequest)
					return
				}
				if body.Stream {
					streamCalls.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, anthropicChatTestStream)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if int(summaryCalls.Add(1)) <= tc.failures {
					w.WriteHeader(524)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"origin_response_timeout","message":"Cloudflare 524"}}`)
					return
				}
				_, _ = io.WriteString(w, `{"id":"summary","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"测试摘要"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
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
			settings.ContextTokens = 100
			settings.RetryMax = tc.retryMax
			settings.RetryDelayMs = 1
			if err := service.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			for i := range 12 {
				suffix := strconv.Itoa(i)
				appendMessage(t, st, session.ID, "u"+suffix, "user", strings.Repeat("history ", 150))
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
			summary, err := st.LoadSummary(ctx, session.ID)
			if err != nil || (summary.SummarizedUntil > 0) != wantSuccess {
				t.Fatalf("只有摘要成功后才能更新压缩边界：%+v, err=%v", summary, err)
			}
		})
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
