package chat

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestOrdinaryAttachmentOnlyReadOnDemand(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	id := newSession(t, db, modelID).ID
	const text = "本轮文件独有内容-42"
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := string(raw)
		if strings.Contains(body, encoded) || strings.Contains(body, ";base64,") {
			t.Error("base64 leaked into the model request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			for _, want := range []string{"notes.txt", "record.wav", "clip.mp4", "arch.zip", "attachments/", `"name":"read_attachment"`} {
				if !strings.Contains(body, want) {
					t.Errorf("initial request missing %q", want)
				}
			}
			if strings.Contains(body, text) {
				t.Error("content was sent before tool invocation")
			}
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_attachment","arguments":"{\"path\":\"notes.txt\"}"}]}}`+"\n\n")
			return
		}
		if !strings.Contains(body, text) || !strings.Contains(body, "function_call_output") {
			t.Error("text missing from tool result")
		}
		io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}`+"\n\n")
	}))
	defer server.Close()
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
	files := []Attachment{
		{Name: "notes.txt", Base64Data: encoded},
		{Name: "record.wav", MimeType: "audio/wav", Base64Data: "YQ=="},
		{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YQ=="},
		{Name: "arch.zip", MimeType: "application/zip", Base64Data: "AAE="},
	}
	if err := s.Send(ctx, id, "", "", files); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	messages, err := db.ListMessages(ctx, id)
	if err != nil || calls.Load() != 2 || len(messages) != 4 || len(messages[0].Attachments) != len(files) || messages[3].Content != "ok" {
		t.Fatalf("requests=%d messages=%d err=%v", calls.Load(), len(messages), err)
	}
	replay, err := s.toSchemaMessage(messages[0])
	if err != nil || len(replay.UserInputMultiContent) != 0 || strings.Contains(replay.Content, text) || strings.Contains(replay.Content, encoded) || !strings.Contains(replay.Content, "notes.txt") {
		t.Fatalf("user message replay must only contain metadata: %v", err)
	}
}

func TestAttachmentReaderIsBoundedAndTurnScoped(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	id := newSession(t, db, modelID).ID
	items, err := s.saveAttachments([]Attachment{
		{Name: "previous.txt", Base64Data: "YQ=="},
		{Name: "log.txt", Base64Data: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("字", 12000) + "末尾"))},
		{Name: "report.pdf", MimeType: "application/pdf", Base64Data: "JVBERi0="},
		{Name: "blob", Base64Data: "AAEC"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, group := range [][]store.Attachment{items[:1], items[1:]} {
		if _, err := db.AppendMessage(ctx, store.Message{ID: fmt.Sprintf("u%d", i), Role: "user", SessionID: id, Attachments: group}); err != nil {
			t.Fatal(err)
		}
	}
	current := s.turnAttachments(ctx, id, 2)
	if current == nil || !current.hasOrdinaryFile() {
		t.Fatal("missing current turn attachments")
	}
	for _, tc := range []struct{ path, want string }{
		{items[0].Path, "未找到本轮附件"}, {"../log.txt", "未找到本轮附件"},
		{"report.pdf", "二进制"}, {"blob", "二进制"}, {items[1].Path, "offset=12000"},
	} {
		out, err := current.readText(ctx, fmt.Sprintf(`{"path":%q}`, tc.path))
		if err != nil || !strings.Contains(out, tc.want) || strings.Contains(out, "末尾") {
			t.Fatalf("unexpected result for %q: %v", tc.path, err)
		}
	}
	out, err := current.readText(ctx, `{"path":"log.txt","offset":12000}`)
	if out != "末尾" || err != nil {
		t.Fatalf("wrong next page: %q, %v", out, err)
	}
}
