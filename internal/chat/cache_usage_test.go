package chat

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
	"lathe/internal/provider"
)

// 同一客户端连续收到命中、缺字段、显式零三种结果。走真实 SDK、工具绑定、
// 重试缓冲、消息合并和临时 SQLite，不能把适配器的零值当成供应商上报。
func TestCacheUsageAcrossProtocols(t *testing.T) {
	for variant, tc := range []struct {
		protocol, hits, zero string
		write                bool
	}{
		{config.ProtocolOpenAIChat, `,"prompt_tokens_details":{"cached_tokens":40}`, `,"prompt_tokens_details":{"cached_tokens":0}`, false},
		{config.ProtocolOpenAIChat, `,"prompt_cache_hit_tokens":40,"prompt_cache_miss_tokens":60,"cache_creation_input_tokens":10`, `,"prompt_cache_hit_tokens":0`, true},
		{config.ProtocolOpenAIResponses, `,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":10}`, `,"input_tokens_details":{"cached_tokens":0}`, true},
		{config.ProtocolDeepSeekResponses, `,"input_tokens_details":{"cached_tokens":40}`, `,"input_tokens_details":{"cached_tokens":0}`, false},
		{config.ProtocolDeepSeekResponses, `,"prompt_cache_hit_tokens":40,"cache_write_tokens":10`, `,"prompt_cache_hit_tokens":0`, true},
		{config.ProtocolAnthropic, `,"cache_read_input_tokens":40,"cache_creation_input_tokens":10`, `,"cache_read_input_tokens":0,"cache_creation_input_tokens":0`, true},
		{config.ProtocolGemini, `,"cachedContentTokenCount":40`, `,"cachedContentTokenCount":0`, false},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/variant-%d/stream=%v", tc.protocol, variant, stream), func(t *testing.T) {
				ctx := t.Context()
				s, db, _, mid := newTestService(t)
				t.Cleanup(s.Close)
				id := newSession(t, db, mid).ID
				responses := make(chan string, 3)
				responses <- tc.hits
				responses <- ""
				responses <- tc.zero
				close(responses)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					fields, ok := <-responses
					if !ok {
						t.Error("unexpected retry")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					writeCacheReply(w, tc.protocol, fields, stream)
				}))
				defer server.Close()
				cm, err := provider.NewChatModel(ctx, provider.Credentials{BaseURL: server.URL, APIKey: "test", ModelName: "gateway", Protocol: tc.protocol})
				if err != nil {
					t.Fatal(err)
				}
				var stats provider.AttemptUsage
				cm = provider.WithRetry(cm, provider.RetryPolicy{Max: 1, Observe: func(int, []*schema.Message, []*schema.ToolInfo) func(provider.AttemptUsage, error) {
					return func(u provider.AttemptUsage, _ error) { stats = u }
				}})
				cm, err = cm.WithTools([]*schema.ToolInfo{{Name: "read", Desc: "Read"}})
				if err != nil {
					t.Fatal(err)
				}
				usage := &turnUsage{}
				for i, known := range []int64{100, 100, 200} {
					input := []*schema.Message{schema.UserMessage("test")}
					turn := &assistantTurn{}
					if stream {
						r, err := cm.Stream(ctx, input)
						if err != nil {
							t.Fatal(err)
						}
						defer r.Close()
						for {
							msg, err := r.Recv()
							if err == io.EOF {
								break
							}
							if err != nil {
								t.Fatal(err)
							}
							turn.add(msg)
						}
					} else {
						msg, err := cm.Generate(ctx, input)
						if err != nil {
							t.Fatal(err)
						}
						turn.add(msg)
					}
					row, err := s.flushAssistant(ctx, id, turn, usage, false)
					if err != nil || row.Content != "ok" || row.PromptTokens != 100 || row.CompletionTokens != 5 {
						t.Fatalf("%d: input=%d output=%d content=%q err=%v", i, row.PromptTokens, row.CompletionTokens, row.Content, err)
					}
					if stats.Prompt != 100 || stats.Cached != []int{40, 0, 0}[i] || int64(stats.Cached) != row.CachedTokens || stats.CachedReported != (i != 1) {
						t.Errorf("%d: observer=%+v stored=%d", i, stats, row.CachedTokens)
					}
					if tc.write && i == 0 && (row.CacheWriteTokens == nil || *row.CacheWriteTokens != 10) || i == 1 && row.CacheWriteTokens != nil {
						t.Errorf("%d: write=%v, observer=%+v", i, row.CacheWriteTokens, stats)
					}
					if tc.protocol == config.ProtocolAnthropic && i == 2 && (row.CacheWriteTokens == nil || *row.CacheWriteTokens != 0 || !stats.WriteReported) {
						t.Error("lost explicit zero cache write")
					}
					u, err := db.UsageTotals(ctx, id)
					if err != nil || u.CacheInputTokens != known || u.CachedTokens != 40 || u.PromptTokens != int64(i+1)*100 {
						t.Errorf("%d: hits=%d/%d input=%d want 40/%d, %v", i, u.CachedTokens, u.CacheInputTokens, u.PromptTokens, known, err)
					}
				}
				all, err := db.UsageTotalsAll(ctx)
				if err != nil || all.CachedTokens != 40 || all.CacheInputTokens != 200 || all.PromptTokens != 300 || tc.write && (all.CacheWriteTokens == nil || *all.CacheWriteTokens != 10) {
					t.Errorf("all=%+v %v", all, err)
				}
				rows, err := db.UsageBySession(ctx, 50)
				if err != nil || len(rows) != 1 || rows[0].CachedTokens != 40 || rows[0].CacheInputTokens != 200 {
					t.Errorf("by session=%+v %v", rows, err)
				}
			})
		}
	}
}

func writeCacheReply(w http.ResponseWriter, protocol, fields string, stream bool) {
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	data := func(payload string) {
		if stream {
			fmt.Fprintf(w, "data: %s\r\n\r\n", payload)
		} else {
			io.WriteString(w, payload)
		}
	}
	switch protocol {
	case config.ProtocolOpenAIChat:
		u := `{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105` + fields + `}`
		if stream {
			data(`{"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
			data(`{"choices":[],"usage":` + u + `}`)
			data(`[DONE]`)
		} else {
			data(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":` + u + `}`)
		}
	case config.ProtocolAnthropic:
		input := 100
		if strings.Contains(fields, `"cache_read_input_tokens":40`) {
			input = 50
		}
		u := fmt.Sprintf(`{"input_tokens":%d,"output_tokens":5%s}`, input, fields)
		if stream {
			io.WriteString(w, "event: message_start\r\n")
			data(`{"type":"message_start","message":{"type":"message","role":"assistant","content":[],"usage":` + u + `}}`)
			io.WriteString(w, "event: content_block_start\r\n")
			data(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"ok"}}`)
			io.WriteString(w, "event: content_block_stop\r\n")
			data(`{"type":"content_block_stop","index":0}`)
			io.WriteString(w, "event: message_delta\r\n")
			data(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`)
			io.WriteString(w, "event: message_stop\r\n")
			data(`{"type":"message_stop"}`)
		} else {
			data(`{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":` + u + `}`)
		}
	case config.ProtocolGemini:
		data(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":5,"totalTokenCount":105` + fields + `}}`)
	default:
		payload := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":100,"output_tokens":5,"total_tokens":105` + fields + `}}`
		if stream {
			payload = `{"type":"response.completed","response":` + payload + `}`
		}
		data(payload)
	}
}

func TestCacheUsageMatchesChatLog(t *testing.T) {
	for _, tc := range []struct{ protocol, fields string }{
		{config.ProtocolOpenAIChat, `,"prompt_cache_hit_tokens":40`},
		{config.ProtocolOpenAIResponses, `,"input_tokens_details":{"cached_tokens":40}`},
		{config.ProtocolDeepSeekResponses, `,"input_tokens_details":{"cached_tokens":40}`},
		{config.ProtocolAnthropic, `,"cache_read_input_tokens":40,"cache_creation_input_tokens":10`},
		{config.ProtocolGemini, `,"cachedContentTokenCount":40`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			s, id, _ := contextGateway(t, tc.protocol, 100000, func(w http.ResponseWriter, r *http.Request) {
				writeCacheReply(w, tc.protocol, tc.fields, true)
			})
			if err := s.Send(t.Context(), id, "PRIVATE-input", "", nil); err != nil {
				t.Fatal(err)
			}
			checkContextDone(t, s, id)
			all, err := s.UsageTotalsAll(t.Context())
			if err != nil || all.PromptTokens != 100 || all.CacheInputTokens != 100 || all.CachedTokens != 40 {
				t.Fatalf("usage=%+v err=%v", all, err)
			}
			for _, entry := range readContextLog(t, s) {
				if entry.Phase != "result" || entry.Purpose != "chat" {
					continue
				}
				u := entry.Usage
				if u == nil || !u.CachedReported || u.CachedTokens != 40 || u.PromptTokens != 100 || u.CacheWriteReported != (tc.protocol == config.ProtocolAnthropic) {
					t.Fatalf("wrong cache diagnostic: %+v", u)
				}
				return
			}
			t.Fatal("missing usage log")
		})
	}
}
