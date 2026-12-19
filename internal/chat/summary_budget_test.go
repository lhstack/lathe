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
	"unicode/utf8"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestHandoffCharacterBudget(t *testing.T) {
	for _, sync := range []bool{false, true} {
		for _, recover := range []bool{false, true} {
			t.Run(fmt.Sprintf("sync=%t/recover=%t", sync, recover), func(t *testing.T) {
				ctx := t.Context()
				s, db, _, modelID := newTestService(t)
				id := newSession(t, db, modelID).ID
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						Messages []struct{ Content string } `json:"messages"`
						Stream   bool                       `json:"stream"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) < 3 || body.Stream == sync {
						t.Errorf("bad request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					n := requests.Add(1)
					instruction := body.Messages[len(body.Messages)-1].Content
					if strings.Contains(instruction, "<analysis>") || (n == 1 && !strings.Contains(instruction, "4096")) || (n == 2 && !strings.Contains(instruction, "2048")) {
						t.Errorf("unexpected summary instruction on request %d", n)
					}
					text := strings.Repeat("界", 4097)
					if n == 2 && recover {
						text = "完整交接"
					}
					if sync {
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, text)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					for _, part := range []string{text[:3], text[3:]} {
						fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"content":%q}}]}`+"\n\n", part)
					}
					io.WriteString(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
				}))
				defer server.Close()
				if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", Protocol: config.ProtocolOpenAIChat, BaseURL: server.URL}); err != nil {
					t.Fatal(err)
				}
				if err := s.SetSessionCompactionSync(ctx, id, sync); err != nil {
					t.Fatal(err)
				}
				cfg, err := s.Settings(ctx)
				if err != nil {
					t.Fatal(err)
				}
				cfg.RetryMax, cfg.RetryDelayMs, cfg.WorkDir = 1, 1, t.TempDir()
				if err := s.SaveSettings(ctx, cfg); err != nil {
					t.Fatal(err)
				}
				appendMessage(t, db, id, "u1", "user", "前情")
				appendMessage(t, db, id, "a1", "assistant", "完成")
				if _, err := db.MarkSummarized(ctx, id, "旧摘要"); err != nil {
					t.Fatal(err)
				}
				appendMessage(t, db, id, "u2", "user", "继续")
				appendMessage(t, db, id, "a2", "assistant", "新进展")
				_, compactErr := s.Compact(ctx, id)
				state, err := db.LoadSummary(ctx, id)
				if err != nil || requests.Load() != 2 {
					t.Fatalf("requests=%d, load=%v, compact=%v", requests.Load(), err, compactErr)
				}
				if recover {
					if compactErr != nil || state.SummarizedUntil != 4 || !strings.Contains(state.Summary, "完整交接") || utf8.RuneCountInString(state.Summary) > 4096 {
						t.Fatalf("invalid recovered summary: %v", compactErr)
					}
				} else if compactErr == nil || !strings.Contains(compactErr.Error(), "4096") || state.SummarizedUntil != 2 || state.Summary != "旧摘要" {
					t.Fatalf("oversize summary changed history or lacked explanation: %v", compactErr)
				}
			})
		}
	}
}
