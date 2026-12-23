package reqlog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptLoggerWritesPromptAndRedactsMedia(t *testing.T) {
	dir := t.TempDir()
	logger := New(filepath.Join(dir, "logs"))
	logger.WritePrompt(PromptEntry{
		SessionID: "session-1",
		Purpose:   "chat",
		Protocol:  "deepseek-responses",
		Model:     "deepseek-chat",
	}, []byte(`{"instructions":"只报告有证据的问题","input":[{"role":"user","content":"执行任务"},{"type":"input_image","image_url":"data:image/png;base64,QUJDREVGRw=="}]}`))

	files, err := filepath.Glob(filepath.Join(dir, "logs", "prompts-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("prompt log files = %v, %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "QUJDREVGRw==") || !strings.Contains(string(raw), "只报告有证据的问题") {
		t.Fatalf("prompt log did not preserve text and redact media: %s", raw)
	}
	var entry PromptEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	if entry.SessionID != "session-1" || entry.Purpose != "chat" || entry.Model != "deepseek-chat" {
		t.Fatalf("entry metadata = %+v", entry)
	}
	if mode := fileMode(t, files[0]); mode.Perm() != 0o600 {
		t.Fatalf("prompt log mode = %o, want 600", mode.Perm())
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}
