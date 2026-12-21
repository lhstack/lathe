package provider

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/config"
)

func TestGeminiModelsPagination(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gateway/v1beta/models" || r.Header.Get("x-goog-api-key") != "key" || r.URL.Query().Has("key") {
			t.Errorf("unexpected probe %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("pageToken") {
		case "":
			io.WriteString(w, `{"models":[{"name":"models/b","supportedGenerationMethods":["generateContent"]},{"name":"models/embed","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"more"}`)
		case "more":
			io.WriteString(w, `{"models":[{"name":"models/a","supportedGenerationMethods":["generateContent"]}]}`)
		default:
			t.Error("unexpected page token")
		}
	}))
	defer server.Close()
	ids, err := ProbeModels(t.Context(), config.ProtocolGemini, server.URL+"/gateway/v1beta/", "key")
	if err != nil || !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("models = %v err = %v", ids, err)
	}
}

func TestResponsesProbe(t *testing.T) {
	rec, server := newProbeServer(t, `{"data":[{"id":"gpt-5"}]}`)
	ids, err := ProbeModels(t.Context(), config.ProtocolOpenAIResponses, server.URL+"/v1/", "key")
	if err != nil || !slices.Equal(ids, []string{"gpt-5"}) || rec.path != "/v1/models" || rec.headers.Get("Authorization") != "Bearer key" {
		t.Fatalf("models=%v rec=%+v err=%v", ids, rec, err)
	}
}

func TestNewProtocolGenerate(t *testing.T) {
	for _, tc := range []struct {
		protocol, name, level, path string
		want, omit                  []string
	}{
		{config.ProtocolGemini, "gemini-2.5-pro", "low", "/v1beta/models/gemini-2.5-pro:generateContent", []string{`"thinkingBudget":1024`, `"maxOutputTokens":4096`, `"includeThoughts":true`}, []string{"thinkingLevel"}},
		{config.ProtocolGemini, "models/gemini-3-flash", "high", "/v1beta/models/gemini-3-flash:generateContent", []string{`"thinkingLevel":"HIGH"`}, []string{"thinkingBudget"}},
		{config.ProtocolGemini, "gemini-2.5-pro", "max", "/v1beta/models/gemini-2.5-pro:generateContent", []string{`"thinkingBudget":32768`}, nil},
		{config.ProtocolGemini, "gemini-2.5-flash", "xhigh", "/v1beta/models/gemini-2.5-flash:generateContent", []string{`"thinkingBudget":16384`}, nil},
		{config.ProtocolGemini, "gateway", "xhigh", "/v1beta/models/gateway:generateContent", []string{`"thinkingLevel":"XHIGH"`}, nil},
		{config.ProtocolGemini, "gateway", "max", "/v1beta/models/gateway:generateContent", []string{`"thinkingLevel":"MAX"`}, nil},
		{config.ProtocolOpenAIResponses, "gateway", "max", "/responses", []string{`"effort":"max"`}, nil},

		{config.ProtocolOpenAIResponses, "gpt-5", "high", "/responses", []string{`"effort":"high"`, `"summary":"auto"`, `"store":false`, `"max_output_tokens":4096`, `"input":[`}, []string{"reasoning_effort", "previous_response_id", "max_completion_tokens"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					t.Errorf("path = %s", r.URL.Path)
				}
				var request map[string]any
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
				}
				raw, _ := json.Marshal(request)
				for _, s := range tc.want {
					if !strings.Contains(string(raw), s) {
						t.Errorf("missing %s in %s", s, raw)
					}
				}
				for _, s := range tc.omit {
					if strings.Contains(string(raw), s) {
						t.Errorf("unexpected %s in %s", s, raw)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.protocol == config.ProtocolGemini {
					io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"why","thought":true},{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":2,"totalTokenCount":9}}`)
				} else {
					io.WriteString(w, `{"status":"completed","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"why"}]},{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}`)
				}
			}))
			defer server.Close()
			cm, err := NewChatModel(t.Context(), Credentials{Protocol: tc.protocol, APIKey: "key", BaseURL: server.URL, ModelName: tc.name, Reasoning: tc.level, MaxOutputTokens: 4096, NonStreaming: true})
			if err != nil {
				t.Fatal(err)
			}
			msg, err := cm.Generate(t.Context(), []*schema.Message{schema.SystemMessage("system"), schema.UserMessage("test")})
			if err != nil || msg.Content != "ok" || msg.ReasoningContent != "why" || msg.ResponseMeta.Usage.PromptTokens != 7 {
				t.Fatalf("reply=%+v err=%v", msg, err)
			}
		})
	}
}

func TestResponsesToolImagesAndOptions(t *testing.T) {
	m := newResponsesModel(Credentials{ModelName: "test"})
	img := "YWJj"
	msg := schema.ToolMessage("", "call_1")
	msg.UserInputMultiContent = []schema.MessageInputPart{
		{Type: schema.ChatMessagePartTypeText, Text: "image"},
		{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: schema.MessagePartCommon{Base64Data: &img, MIMEType: "image/png"}}},
	}
	req, err := m.request([]*schema.Message{msg}, []model.Option{model.WithTools([]*schema.ToolInfo{{Name: "find"}, {Name: "write"}}), model.WithToolChoice(schema.ToolChoiceForced, "find")})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`"tool_choice":"required"`, `"name":"find"`, `"type":"input_image"`, `data:image/png;base64,YWJj`, `"call_id":"call_1"`} {
		if !strings.Contains(string(raw), s) {
			t.Errorf("missing %s in %s", s, raw)
		}
	}
	for _, s := range []string{`"write"`, `"reasoning":`, `"max_output_tokens":`} {
		if strings.Contains(string(raw), s) {
			t.Errorf("unexpected %s in %s", s, raw)
		}
	}
}

func TestNewProtocolSDKRetriesDisabled(t *testing.T) {
	for _, protocol := range []string{config.ProtocolGemini, config.ProtocolOpenAIResponses} {
		t.Run(protocol, func(t *testing.T) {
			var count atomic.Int32
			cm := newRetryStreamModel(t, protocol, func(w http.ResponseWriter) {
				count.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(503)
				io.WriteString(w, `{"error":{"code":503,"message":"busy","status":"UNAVAILABLE"}}`)
			})
			_, err := WithRetry(cm, RetryPolicy{Max: 1}).Stream(t.Context(), retryStreamInput())
			ok := err != nil && strings.Contains(err.Error(), "busy")
			if protocol == config.ProtocolOpenAIResponses {
				var apiErr *responses.Error
				ok = errors.As(err, &apiErr) && apiErr.StatusCode == 503 && apiErr.Message == "busy"
			}
			if !ok || count.Load() != 2 {
				t.Fatalf("requests=%d err=%v", count.Load(), err)
			}
		})
	}
}

func TestResponsesExhaustsRetriesAfterSummary(t *testing.T) {
	var count atomic.Int32
	cm := newRetryStreamModel(t, config.ProtocolOpenAIResponses, func(w http.ResponseWriter) {
		count.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"response.reasoning_text.delta","delta":"仅压缩计数"}

data: {"type":"response.reasoning_summary_text.delta","delta":"why"}

data: {"type":"response.failed","response":{"error":{"message":"bad upstream"}}}

`)
	})
	reader, err := WithRetry(cm, RetryPolicy{Max: 1}).Stream(t.Context(), retryStreamInput())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	first, err := reader.Recv()
	if err != nil || first.ReasoningContent != "why" {
		t.Fatalf("chunk=%+v err=%v", first, err)
	}
	_, err = reader.Recv()
	if err == nil || !strings.Contains(err.Error(), "bad upstream") || count.Load() != 2 {
		t.Fatalf("requests=%d err=%v", count.Load(), err)
	}
}

func TestResponsesParallelToolOrderAndUsage(t *testing.T) {
	cm := newRetryStreamModel(t, config.ProtocolOpenAIResponses, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","encrypted_content":"secret"}}

data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","name":"read","id":"fc_2","call_id":"call_2"}}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","name":"find","id":"fc_1","call_id":"call_1"}}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{"}

data: {"type":"response.function_call_arguments.done","output_index":2,"arguments":"{\"path\":\"a\"}"}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"}"}

data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":7,"output_tokens":4,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":11}}}

`)
	})
	reader, err := cm.Stream(t.Context(), retryStreamInput())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	msg, err := reader.Recv()
	if err != nil {
		t.Fatal(err)
	}
	calls := msg.ToolCalls
	if len(calls) != 2 || calls[0].ID != "call_1" || calls[0].Function.Arguments != "{}" || calls[1].ID != "call_2" || calls[1].Function.Arguments != `{"path":"a"}` {
		t.Fatalf("calls = %+v", calls)
	}
	if usage := msg.ResponseMeta.Usage; usage.TotalTokens != 11 || usage.CompletionTokensDetails.ReasoningTokens != 2 {
		t.Fatalf("usage = %+v", usage)
	}
	items, err := responseInput(msg, false)
	if err != nil || len(items) != 3 || items[0].OfResponseInputItemUnion.OfReasoning.EncryptedContent.Value != "secret" || items[1].OfResponseInputItemUnion.OfFunctionCall.CallID != "call_1" || items[2].OfResponseInputItemUnion.OfFunctionCall.CallID != "call_2" {
		t.Fatalf("replay = %+v err=%v", items, err)
	}
	if _, err := reader.Recv(); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestGeminiGatewayModels(t *testing.T) {
	for _, body := range []string{
		`{"models":[{"name":"models/b"},{"name":"models/a","supportedGenerationMethods":["streamGenerateContent"]},{"name":"b"}]}`,
		`{"data":[{"id":"models/b"},{"id":"a"}]}`,
	} {
		rec, server := newProbeServer(t, body)
		ids, err := ProbeModels(t.Context(), config.ProtocolGemini, server.URL+"/proxy/v1/models/", "key")
		if err != nil || !slices.Equal(ids, []string{"a", "b"}) || rec.path != "/proxy/v1/models" || rec.headers.Get("Authorization") != "Bearer key" {
			t.Fatalf("models=%v request=%+v err=%v", ids, rec, err)
		}
	}
}

func TestGeminiSharedModelDirectory(t *testing.T) {
	for _, status := range []int{404, 405, 401, 429} {
		var shared atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/proxy/v1beta/models":
				http.Error(w, "unavailable", status)
			case "/proxy/v1/models":
				shared.Add(1)
				io.WriteString(w, `{"data":[{"id":"gemini-3"}]}`)
			default:
				t.Errorf("unexpected directory %s", r.URL)
			}
		}))
		ids, err := ProbeModels(t.Context(), config.ProtocolGemini, server.URL+"/proxy", "key")
		server.Close()
		if status == 401 || status == 429 {
			if shared.Load() != 0 || err == nil {
				t.Fatalf("masked status %d: %v", status, err)
			}
		} else if shared.Load() != 1 || err != nil || !slices.Equal(ids, []string{"gemini-3"}) {
			t.Fatalf("shared catalog: %v, %v", ids, err)
		}
	}
}
