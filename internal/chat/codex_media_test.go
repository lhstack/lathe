package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/attachments"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func codexRecording() Attachment {
	return Attachment{Name: "sound.wav", MimeType: "audio/wav", Base64Data: "data:audio/wav;base64,YXVkaW8="}
}

// One silent 24 kHz PCM16 sample.
const tinyWAV = "UklGRiYAAABXQVZFZm10IBAAAAABAAEAwF0AAIC7AAACABAAZGF0YQIAAAAAAA=="

func TestCodexNativeAudioOnly(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	f.check(f.s.Send(f.ctx, "main", "", "", []Attachment{
		{Name: "a.wav", MimeType: "audio/x-wav", Base64Data: tinyWAV}, codexRecording(),
	}))
	f.wait("main", "audio-only")
}

func TestCodexAudioOnFirstReceipt(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	previous := f.s.emitter
	f.s.emitter = queueHook(func(name string, payload any) {
		previous.Emit(name, payload)
		if user, ok := payload.(events.User); ok && user.Content == "audio-live" {
			video := Attachment{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YWJj"}
			if err := f.s.SendQueued(f.ctx, "main", "bad", "", []Attachment{video}, true); err == nil {
				t.Fatal("video accepted before binding Codex")
			}
			f.check(f.s.SendQueued(f.ctx, "main", "补充录音", "", []Attachment{codexRecording()}, true))
		}
	})
	f.run("main", "audio-live")
}

func TestCodexIsolatedDebugNativeAudio(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	agent, err := f.s.SaveSubAgent(f.ctx, store.SubAgent{Name: "audio-debug", ProviderID: "p1", ModelID: "cap-audio", Instruction: "Listen"})
	f.check(err)
	bus := newEventBus()
	f.s.emitter = bus
	req := SubagentDebugRequest{AgentID: agent.ID, Prompt: "听音频", Files: []Attachment{{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YWJj"}}}
	if _, err := f.s.StartSubagentDebug(f.ctx, "main", req); err == nil || !strings.Contains(err.Error(), "视频") {
		t.Fatalf("expected video rejection before debug: %v", err)
	}
	req.Files = []Attachment{codexRecording()}
	start, err := f.s.StartSubagentDebug(f.ctx, "main", req)
	f.check(err)
	last := waitForDebug(t, bus, start.ID, "success", "native audio")
	if len(last.Tools) != 0 {
		t.Fatal("native debug audio produced tool cards")
	}
}

func (f *codexFixture) selectAudio() {
	f.t.Helper()
	m, err := f.db.CreateModel(f.ctx, store.Model{ID: "cap-audio", ProviderID: "p1", Name: "gpt-6.3-astra", Capabilities: "image,audio"})
	f.check(err)
	f.check(f.s.SetSessionModel(f.ctx, "main", "p1", m.ID, ""))
}

func TestCodexNativeMediaRejectedBeforeCommit(t *testing.T) {
	f := newCodexFixture(t)
	reject := func(file Attachment, want string) {
		t.Helper()
		err := f.s.Send(f.ctx, "main", "bad", "", []Attachment{file})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected %s before starting, got %v", want, err)
		}
		rows, err := f.db.ListMessages(f.ctx, "main")
		f.check(err)
		if len(rows) != 0 || len(f.s.QueuedMessages("main")) != 0 {
			t.Fatal("invalid attachment persisted or queued")
		}
	}
	reject(codexRecording(), "音频")
	f.selectAudio()
	reject(Attachment{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YWJj"}, "视频")
	reject(Attachment{Name: "clip.mov", MimeType: "application/octet-stream", Base64Data: "YWJj"}, "视频")
	reject(Attachment{Name: "audio.flac", MimeType: "audio/flac", Base64Data: "YWJj"}, "格式")
}

func TestCodexNativeAudioSteering(t *testing.T) {
	for _, id := range []string{"audio-live", "audio-tool"} {
		t.Run(id, func(t *testing.T) {
			f := newCodexFixture(t)
			f.selectAudio()
			f.check(f.s.Send(f.ctx, "main", id, "", nil))
			var ask events.Ask
			f.until(func(event any) bool {
				switch v := event.(type) {
				case events.Ask:
					ask = v
					return id == "audio-tool"
				case events.Usage:
					return id == "audio-live"
				}
				return false
			})
			if id == "audio-live" {
				// Changing the next model must not change the active turn's audio capability.
				f.check(f.s.SetSessionModel(f.ctx, "main", "p1", "fixture", ""))
				if err := f.s.Send(f.ctx, "main", "next", "", []Attachment{codexRecording()}); err == nil {
					t.Fatal("next turn incorrectly used the active model's capability")
				}
			}
			video := Attachment{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YWJj"}
			if err := f.s.SendQueued(f.ctx, "main", "bad", "", []Attachment{video}, true); err == nil {
				t.Fatal("video steer accepted")
			}
			f.check(f.s.SendQueued(f.ctx, "main", "补充录音", "", []Attachment{codexRecording()}, true))
			if id == "audio-tool" {
				f.check(f.s.ResolveAsk(f.ctx, ask.RequestID, "yes"))
			}
			f.wait("main", id)
			rows, err := f.db.ListMessages(f.ctx, "main")
			f.check(err)
			var found int
			for _, row := range rows {
				if row.Role == store.RoleSteer && row.Content == "补充录音" && len(row.Attachments) == 1 {
					found++
				}
			}
			if found != 1 {
				t.Fatalf("expected one audio steer, got %d", found)
			}
		})
	}
}

func TestCodexQueuedAudioAndRegeneration(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	f.run("main", "anchor")
	_, err := f.s.claimRun(f.ctx, "main")
	f.check(err)
	f.check(f.s.SendWithOptions(f.ctx, "main", "draft", "", "queued", nil, TurnOptions{}))
	f.check(f.s.EditQueued(f.ctx, "main", "queued", "audio-redo", []Attachment{codexRecording()}))
	video := Attachment{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YWJj"}
	if err := f.s.EditQueued(f.ctx, "main", "queued", "replaced", []Attachment{video}); err == nil {
		t.Fatal("queue editor accepted video")
	}
	f.s.finishRun("main", f.ctx)
	f.wait("main", "redo")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 4 || rows[2].Content != "audio-redo" || len(rows[2].Attachments) != 1 {
		t.Fatal("invalid queue edit replaced the original audio message")
	}
	file := rows[2].Attachments[0]
	// A workspace copy can be edited; explicit regeneration uses the stored original.
	f.check(os.WriteFile(filepath.Join(f.work, file.WorkspacePath), []byte("changed"), 0600))
	f.check(f.s.Regenerate(f.ctx, "main"))
	f.wait("main", "redone")
	rows, err = f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 4 || rows[3].Content != "ok-redone" {
		t.Fatal("native audio regeneration did not replace the reply")
	}
	path, err := f.s.AttachmentPath(file.Path)
	f.check(err)
	f.check(os.Rename(path, path+".missing"))
	if err := f.s.Regenerate(f.ctx, "main"); err == nil || !strings.Contains(err.Error(), "读取音频附件") {
		t.Fatalf("missing audio did not stop regeneration: %v", err)
	}
	after, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(after) != len(rows) || after[3].ID != rows[3].ID {
		t.Fatal("failed preparation lost the old reply")
	}
}

func TestCodexAudioFormatsAndDebugTools(t *testing.T) {
	policy := codexMediaFor(config.ProtocolCodexCLI, "image,audio")
	for _, mime := range []string{"audio/wav", "audio/x-wav", "audio/mpeg", "audio/mp3", "audio/mp4", "audio/x-m4a", "audio/webm", "audio/ogg"} {
		if err := policy.validate([]store.Attachment{{Name: "clip", MimeType: mime, Bytes: config.MaxAudioBytes}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := policy.validate([]store.Attachment{{Name: "long.wav", MimeType: "audio/wav", Bytes: config.MaxAudioBytes + 1}}); err == nil {
		t.Fatal("accepted oversized audio")
	}
	creds := provider.Credentials{Protocol: config.ProtocolCodexCLI}
	tools := modelMediaTools(creds, "image,audio,video", media.Options{}, nil)
	if len(tools) != 1 || tools[0].Name != media.ToolReadImage {
		t.Fatal("isolated Codex debug should only supply image reading")
	}
	msg := schema.UserMessage("draft")
	clip := codexRecording()
	clip.MimeType = "audio/x-wav"
	if err := appendPolishFiles(t.Context(), msg, []Attachment{clip}, creds, []string{"audio"}); err != nil {
		t.Fatal(err)
	}
	if len(msg.UserInputMultiContent) != 2 || msg.UserInputMultiContent[1].Audio.MIMEType != "audio/wav" {
		t.Fatal("polish did not normalize native audio")
	}
}

func TestCodexAudioFileTypes(t *testing.T) {
	for _, tc := range []struct{ name, mime, want string }{
		{"voice.wav", "", "audio/wav"},
		{"voice.mp3", "", "audio/mpeg"},
		{"voice.m4a", "", "audio/mp4"},
		{"voice.ogg", "application/ogg", "audio/ogg"},
		{"voice.webm", "audio/webm; codecs=opus", "audio/webm"},
	} {
		file := store.Attachment{Name: tc.name, MimeType: attachments.MimeType(tc.name, tc.mime)}
		got, err := codexAudioMIME(codexAttachmentMIME(file))
		if err != nil || got != tc.want {
			t.Errorf("%s (%s): got %q, %v, want %s", tc.name, file.MimeType, got, err, tc.want)
		}
	}
}

func TestCodexAudioPartsOrderAndIsolation(t *testing.T) {
	f := newCodexFixture(t)
	one := codexRecording()
	two := Attachment{Name: "other.ogg", MimeType: "audio/ogg", Base64Data: "b3RoZXI="}
	files, err := f.s.saveAttachments([]Attachment{one, two})
	f.check(err)
	parts, err := f.s.codexAudioParts(f.ctx, codexMediaFor(config.ProtocolCodexCLI, "audio"), files)
	f.check(err)
	if len(parts) != 2 || *parts[0].Audio.Base64Data != "YXVkaW8=" || *parts[1].Audio.Base64Data != two.Base64Data {
		t.Fatal("audio input order changed")
	}
	parts, err = f.s.codexAudioParts(f.ctx, codexMediaFor(config.ProtocolOpenAIResponses, "audio"), files)
	f.check(err)
	if len(parts) != 0 {
		t.Fatal("injected recordings into another provider")
	}
	meta, err := json.Marshal(files)
	f.check(err)
	if strings.Contains(string(meta), two.Base64Data) || strings.Contains(string(meta), "YXVkaW8=") {
		t.Fatal("stored audio in metadata")
	}
}
