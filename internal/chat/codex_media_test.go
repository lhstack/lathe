package chat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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

func codexPicture() Attachment {
	return Attachment{Name: "pic.png", MimeType: "image/png", Base64Data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="}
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

func TestCodexWorkspaceAudioReplay(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	clip := Attachment{Name: "sample.mp3", MimeType: "audio/mpeg", Base64Data: "YXVkaW8="}
	f.check(f.s.Send(f.ctx, "main", "audio-save", "", []Attachment{clip}))
	f.wait("main", "audio-save")
	rows, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 4 || len(rows[0].Attachments) != 1 || len(rows[1].ToolCalls) != 1 || rows[2].ToolName != media.ToolReadAudio {
		t.Fatal("missing first audio read")
	}
	path := rows[0].Attachments[0].WorkspacePath
	if !strings.Contains(rows[1].ToolCalls[0].Arguments, path) {
		t.Fatal("workspace path not saved in tool arguments")
	}
	// 原件仍是 audio；续聊应按之前工具记录中的路径读到修改后的副本。
	f.check(os.WriteFile(filepath.Join(f.work, path), []byte("new"), 0600))
	f.run("main", "audio-again")
	f.check(os.Mkdir(filepath.Join(f.work, "音乐"), 0700))
	f.check(os.WriteFile(filepath.Join(f.work, "音乐", "clip.mp3"), []byte("disk"), 0600))
	f.run("main", "audio-disk")
	rows, err = f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(rows) != 12 || len(rows[4].Attachments) != 0 || len(rows[8].Attachments) != 0 {
		t.Fatal("workspace read created a new attachment or lost a tool result")
	}
	for _, row := range rows {
		if strings.Contains(row.Content, "data:audio/") || strings.Contains(row.Content, clip.Base64Data) {
			t.Fatal("stored an audio payload in chat history")
		}
	}
}

func TestCodexWorkspaceAudioFailures(t *testing.T) {
	f := newCodexFixture(t)
	f.check(os.WriteFile(filepath.Join(f.work, "clip.flac"), []byte("unsupported"), 0600))
	f.check(os.WriteFile(filepath.Join(f.work, "empty.mp3"), nil, 0600))
	large := filepath.Join(f.work, "large.mp3")
	f.check(os.WriteFile(large, nil, 0600))
	f.check(os.Truncate(large, config.MaxAudioBytes+1))
	for _, name := range []string{"audio-missing", "audio-outside", "audio-format", "audio-empty", "audio-large"} {
		f.run("main", name)
	}
}

func TestCodexAudioDirectRecording(t *testing.T) {
	creds := provider.Credentials{Protocol: config.ProtocolCodexCLI, ModelName: "test", ProviderName: "test"}
	creds.Responses.CacheTTL, creds.Responses.Diagnostics = "12h", true
	audio := &ControlAudio{ProviderID: "p1", ProviderName: "test", Protocol: creds.Protocol, ModelName: "test",
		MimeType: "audio/wav", Base64Data: controlSilence(864)}
	msg := schema.UserMessage("补充文字")
	s, _, _, _ := newTestService(t)
	defer s.Close()
	in := ControlRequest{personal: &personalTurn{}, Audio: audio}
	files, err := s.prepareControlInput(t.Context(), in, msg, &creds, store.Model{ProviderID: "p1"})
	if err != nil || files == nil || len(files.items) != 0 || creds.Responses.CacheTTL != "" || creds.Responses.Diagnostics {
		t.Fatal("recording should not create a file manifest or use diagnostics", err)
	}
	defer files.close()
	if msg.Content != "补充文字" || len(msg.UserInputMultiContent) != 1 || msg.UserInputMultiContent[0].Audio == nil ||
		msg.UserInputMultiContent[0].Audio.Base64Data == nil || *msg.UserInputMultiContent[0].Audio.Base64Data != audio.Base64Data {
		t.Fatal("explicit recording should remain a direct input")
	}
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

func TestCodexIsolatedDebugAudioOnDemand(t *testing.T) {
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
	if len(last.Tools) != 1 || last.Tools[0].ToolName != media.ToolReadAudio || last.Tools[0].Status != "ok" || strings.Contains(last.Tools[0].Content, "YXVkaW8=") {
		t.Fatal("debug audio must have exactly one tool card without the original audio")
	}
	req.Files = []Attachment{codexPicture(), codexRecording()}
	start, err = f.s.StartSubagentDebug(f.ctx, "main", req)
	f.check(err)
	last = waitForDebug(t, bus, start.ID, "success", "native audio")
	if len(last.Tools) != 2 || last.Tools[0].ToolName != media.ToolReadAudio || last.Tools[0].Status != "ok" ||
		last.Tools[1].CallID != "debug-img" || last.Tools[1].ToolName != media.ToolReadImage ||
		last.Tools[1].Status != "ok" || strings.Contains(last.Tools[1].Content, codexPicture().Base64Data) {
		t.Fatal("debug did not isolate audio and image reads")
	}
}

func TestCodexPolishDraftWithMedia(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	f.check(f.s.SaveDefaultPolishModel(f.ctx, "cap-audio"))
	req := PolishRequest{ModelID: "cap-audio", Text: "改写草稿", Files: []Attachment{codexPicture(), codexRecording()}}
	want := []string{"精简", "结构", "步骤", "约束", "验收"}
	got, err := f.s.PolishDraft(f.ctx, "main", req)
	f.check(err)
	if !slices.Equal(got, want) {
		t.Fatalf("wrong polish response: %v", got)
	}
	if _, err := f.s.PolishControlDraft(f.ctx, req); err == nil || !strings.Contains(err.Error(), "仅上传一次") {
		t.Fatalf("control attachment privacy guard: %v", err)
	}
	control, err := f.s.PolishControlDraft(f.ctx, PolishRequest{ModelID: req.ModelID, Text: req.Text})
	f.check(err)
	if !slices.Equal(control, want) {
		t.Fatalf("wrong control text response: %v", control)
	}
	req.Text += "，缺少字段"
	if _, err := f.s.PolishDraft(f.ctx, "main", req); !errors.Is(err, errPolishOutput) {
		t.Fatalf("invalid function result was not rejected: %v", err)
	}
	counts, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "polish-attempts"))
	f.check(err)
	if string(counts) != "3\n1\n3\n" {
		t.Fatalf("unexpected polish requests or payload sizes: %q", counts)
	}
	history, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(history) != 0 {
		t.Fatal("polishing wrote chat messages")
	}
}

func (f *codexFixture) selectAudio() {
	f.t.Helper()
	// 模拟旧记录中图片、音频都未勾选的模型。由模拟 Codex 决定是否接受输入。
	m, err := f.db.CreateModel(f.ctx, store.Model{ID: "cap-audio", ProviderID: "p1", Name: "gpt-6.3-astra", Capabilities: "text"})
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
	reject(Attachment{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YWJj"}, "视频")
	reject(Attachment{Name: "clip.mov", MimeType: "application/octet-stream", Base64Data: "YWJj"}, "视频")
	reject(Attachment{Name: "audio.flac", MimeType: "audio/flac", Base64Data: "YWJj"}, "格式")
}

func TestCodexUnsupportedAudioReportedByClient(t *testing.T) {
	f := newCodexFixture(t)
	f.check(f.s.Send(f.ctx, "main", "audio-unsupported", "", []Attachment{codexRecording()}))
	for {
		select {
		case <-f.ctx.Done():
			f.check(f.ctx.Err())
		case event := <-f.queue:
			switch v := event.(type) {
			case events.Retry:
				t.Fatal("unsupported audio must not be retried")
			case events.Done:
				waitIdleSession(t, f.s, "main")
				if v.Stopped || !strings.Contains(v.Error, "不支持上传的音频") || !strings.Contains(v.Error, "切换") {
					t.Fatalf("expected actionable Codex audio error: %+v", v)
				}
				rows, err := f.db.ListMessages(f.ctx, "main")
				f.check(err)
				if len(rows) != 3 || len(rows[0].Attachments) != 1 || rows[2].Role != "tool" || rows[2].ToolName != media.ToolReadAudio {
					t.Fatal("Codex rejection must retain the original message and the paired read")
				}
				return
			}
		}
	}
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
				// 新模型也没有勾选音频；普通排队和运行中的引导都不应因此被拒绝。
				f.check(f.s.SetSessionModel(f.ctx, "main", "p1", "fixture", ""))
				f.check(f.s.SendWithOptions(f.ctx, "main", "next", "", "next-audio", []Attachment{codexRecording()}, TurnOptions{}))
				f.check(f.s.CancelQueued(f.ctx, "main", "next-audio"))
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
	if len(rows) != 6 || rows[4].ToolName != media.ToolReadAudio || rows[5].Content != "ok-redone" {
		t.Fatal("audio regeneration did not read the original and replace the reply")
	}
	path, err := f.s.AttachmentPath(file.Path)
	f.check(err)
	f.check(os.Rename(path, path+".missing"))
	if err := f.s.Regenerate(f.ctx, "main"); err == nil || !strings.Contains(err.Error(), "读取音频附件") {
		t.Fatalf("missing audio did not stop regeneration: %v", err)
	}
	after, err := f.db.ListMessages(f.ctx, "main")
	f.check(err)
	if len(after) != len(rows) || after[5].ID != rows[5].ID {
		t.Fatal("failed preparation lost the old reply")
	}
}

func TestCodexAudioFormatsAndDebugTools(t *testing.T) {
	policy := codexMediaFor(config.ProtocolCodexCLI)
	for _, mime := range []string{"audio/wav", "audio/x-wav", "audio/mpeg", "audio/mp3", "audio/mp4", "audio/x-m4a", "audio/webm", "audio/ogg"} {
		if err := policy.validate([]store.Attachment{{Name: "clip", MimeType: mime, Bytes: config.MaxAudioBytes}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := policy.validate([]store.Attachment{{Name: "long.wav", MimeType: "audio/wav", Bytes: config.MaxAudioBytes + 1}}); err == nil {
		t.Fatal("accepted oversized audio")
	}
	creds := provider.Credentials{Protocol: config.ProtocolCodexCLI}
	tools := modelMediaTools(creds, "text", media.Options{}, nil)
	if len(tools) != 2 || tools[0].Name != media.ToolReadImage || tools[1].Name != media.ToolReadAudio {
		t.Fatal("isolated Codex debug should supply image and audio readers")
	}
	msg := schema.UserMessage("draft")
	clip := codexRecording()
	clip.MimeType = "audio/x-wav"
	picture := codexPicture()
	if err := appendPolishFiles(t.Context(), msg, []Attachment{clip, picture}, creds, []string{"text"}); err != nil {
		t.Fatal(err)
	}
	parts := msg.UserInputMultiContent
	if len(parts) != 3 || parts[1].Audio == nil || parts[1].Audio.MIMEType != "audio/wav" || parts[2].Image == nil {
		t.Fatal("polish did not pass native audio and image to Codex")
	}
	video := Attachment{Name: "clip.mp4", MimeType: "video/mp4", Base64Data: "YWJj"}
	if err := appendPolishFiles(t.Context(), schema.UserMessage("draft"), []Attachment{video}, creds, []string{"video"}); err == nil {
		t.Fatal("Codex polish accepted video from a stale capability")
	}
	creds.Protocol = config.ProtocolOpenAIResponses
	if err := appendPolishFiles(t.Context(), schema.UserMessage("draft"), []Attachment{picture}, creds, []string{"text"}); err == nil {
		t.Fatal("non-Codex polish ignored input capability settings")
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

func TestCodexAudioMetadataOrderAndIsolation(t *testing.T) {
	f := newCodexFixture(t)
	one := codexRecording()
	one.MimeType = "audio/x-wav"
	two := Attachment{Name: "other.ogg", MimeType: "audio/ogg", Base64Data: "b3RoZXI="}
	files, err := f.s.saveAttachments([]Attachment{one, two})
	f.check(err)
	before := slices.Clone(files)
	normalized, err := codexMediaFor(config.ProtocolCodexCLI).toolItems(files)
	f.check(err)
	if len(normalized) != 2 || normalized[0].MimeType != "audio/wav" || normalized[1].MimeType != "audio/ogg" || !slices.Equal(before, files) {
		t.Fatal("audio input order changed or stored metadata modified")
	}
	normalized[0].WorkspacePath = ".lathe/attachments/work.wav"
	reader := codexToolFiles{&turnAttachments{files: f.s.files, items: normalized[:1]}}
	if _, ok := reader.AttachmentByPath(files[0].Path); ok {
		t.Fatal("the private storage path was accepted as a Codex audio path")
	}
	if item, ok := reader.AttachmentByPath(normalized[0].WorkspacePath); !ok || item.Path != files[0].Path {
		t.Fatal("workspace path did not select the stored original")
	}
	if _, ok := reader.AttachmentByPath(files[0].Name); ok {
		t.Fatal("audio must be addressed by the exact manifest path, not by file name")
	}
	if _, ok := reader.AttachmentByPath(files[1].Path); ok {
		t.Fatal("reader accepted an attachment from a different turn")
	}
	meta, err := json.Marshal(files)
	f.check(err)
	if strings.Contains(string(meta), two.Base64Data) || strings.Contains(string(meta), "YXVkaW8=") {
		t.Fatal("stored audio in metadata")
	}
}
