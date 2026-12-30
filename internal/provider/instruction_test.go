package provider

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func TestUserInstructionRequiresExplicitCompatibility(t *testing.T) {
	for _, protocol := range config.Protocols() {
		for _, target := range []struct{ provider, model string }{
			{"gateway", config.DeepSeekFlash}, {"test", "deepseek-v4.1-flash"},
			{"other", "custom-model"}, {MockProviderName, MockModelName},
		} {
			c := Credentials{ProviderName: target.provider, ModelName: target.model, Protocol: protocol}
			for _, mode := range []string{"", config.InstructionNative, config.InstructionDeveloper, config.InstructionCompat} {
				c.Responses.InstructionMode = mode
				wantPrefix := ""
				if mode == config.InstructionCompat {
					wantPrefix = InstructionPrefix
				}
				if c.usesUserInstructions() != (mode == config.InstructionCompat) || c.UserInstructionPrefix() != wantPrefix {
					t.Errorf("%s/%s/%s: unexpected instruction policy for mode %q", protocol, target.provider, target.model, mode)
				}
			}
		}
	}
	opts := config.ResponsesOptions{InstructionMode: config.InstructionCompat}
	summary := Credentials{Responses: opts, Compaction: true}
	if !summary.usesUserInstructions() || summary.UserInstructionPrefix() != "" {
		t.Error("compatible summaries must not inherit the chat prefix")
	}
}

func TestUserInstructionRemovesSystemFieldsAndReplaysOnce(t *testing.T) {
	m := &instructionModel{firstRole: schema.User, prefix: InstructionPrefix}
	input := []*schema.Message{
		schema.SystemMessage("rules"),
		schema.UserMessage("past summary"),
		schema.SystemMessage("historical context"),
		schema.UserMessage("task"),
		schema.ToolMessage("output", "call"),
	}
	for i := 0; i < 2; i++ {
		got := m.requestInput(input)
		if len(got) != len(input) || got[0].Role != schema.User || got[0].Content != InstructionPrefix+"rules" ||
			got[1] != input[1] || got[2].Role != schema.User || got[2].Content != input[2].Content || got[3] != input[3] || got[4] != input[4] {
			t.Fatalf("unexpected compatibility input: %#v", got)
		}
		for _, msg := range got {
			if msg != nil && msg.Role == schema.System {
				t.Fatal("compatibility input retained a system message")
			}
		}
	}
	if input[0].Role != schema.System || input[0].Content != "rules" || input[2].Role != schema.System || input[2].Content != "historical context" {
		t.Fatal("compatibility conversion modified agent history")
	}
	noRules := []*schema.Message{schema.UserMessage("task")}
	if got := m.requestInput(noRules); len(got) != 1 || got[0] != noRules[0] {
		t.Fatal("input without system messages should be passed through")
	}
	emptySystem := []*schema.Message{schema.SystemMessage(" \n "), schema.UserMessage("task")}
	got := m.requestInput(emptySystem)
	if len(got) != 1 || got[0] != emptySystem[1] {
		t.Fatalf("compatibility input retained an empty system message: %#v", got)
	}
}

func TestUserInstructionRetryAfterToolBinding(t *testing.T) {
	cm := &instructionModel{ToolCallingChatModel: newFlaky(1), firstRole: schema.User, prefix: InstructionPrefix}
	attempts := 0
	policy := RetryPolicy{Max: 1, Observe: func(attempt int, messages []*schema.Message, tools []*schema.ToolInfo) func(AttemptUsage, error) {
		attempts++
		if len(tools) != 1 || len(messages) != 2 || messages[0].Role != schema.User || messages[0].Content != InstructionPrefix+"rules" || messages[1].Content != "question" {
			t.Errorf("attempt %d did not see exactly one converted instruction", attempt)
		}
		return nil
	}}
	bound, err := WithRetry(cm, policy).WithTools([]*schema.ToolInfo{{Name: "read"}})
	if err != nil {
		t.Fatal(err)
	}
	input := []*schema.Message{schema.SystemMessage("rules"), schema.UserMessage("question")}
	if _, err := bound.Generate(t.Context(), input); err != nil || attempts != 2 || input[0].Role != schema.System {
		t.Fatalf("attempts=%d, error=%v", attempts, err)
	}
}

func TestDeveloperInstructionDoesNotPromoteHistory(t *testing.T) {
	m := &instructionModel{firstRole: RoleDeveloper}
	input := []*schema.Message{schema.SystemMessage("rules"), schema.UserMessage("question"), schema.SystemMessage("old summary"), schema.ToolMessage("result", "id")}
	got := m.requestInput(input)
	if len(got) != 4 || got[0].Role != "developer" || got[0].Content != "rules" || got[1] != input[1] ||
		got[2].Role != schema.User || got[2].Content != "old summary" || got[3] != input[3] {
		t.Fatalf("unexpected developer input: %+v", got)
	}
	if again := m.requestInput(got); len(again) != 4 || again[0] != got[0] || input[0].Role != schema.System || input[2].Role != schema.System {
		t.Fatal("developer conversion duplicated instructions or modified the source messages")
	}
	input[0] = schema.SystemMessage(" \n")
	if got := m.requestInput(input); len(got) != 3 || got[0] != input[1] || got[1].Role != schema.User {
		t.Fatal("empty instructions must not promote historical text")
	}
}

// 通过实际 Chat SDK 请求本地网关。同步与流式各失败一次，确保绑定工具和重试都保留首条指令。
func TestChatInstructionRequests(t *testing.T) {
	for _, tc := range []struct{ name, mode, role, text string }{
		{"legacy", "", "system", "rules"},
		{"native", config.InstructionNative, "system", "rules"},
		{"developer", config.InstructionDeveloper, "developer", "rules"},
		{"compat", config.InstructionCompat, "user", InstructionPrefix + "rules"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				body := gjson.ParseBytes(raw)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || body.Get("stream").Bool() != (n > 2) ||
					body.Get("instructions").Exists() || body.Get("input").Exists() || body.Get("prompt_cache_retention").Exists() ||
					body.Get("tools.0.function.name").Str != "read" || body.Get("prompt_cache_key").Str != "fixture" {
					t.Errorf("request %d: unexpected Chat envelope: %s %s", n, r.URL.Path, raw)
				}
				if body.Get("messages.#").Int() != 2 || body.Get("messages.0.role").Str != tc.role || body.Get("messages.0.content").Str != tc.text ||
					body.Get("messages.1.role").Str != "user" || body.Get("messages.1.content").Str != "question" {
					t.Errorf("request %d: unexpected messages: %s", n, body.Get("messages"))
				}
				if n%2 == 1 {
					http.Error(w, "retry", http.StatusBadGateway)
					return
				}
				if n > 2 {
					writeRetryTestReply(w, config.ProtocolOpenAIChat)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
			}))
			defer server.Close()
			cm, err := NewChatModel(t.Context(), Credentials{
				Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL + "/v1", APIKey: "fixture", ModelName: "custom-model", PromptCacheKey: "fixture",
				Responses: config.ResponsesOptions{InstructionMode: tc.mode, Transport: config.TransportWS, CacheTTL: "12h", Diagnostics: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			observed := 0
			policy := RetryPolicy{Max: 1, Observe: func(attempt int, msgs []*schema.Message, tools []*schema.ToolInfo) func(AttemptUsage, error) {
				observed++
				if len(tools) != 1 || len(msgs) != 2 || string(msgs[0].Role) != tc.role || msgs[0].Content != tc.text {
					t.Errorf("attempt %d: observed input differs from wire", attempt)
				}
				return nil
			}}
			bound, err := WithRetry(cm, policy).WithTools([]*schema.ToolInfo{{Name: "read", ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{})}})
			if err != nil {
				t.Fatal(err)
			}
			input := []*schema.Message{schema.SystemMessage("rules"), schema.UserMessage("question")}
			if reply, err := bound.Generate(t.Context(), input); err != nil || reply.Content != "ok" {
				t.Fatalf("sync: %+v, %v", reply, err)
			}
			stream, err := bound.Stream(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if reply, err := stream.Recv(); err != nil || reply.Content != "ok" {
				t.Fatalf("stream: %+v, %v", reply, err)
			}
			if _, err := stream.Recv(); err != io.EOF || calls.Load() != 4 || observed != 4 || input[0].Role != schema.System || input[0].Content != "rules" {
				t.Fatalf("end: %v calls=%d observed=%d input=%+v", err, calls.Load(), observed, input)
			}
		})
	}
}
