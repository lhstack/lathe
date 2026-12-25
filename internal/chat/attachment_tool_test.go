package chat

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestOrdinaryAttachmentIsMetadataOnly(t *testing.T) {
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
		calls.Add(1)
		for _, want := range []string{"notes.txt", "record.wav", "clip.mp4", "arch.zip", "attachments/", "普通文件仅提供元数据", "工具=read_audio", "工具=read_video"} {
			if !strings.Contains(body, want) {
				t.Errorf("initial request missing %q", want)
			}
		}
		for _, forbidden := range append([]string{text, "read_attachment", "list_background_tasks"}, managementToolNames...) {
			if strings.Contains(body, forbidden) {
				t.Errorf("unexpected tool or attachment content %q", forbidden)
			}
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
	if err != nil || calls.Load() != 1 || len(messages) != 2 || len(messages[0].Attachments) != len(files) || messages[1].Content != "ok" {
		t.Fatalf("requests=%d messages=%d err=%v", calls.Load(), len(messages), err)
	}
	replay, err := s.toSchemaMessage(messages[0])
	if err != nil || len(replay.UserInputMultiContent) != 0 || strings.Contains(replay.Content, text) || strings.Contains(replay.Content, encoded) || strings.Contains(replay.Content, "read_attachment") || !strings.Contains(replay.Content, "notes.txt") {
		t.Fatalf("user message replay must only contain metadata: %v", err)
	}
	for _, file := range messages[0].Attachments {
		if !strings.HasPrefix(file.WorkspacePath, ".lathe/attachments/") || !strings.Contains(replay.Content, "path="+file.WorkspacePath) || strings.Contains(replay.Content, "path="+file.Path) {
			t.Fatal("every attachment must advertise only its workspace path", replay.Content)
		}
	}
}

func TestMediaAttachmentLookupIsTurnScoped(t *testing.T) {
	ctx := t.Context()
	s, db, _, modelID := newTestService(t)
	id := newSession(t, db, modelID).ID
	items, err := s.saveAttachments([]Attachment{
		{Name: "previous.png", MimeType: "image/png", Base64Data: "YQ=="},
		{Name: "image.png", MimeType: "image/png", Base64Data: "Yg=="},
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
	if current == nil {
		t.Fatal("missing current turn attachments")
	}
	for _, path := range []string{items[0].Path, "previous.png", "../image.png"} {
		if _, ok := current.AttachmentByPath(path); ok {
			t.Errorf("unexpected attachment: %s", path)
		}
	}
	item, ok := current.AttachmentByPath("image.png")
	if !ok || item.Path != items[1].Path {
		t.Fatal("current attachment missing")
	}
}

func TestSystemToolDefaultsAndExplicitOptIn(t *testing.T) {
	ctx := t.Context()
	s, db, _, m := newTestService(t)
	id := newSession(t, db, m).ID
	info, err := s.RuntimeInfo(ctx, id)
	if err != nil || len(info.Preferences.DisabledTools) != 8 {
		t.Fatalf("default preferences: %+v %v", info.Preferences, err)
	}
	p := info.Preferences
	for _, name := range []string{"read_img", "read_audio", "read_video", "read_attachment", "list_background_tasks"} {
		p.DisabledTools = []string{name}
		if slices.Contains(info.SystemTools, name) || s.SaveSessionPreferences(ctx, id, p) == nil {
			t.Errorf("configurable: %s", name)
		}
	}
	for _, disabled := range [][]string{{}, {"read_img", "bash", "read_attachment"}} {
		p.DisabledTools = disabled
		if err := db.SetSessionPreferences(ctx, id, p); err != nil {
			t.Fatal(err)
		}
		got, err := s.RuntimeInfo(ctx, id)
		if err != nil || len(got.Preferences.DisabledTools) != min(1, len(disabled)) || (len(disabled) > 0 && got.Preferences.DisabledTools[0] != "bash") {
			t.Fatalf("saved preferences: %+v %v", got.Preferences, err)
		}
	}
}
