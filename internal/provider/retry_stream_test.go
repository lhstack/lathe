package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

func TestStreamRetriesHTTPFailures(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolAnthropic} {
		for _, status := range []int{400, 401, 403, 404, 408, 409, 418, 422, 429, 500, 502, 503, 504, 524, 529} {
			t.Run(fmt.Sprintf("%s/%d", protocol, status), func(t *testing.T) {
				var requests atomic.Int32
				cm := newRetryStreamModel(t, protocol, func(w http.ResponseWriter) {
					if requests.Add(1) <= 2 {
						w.Header().Set("X-Should-Retry", "true")
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(status)
						fmt.Fprintf(w, `{"type":"error","error":{"type":"test_error","message":"HTTP %d"}}`, status)
						return
					}
					writeRetryTestReply(w, protocol)
				})
				attempts, recovered := 0, 0
				wrapped := WithRetry(cm, RetryPolicy{
					Max: 2, Delay: time.Millisecond,
					OnRetry: func(attempt, max int, err error, delay time.Duration) {
						attempts++
						if attempt != attempts || max != 2 || delay != time.Millisecond || !strings.Contains(err.Error(), strconv.Itoa(status)) {
							t.Errorf("unexpected retry: attempt=%d max=%d delay=%s err=%v", attempt, max, delay, err)
						}
					},
					OnRecovered: func() { recovered++ },
				})
				assertRetryTestReply(t, wrapped)
				if requests.Load() != 3 || attempts != 2 || recovered != 1 {
					t.Fatalf("requests=%d attempts=%d recovered=%d, want 3, 2, 1", requests.Load(), attempts, recovered)
				}
			})
		}
	}
}

func TestStreamDoesNotRetryHTTPWhenDisabled(t *testing.T) {
	var requests atomic.Int32
	cm := newRetryStreamModel(t, config.ProtocolAnthropic, func(w http.ResponseWriter) {
		if requests.Add(1) > 1 {
			writeRetryTestReply(w, config.ProtocolAnthropic)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(524)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"test_error","message":"HTTP 524"}}`)
	})
	reader, err := WithRetry(cm, RetryPolicy{}).Stream(t.Context(), retryStreamInput())
	if reader != nil {
		reader.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "524") || requests.Load() != 1 {
		t.Fatalf("err=%v requests=%d, want 524 returned after one request", err, requests.Load())
	}
}

func TestStreamRetriesBeforeOutput(t *testing.T) {
	for _, first := range []struct {
		name     string
		protocol string
		sse      string
		want     string
	}{
		{name: "Anthropic SSE error", protocol: config.ProtocolAnthropic, sse: anthropicPrelude + anthropicStreamError, want: "HTTP 524"},
		{name: "OpenAI SSE error", protocol: config.ProtocolOpenAIChat, sse: `data: {"error":{"message":"HTTP 524"}}` + "\n\n", want: "HTTP 524"},
		{name: "metadata without output", protocol: config.ProtocolAnthropic, sse: anthropicPrelude, want: errEmptyModelStream.Error()},
	} {
		t.Run(first.name, func(t *testing.T) {
			var requests atomic.Int32
			cm := newRetryStreamModel(t, first.protocol, func(w http.ResponseWriter) {
				if requests.Add(1) == 1 {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, first.sse)
					return
				}
				writeRetryTestReply(w, first.protocol)
			})
			var retryErr error
			wrapped := WithRetry(cm, RetryPolicy{
				Max: 1, OnRetry: func(_, _ int, err error, _ time.Duration) { retryErr = err },
			})
			assertRetryTestReply(t, wrapped)
			if requests.Load() != 2 || retryErr == nil || !strings.Contains(retryErr.Error(), first.want) {
				t.Fatalf("requests=%d retryErr=%v, want 2 and %s", requests.Load(), retryErr, first.want)
			}
		})
	}
}

func TestStreamCancellationBeforeOutputDoesNotRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var requests atomic.Int32
	opened := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		if requests.Add(1) == 1 {
			close(opened)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	cm, err := NewChatModel(ctx, Credentials{
		ProviderName: "test", BaseURL: server.URL + "/v1", APIKey: "test-key", ModelName: config.DefaultModelName,
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		select {
		case <-opened:
			cancel()
		case <-ctx.Done():
		}
	}()
	reader, err := WithRetry(cm, RetryPolicy{Max: 2}).Stream(ctx, retryStreamInput())
	if reader != nil {
		reader.Close()
	}
	if !errors.Is(err, context.Canceled) || requests.Load() != 1 {
		t.Fatalf("err=%v requests=%d, want cancellation after one request", err, requests.Load())
	}
}

func TestStreamReplacesInterruptedText(t *testing.T) {
	for _, delta := range []string{`{"role":"assistant","content":"partial"}`, `{"role":"assistant","reasoning_content":"partial"}`} {
		t.Run(delta, func(t *testing.T) {
			var requests atomic.Int32
			cm := newRetryStreamModel(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter) {
				switch requests.Add(1) {
				case 1:
					http.Error(w, "gateway error", http.StatusBadGateway)
				case 2:
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, openAIStreamDelta(delta)+"data: invalid-json\n\n")
				default:
					writeRetryTestReply(w, config.ProtocolOpenAIChat)
				}
			})
			var retries, recovered int
			wrapped := WithRetry(cm, RetryPolicy{Max: 2, OnRetry: func(n, max int, _ error, _ time.Duration) {
				retries++
				if n != retries || max != 2 {
					t.Errorf("retry %d/%d, expected %d/2", n, max, retries)
				}
			}, OnRecovered: func() { recovered++ }})
			assertRetryTestReply(t, wrapped)
			if requests.Load() != 3 || retries != 2 || recovered != 1 {
				t.Fatalf("requests=%d retries=%d recovered=%d", requests.Load(), retries, recovered)
			}
		})
	}
}

func TestStreamDoesNotReplayToolCallsOrDisabledText(t *testing.T) {
	for _, tc := range []struct {
		name, delta string
		max         int
	}{
		{"tool", `{"role":"assistant","tool_calls":[{"index":0,"id":"call_test","type":"function","function":{"name":"read","arguments":"{}"}}]}`, 2},
		{"disabled", `{"role":"assistant","content":"part"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			cm := newRetryStreamModel(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, openAIStreamDelta(tc.delta)+"data: invalid-json\n\n")
			})
			reader, err := WithRetry(cm, RetryPolicy{Max: tc.max}).Stream(t.Context(), retryStreamInput())
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			if chunk, err := reader.Recv(); err != nil || !hasModelStreamOutput(chunk) {
				t.Fatalf("chunk=%+v err=%v", chunk, err)
			}
			if _, err := reader.Recv(); err == nil || errors.Is(err, io.EOF) || requests.Load() != 1 {
				t.Fatalf("requests=%d err=%v", requests.Load(), err)
			}
		})
	}
}

func newRetryStreamModel(t *testing.T, protocol string, respond func(http.ResponseWriter)) model.ToolCallingChatModel {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { respond(w) }))
	t.Cleanup(server.Close)
	creds := Credentials{ProviderName: "test", BaseURL: server.URL, APIKey: "test-key", ModelName: "claude-sonnet-4-5", Protocol: protocol}
	if protocol == config.ProtocolOpenAIChat {
		creds.BaseURL += "/v1"
	}
	cm, err := NewChatModel(t.Context(), creds)
	if err != nil {
		t.Fatal(err)
	}
	return cm
}

func retryStreamInput() []*schema.Message { return []*schema.Message{schema.UserMessage("test")} }

func assertRetryTestReply(t *testing.T, cm model.ToolCallingChatModel) {
	t.Helper()
	reader, err := cm.Stream(t.Context(), retryStreamInput())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var reply strings.Builder
	for {
		chunk, err := reader.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		reply.WriteString(chunk.Content)
	}
	if reply.String() != "ok" {
		t.Fatalf("reply = %q, want ok exactly once", reply.String())
	}
}

func writeRetryTestReply(w http.ResponseWriter, protocol string) {
	w.Header().Set("Content-Type", "text/event-stream")
	if protocol == config.ProtocolAnthropic {
		_, _ = io.WriteString(w, anthropicPrelude+anthropicReply)
		return
	}
	_, _ = io.WriteString(w, openAIStreamDelta(`{"role":"assistant","content":"ok"}`)+"data: [DONE]\n\n")
}

func openAIStreamDelta(delta string) string {
	return `data: {"id":"reply","object":"chat.completion.chunk","model":"test","choices":[{"index":0,"delta":` + delta + `}]}` + "\n\n"
}

const anthropicPrelude = `event: message_start
data: {"type":"message_start","message":{"id":"reply","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":0}}}

`

const anthropicStreamError = `event: error
data: {"type":"error","error":{"type":"api_error","message":"HTTP 524"}}

`

const anthropicReply = `event: content_block_start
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

func TestLongTextReplayPreservesTextAndReasoning(t *testing.T) {
	const count = 2048
	cm := newRetryStreamModel(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < count; i++ {
			io.WriteString(w, openAIStreamDelta(`{"role":"assistant","content":"文","reasoning_content":"想"}`))
		}
		io.WriteString(w, "data: [DONE]\n\n")
	})
	previews := 0
	reader, err := WithRetry(cm, RetryPolicy{Max: 1, OnPreview: func(context.Context, *schema.Message) { previews++ }}).Stream(t.Context(), retryStreamInput())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var text, thought strings.Builder
	chunks := 0
	for {
		msg, err := reader.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		chunks++
		text.WriteString(msg.Content)
		thought.WriteString(msg.ReasoningContent)
	}
	t.Logf("chunks=%d previews=%d", chunks, previews)
	if chunks > count/2 || previews != count || text.String() != strings.Repeat("文", count) || thought.String() != strings.Repeat("想", count) {
		t.Fatalf("chunks=%d previews=%d text=%d thought=%d", chunks, previews, text.Len(), thought.Len())
	}
}
