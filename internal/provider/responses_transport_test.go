package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/coder/websocket"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

func socketTestModel(t *testing.T, serve func(context.Context, *websocket.Conn, []byte)) *responsesModel {
	return newResponsesModel(socketTestCredentials(t, serve))
}

func socketTestCredentials(t *testing.T, serve func(context.Context, *websocket.Conn, []byte)) Credentials {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("incorrect handshake")
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		if gjson.GetBytes(data, "type").String() != "response.create" || gjson.GetBytes(data, "stream").Exists() || gjson.GetBytes(data, "store").Raw != "false" || gjson.GetBytes(data, "previous_response_id").Exists() {
			t.Errorf("unexpected envelope %s", data)
		}
		serve(ctx, conn, data)
	}))
	t.Cleanup(server.Close)
	return Credentials{Protocol: config.ProtocolOpenAIResponses, APIKey: "test", ModelName: "model", BaseURL: server.URL + "/v1", Responses: config.ResponsesOptions{Transport: config.TransportWS}}
}

func TestResponsesSocketStreamAndGenerate(t *testing.T) {
	for _, mode := range []string{config.InstructionNative, config.InstructionCompat} {
		t.Run(mode, func(t *testing.T) { checkResponsesSocketInstructions(t, mode) })
	}
}

func checkResponsesSocketInstructions(t *testing.T, mode string) {
	var calls atomic.Int32
	creds := socketTestCredentials(t, func(ctx context.Context, conn *websocket.Conn, data []byte) {
		calls.Add(1)
		body := gjson.ParseBytes(data)
		if mode == config.InstructionCompat {
			if body.Get("instructions").Exists() || body.Get("input.#").Int() != 2 ||
				body.Get("input.0.role").String() != "user" || body.Get("input.0.content").String() != InstructionPrefix+"仅回复问候" ||
				body.Get("input.1.role").String() != "user" || body.Get("input.1.content").String() != "hello" {
				t.Error("socket compatibility mode must use two user messages and omit instructions")
			}
		} else if body.Get("instructions").String() != "仅回复问候" || body.Get("input.#").Int() != 1 || body.Get("input.0.content").String() != "hello" {
			t.Error("socket native mode lost system instructions or duplicated them in input")
		}
		for _, event := range []string{
			`{"type":"response.output_text.delta","delta":"hello"}`,
			`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		} {
			if err := conn.Write(ctx, websocket.MessageText, []byte(event)); err != nil {
				t.Error(err)
				return
			}
		}
		_, _, _ = conn.Read(ctx)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	creds.Responses.InstructionMode = mode
	m, err := NewChatModel(ctx, creds)
	if err != nil {
		t.Fatal(err)
	}
	input := []*schema.Message{schema.SystemMessage("仅回复问候"), schema.UserMessage("hello")}
	msg, err := m.Generate(ctx, input)
	if err != nil || msg.Content != "hello" || msg.ResponseMeta.Usage.TotalTokens != 15 {
		t.Fatalf("sync: %+v %v", msg, err)
	}
	stream, err := m.Stream(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	first, err := stream.Recv()
	if err != nil || first.Content != "hello" {
		t.Fatalf("first: %+v %v", first, err)
	}
	last, err := stream.Recv()
	if err != nil || last.Content != "" || last.ResponseMeta.Usage.TotalTokens != 15 {
		t.Fatalf("last: %+v %v", last, err)
	}
	if _, err := stream.Recv(); err != io.EOF || calls.Load() != 2 {
		t.Fatalf("end: %v calls=%d", err, calls.Load())
	}
}

func TestResponsesSocketCancel(t *testing.T) {
	started, closed := make(chan struct{}), make(chan struct{})
	m := socketTestModel(t, func(ctx context.Context, conn *websocket.Conn, data []byte) {
		close(started)
		_, _, err := conn.Read(ctx)
		if err == nil || ctx.Err() != nil {
			t.Errorf("expected client close: %v", err)
		}
		close(closed)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	stream, err := m.Stream(ctx, retryStreamInput())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("not started")
	}
	cancel()
	if _, err := stream.Recv(); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("socket leaked")
	}
}

func TestResponsesSocketErrors(t *testing.T) {
	for _, event := range []string{`{"type":"error","status":429,"error":{"message":"sensitive"}}`, `{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`, ""} {
		m := socketTestModel(t, func(ctx context.Context, conn *websocket.Conn, data []byte) {
			if event != "" {
				_ = conn.Write(ctx, websocket.MessageText, []byte(event))
				_, _, _ = conn.Read(ctx)
			}
		})
		_, err := m.Generate(t.Context(), retryStreamInput())
		if err == nil || strings.Contains(err.Error(), "sensitive") || (event == "" && !errors.Is(err, io.ErrUnexpectedEOF)) || (strings.Contains(event, "incomplete") && !errors.Is(err, ErrResponsesOutputLimit)) {
			t.Fatalf("event %s: %v", event, err)
		}
		if event == "" {
			var detail *ResponsesEventError
			if !errors.As(err, &detail) || detail.Event != "websocket.read" || detail.Message == "" {
				t.Fatalf("lost WebSocket read error: %v", err)
			}
		}
	}
}

func TestResponsesSocketRetryAndMetadata(t *testing.T) {
	var calls atomic.Int32
	m := socketTestModel(t, func(ctx context.Context, conn *websocket.Conn, data []byte) {
		if calls.Add(1) == 1 {
			// 已收到局部参数，不是一次完整工具调用；不应移交给本地执行。
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","name":"glob","call_id":"partial"}}`))
			return
		}
		for _, ev := range []string{
			`{"type":"response.output_text.annotation.added","annotation":{"type":"url_citation","title":"Result","url":"https://example.test/article"}}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"good","name":"glob","arguments":"{}"}}`,
			`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":25}},"tool_usage":{"web_search":{"num_requests":2}}}}`,
		} {
			if err := conn.Write(ctx, websocket.MessageText, []byte(ev)); err != nil {
				t.Error(err)
				return
			}
		}
		_, _, _ = conn.Read(ctx)
	})
	m.webSearch = true
	var last events.SearchRecord
	ctx := WithSearchObserver(t.Context(), func(r events.SearchRecord) { last = r })
	stream, err := WithRetry(m, RetryPolicy{Max: 1}).Stream(ctx, retryStreamInput())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	msg, err := stream.Recv()
	if err != nil || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "good" || calls.Load() != 2 {
		t.Fatalf("calls %d: %+v %v", calls.Load(), msg, err)
	}
	if _, err = stream.Recv(); err != io.EOF {
		t.Fatal("extra output")
	}
	if last.Status != "ok" || len(last.Citations) != 1 || last.Citations[0].Title != "Result" {
		t.Fatalf("annotation %+v", last)
	}
	row := WithResponseUsage(store.Message{}, msg)
	if row.WebSearchRequests == nil || *row.WebSearchRequests != 2 || row.CacheWriteTokens == nil || *row.CacheWriteTokens != 25 {
		t.Fatalf("missing socket usage %+v", row)
	}
}
