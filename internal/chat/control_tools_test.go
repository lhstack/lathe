package chat

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
			if strings.Contains(string(body), encoded) || strings.Contains(string(body), "fixture-body") {
				t.Error("first request was not metadata-only")
			}
			imgArg := controlTestArgs(controlTestPath(t, req.Raw, "shot.png"))
			txtArg := controlTestArgs(controlTestPath(t, req.Raw, "note.txt"))
			controlSSE(w, fmt.Sprintf(`{"type":"function_call","id":"fc_img","call_id":"img","name":"read_img","arguments":%q},`, imgArg)+
				fmt.Sprintf(`{"type":"function_call","id":"fc_txt","call_id":"txt","name":"read","arguments":%q},`, txtArg)+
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
	if cards[0].Name != "read_img" || cards[1].Name != "read" || cards[2].Name != "bash" || cards[2].Content != "ok" || !filepath.IsAbs(gjson.Get(cards[0].Arguments, "path").String()) {
		t.Fatal("missing tool details", cards)
	}
	public, err := json.Marshal(reply)
	if err != nil || bytes.Contains(public, []byte(encoded)) || len(s.emitter.(*eventBus).names()) != 0 || s.ControlProgress(in.ProgressID, 0) != nil {
		t.Fatal("media or private progress escaped the turn", err)
	}
}

func TestControlToolsImageOnDemand(t *testing.T) {
	for _, protocol := range []string{config.ProtocolAnthropic, config.ProtocolGemini} {
		for _, mode := range []string{"sync", "stream"} {
			t.Run(protocol+"/"+mode, func(t *testing.T) {
				img := codexPicture()
				var calls atomic.Int32
				stream := mode == "stream"
				s, _, _ := contextGateway(t, protocol, 64000, func(w http.ResponseWriter, r *http.Request) {
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					req := gjson.ParseBytes(raw)
					switch calls.Add(1) {
					case 1:
						tools := req.Get("tools")
						if protocol == config.ProtocolGemini {
							tools = tools.Get("#(functionDeclarations).functionDeclarations")
						}
						if !tools.Get(`#(name=="read_img")`).Exists() || tools.Get(`#(name=="read_audio")`).Exists() != (protocol == config.ProtocolGemini) ||
							tools.Get(`#(name=="read_video")`).Exists() || strings.Contains(req.Raw, img.Base64Data) {
							t.Error("expected metadata only and readers matching the model and protocol")
						}
						writeControlImageCall(w, protocol, stream, controlTestArgs(controlTestPath(t, req.Raw, "pic.png")))
					case 2:
						data := req.Get(`messages.@reverse.0.content.#(tool_use_id=="img").content.#(type=="image").source.data`)
						if protocol == config.ProtocolGemini {
							data = req.Get(`contents.@reverse.0.parts.#(functionResponse.name=="read_img").functionResponse.parts.0.inlineData.data`)
						}
						if strings.Count(req.Raw, img.Base64Data) != 1 || data.String() != img.Base64Data {
							t.Error("image not paired with the reader's tool result")
						}
						writeCacheReply(w, protocol, "", stream)
					default:
						t.Error("unexpected follow-up")
						w.WriteHeader(http.StatusBadRequest)
					}
				})
				ctx := t.Context()
				model, err := s.store.GetModel(ctx, "m1")
				if err != nil {
					t.Fatal(err)
				}
				model.Capabilities = "text,image,audio"
				if err := s.store.UpdateModel(ctx, model); err != nil {
					t.Fatal(err)
				}
				in := ControlRequest{ModelID: model.ID, Personal: true, Files: []Attachment{img}}
				if stream {
					in.ProgressID = controlProgressID
				}
				out, err := s.ControlChat(ctx, in)
				if err != nil || calls.Load() != 2 || out.Text != "ok" || len(out.Receipts) != 1 || out.Receipts[0].Name != "read_img" {
					t.Fatalf("image tool: requests=%d receipts=%d err=%v", calls.Load(), len(out.Receipts), err)
				}
			})
		}
	}
}

func writeControlImageCall(w http.ResponseWriter, protocol string, stream bool, args string) {
	geminiCall := fmt.Sprintf(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read_img","args":%s}}]},"finishReason":"STOP"}]}`, args)
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		if protocol == config.ProtocolGemini {
			io.WriteString(w, geminiCall)
			return
		}
		fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"tool_use","id":"img","name":"read_img","input":%s}],"stop_reason":"tool_use"}`, args)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if protocol == config.ProtocolGemini {
		io.WriteString(w, "data: "+geminiCall+"\n\n")
		return
	}
	for _, event := range []string{
		`{"type":"message_start","message":{"type":"message","role":"assistant","content":[]}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"img","name":"read_img","input":{}}}`,
		fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, args),
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	} {
		io.WriteString(w, "event: "+gjson.Get(event, "type").String()+"\ndata: "+event+"\n\n")
	}
}

func TestControlToolsRejectInvalidCallsAfterMapping(t *testing.T) {
	for _, protocol := range []string{config.ProtocolGemini, config.ProtocolAnthropic, config.ProtocolOpenAIChat} {
		t.Run(protocol, func(t *testing.T) {
			call := menuTool("a", "control", `{"command":"help"}`)
			call.Type = ""
			invalid, missing, unknown := call, call, call
			invalid.Type, missing.ID, unknown.Function.Name = "other", "", "unknown"
			batches := [][]schema.ToolCall{{invalid}, {missing}, {unknown}, {call, call}}
			if protocol == config.ProtocolOpenAIChat {
				batches = append(batches, []schema.ToolCall{call})
			}
			for i, calls := range batches {
				provider.NormalizeToolCallTypes(protocol, calls)
				turn := controlDispatch{}
				if _, err := turn.dispatch(t.Context(), calls); err != errControlAction {
					t.Fatalf("invalid batch %d: %v", i, err)
				}
			}
		})
	}
}

func TestControlToolsVideoOnDemand(t *testing.T) {
	var calls, uploads, reads, deletes atomic.Int32
	const video = "c2FtcGxlLW1wNA=="
	s, _, work := contextGateway(t, config.ProtocolOpenAIResponses, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /main/files":
			if calls.Load() != 1 && calls.Load() != 3 {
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
		if n := calls.Add(1); n == 1 || n == 3 {
			if !req.Get(`tools.#(name=="read_video").parameters.properties.focus`).Exists() {
				t.Error("missing read_video focus")
			}
			path := "local.mp4"
			if n == 1 {
				path = controlTestPath(t, req.Raw, "movie.mp4")
			}
			args := fmt.Sprintf(`{"path":%q,"focus":"inspect"}`, path)
			controlSSE(w, fmt.Sprintf(`{"type":"function_call","id":"fc_vid","call_id":"vid","name":"read_video","arguments":%q}`, args))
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
	if err = os.WriteFile(filepath.Join(work, "local.mp4"), []byte("sample-mp4"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = s.ControlChat(ctx, ControlRequest{Personal: true, ModelID: m.ID, ProgressID: controlProgressID, Text: "inspect local.mp4"})
	if err != nil || out.Text != "完成" || calls.Load() != 4 || uploads.Load() != 2 || reads.Load() != 2 || deletes.Load() != 2 || len(out.Receipts) != 1 || out.Receipts[0].Target != `path="local.mp4"` || out.Receipts[0].Summary != "" {
		t.Fatal("workspace video read", err, calls.Load(), uploads.Load(), reads.Load(), deletes.Load())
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
			files, path, err := controlTestUpload(t, []Attachment{{Name: "pic.png", MimeType: "image/png", Base64Data: "dGVzdA=="}}, &creds, caps)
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
			res, err = turn.dispatch(t.Context(), []schema.ToolCall{menuTool("audio", "read_audio", controlTestArgs(path))})
			if err != nil || !strings.Contains(res[0].Content, "不支持") || len(files.loader.Peek("audio")) != 0 {
				t.Fatal("unsupported modality not rejected", err)
			}
			if _, _, err := controlTestUpload(t, []Attachment{{Name: "sample.wav", MimeType: "audio/wav", Base64Data: controlSilence(3244)}}, &creds, caps); err == nil {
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
