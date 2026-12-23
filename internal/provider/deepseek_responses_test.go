package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

func TestDeepSeekRequestTools(t *testing.T) {
	for _, tc := range []struct {
		model   string
		search  bool
		readURL bool
		tools   []string
	}{
		{"deepseek-flash", true, true, []string{"function", "deepseek_web_search", "deepseek_read_url"}},
		{"deepseek-flash", true, false, []string{"function", "deepseek_web_search"}},
		{"deepseek-flash", false, true, []string{"function", "deepseek_read_url"}},
		{"gateway/custom-dsf", true, true, []string{"function", "deepseek_web_search", "deepseek_read_url"}},
		{"gateway/custom-dsf", true, false, []string{"function", "deepseek_web_search"}},
		{"gateway/custom-dsf", false, true, []string{"function", "deepseek_read_url"}},
		{"gateway/custom-dsf", false, false, []string{"function"}},
		{"deepseek-v4-pro", true, false, []string{"function", "web_search"}},
		{"deepseek-flash", false, false, []string{"function"}},
	} {
		t.Run(fmt.Sprintf("%s/search=%t/readURL=%t", tc.model, tc.search, tc.readURL), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("bearer key missing")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /models":
					fmt.Fprintf(w, `{"data":[{"id":%q}]}`, tc.model)
				case "POST /responses":
					raw, _ := io.ReadAll(r.Body)
					body := gjson.ParseBytes(raw)
					var got []string
					for _, f := range body.Get("tools").Array() {
						got = append(got, f.Get("type").String())
						if f.Get("type").String() == "function" && f.Get("name").String() != "read" {
							t.Errorf("missing bound function name: %s", f.Raw)
						} else if f.Get("type").String() != "function" && f.Get("name").Exists() {
							t.Errorf("unexpected native tool name: %s", f.Raw)
						}
					}
					if !slices.Equal(got, tc.tools) || body.Get("model").String() != tc.model || body.Get("reasoning.effort").String() != "high" || body.Get("max_output_tokens").Int() != 2400 {
						t.Errorf("unexpected body: %s", raw)
					}
					for _, field := range []string{"reasoning.summary", "include", "store", "previous_response_id", "prompt_cache_key", "prompt_cache_retention"} {
						if body.Get(field).Exists() {
							t.Errorf("OpenAI-only field sent: %s", field)
						}
					}
					io.WriteString(w, `{"status":"completed","output":[{"type":"reasoning","id":"r","summary":[],"content":[{"type":"reasoning_text","text":"思考"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"回答"}]}]}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer upstream.Close()
			creds := Credentials{Protocol: config.ProtocolDeepSeekResponses, APIKey: "fixture", BaseURL: upstream.URL,
				ModelName: tc.model, Reasoning: config.ReasoningHigh, WebSearch: tc.search, MaxOutputTokens: 2400,
				ReadURL:        tc.readURL,
				PromptCacheKey: "not-for-deepseek", Responses: config.ResponsesOptions{Transport: config.TransportWS, CacheTTL: "12h", Diagnostics: true}}
			ids, err := ProbeModels(t.Context(), creds.Protocol, creds.BaseURL, creds.APIKey)
			if err != nil || !slices.Equal(ids, []string{tc.model}) {
				t.Fatalf("probe = %v, %v", ids, err)
			}
			m, err := NewChatModel(t.Context(), creds)
			if err != nil {
				t.Fatal(err)
			}
			m, err = m.WithTools([]*schema.ToolInfo{{Name: "read", Desc: "Read a file"}})
			if err != nil {
				t.Fatal(err)
			}
			result, err := m.Generate(t.Context(), []*schema.Message{schema.UserMessage("你好")})
			if err != nil || result.Content != "回答" || result.ReasoningContent != "思考" {
				t.Fatalf("generate = %+v, %v", result, err)
			}
		})
	}
}

func TestDeepSeekSystemInstructionUsesInstructionsField(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := gjson.ParseBytes(raw)
		valid := body.Get("instructions").String() == "只回复 hello" && !body.Get("input.#(role=system)").Exists() &&
			body.Get("input.0.role").String() == "user" && body.Get("input.0.content").String() == "任务"
		if !valid {
			t.Errorf("system instruction was not isolated: %s", raw)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}`)
	}))
	defer upstream.Close()

	model, err := NewChatModel(t.Context(), Credentials{
		Protocol: config.ProtocolDeepSeekResponses, APIKey: "fixture", BaseURL: upstream.URL, ModelName: "deepseek-flash",
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := model.Generate(t.Context(), []*schema.Message{schema.SystemMessage("只回复 hello"), schema.UserMessage("任务")})
	if err != nil || result.Content != "hello" {
		t.Fatalf("generate = %+v, %v", result, err)
	}
}

func TestDeepSeekSSESearchFetchAndReplay(t *testing.T) {
	const reasoning = `{"type":"reasoning","id":"r","summary":[],"content":[{"type":"reasoning_text","text":"先读取链接"}]}`
	const search = `{"type":"web_search_call","id":"s","kind":"search","status":"completed","action":{"type":"search","queries":["示例"],"sources":[{"type":"url","url":"https://example.org/source","title":"来源"}]}}`
	const fetch = `{"type":"web_search_call","id":"f","kind":"read_link","status":"completed","action":{"type":"open_page","url":"https://example.org/doc"},"page":{"url":"https://example.org/doc","title":"网页"},"signature":"opaque-fixture"}`
	const text = `{"type":"message","role":"assistant","id":"m","content":[{"type":"output_text","text":"网页已读取","annotations":[{"type":"url_citation","url":"https://example.org/doc","title":"网页","start_index":0,"end_index":2}]}]}`
	const protocol = config.ProtocolDeepSeekResponses
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !gjson.GetBytes(raw, "stream").Bool() || r.URL.Path != "/responses" {
			t.Errorf("expected streaming /responses, got %s %s", r.URL, raw)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.reasoning_text.delta","output_index":0,"delta":"先读取链接"}`,
			`{"type":"response.output_item.done","output_index":0,"item":` + reasoning + `}`,
			`{"type":"response.output_item.done","output_index":1,"item":` + search + `}`,
			`{"type":"response.web_search_call.in_progress","output_index":2}`,
			`{"type":"response.output_item.done","output_index":2,"item":` + fetch + `}`,
			`{"type":"response.output_text.delta","output_index":3,"content_index":0,"delta":"网页已读取"}`,
			`{"type":"response.completed","response":{"status":"completed","output":[` + reasoning + `,` + search + `,` + fetch + `,` + text + `],"usage":{"input_tokens":200,"input_tokens_details":{"cached_tokens":32},"output_tokens":8,"total_tokens":208,"server_tool_use":{"tool_search":2,"tool_fetch":1,"tool_image_search":0}}}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer upstream.Close()
	creds := Credentials{Protocol: protocol, APIKey: "fixture", BaseURL: upstream.URL, ModelName: "deepseek-flash", WebSearch: true, ReadURL: true}
	m, err := NewChatModel(t.Context(), creds)
	if err != nil {
		t.Fatal(err)
	}
	records := make(map[string]events.SearchRecord)
	ctx := WithSearchObserver(t.Context(), func(r events.SearchRecord) { records[r.ID] = r })
	stream, err := m.Stream(ctx, []*schema.Message{schema.UserMessage("读取 https://example.org/doc")})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var chunks []*schema.Message
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, msg)
	}
	msg, err := schema.ConcatMessages(chunks)
	if err != nil || msg.Content != "网页已读取" || msg.ReasoningContent != "先读取链接" {
		t.Fatalf("stream = %+v, %v", msg, err)
	}
	if len(records) != 2 {
		t.Fatalf("expected separate search and read records: %+v", records)
	}
	for _, record := range records {
		if record.Status != "ok" || len(record.Steps) != 1 || len(record.Pages) != 1 {
			t.Fatalf("search record = %+v", record)
		}
		if record.Steps[0].Kind == "read_link" && (record.Pages[0].Title != "网页" || len(record.Citations) != 1) {
			t.Fatalf("missing read source: %+v", record)
		}
	}
	usage := WithResponseUsage(store.Message{}, msg)
	if usage.WebSearchRequests == nil || *usage.WebSearchRequests != 2 || usage.WebFetchRequests == nil || *usage.WebFetchRequests != 1 || usage.ImageSearchRequests == nil || *usage.ImageSearchRequests != 0 {
		t.Fatalf("incorrect tool counts: %+v", usage.ResponseCounters)
	}

	// 和 SQLite 内的 response_tail 使用同一份序列化契约；关闭联网也可带回已读取的网页。
	stored, err := json.Marshal(ResponseTail(msg))
	if err != nil {
		t.Fatal(err)
	}
	var row store.Message
	if err := json.Unmarshal(stored, &row.ResponseTail); err != nil {
		t.Fatal(err)
	}
	restored := schema.AssistantMessage(msg.Content, nil)
	RestoreAssistantReplay(protocol, restored, row)
	creds.SetNativeTools(0)
	model := newResponsesModel(creds)
	req, err := model.request([]*schema.Message{schema.UserMessage("读取 https://example.org/doc"), restored, schema.UserMessage("第一句是什么？")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	items := gjson.GetBytes(body, "input").Array()
	if len(items) != 6 || gjson.GetBytes(body, "tools").Exists() {
		t.Fatalf("unexpected replay request: %s", body)
	}
	for i, want := range []string{reasoning, search, fetch, text} {
		var a, b any
		if json.Unmarshal([]byte(items[i+1].Raw), &a) != nil || json.Unmarshal([]byte(want), &b) != nil || !reflect.DeepEqual(a, b) {
			t.Errorf("replay item %d = %s; want %s", i, items[i+1].Raw, want)
		}
	}
	other := schema.AssistantMessage(msg.Content, nil)
	RestoreAssistantReplay(config.ProtocolOpenAIResponses, other, row)
	if len(ResponseTail(other)) != 0 || bytes.Contains(stored, []byte("encrypted_content")) {
		t.Fatal("DeepSeek replay should not leak to OpenAI")
	}
}

func deepSeekStreamFixture(t *testing.T, s *responseStream, events ...string) *schema.Message {
	t.Helper()
	var chunks []*schema.Message
	for i, raw := range events {
		var event responses.ResponseStreamEventUnion
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		msg, done, err := s.consume(event)
		if err != nil || done != (i == len(events)-1) {
			t.Fatalf("event %d: done=%v err=%v", i, done, err)
		}
		if msg != nil {
			chunks = append(chunks, msg)
		}
	}
	merged, err := schema.ConcatMessages(chunks)
	if err != nil || merged == nil {
		t.Fatalf("merge: %v", err)
	}
	return merged
}

func TestDeepSeekStreamPartialAndRepeatedSnapshots(t *testing.T) {
	s := responseStream{deepSeek: true, items: make(map[int64]responses.ResponseOutputItemUnion)}
	const first = `{"type":"message","id":"m1","content":[{"type":"output_text","text":"第一段。"},{"type":"output_text","text":"补充。"}]}`
	const second = `{"type":"message","id":"m2","content":[{"type":"output_text","text":"第二段。"}]}`
	const web = `{"type":"web_search_call","id":"s","action":{"type":"search","query":"test"}}`
	msg := deepSeekStreamFixture(t, &s,
		`{"type":"response.output_text.delta","output_index":0,"delta":"第一"}`,
		`{"type":"response.output_text.done","output_index":0,"text":"第一段。"}`,
		`{"type":"response.output_item.done","output_index":0,"item":`+first+`}`,
		`{"type":"response.output_item.done","output_index":0,"item":`+first+`}`,
		`{"type":"response.output_text.delta","output_index":2,"delta":"第二"}`,
		`{"type":"response.completed","response":{"status":"completed","output":[`+first+`,`+web+`,`+second+`]}}`,
	)
	var observed attemptObserver
	observed.add(msg)
	text := msg.Content
	n := observed.usage.NativeOutput
	if text != "第一段。补充。第二段。" || n == nil || n.Messages != 2 || n.WebItems != 1 || !n.EndsWithMessage || n.SupplementBytes != len("段。补充。段。") {
		t.Fatalf("text=%q, output=%+v", text, n)
	}
}

func TestDeepSeekPartialSnapshotIDs(t *testing.T) {
	const named = `{"type":"message","id":"m1","content":[{"type":"output_text","text":"继续搜索。"}]}`
	const unnamed = `{"type":"message","content":[{"type":"output_text","text":"继续搜索。"}]}`
	const web = `{"type":"web_search_call","id":"s","action":{"type":"search","query":"test"}}`
	const answer = `{"type":"message","id":"m2","content":[{"type":"output_text","text":"最终结论。"}]}`
	for _, tc := range []struct{ name, done, final string }{
		{"completed omits ID", named, unnamed + "," + web + "," + answer},
		{"completed omits ID and text", named, `{"type":"message","content":[]},` + web + "," + answer},
		{"completed omits unnamed message", unnamed, web + "," + answer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := responseStream{deepSeek: true, items: make(map[int64]responses.ResponseOutputItemUnion)}
			msg := deepSeekStreamFixture(t, &s,
				`{"type":"response.output_item.done","output_index":0,"item":`+tc.done+`}`,
				`{"type":"response.output_item.done","output_index":1,"item":`+web+`}`,
				`{"type":"response.completed","response":{"status":"completed","output":[`+tc.final+`]}}`,
			)
			var observed attemptObserver
			observed.add(msg)
			n := observed.usage.NativeOutput
			if msg.Content != "继续搜索。最终结论。" || len(ResponseTail(msg)) != 3 || n == nil || n.Messages != 2 || n.WebItems != 1 {
				t.Fatalf("text=%q replay items=%d output=%+v", msg.Content, len(ResponseTail(msg)), n)
			}
		})
	}
}

func TestDeepSeekSparseCallSnapshots(t *testing.T) {
	const call = `{"type":"web_search_call","kind":"read_link","id":"f1","page":{"url":"https://example.org/doc"}}`
	for _, output := range []string{"[]", "[" + call + "]"} {
		var snapshots []events.SearchRecord
		ctx := WithSearchObserver(t.Context(), func(r events.SearchRecord) { snapshots = append(snapshots, r) })
		s := responseStream{deepSeek: true, webSearch: true, refs: newResponseSources(ctx, true), items: make(map[int64]responses.ResponseOutputItemUnion)}
		deepSeekStreamFixture(t, &s,
			`{"type":"response.web_search_call.in_progress","output_index":4}`,
			`{"type":"response.output_item.done","output_index":4,"item":`+call+`}`,
			`{"type":"response.completed","response":{"status":"completed","output":`+output+`}}`,
		)
		if len(snapshots) != 3 || snapshots[0].ID != snapshots[1].ID || snapshots[1].ID != snapshots[2].ID || snapshots[2].Status != "ok" || len(snapshots[2].Steps) != 1 || snapshots[2].Steps[0].Kind != "read_link" {
			t.Errorf("expected one progress -> read -> completed card: %+v", snapshots)
		}
	}
}

func TestDeepSeekSparseDistinctCalls(t *testing.T) {
	const first = `{"type":"web_search_call","id":"s1","action":{"type":"search","query":"相同查询"}}`
	const second = `{"type":"web_search_call","id":"s2","action":{"type":"search","query":"相同查询"}}`
	var completed []events.SearchRecord
	ctx := WithSearchObserver(t.Context(), func(r events.SearchRecord) {
		if r.Status == "ok" {
			completed = append(completed, r)
		}
	})
	s := responseStream{deepSeek: true, webSearch: true, refs: newResponseSources(ctx, true), items: make(map[int64]responses.ResponseOutputItemUnion)}
	// 终态压紧数组后，第二次搜索占用了第一次搜索的流式索引，只有 ID 能区分。
	deepSeekStreamFixture(t, &s,
		`{"type":"response.output_item.done","output_index":1,"item":`+first+`}`,
		`{"type":"response.completed","response":{"status":"completed","output":[`+first+`,`+second+`]}}`,
	)
	if len(completed) != 2 || completed[0].ID == completed[1].ID {
		t.Fatalf("distinct calls combined: %+v", completed)
	}
}
