package chat

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/store"
)

func TestWorkspaceAttachmentReadFromModelPath(t *testing.T) {
	ctx := t.Context()
	const script = "echo file-contents-42"
	encoded := base64.StdEncoding.EncodeToString([]byte(script))
	var requests atomic.Int32
	pattern := regexp.MustCompile(`path=(\.lathe/attachments/[0-9a-f-]+\.sh)\b`)
	s, id, work := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		messages := gjson.GetBytes(body, "messages")
		if requests.Add(1) == 1 {
			text := messages.Get(`#(role=="user").content`).String()
			paths := pattern.FindAllStringSubmatch(text, -1)
			if len(paths) != 2 || paths[0][1] == paths[1][1] || strings.Contains(text, script) || strings.Contains(text, encoded) || strings.Contains(text, ".bin") {
				t.Errorf("incorrect workspace paths: %s", text)
				w.WriteHeader(400)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			args := fmt.Sprintf(`{"path":%q}`, paths[0][1])
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"read-file","type":"function","function":{"name":"read","arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", args)
			return
		}
		if got := messages.Get(`#(role=="tool").content`).String(); !strings.Contains(got, script) {
			t.Errorf("read did not return the actual script: %s", got)
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "ok", 1000)
	})
	files := []Attachment{{Name: "download_models.sh", Base64Data: encoded}, {Name: "download_models.sh", Base64Data: "YQ=="}}
	if _, err := s.SaveComposerDraft(ctx, id, DraftChange{Files: files, ReplaceFiles: true}); err != nil {
		t.Fatal(err)
	}
	_, release, err := s.beginRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SendTracked(ctx, id, "读取第一个脚本", "", "file-queue", files, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(work, ".lathe", "attachments")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("draft or pending queue wrote workspace files", err)
	}
	release()
	s.finishRun(id, ctx)
	checkContextDone(t, s, id)
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil || requests.Load() != 2 || len(rows) < 1 || len(rows[0].Attachments) != 2 {
		t.Fatal("missing queued attachments", err)
	}
	item := rows[0].Attachments[0]
	if err := os.WriteFile(filepath.Join(work, item.WorkspacePath), []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := s.files.Read(item); err != nil || string(data) != script {
		t.Fatal("workspace edits modified the original", err)
	}
}

func TestWorkspaceAttachmentFailureCleansBatch(t *testing.T) {
	ctx := t.Context()
	s, id, work := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected model request after attachment failure")
	})
	file := []Attachment{{Name: "notes.txt", Base64Data: "YQ=="}}
	d := steeringDelivery{service: s, id: id}
	_, err := d.appendInputs(ctx, 1, []QueuedMessage{{Files: file}, {Files: []Attachment{{Name: "broken.txt", Base64Data: "!"}}}})
	if err == nil {
		t.Fatal("invalid batch succeeded")
	}
	dir := filepath.Join(work, ".lathe", "attachments")
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("failed steering batch retained workspace files", entries, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, dir); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	if err := s.Send(ctx, id, "", "", file); err == nil || !strings.Contains(err.Error(), ".lathe/attachments") {
		t.Fatal("symlink accepted or unclear failure", err)
	}
	for _, path := range []string{outside, filepath.Join(s.cfg.DataDir, "attachments")} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) != 0 {
			t.Fatal("unexpected files", entries, err)
		}
	}
	if rows, err := s.store.ListMessages(ctx, id); err != nil || len(rows) != 0 {
		t.Fatal("failed message saved", err)
	}
}

func TestLegacyAttachmentDoesNotAdvertisePrivatePath(t *testing.T) {
	text := withAttachmentList("", []store.Attachment{{Name: "old.txt", Path: "attachments/old.bin"}})
	if strings.Contains(text, "path=") || !strings.Contains(text, "重新发送") {
		t.Fatal("legacy attachment advertises nonexistent file", text)
	}
}

func TestMediaAttachmentWorkspaceReplay(t *testing.T) {
	ctx := t.Context()
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	files := []Attachment{
		{Name: "image", MimeType: "image/png", Base64Data: png},
		{Name: "recording.webm", MimeType: "audio/webm", Base64Data: "YWJj"},
		{Name: "video.bin", MimeType: "video/mp4", Base64Data: "YWJjZA=="},
	}
	var requests atomic.Int32
	s, id, work := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		if n <= 2 && strings.Contains(string(body), png) {
			t.Error("image injected without a tool call")
		}
		if n == 2 {
			original := gjson.GetBytes(body, `messages.#(role=="user").content`).String()
			match := regexp.MustCompile(`path=(\.lathe/attachments/[0-9a-f-]+\.png)，工具=read_img`).FindStringSubmatch(original)
			if len(match) != 2 {
				t.Errorf("second turn did not receive workspace image path: %s", original)
				w.WriteHeader(400)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			args := fmt.Sprintf(`{"path":%q}`, match[1])
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"image-again","type":"function","function":{"name":"read_img","arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", args)
			return
		}
		if n == 3 && !strings.Contains(string(body), png) {
			t.Error("read_img did not inject the workspace image in the second turn")
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "ok", 300)
	})
	model, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	model.Capabilities = "text,image,audio,video"
	if err := s.store.UpdateModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, id, "保存附件", "", files); err != nil {
		t.Fatal(err)
	}
	checkContextDone(t, s, id)
	rows, err := s.store.ListMessages(ctx, id)
	if err != nil || len(rows) == 0 || len(rows[0].Attachments) != len(files) {
		t.Fatal("missing stored media metadata", err)
	}
	current := s.turnAttachments(ctx, id, rows[0].Seq)
	if current == nil {
		t.Fatal("missing current attachments")
	}
	// 不提供任何本轮附件，只通过工作区解析持久化的路径。
	readers := media.Tools([]string{config.CapabilityImage, config.CapabilityAudio, config.CapabilityVideo}, media.Options{Workspace: workspaceReader{workDir: work}})
	for i, item := range rows[0].Attachments {
		path := item.WorkspacePath
		if got, ok := current.AttachmentByPath(path); !ok || got.ID != item.ID {
			t.Fatalf("current attachment lookup failed for %s", path)
		}
		if !strings.HasPrefix(path, ".lathe/attachments/") || !strings.HasSuffix(path, []string{".png", ".weba", ".mp4"}[i]) {
			t.Fatalf("unusable path: %q", path)
		}
		if data, err := os.ReadFile(filepath.Join(work, path)); err != nil || base64.StdEncoding.EncodeToString(data) != files[i].Base64Data {
			t.Fatal("media copy differs from upload", err)
		}
		reader := findTool(t, readers, toolNameForMime(item.MimeType))
		out, err := reader.Run(ctx, fmt.Sprintf(`{"path":%q}`, path))
		if err != nil || !strings.Contains(out, "已读取") || !strings.Contains(out, item.MimeType) {
			t.Fatalf("workspace tool %s: %s %v", reader.Name, out, err)
		}
	}
	if err := s.Send(ctx, id, "再读一次图片", "", nil); err != nil {
		t.Fatal(err)
	}
	checkContextDone(t, s, id)
	if requests.Load() != 3 {
		t.Fatalf("unexpected request count: %d", requests.Load())
	}
}

func TestMediaAttachmentVideoAbovePreviewLimit(t *testing.T) {
	work := t.TempDir()
	file := filepath.Join(work, "video.mp4")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{config.MaxVideoBytes, config.MaxVideoBytes + 1} {
		if err := os.Truncate(file, size); err != nil {
			t.Fatal(err)
		}
		got, err := (workspaceReader{workDir: work}).ReadRaw("video.mp4")
		if err != nil || got.Truncated != (size > config.MaxVideoBytes) || len(got.Data) != config.MaxVideoBytes {
			t.Fatalf("video size %d: read=%d truncated=%v err=%v", size, len(got.Data), got.Truncated, err)
		}
	}
}
