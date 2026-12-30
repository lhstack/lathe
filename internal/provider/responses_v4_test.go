package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestResponsesV4CacheIsolationAndAudio(t *testing.T) {
	creds := Credentials{ProviderName: "gateway", BaseURL: "https://example.test/v1", APIKey: "fixture", ModelName: "a", PromptCacheKey: "chat-1", Comparisons: &CacheComparisons{}, Responses: config.ResponsesOptions{CacheTTL: "12h", Diagnostics: true}}
	m := newResponsesModel(creds)
	m.comparison.remember("resp_one")
	encoded := "YWJj"
	part := schema.MessageInputPart{Type: schema.ChatMessagePartTypeAudioURL, Audio: &schema.MessageInputAudio{MessagePartCommon: schema.MessagePartCommon{Base64Data: &encoded, MIMEType: "audio/m4a"}}}
	user, tool := schema.UserMessage(""), schema.ToolMessage("", "call_1")
	user.UserInputMultiContent = []schema.MessageInputPart{part}
	tool.UserInputMultiContent = []schema.MessageInputPart{part}
	input := []*schema.Message{schema.SystemMessage("system"), schema.UserMessage("old"), user, tool}
	req, err := m.request(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	payload := gjson.ParseBytes(b)
	if payload.Get("instructions").String() != "system" || payload.Get("input.#").Int() != 3 ||
		payload.Get("prompt_cache_options.comparison_response_id").String() != "resp_one" || payload.Get("prompt_cache_options.mode").String() != "implicit" ||
		strings.Count(string(b), `"prompt_cache_breakpoint"`) != 2 || payload.Get("input.0.content.0.prompt_cache_breakpoint").Exists() {
		t.Fatalf("request: %s", b)
	}
	for _, key := range []string{"input.1.content.0", "input.2.output.0"} {
		if payload.Get(key+".prompt_cache_breakpoint.ttl").String() != "12h" || payload.Get(key+".audio_url").String() != "data:audio/mp4;base64,YWJj" {
			t.Fatalf("%s: %s", key, b)
		}
	}
	for _, change := range []func(*Credentials){
		func(c *Credentials) { c.PromptCacheKey = "chat-2" }, func(c *Credentials) { c.PromptCacheKey = "summary-1" }, func(c *Credentials) { c.APIKey = "changed" }, func(c *Credentials) { c.BaseURL = "https://another.test" }, func(c *Credentials) { c.ModelName = "b" }, func(c *Credentials) { c.Responses.Diagnostics = false },
	} {
		other := creds
		change(&other)
		if newResponsesModel(other).comparison.previous() != "" {
			t.Error("comparison ID leaked")
		}
	}
	creds.Responses = config.ResponsesOptions{}
	plain, err := newResponsesModel(creds).request(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err = json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "prompt_cache_options") || strings.Contains(string(b), "prompt_cache_breakpoint") ||
		gjson.GetBytes(b, "instructions").String() != "system" || gjson.GetBytes(b, "input.0.content").String() != "old" {
		t.Fatalf("default request: %s", b)
	}
}

func TestResponsesV4UnknownReporting(t *testing.T) {
	var result responses.Response
	if err := json.Unmarshal([]byte(`{"output":[{"type":"web_search_call"}],"prompt_cache_diagnostics":{"type":"cache_miss","reason":"sensitive text"},"usage":{"input_tokens":200}}`), &result); err != nil {
		t.Fatal(err)
	}
	msg, err := responseMessage(&result, false)
	if err != nil {
		t.Fatal(err)
	}
	row := WithResponseUsage(store.Message{}, msg)
	if row.CacheDiagnostic == nil || row.CacheDiagnostic.Reason != "" || row.WebSearchRequests != nil || row.CacheWriteTokens != nil {
		t.Fatalf("invented usage %+v", row)
	}
}

func TestResponsesVideoInstructionMode(t *testing.T) {
	for _, mode := range []string{config.InstructionNative, config.InstructionDeveloper, config.InstructionCompat} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/files":
					io.WriteString(w, `{"id":"video-id"}`)
				case "/files/video-id":
					io.WriteString(w, `{"deleted":true}`)
				case "/responses":
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					body := gjson.ParseBytes(raw)
					items := body.Get("input").Array()
					if mode == config.InstructionCompat {
						if body.Get("instructions").Exists() || len(items) != 2 || items[0].Get("role").String() != "user" || !strings.Contains(items[0].Get("content.0.text").String(), "video_read") {
							t.Error("expected separate video instruction without native field")
						}
					} else if mode == config.InstructionDeveloper {
						if body.Get("instructions").Exists() || len(items) != 2 || items[0].Get("role").Str != "developer" || !strings.Contains(items[0].Get("content").Str, "video_read") {
							t.Error("expected developer video instruction before video input")
						}
					} else if !strings.Contains(body.Get("instructions").String(), "video_read") || len(items) != 1 {
						t.Error("expected native video instruction")
					}
					if len(items) == 0 || items[len(items)-1].Get("content.0.file_id").String() != "video-id" || items[len(items)-1].Get("content.1.text").String() != "focus" {
						t.Error("lost video or focus")
					}
					io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`)
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
				}
			}))
			defer server.Close()
			creds := Credentials{ModelName: "video", BaseURL: server.URL, APIKey: "test", Responses: config.ResponsesOptions{InstructionMode: mode}}
			if _, err := ReadResponseVideo(t.Context(), creds, "video/mp4", "focus", []byte("mp4")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestResponsesVideoCleanupAfterCancelOrError(t *testing.T) {
	for _, mode := range []string{"cancel", "failure", "upload rejected", "cleanup rejected"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			var deletions atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/files":
					if mode == "upload rejected" {
						w.WriteHeader(403)
						return
					}
					io.WriteString(w, `{"id":"file-cleanup"}`)
				case "/responses":
					if mode == "cancel" {
						cancel()
						return
					}
					if mode == "failure" {
						w.WriteHeader(400)
						io.WriteString(w, `{"error":{"message":"sensitive"}}`)
						return
					}
					io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`)
				case "/files/file-cleanup":
					deletions.Add(1)
					if mode == "cleanup rejected" {
						w.WriteHeader(403)
						return
					}
					io.WriteString(w, `{"deleted":true}`)
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
				}
			}))
			defer server.Close()
			_, err := ReadResponseVideo(ctx, Credentials{ModelName: "video", BaseURL: server.URL, APIKey: "test"}, "video/mp4", "", []byte("mp4"))
			if err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatalf("expected safe error: %v", err)
			}
			want := int32(1)
			if mode == "upload rejected" {
				want = 0
			}
			if deletions.Load() != want {
				t.Fatalf("delete count: %d", deletions.Load())
			}
		})
	}
}

func TestResponsesRequireHTTPSOutsideLoopback(t *testing.T) {
	for _, url := range []string{"https://gateway.test/v1", "http://localhost:8000/v1", "http://127.0.0.1:8080", "http://[::1]:8000"} {
		if err := config.ValidateResponsesURL(url); err != nil {
			t.Error(err)
		}
	}
	for _, url := range []string{"http://gateway.test/v1", "http://127.0.0.1.example.test/", "https://example.test/?key=sensitive", "wss://example.test/v1"} {
		if err := config.ValidateResponsesURL(url); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("expected safe validation error: %v", err)
		}
	}
}

func TestResponsesV4PersistentDeadline(t *testing.T) {
	var result responses.Response
	if err := json.Unmarshal([]byte(`{"status":"incomplete","incomplete_details":{"reason":"reasoning_deadline_exceeded"}}`), &result); err != nil {
		t.Fatal(err)
	}
	if msg, err := responseMessage(&result, true); msg != nil || !errors.Is(err, ErrResponsesReasoningDeadline) {
		t.Fatalf("sync: %+v, %v", msg, err)
	}
	s := responseStream{clock: &testPersistentClock{}}
	msg, done, err := s.consume(responses.ResponseStreamEventUnion{Type: "response.incomplete", Response: result})
	if msg != nil || !done || !errors.Is(err, ErrResponsesReasoningDeadline) {
		t.Fatalf("stream: %+v, %v, %v", msg, done, err)
	}
}

func TestResponsesV4ReplayMixedPhases(t *testing.T) {
	var result responses.Response
	if err := json.Unmarshal([]byte(`{"output":[
		{"type":"reasoning","id":"rs_1","encrypted_content":"stale"},
		{"type":"message","id":"m1","content":[{"type":"output_text","text":"检查中"}]},
		{"type":"current_time_reminder","id":"t1","current_time":"2026-12-21T00:00:00Z"},
		{"type":"message","id":"m2","phase":"final_answer","content":[{"type":"output_text","text":"完成"}]}
	]}`), &result); err != nil {
		t.Fatal(err)
	}
	s := responseStream{clock: &testPersistentClock{}, items: make(map[int64]responses.ResponseOutputItemUnion)}
	for i, raw := range []string{
		`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","encrypted_content":"complete"}}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"m1","phase":"commentary"}}`,
	} {
		var ev responses.ResponseStreamEventUnion
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			t.Fatal(err)
		}
		if _, done, err := s.consume(ev); done || err != nil {
			t.Fatalf("item %d: %v", i, err)
		}
	}
	msg, err := s.finish(result)
	if err != nil || msg.Content != "检查中完成" {
		t.Fatalf("mixed phases: %+v %v", msg, err)
	}
	row := store.Message{Content: msg.Content, ResponseTail: ResponseTail(msg)}
	for _, protocol := range config.Protocols() {
		restored := schema.AssistantMessage(row.Content, nil)
		RestoreAssistantReplay(protocol, restored, row)
		if protocol != config.ProtocolOpenAIResponses && len(restored.Extra) != 0 {
			t.Fatalf("cross-protocol metadata: %s", protocol)
		}
	}
	items, err := responseInput(msg, true)
	if err != nil || len(items) != 3 {
		t.Fatalf("replay count %d, %v", len(items), err)
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	replay := gjson.ParseBytes(raw)
	for k, want := range map[string]string{"0.encrypted_content": "complete", "1.phase": "commentary", "1.content": "检查中", "2.phase": "final_answer", "2.content": "完成"} {
		if replay.Get(k).String() != want {
			t.Errorf("missing replay field %s", k)
		}
	}
	items, err = responseInput(msg, false)
	if err != nil || len(items) != 1 || items[0].OfResponseInputItemUnion.OfMessage.Content.OfString.Value != msg.Content {
		t.Error("persistent metadata leaked into regular reasoning")
	}
}
