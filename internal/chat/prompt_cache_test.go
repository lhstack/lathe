package chat

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestCompatibilityInstructionTokenEstimate(t *testing.T) {
	creds := provider.Credentials{Responses: config.ResponsesOptions{InstructionMode: config.InstructionCompat}}
	for _, text := range []string{"规则", strings.Repeat("长提示词", 4096) + "abc"} {
		_, extra := conversationModel(nil, creds, provider.RetryPolicy{}, text)
		got := agent.EstimateMessageTokens(schema.SystemMessage(text)) + extra
		want := agent.EstimateMessageTokens(schema.UserMessage(provider.InstructionPrefix + text))
		if got != want {
			t.Fatalf("instruction budget = %d, want %d", got, want)
		}
	}
	if _, extra := conversationModel(nil, creds, provider.RetryPolicy{}, " "); extra != 0 {
		t.Fatal("blank system message consumed extra budget")
	}
}

func TestPromptCacheKeyBySessionAndPurpose(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	s.emitter = newEventBus() // 工具事件与用量更新可能并发到达。
	defer s.Close()
	first := newSession(t, db, modelID)
	second, err := db.CreateSession(ctx, store.Session{
		ID: "second", Title: "第二个会话", ProviderID: first.ProviderID, ModelID: modelID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 第一轮包含一次工具调用，第二轮沿用同一前缀，再切换会话和调用用途。
	deviceID := testDeviceID(t, s)
	chatKey := promptCacheKey(deviceID, first.ID, "chat")
	want := []string{
		chatKey, chatKey, chatKey,
		promptCacheKey(deviceID, second.ID, "chat"), promptCacheKey(deviceID, first.ID, "subagent"),
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Key      string `json:"prompt_cache_key"`
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		n := int(requests.Add(1))
		if n > len(want) || body.Key != want[n-1] {
			t.Errorf("request %d: cache key %q, expected sequence %v", n, body.Key, want)
		}
		if len(body.Messages) == 0 || body.Messages[0].Role != "developer" || body.Messages[0].Content == "" {
			t.Errorf("request %d: missing leading developer instruction", n)
		}
		for i, msg := range body.Messages {
			if msg.Role == "system" || (i > 0 && msg.Role == "developer") {
				t.Errorf("request %d: duplicate or misplaced instruction at %d", n, i)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_glob","type":"function","function":{"name":"glob","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	if err := db.UpdateProvider(ctx, store.Provider{
		ID: first.ProviderID, Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIChat,
		Responses: config.ResponsesOptions{InstructionMode: config.InstructionDeveloper},
	}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.RetryMax = t.TempDir(), 0
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first.ID, first.ID, second.ID} {
		if err := s.Send(ctx, id, "test", "", nil); err != nil {
			t.Fatal(err)
		}
		checkContextDone(t, s, id)
	}

	def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "helper", ProviderID: first.ProviderID, ModelID: modelID, Instruction: "child"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionSubAgents(ctx, first.ID, []string{def.ID}); err != nil {
		t.Fatal(err)
	}
	target := taskTarget{service: s, sessionID: first.ID}
	for _, tool := range s.subAgentTools(ctx, target, settings.WorkDir, "", settings) {
		if tool.Name != "run_subagent" {
			continue
		}
		result, err := tool.Run(ctx, `{"name":"helper","prompt":"test"}`)
		if err != nil || !strings.HasSuffix(result, "\nok") {
			t.Fatalf("subagent: result=%q err=%v", result, err)
		}
		if got := int(requests.Load()); got != len(want) {
			t.Fatalf("requests = %d, want %d", got, len(want))
		}
		return
	}
	t.Fatal("run_subagent not registered")
}

func testDeviceID(t *testing.T, s *Service) string {
	t.Helper()
	id, err := s.cfg.DeviceID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPromptCacheDigestIsolation(t *testing.T) {
	const device, session = "device-one", "same-session-id"
	seen := make(map[string]bool)
	for _, tc := range []struct{ device, session, purpose string }{
		{device, session, "chat"},
		{"device-two", session, "chat"},
		{device, "another-session", "chat"},
		{device, session, "subagent"},
		{device, session, "summary"},
	} {
		key := promptCacheKey(tc.device, tc.session, tc.purpose)
		digest, ok := strings.CutPrefix(key, "lathe:"+tc.purpose+":")
		raw, err := base64.RawURLEncoding.DecodeString(digest)
		if !ok || err != nil || len(raw) != 32 || len(key) > 64 || strings.Contains(key, tc.device) || strings.Contains(key, tc.session) {
			t.Fatalf("invalid or identifying cache key for %+v: %q", tc, key)
		}
		if seen[digest] {
			t.Fatalf("reused digest for %+v", tc)
		}
		seen[digest] = true
	}
}

func TestDeviceIDFailureOnlyBlocksOpenAI(t *testing.T) {
	// 目录不能被读取为设备标识文件。构造模型时就应阻止使用旧键或空键发请求。
	s := &Service{cfg: &config.Config{DeviceIDPath: t.TempDir()}}
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolAnthropic, config.ProtocolGemini} {
		creds := provider.Credentials{Protocol: protocol, ProviderName: "test", ModelName: "test", APIKey: "test"}
		_, err := s.newSessionModel(t.Context(), creds, "s1", "chat")
		if protocol == config.ProtocolOpenAIChat || protocol == config.ProtocolOpenAIResponses {
			if err == nil || !strings.Contains(err.Error(), "设备标识") {
				t.Errorf("%s: expected device error, got %v", protocol, err)
			}
		} else if err != nil {
			t.Errorf("%s: %v", protocol, err)
		}
	}
	mock := provider.Credentials{ProviderName: provider.MockProviderName, ModelName: provider.MockModelName}
	if _, err := s.newSessionModel(t.Context(), mock, "s1", "chat"); err != nil {
		t.Fatal(err)
	}
}

func TestRegeneratePreservesAnswerOnDeviceError(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses} {
		t.Run(protocol, func(t *testing.T) {
			ctx := t.Context()
			s, db, _, modelID := newTestService(t)
			defer s.Close()
			session := newSession(t, db, modelID)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); http.Error(w, "unexpected request", 400) }))
			defer server.Close()
			if err := db.UpdateProvider(ctx, store.Provider{ID: session.ProviderID, Name: "test", BaseURL: server.URL, Protocol: protocol}); err != nil {
				t.Fatal(err)
			}
			question := appendMessage(t, db, session.ID, "q", "user", "问题")
			answer := appendMessage(t, db, session.ID, "a", "assistant", "保留这条回复")
			if err := os.WriteFile(s.cfg.DeviceIDPath, []byte("broken"), 0600); err != nil {
				t.Fatal(err)
			}
			err := s.RegenerateWithOptions(ctx, session.ID, TurnOptions{ExpectedUserID: question.ID})
			if err == nil || !strings.Contains(err.Error(), "设备标识") {
				t.Fatalf("expected synchronous device error, got %v", err)
			}
			rows, err := db.ListMessages(ctx, session.ID)
			if err != nil || len(rows) != 2 || rows[1].ID != answer.ID || rows[1].Content != answer.Content || rows[0].Error != "" || calls.Load() != 0 || s.IsRunning(session.ID) {
				t.Fatalf("regenerate changed history or left work running: %+v %v requests=%d", rows, err, calls.Load())
			}
		})
	}
}
