package chat

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

func TestSendValidatesEffectiveReasoningLevel(t *testing.T) {
	for _, tc := range []struct {
		name, explicit, session, model string
		invalid, queued                bool
	}{
		{"explicit", "high", "low", "", true, false},
		{"session", "", "high", "low", true, false},
		{"model", "", "", "high", true, false},
		{"queued-before-preset-change", "", "high", "", true, true},
		{"queued-explicit-before-preset-change", "high", "low", "", true, true},
		{"queued-override", "low", "high", "high", false, true},
		{"override-session", "low", "high", "", false, false},
		{"override-model", "low", "", "high", false, false},
		{"session-over-model", "", "low", "high", false, false},
		{"model-default", "", "", "low", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, db, _, _ := newTestService(t)
			bus := newEventBus()
			s.emitter = bus
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || gjson.GetBytes(body, "reasoning.effort").String() != "low" {
					t.Errorf("unexpected reasoning effort %q, err=%v", gjson.GetBytes(body, "reasoning.effort"), err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}}`+"\n\n")
			}))
			t.Cleanup(server.Close)
			t.Cleanup(s.Close)
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIResponses, BaseURL: server.URL}); err != nil {
				t.Fatal(err)
			}
			cfg, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cfg.WorkDir, cfg.RetryMax = t.TempDir(), 0
			if err := s.SaveSettings(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			preset := store.ModelCapabilityPreset{
				ModelID:         "test-reasoning-levels",
				Label:           "档位校验",
				Capabilities:    "text",
				ContextWindow:   64000,
				ReasoningLevels: "low,high",
			}
			if err := s.CreateModelCapabilityPreset(ctx, preset); err != nil {
				t.Fatal(err)
			}
			model, err := db.CreateModel(ctx, store.Model{ID: "level", Name: preset.ModelID, ProviderID: "p1", Capabilities: "text", ContextWindow: 64000, Reasoning: tc.model})
			if err != nil {
				t.Fatal(err)
			}
			id := newSession(t, db, model.ID).ID
			if err := s.SetSessionModel(ctx, id, model.ProviderID, model.ID, tc.session); err != nil {
				t.Fatal(err)
			}
			var files []Attachment
			if tc.invalid {
				files = []Attachment{{Name: "draft.txt", MimeType: "text/plain", Base64Data: "dGVzdA=="}}
			}
			send := func() error { return s.SendWithOptions(ctx, id, "检查", tc.explicit, "draft", files, TurnOptions{}) }
			if tc.queued {
				if _, err := s.claimRun(ctx, id); err != nil {
					t.Fatal(err)
				}
				if err := send(); err != nil || s.PendingMessages(id) != 1 {
					t.Fatalf("queue while high is supported: %v", err)
				}
			}
			preset.ReasoningLevels = "low"
			if err := s.UpdateModelCapabilityPreset(ctx, preset); err != nil {
				t.Fatal(err)
			}
			if tc.queued {
				s.finishRun(id, ctx)
			} else {
				err = send()
			}
			if tc.invalid && !tc.queued && (err == nil || !strings.Contains(err.Error(), "推理级别「high」")) {
				t.Errorf("expected synchronous reasoning error, got %v", err)
			} else if !tc.invalid && err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, s, id)
			rows, err := db.ListMessages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			current, err := db.GetSession(ctx, id)
			if err != nil || current.Reasoning != tc.session {
				t.Fatalf("session level changed to %q: %v", current.Reasoning, err)
			}
			if m, err := db.GetModel(ctx, model.ID); err != nil || m.Reasoning != tc.model {
				t.Fatalf("model level changed to %q: %v", m.Reasoning, err)
			}
			if !tc.invalid {
				if calls.Load() != 1 || len(rows) != 2 || rows[1].Content != "answer" {
					t.Fatalf("valid effort: requests=%d rows=%+v", calls.Load(), rows)
				}
				return
			}
			if _, acknowledged := bus.find(events.NameAgentUser); acknowledged || len(rows) != 0 || calls.Load() != 0 {
				t.Fatalf("invalid level: acknowledged=%t rows=%d requests=%d", acknowledged, len(rows), calls.Load())
			}
			if _, err := os.Stat(filepath.Join(s.cfg.DataDir, "attachments")); !os.IsNotExist(err) {
				t.Fatalf("invalid level reached attachment storage: %v", err)
			}
			if tc.queued {
				failure, ok := bus.find(events.NameAgentError)
				if !ok || failure.(events.Error).LocalID != "draft" || !strings.Contains(failure.(events.Error).Message, "推理级别「high」") {
					t.Fatalf("missing queued draft error: %+v", failure)
				}
			}
		})
	}
}
