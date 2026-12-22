package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/config"
)

func TestCacheUsageBodyKeepsStreamIntact(t *testing.T) {
	const payload = "event: chunk\r\n" +
		`data: {"choices":[{"delta":{"content":"usage"}}],` + "\r\n" +
		`data: "usage":{"prompt_cache_hit_tokens":15,"prompt_tokens_details":{"cached_tokens":0},"cache_write_tokens":4}}` + "\r\n\r\n" +
		`data: {"usage":{"prompt_tokens_details":{"cached_tokens":0},"cache_write_tokens":4}}` + "\n\n" +
		`data: {"usage":{"prompt_cache_hit_tokens":null,"cache_creation_input_tokens":-1}}` + "\n\n" +
		`data: [DONE]`
	c := &cacheUsage{}
	body := &cacheBody{ReadCloser: io.NopCloser(iotest.OneByteReader(strings.NewReader(payload))), protocol: config.ProtocolOpenAIChat, stream: true, usage: c}
	got, err := io.ReadAll(body)
	if err != nil || string(got) != payload {
		t.Fatalf("SSE modified: %q, %v", got, err)
	}
	msg := schema.AssistantMessage("", nil)
	if !c.apply(msg) || c.read == nil || *c.read != 0 || c.write == nil || *c.write != 4 {
		t.Fatalf("cache details: %+v", msg.ResponseMeta)
	}
}

func TestCacheUsageFieldPriorityAndInvalidValues(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		known bool
		read  int64
	}{
		{`{"input_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":12}`, true, 0},
		{`{"prompt_tokens_details":{"cached_tokens":30},"prompt_cache_hit_tokens":45}`, true, 30},
		{`{"prompt_cache_miss_tokens":64}`, false, 0},
		{`{"prompt_cache_hit_tokens":null}`, false, 0},
		{`{"prompt_cache_hit_tokens":-5}`, false, 0},
		{`{"prompt_cache_hit_tokens":0.5}`, false, 0},
		{`{"prompt_cache_hit_tokens":"30"}`, false, 0},
	} {
		var usage responses.ResponseUsage
		if err := json.Unmarshal([]byte(tc.raw), &usage); err != nil {
			t.Fatal(err)
		}
		read, write := responseCache(usage)
		if write != nil || (read != nil) != tc.known || read != nil && *read != tc.read {
			t.Errorf("%s: read=%v write=%v", tc.raw, read, write)
		}
	}
}

func TestCacheUsageIsolatedAcrossRetries(t *testing.T) {
	var requests atomic.Int32
	cm := newRetryStreamModel(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter) {
		if requests.Add(1) == 1 {
			// 只有元数据的空流可重试，不能把第一次的命中和写入传给第二次。
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"choices":[],"usage":{"prompt_tokens":100,"prompt_cache_hit_tokens":40,"cache_write_tokens":10}}`+"\n\ndata: [DONE]\n\n")
			return
		}
		writeRetryTestReply(w, config.ProtocolOpenAIChat)
	})
	var attempts []AttemptUsage
	wrapped := WithRetry(cm, RetryPolicy{Max: 1, Observe: func(int, []*schema.Message, []*schema.ToolInfo) func(AttemptUsage, error) {
		return func(u AttemptUsage, _ error) { attempts = append(attempts, u) }
	}})
	assertRetryTestReply(t, wrapped)
	if len(attempts) != 2 || attempts[0].Cached != 40 || attempts[0].CacheWrite != 10 || attempts[1].CachedReported || attempts[1].WriteReported {
		t.Fatalf("cache usage by attempt: %+v", attempts)
	}
}
