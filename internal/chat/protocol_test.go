package chat

import (
	"encoding/json"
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
	for _, mode := range []string{config.InstructionNative, config.InstructionCompat} {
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
				if mode == config.InstructionCompat {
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
