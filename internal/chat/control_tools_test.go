package chat

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/provider"
)

func TestControlToolsMixedBatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(picture.Bytes())
	var requests atomic.Int32
	s, _, _ := contextGateway(t, config.ProtocolOpenAIResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		for _, name := range []string{"read", "read_img", "read_audio", "bash", "ask_user"} {
			if !req.Get(`tools.#(name=="` + name + `")`).Exists() {
				t.Error("missing registered tool", name)
			}
		}
		for _, name := range []string{"read_attachment", "read_video", "write", "edit", "glob", "grep"} {
			if req.Get(`tools.#(name=="` + name + `")`).Exists() {
				t.Error("unexpected tool", name)
			}
		}
		if requests.Add(1) == 1 {
			if strings.Contains(string(body), encoded) || strings.Contains(string(body), "fixture-body") || !strings.Contains(string(body), "attachments/1/shot.png") {
				t.Error("first request was not metadata-only")
			}
			controlSSE(w, `{"type":"function_call","id":"fc_img","call_id":"img","name":"read_img","arguments":"{\"path\":\"attachments/1/shot.png\"}"},`+
				`{"type":"function_call","id":"fc_txt","call_id":"txt","name":"read","arguments":"{\"path\":\"attachments/2/note.txt\"}"},`+
				`{"type":"function_call","id":"fc_cmd","call_id":"cmd","name":"bash","arguments":"{\"command\":\"printf ok\",\"timeout_seconds\":5}"}`)
			return
		}
		outputs := map[string]string{}
		for _, item := range req.Get("input").Array() {
			if item.Get("type").String() == "function_call_output" {
				outputs[item.Get("call_id").String()] = item.Get("output").String()
			}
		}
		if len(outputs) != 3 || strings.Count(string(body), encoded) != 1 || !strings.Contains(outputs["img"], encoded) || !strings.Contains(outputs["img"], "已读取") || !strings.Contains(outputs["txt"], "1:fixture-body") || outputs["cmd"] != "ok" {
			t.Error("tool results were not paired with the original call IDs")
		}
		controlSSE(w, controlResponseText)
	})
	ctx := t.Context()
	model, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	model.Capabilities = "text,image"
	if err := s.store.UpdateModel(ctx, model); err != nil {
		t.Fatal(err)
	}
	grant, err := s.EnableControlBash(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DisableControlBash(grant.ID)
	in := ControlRequest{ModelID: model.ID, ProgressID: controlProgressID, Text: "核对附件并执行命令", Files: []Attachment{
		{Name: "shot.png", MimeType: "image/png", Base64Data: encoded},
		{Name: "note.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte("fixture-body"))},
	}}
	reply, err := s.ControlChatWithBash(ctx, grant.ID, in)
	if err != nil || requests.Load() != 2 || reply.Progress == nil || len(reply.Progress.Tools) != 3 || reply.Text != "完成" {
		t.Fatal("mixed batch did not finish", requests.Load(), err, reply.Progress)
	}
	cards := reply.Progress.Tools
	if cards[0].Name != "read_img" || cards[1].Name != "read" || cards[2].Name != "bash" || cards[2].Content != "ok" || !strings.Contains(cards[0].Arguments, "attachments/1/shot.png") {
		t.Fatal("missing tool details", cards)
	}
	public, err := json.Marshal(reply)
	if err != nil || bytes.Contains(public, []byte(encoded)) || len(s.emitter.(*eventBus).names()) != 0 || s.ControlProgress(in.ProgressID, 0) != nil {
		t.Fatal("media or private progress escaped the turn", err)
	}
}

func TestControlToolsVideoOnDemand(t *testing.T) {
	var calls, uploads, reads, deletes atomic.Int32
	const video = "c2FtcGxlLW1wNA=="
	s, _, _ := contextGateway(t, config.ProtocolOpenAIResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /main/files":
			if calls.Load() != 1 {
				t.Error("video uploaded before tool call")
			}
			file, header, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			defer file.Close()
			data, _ := io.ReadAll(file)
			if string(data) != "sample-mp4" || header.Filename != "clip.mp4" {
				t.Error("wrong uploaded file")
			}
			uploads.Add(1)
			io.WriteString(w, `{"id":"file-test"}`)
			return
		case "DELETE /main/files/file-test":
			deletes.Add(1)
			io.WriteString(w, `{"id":"file-test","deleted":true}`)
			return
		case "POST /main/responses":
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			return
		}
		body, _ := io.ReadAll(r.Body)
		req := gjson.ParseBytes(body)
		if strings.Contains(string(body), video) {
			t.Error("video data embedded in prompt")
		}
		if req.Get(`tools.#(type=="video_read")`).Exists() {
			reads.Add(1)
			if req.Get("tools.#").Int() != 1 || req.Get("input.0.content.1.text").String() != "inspect" {
				t.Error("wrong video subrequest")
			}
			io.WriteString(w, `{"id":"resp_video","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"fixture-observation"}]}]}`)
			return
		}
		if calls.Add(1) == 1 {
			if !req.Get(`tools.#(name=="read_video").parameters.properties.focus`).Exists() {
				t.Error("missing read_video focus")
			}
			controlSSE(w, `{"type":"function_call","id":"fc_vid","call_id":"vid","name":"read_video","arguments":"{\"path\":\"attachments/1/movie.mp4\",\"focus\":\"inspect\"}"}`)
			return
		}
		if !strings.Contains(string(body), "fixture-observation") {
			t.Error("missing observation")
		}
		controlSSE(w, controlResponseText)
	})
	ctx := t.Context()
	m, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,video"
	if err := s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	out, err := s.ControlChat(ctx, ControlRequest{ModelID: m.ID, ProgressID: controlProgressID, Files: []Attachment{{Name: "movie.mp4", MimeType: "video/mp4", Base64Data: video}}})
	data, _ := json.Marshal(out)
	if err != nil || out.Text != "完成" || calls.Load() != 2 || uploads.Load() != 1 || reads.Load() != 1 || deletes.Load() != 1 || strings.Contains(string(data), "fixture-observation") || strings.Contains(string(data), video) {
		t.Fatal(err, calls.Load(), uploads.Load(), reads.Load(), deletes.Load())
	}
}

func TestControlToolsWithoutGrantOrAttachments(t *testing.T) {
	turn := controlDispatch{service: &Service{}, progress: &controlProgress{}}
	if _, err := turn.setupTools(t.Context(), provider.Credentials{Protocol: config.ProtocolOpenAIChat}, "text,image,audio"); err != nil {
		t.Fatal(err)
	}
	for i, test := range []struct{ name, args, want string }{
		{"read", `{"path":"test.txt"}`, "只能读取本轮"},
		{"read_img", `{"path":"image.png"}`, "本轮清单"},
		{"read_audio", `{"path":"audio.wav"}`, "本轮清单"},
		{"bash", `{"command":"echo test"}`, "未执行命令"},
		{"ask_user", `{"question":"问题"}`, "未连接交互窗口"},
	} {
		result, err := turn.dispatch(t.Context(), []schema.ToolCall{menuTool(test.name, test.name, test.args)})
		if err != nil || len(result) != 1 || !strings.Contains(result[0].Content, test.want) {
			t.Fatalf("%s: %v %v", test.name, result, err)
		}
		if test.name == "bash" && turn.progress.view.Tools[i].Status != "error" {
			t.Fatal("unauthorized command appeared successful")
		}
	}
}

func TestControlToolsCapabilityAndScope(t *testing.T) {
	for _, protocol := range []string{config.ProtocolAnthropic, config.ProtocolDeepSeekResponses} {
		t.Run(protocol, func(t *testing.T) {
			creds := provider.Credentials{Protocol: protocol, BaseURL: "http://127.0.0.1"}
			const caps = "text,image,video,audio"
			files, err := prepareControlFiles([]Attachment{{Name: "pic.png", MimeType: "image/png", Base64Data: "dGVzdA=="}}, schema.UserMessage(""), &creds, narrowCapabilities(protocol, caps))
			if err != nil {
				t.Fatal(err)
			}
			turn := controlDispatch{files: files, progress: &controlProgress{}}
			if _, err := turn.setupTools(t.Context(), creds, caps); err != nil {
				t.Fatal(err)
			}
			if len(turn.registered) != 5 || !turn.registered["read_img"] || !turn.registered["read_audio"] || turn.registered["read_video"] {
				t.Fatal(turn.registered)
			}
			res, err := turn.dispatch(t.Context(), []schema.ToolCall{menuTool("unsafe", "read_img", `{"path":"../pic.png"}`)})
			if err != nil || !strings.Contains(res[0].Content, "本轮清单") || len(files.loader.Peek("unsafe")) != 0 {
				t.Fatal("unexpected external access", err)
			}
			res, err = turn.dispatch(t.Context(), []schema.ToolCall{menuTool("audio", "read_audio", `{"path":"attachments/1/pic.png"}`)})
			if err != nil || !strings.Contains(res[0].Content, "不支持") || len(files.loader.Peek("audio")) != 0 {
				t.Fatal("unsupported modality not rejected", err)
			}
			if _, err := prepareControlFiles([]Attachment{{Name: "sample.wav", MimeType: "audio/wav", Base64Data: controlSilence(3244)}}, schema.UserMessage(""), &creds, narrowCapabilities(protocol, caps)); err == nil {
				t.Fatal("unsupported audio accepted")
			}
		})
	}
}

func TestControlBashRevalidatesBeforeExecution(t *testing.T) {
	var service atomic.Pointer[Service]
	newDir := t.TempDir()
	ctx := t.Context()
	s, _, dir := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		settings, err := service.Load().Settings(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		settings.WorkDir = newDir
		if err := service.Load().SaveSettings(ctx, settings); err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeControlCall(w, "bash", `{"command":"echo no > unwanted"}`)
	})
	service.Store(s)
	grant, err := s.EnableControlBash(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DisableControlBash(grant.ID)
	out, err := s.ControlChatWithBash(ctx, grant.ID, ControlRequest{ModelID: "m1", Text: "执行测试"})
	if err == nil || !out.BashRevoked || out.Progress == nil || len(out.Progress.Tools) != 1 || out.Progress.Tools[0].Status != "error" {
		t.Fatal("stale grant accepted", out, err)
	}
	for _, path := range []string{dir, newDir} {
		if _, err := os.Stat(filepath.Join(path, "unwanted")); !os.IsNotExist(err) {
			t.Fatal("ran command after environment changed")
		}
	}
}

func TestControlBashTimeoutContinues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	var calls atomic.Int32
	s, _, _ := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			writeControlCall(w, "bash", `{"command":"printf partial; sleep 10","timeout_seconds":1}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		result := gjson.GetBytes(body, "messages.3.content").String()
		if !strings.Contains(result, "partial") || !strings.Contains(result, "命令超时") {
			t.Error("missing timeout or output", result)
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"已超时"},"finish_reason":"stop"}]}`)
	})
	ctx := t.Context()
	grant, err := s.EnableControlBash(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DisableControlBash(grant.ID)
	out, err := s.ControlChatWithBash(ctx, grant.ID, ControlRequest{ModelID: "m1", Text: "执行测试"})
	if err != nil || out.Text != "已超时" || calls.Load() != 2 || out.Progress == nil || len(out.Progress.Tools) != 1 || out.Progress.Tools[0].Status != "error" {
		t.Fatal(out, err)
	}
}
