package chat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// 直接检查 SDK 发到本地网关的 JSON，覆盖主对话与 run_subagent 两条调用路径。
func TestChatAndSubagentSystemInstructions(t *testing.T) {
	for _, mode := range []string{config.InstructionNative, config.InstructionDeveloper, config.InstructionCompat} {
		t.Run(mode, func(t *testing.T) { checkSystemInstructions(t, mode) })
	}
}

func checkSystemInstructions(t *testing.T, mode string) {
	const childInstruction = "只返回审查结果。"
	for _, tc := range []struct{ protocol, instruction, messages, content string }{
		{config.ProtocolOpenAIChat, "messages.0.content", "messages", "content"},
		{config.ProtocolOpenAIResponses, "instructions", "input", "content"},
		{config.ProtocolDeepSeekResponses, "instructions", "input", "content"},
		{config.ProtocolAnthropic, "system.0.text", "messages", "content.0.text"},
		{config.ProtocolGemini, "systemInstruction.parts.0.text", "contents", "parts.0.text"},
	} {
		if mode == config.InstructionDeveloper && !config.SupportsDeveloperInstructions(tc.protocol) {
			continue
		}
		t.Run(tc.protocol, func(t *testing.T) {
			ctx := t.Context()
			var requests atomic.Int32
			s, id, dir := contextGateway(t, tc.protocol, 100000, func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				body := gjson.ParseBytes(raw)
				want, prompt := Instruction, "主对话问题"
				if requests.Add(1) == 2 {
					want, prompt = childInstruction, "检查变更"
				}
				messages := body.Get(tc.messages).Array()
				if mode == config.InstructionDeveloper {
					if body.Get("instructions").Exists() || len(messages) != 2 || messages[0].Get("role").Str != "developer" || messages[0].Get(tc.content).Str != want {
						t.Error("expected one developer message before the original user input")
					}
				} else if mode == config.InstructionCompat {
					for _, key := range []string{"instructions", "system", "systemInstruction", "system_instruction"} {
						if body.Get(key).Exists() {
							t.Errorf("compatibility request retained %s", key)
						}
					}
					if len(messages) != 2 || messages[0].Get("role").String() != "user" || messages[0].Get(tc.content).String() != provider.InstructionPrefix+want {
						t.Error("expected one independent instruction as the first user message")
					}
				} else {
					if body.Get(tc.instruction).String() != want {
						t.Error("native system instruction was not preserved")
					}
					if tc.protocol == config.ProtocolOpenAIChat && len(messages) > 0 && messages[0].Get("role").String() == "system" {
						messages = messages[1:]
					}
					if len(messages) != 1 {
						t.Error("expected only the original user question after native instructions")
					}
				}
				if len(messages) == 0 || messages[len(messages)-1].Get("role").String() != "user" || messages[len(messages)-1].Get(tc.content).String() != prompt {
					t.Error("original user question was not preserved")
				}
				writeCacheReply(w, tc.protocol, "", true)
			})
			p, err := s.store.GetProvider(ctx, "p1")
			if err != nil {
				t.Fatal(err)
			}
			p.Responses.InstructionMode = mode
			if err := s.store.UpdateProvider(ctx, p); err != nil {
				t.Fatal(err)
			}
			if err := s.Send(ctx, id, "主对话问题", "", nil); err != nil {
				t.Fatal(err)
			}
			checkContextDone(t, s, id)
			history, err := s.store.ListMessages(ctx, id)
			if err != nil || len(history) != 2 || history[0].Role != "user" || history[0].Content != "主对话问题" || history[1].Role != "assistant" {
				t.Fatal("instruction must not be persisted as a chat message", err)
			}
			if tc.protocol == config.ProtocolOpenAIChat && mode == config.InstructionDeveloper {
				breakdown, err := s.ContextBreakdown(ctx, id)
				if err != nil || breakdown.System == 0 || breakdown.PromptSnapshotID == "" {
					t.Fatal("developer instruction missing from system token counts or snapshot", err)
				}
				preview, err := s.SystemPromptPreview(ctx, id)
				if err != nil || promptSections(preview.Snapshot).text() != Instruction {
					t.Fatal("developer prompt preview differs from the request", err)
				}
			}
			def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "review", ProviderID: "p1", ModelID: "m1", Instruction: childInstruction})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionSubAgents(ctx, id, []string{def.ID}); err != nil {
				t.Fatal(err)
			}
			settings, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			run := findTool(t, s.subAgentTools(ctx, s.taskTargetFor(id, "origin"), dir, "", settings), "run_subagent")
			out, err := run.Run(ctx, `{"name":"review","prompt":"检查变更"}`)
			if err != nil || !strings.HasSuffix(out, "\nok") || requests.Load() != 2 {
				t.Fatalf("child result: %q (%v), requests=%d", out, err, requests.Load())
			}
		})
	}
}

// 校验 SDK 实际发出的定义，并用空对象调用两个系统工具，检查回执能否传回模型。
func TestNoArgSystemToolsAcrossProtocols(t *testing.T) {
	const (
		responsesTool   = `tools.#(name==%q).parameters`
		responsesResult = `input.@reverse.#(call_id==%q).output`
	)
	for _, tc := range []struct{ protocol, params, result string }{
		{config.ProtocolOpenAIChat, `tools.#(function.name==%q).function.parameters`, `messages.#(tool_call_id==%q).content`},
		{config.ProtocolOpenAIResponses, responsesTool, responsesResult},
		{config.ProtocolDeepSeekResponses, responsesTool, responsesResult},
		{config.ProtocolAnthropic, `tools.#(name==%q).input_schema`, `messages.@reverse.0.content.#(tool_use_id==%q).content`},
		{config.ProtocolGemini, `tools.#(functionDeclarations).functionDeclarations.#(name==%q).parametersJsonSchema`, `contents.@reverse.0.parts.#(functionResponse.name==%q).functionResponse.response`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			ctx := t.Context()
			calls := []struct{ name, want string }{
				{"skill_list", "没有任何技能包"},
				{"list_subagents", "review-fixture"},
			}
			var requests atomic.Int32
			s, id, _ := contextGateway(t, tc.protocol, 100000, func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				body := gjson.ParseBytes(raw)
				if strings.Contains(string(raw), "list_background_tasks") || strings.Contains(string(raw), "read_attachment") {
					t.Error("retired tool in request or attachment hint")
				}
				if !strings.Contains(string(raw), "ordinary.txt") || strings.Contains(string(raw), "dGVzdC1maWxl") {
					t.Error("ordinary file must be included as metadata only")
				}
				for _, name := range []string{"read_img", "read_audio", "read_video"} {
					want := name == "read_img" || (tc.protocol != config.ProtocolAnthropic && tc.protocol != config.ProtocolDeepSeekResponses)
					if got := body.Get(fmt.Sprintf(tc.params, name)).Exists(); got != want {
						t.Errorf("media tool %s registered=%t, want %t", name, got, want)
					}
				}
				step := int(requests.Add(1)) - 1
				for _, call := range calls {
					params := body.Get(fmt.Sprintf(tc.params, call.name))
					props := params.Get("properties")
					if params.Get("type").String() != "object" || !props.IsObject() || len(props.Map()) != 0 || len(params.Get("required").Array()) != 0 {
						t.Errorf("request %d: %s needs an empty object schema, got %q", step+1, call.name, params.Raw)
					}
				}
				if step > 0 && step <= len(calls) {
					prev := calls[step-1]
					if !strings.Contains(body.Get(fmt.Sprintf(tc.result, prev.name)).Raw, prev.want) {
						t.Errorf("request %d: missing %s result", step+1, prev.name)
					}
				}
				if step < len(calls) {
					writeNoArgToolCall(w, tc.protocol, calls[step].name)
					return
				}
				writeCacheReply(w, tc.protocol, "", true)
			})
			model, err := s.store.GetModel(ctx, "m1")
			if err != nil {
				t.Fatal(err)
			}
			model.Capabilities = "text,image,audio,video"
			if err := s.store.UpdateModel(ctx, model); err != nil {
				t.Fatal(err)
			}
			def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "review-fixture", ProviderID: "p1", ModelID: "m1"})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetSessionSubAgents(ctx, id, []string{def.ID}); err != nil {
				t.Fatal(err)
			}
			info, err := s.RuntimeInfo(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			info.Preferences.DisabledTools = []string{}
			if err := s.SaveSessionPreferences(ctx, id, info.Preferences); err != nil {
				t.Fatal(err)
			}
			files := []Attachment{{Name: "ordinary.txt", MimeType: "text/plain", Base64Data: "dGVzdC1maWxl"}}
			if err := s.Send(ctx, id, "列出技能和子代理", "", files); err != nil {
				t.Fatal(err)
			}
			checkContextDone(t, s, id)
			if got := int(requests.Load()); got != len(calls)+1 {
				t.Fatalf("requests = %d, want %d", got, len(calls)+1)
			}
		})
	}
}

func writeNoArgToolCall(w http.ResponseWriter, protocol, name string) {
	w.Header().Set("Content-Type", "text/event-stream")
	switch protocol {
	case config.ProtocolOpenAIChat:
		fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%[1]q,"type":"function","function":{"name":%[1]q,"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", name)
	case config.ProtocolOpenAIResponses, config.ProtocolDeepSeekResponses:
		fmt.Fprintf(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_%[1]s","call_id":%[1]q,"name":%[1]q,"arguments":"{}"}]}}`+"\n\n", name)
	case config.ProtocolGemini:
		fmt.Fprintf(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":%q,"args":{}}}]},"finishReason":"STOP"}]}`+"\n\n", name)
	case config.ProtocolAnthropic:
		for _, event := range []string{
			`{"type":"message_start","message":{"type":"message","role":"assistant","content":[]}}`,
			fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%[1]q,"name":%[1]q,"input":{}}}`, name),
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
			`{"type":"message_stop"}`,
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", gjson.Get(event, "type").String(), event)
		}
	}
}

// 覆盖真实 Agent 的两次工具请求，以及下一轮从 SQLite 重新构造上下文的路径。
func TestProtocolToolReplay(t *testing.T) {
	for _, protocol := range []string{config.ProtocolGemini, config.ProtocolOpenAIResponses} {
		t.Run(protocol, func(t *testing.T) {
			ctx := t.Context()
			service, st, _, modelID := newTestService(t)
			bus := newEventBus()
			service.emitter = bus
			var count atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				request, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				n := count.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if protocol == config.ProtocolGemini {
					if r.Header.Get("x-goog-api-key") != "test-key" || !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
						t.Errorf("bad Gemini request %s", r.URL)
					}
					if n == 1 {
						io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"glob","args":{"pattern":"*.go"}},"thoughtSignature":"c2ln"}]},"finishReason":"STOP"}]}`+"\n\n")
						return
					}
					checkProtocolFields(t, request, `"thoughtSignature":"c2ln"`, `"functionResponse":`, `"name":"glob"`)
					io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`+"\n\n")
					return
				}
				if r.Header.Get("Authorization") != "Bearer test-key" || r.URL.Path != "/responses" {
					t.Errorf("bad Responses request %s", r.URL)
				}
				checkProtocolFields(t, request, `"store":false`, `"stream":true`, `"reasoning.encrypted_content"`, `"tools":[`)
				if n == 1 {
					io.WriteString(w, `data: {"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"opaque"}}

data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"glob","arguments":""}}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"pattern\":"}

data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"\"*.go\"}"}

data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}

`)
					return
				}
				checkProtocolFields(t, request, `"encrypted_content":"opaque"`, `"id":"rs_1"`, `"type":"function_call_output"`, `"id":"fc_1"`, `"call_id":"call_1"`, `*.go`)
				io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"ok"}

data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}

`)
			}))
			t.Cleanup(server.Close)
			p := store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: protocol}
			if err := st.UpdateProvider(ctx, p); err != nil {
				t.Fatal(err)
			}
			settings, err := service.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir, settings.RetryMax = t.TempDir(), 0
			if err := service.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, st, modelID)
			for _, text := range []string{"find files", "continue"} {
				if err := service.Send(ctx, session.ID, text, "", nil); err != nil {
					t.Fatal(err)
				}
				waitIdleSession(t, service, session.ID)
				payload, _ := bus.last(events.NameAgentDone)
				if done, ok := payload.(events.Done); !ok || done.Error != "" || done.Content != "ok" {
					t.Fatalf("done=%+v requests=%d events=%v", payload, count.Load(), bus.names())
				}
			}
			if count.Load() != 3 {
				t.Fatalf("requests = %d, want 3", count.Load())
			}
			if protocol == config.ProtocolOpenAIResponses {
				// 第一次请求回报 7，第二次不回报。工具续调和 SQLite 回放都应使用同一锚点。
				var estimates []logEntry
				for _, entry := range readRequestLog(t, service) {
					if entry.Kind == "estimate" {
						estimates = append(estimates, entry)
					}
				}
				if len(estimates) != 3 || estimates[0].BaseTokens != 0 || estimates[1].BaseTokens != 7 || estimates[2].BaseTokens != 7 || estimates[2].Estimated != estimates[1].Estimated+3 {
					t.Fatalf("usage anchors across tool and user turns: %+v", estimates)
				}
			}
			messages, err := st.ListMessages(ctx, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) != 6 || len(messages[1].ToolCalls) != 1 || messages[1].ToolCalls[0].Replay == nil {
				t.Fatalf("messages: %+v", messages)
			}
			if messages[1].ToolCalls[0].Name != "glob" || messages[2].ToolName != "glob" || messages[2].ToolCallID != messages[1].ToolCalls[0].ID {
				t.Fatalf("glob call and result not paired: %+v / %+v", messages[1], messages[2])
			}
			raw, err := json.Marshal(messages)
			if err != nil || strings.Contains(string(raw), "opaque") || strings.Contains(string(raw), "c2ln") {
				t.Fatalf("private metadata exported: %s, %v", raw, err)
			}
			p.Protocol = config.ProtocolOpenAIChat
			if err := st.UpdateProvider(ctx, p); err != nil {
				t.Fatal(err)
			}
			history, err := service.loadHistory(ctx, session.ID)
			if err != nil || history[1].ToolCalls[0].Extra != nil {
				t.Fatalf("replay crossed protocols: %v", err)
			}
		})
	}
}

func checkProtocolFields(t *testing.T, request []byte, fields ...string) {
	t.Helper()
	for _, field := range fields {
		if !strings.Contains(string(request), field) {
			t.Errorf("missing %s in request", field)
		}
	}
}
