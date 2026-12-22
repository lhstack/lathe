package provider

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
)

func TestResponseAudioInput(t *testing.T) {
	base := "YWJj"
	audio := &schema.MessageInputAudio{MessagePartCommon: schema.MessagePartCommon{MIMEType: "audio/x-wav", Base64Data: &base}}
	tool := schema.ToolMessage("", "call_1")
	user := schema.UserMessage("")
	for _, msg := range []*schema.Message{user, tool} {
		msg.UserInputMultiContent = []schema.MessageInputPart{
			{Type: schema.ChatMessagePartTypeText, Text: "listen"},
			{Type: schema.ChatMessagePartTypeAudioURL, Audio: audio},
		}
	}
	m := newResponsesModel(Credentials{ModelName: "audio-model"})
	req, err := m.request([]*schema.Message{user, tool}, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"input.0.content", "input.1.output"} {
		parts := gjson.GetBytes(body, key)
		if parts.Get("0.text").String() != "listen" || parts.Get("1.type").String() != "input_audio" || parts.Get("1.audio_url").String() != "data:audio/wav;base64,YWJj" {
			t.Fatalf("bad audio payload: %s", body)
		}
	}
	audio.MIMEType = "audio/flac"
	if _, err := m.request([]*schema.Message{tool}, nil); err == nil {
		t.Fatal("expected invalid format error")
	}
}

func TestNativeSearchAcrossProviders(t *testing.T) {
	const cacheKey = "lathe:chat:search-test"
	const citation = `{"type":"url_citation","url":"https://example.org/a","title":"Site"}`
	const block = `{"type":"web_search_tool_result","tool_use_id":"srv_1","content":[{"type":"web_search_result","title":"Candidate","url":"https://example.org/unused"}]}`
	const claudeCitation = `{"type":"web_search_result_location","url":"https://example.org/a","title":"Site","cited_text":"test"}`
	const chatCitation = `{"type":"url_citation","url_citation":{"url":"https://example.org/a","title":"Site"}}`
	const geminiResponse = `{"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["query A","query B"],"groundingSupports":[{"groundingChunkIndices":[0]}],"groundingChunks":[{"web":{"title":"Site","uri":"https://example.org/a"}}]}}]}`
	const responsesResult = `{"status":"completed","output":[{"type":"web_search_call","id":"ws","status":"completed","action":{"type":"search","query":"query A","queries":["query A","query B"],"sources":[{"type":"url","url":"https://example.org/unused"}]}},{"type":"web_search_call","action":{"type":"open_page","url":"https://example.org/page"}},{"type":"web_search_call","action":{"type":"find_in_page","url":"https://example.org/page","pattern":"keyword"}},{"type":"message","content":[{"type":"output_text","text":"answer","annotations":[` + citation + `]}]}]}`
	cases := []struct {
		protocol, key, function, reply string
		events                         []string
	}{
		{config.ProtocolOpenAIChat, "web_search_options", `tools.#(function.name=="glob")`, `{"choices":[{"message":{"role":"assistant","content":"answer","annotations":[` + chatCitation + `]},"finish_reason":"stop"}]}`, []string{
			`{"choices":[{"index":0,"delta":{"role":"assistant","content":"answer"}}]}`,
			`{"choices":[{"index":0,"delta":{"annotations":[` + chatCitation + `]},"finish_reason":"stop"}]}`, `[DONE]`}},
		{config.ProtocolOpenAIResponses, `tools.#(type=="web_search")`, `tools.#(name=="glob")`, responsesResult, []string{
			`{"type":"response.output_text.delta","delta":"answer"}`,
			`{"type":"response.output_text.annotation.added","annotation":` + citation + `}`,
			`{"type":"response.completed","response":` + responsesResult + `}`}},
		{config.ProtocolGemini, `tools.#(googleSearch)`, `tools.#(functionDeclarations).functionDeclarations.#(name=="glob")`, geminiResponse, []string{geminiResponse}},
		{config.ProtocolAnthropic, `tools.#(type=="web_search_20250305")`, `tools.#(name=="glob")`, `{"type":"message","role":"assistant","content":[{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{"query":"query A"}},` + block + `,{"type":"text","text":"answer","citations":[` + claudeCitation + `]}],"stop_reason":"end_turn"}`, []string{
			`{"type":"message_start","message":{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"que"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"ry A\"}"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":` + block + `}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"answer"}}`,
			`{"type":"content_block_delta","index":2,"delta":{"type":"citations_delta","citation":` + claudeCitation + `}}`,
			`{"type":"content_block_stop","index":2}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":17}}`,
			`{"type":"message_stop"}`}},
	}
	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.protocol, stream), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					if !gjson.GetBytes(body, tc.key).Exists() {
						t.Errorf("missing %s: %s", tc.key, body)
					}
					key := gjson.GetBytes(body, "prompt_cache_key")
					if tc.protocol == config.ProtocolOpenAIChat || tc.protocol == config.ProtocolOpenAIResponses {
						if key.String() != cacheKey {
							t.Errorf("prompt_cache_key = %q, want %q", key.String(), cacheKey)
						}
					} else if key.Exists() {
						t.Errorf("unexpected prompt_cache_key for %s", tc.protocol)
					}
					if tc.protocol == config.ProtocolAnthropic {
						for _, path := range []string{"system.0", `tools.#(name=="glob")`, "messages.0.content.0"} {
							control := gjson.GetBytes(body, path+".cache_control")
							if control.Get("type").String() != "ephemeral" || control.Get("ttl").String() != "5m" {
								t.Errorf("%s.cache_control = %s, want ephemeral/5m", path, control.Raw)
							}
						}
					}
					if !gjson.GetBytes(body, tc.function).Exists() {
						t.Errorf("missing local function: %s", body)
					}
					if tc.protocol == config.ProtocolGemini && !gjson.GetBytes(body, "toolConfig.includeServerSideToolInvocations").Bool() {
						t.Errorf("missing multi-tool opt-in: %s", body)
					}
					if !stream {
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, tc.reply)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					for _, event := range tc.events {
						if tc.protocol == config.ProtocolAnthropic {
							fmt.Fprintf(w, "event: %s\n", gjson.Get(event, "type").String())
						}
						fmt.Fprintf(w, "data: %s\n\n", event)
					}
				}))
				defer server.Close()
				creds := Credentials{BaseURL: server.URL, ModelName: "gateway", APIKey: "test", Protocol: tc.protocol, WebSearch: true, PromptCacheKey: cacheKey}
				cm, err := NewChatModel(t.Context(), creds)
				if err != nil {
					t.Fatal(err)
				}
				cm, err = cm.WithTools([]*schema.ToolInfo{{Name: "glob", Desc: "Find files by glob"}})
				if err != nil {
					t.Fatal(err)
				}
				input := []*schema.Message{schema.SystemMessage("Search for evidence."), schema.UserMessage("query")}
				var text string
				var snapshots []events.SearchRecord
				ctx := WithSearchObserver(t.Context(), func(r events.SearchRecord) { snapshots = append(snapshots, r) })
				if stream {
					reader, err := cm.Stream(ctx, input)
					if err != nil {
						t.Fatal(err)
					}
					defer reader.Close()
					for {
						msg, err := reader.Recv()
						if err == io.EOF {
							break
						}
						if err != nil {
							t.Fatal(err)
						}
						if len(msg.ToolCalls) != 0 {
							t.Fatalf("search became a function: %+v", msg.ToolCalls)
						}
						text += msg.Content
					}
				} else {
					msg, err := cm.Generate(ctx, input)
					if err != nil {
						t.Fatal(err)
					}
					text = msg.Content
				}
				if len(snapshots) == 0 {
					t.Fatal("no search events")
				}
				result := snapshots[len(snapshots)-1]
				if result.ID == "" || result.Status != "ok" || len(result.Citations) != 1 || result.Citations[0].URL != "https://example.org/a" {
					t.Fatalf("unexpected search: %+v", result)
				}
				for i, r := range snapshots[:len(snapshots)-1] {
					if r.ID != result.ID || r.Status != "running" || snapshots[i+1].Revision <= r.Revision {
						t.Fatalf("bad snapshots %+v", snapshots)
					}
				}
				switch tc.protocol {
				case config.ProtocolOpenAIChat:
					if len(result.Steps) != 0 || len(result.Pages) != 0 {
						t.Fatal("invented details")
					}
				case config.ProtocolOpenAIResponses:
					if len(result.Steps) != 4 || result.Steps[1].Query != "query B" || result.Steps[2].Kind != "open_page" || result.Steps[3].Query != "keyword" || len(result.Pages) != 1 {
						t.Fatalf("actions: %+v", result)
					}
				case config.ProtocolGemini:
					if len(result.Steps) != 2 || result.Steps[0].Query != "query A" || len(result.Pages) != 1 {
						t.Fatalf("grounding: %+v", result)
					}
				case config.ProtocolAnthropic:
					if len(result.Steps) != 1 || result.Steps[0].Query != "query A" || len(result.Pages) != 1 || (stream && len(snapshots) < 3) {
						t.Fatalf("claude: %+v", snapshots)
					}
				}
				if text != "answer" {
					t.Fatalf("reply = %q", text)
				}
			})
		}
	}
}

func TestGeminiSplitGroundingDoesNotChangeStream(t *testing.T) {
	for _, finish := range []string{`"finishReason":"STOP",`, ""} {
		input := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]},"groundingMetadata":{"webSearchQueries":["prompt"]}}]}` + "\n\n" + `data: {"candidates":[{` + finish + `"content":{"role":"model","parts":[{"text":" continued"}]},"groundingMetadata":{"groundingChunks":[{"web":{"title":"Site","uri":"https://example.org/a"}}]}}]}` + "\n\n"
		var snapshots []events.SearchRecord
		stream := &searchStream{reader: bufio.NewReader(strings.NewReader(input)), reply: &searchReply{
			protocol: config.ProtocolGemini,
			refs:     webSources{observe: func(r events.SearchRecord) { snapshots = append(snapshots, r) }},
		}}
		raw, err := io.ReadAll(stream)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != input {
			t.Fatalf("stream changed: %q", raw)
		}
		if len(snapshots) < 2 || snapshots[0].Status != "running" {
			t.Fatalf("missing search updates: %+v", snapshots)
		}
		final := snapshots[len(snapshots)-1]
		if final.Status != "ok" || len(final.Citations) != 0 || len(final.Pages) != 1 || final.Pages[0].URL != "https://example.org/a" {
			t.Fatalf("unexpected final record: %+v", final)
		}
	}
}

func TestSearchEvidenceOnly(t *testing.T) {
	var snapshots []events.SearchRecord
	observe := func(r events.SearchRecord) { snapshots = append(snapshots, r) }
	reply := searchReply{protocol: config.ProtocolGemini, refs: webSources{observe: observe}}
	for _, raw := range []string{
		`{"candidates":[{"content":{"parts":[{"toolCall":{"toolType":"FILE_SEARCH","args":{"query":"local"}}}]}}]}`,
		`{"candidates":[{"groundingMetadata":{"groundingChunks":[{"web":{"uri":"file:///secret"}},{"web":{"uri":"https://foo:bar@example.org/"}}]}}]}`,
	} {
		if _, err := reply.convert(raw, true); err != nil {
			t.Fatal(err)
		}
	}
	if len(snapshots) != 0 {
		t.Fatalf("unexpected search %+v", snapshots)
	}
	if _, err := reply.convert(`{"candidates":[{"content":{"parts":[{"toolCall":{"toolType":"GOOGLE_SEARCH_WEB","args":{"queries":["weather"]}}}]}}]}`, true); err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 1 || snapshots[0].Status != "running" || snapshots[0].Steps[0].Query != "weather" {
		t.Fatalf("search %+v", snapshots)
	}
	reply = searchReply{protocol: config.ProtocolAnthropic, refs: webSources{observe: observe}}
	_, err := reply.convert(`{"content":[{"type":"server_tool_use","name":"web_search","input":{"query":"news"}},{"type":"web_search_tool_result","content":{"error_code":"max_uses_exceeded"}}]}`, false)
	if err == nil || len(snapshots) != 2 || snapshots[1].Status != "error" || !strings.Contains(snapshots[1].Error, "max_uses_exceeded") {
		t.Fatalf("error snapshots=%+v err=%v", snapshots, err)
	}
}
