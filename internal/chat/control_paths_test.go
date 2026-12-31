package chat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/provider"
)

func TestPersonalSharedMedia(t *testing.T) {
	ctx := t.Context()
	img := codexPicture()
	wav := controlSilence(864)
	updated := controlSilence(3244)
	var calls atomic.Int32
	var paths atomic.Value
	s, _, work := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(body)
		n := calls.Add(1)
		if strings.Contains(req.Raw, wav) || n != 3 && (strings.Contains(req.Raw, updated) || strings.Contains(req.Raw, img.Base64Data)) {
			t.Error("unrequested media or stale original sent")
		}
		switch n {
		case 1:
			paths.Store([]string{controlTestPath(t, req.Raw, img.Name), controlTestPath(t, req.Raw, "old.wav")})
		case 2:
			p := paths.Load().([]string)
			if strings.Contains(req.Raw, filepath.Base(p[0])) || strings.Contains(req.Raw, "old.wav") || strings.Contains(req.Raw, "上次上传") {
				t.Error("new thread automatically replayed old uploads")
			}
			for _, name := range []string{"read_img", "read_audio", "read_video"} {
				if !req.Get(`tools.#(function.name=="` + name + `")`).Exists() {
					t.Error("missing reader without uploads", name)
				}
			}
			batch := []schema.ToolCall{menuTool("img", "read_img", controlTestArgs(p[0])), menuTool("wav", "read_audio", controlTestArgs(p[1])), menuTool("txt", "read", controlTestArgs("草稿.txt"))}
			raw, _ := json.Marshal(batch)
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":%s},"finish_reason":"tool_calls"}]}`, raw)
			return
		case 3:
			if strings.Count(req.Raw, updated) != 1 || strings.Count(req.Raw, img.Base64Data) != 1 || !strings.Contains(req.Raw, "unregistered-draft") {
				t.Error("missing updated audio, shared image or relative text")
			}
		default:
			t.Error("unexpected replay")
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	})
	m, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,image,audio,video"
	if err = s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ControlChat(ctx, ControlRequest{Personal: true, ModelID: m.ID, Text: "上次上传", Files: []Attachment{img, {Name: "old.wav", MimeType: "audio/wav", Base64Data: wav}}}); err != nil {
		t.Fatal(err)
	}
	if err = s.NewControlThread(ctx); err != nil {
		t.Fatal(err)
	}
	p := paths.Load().([]string)
	data, err := base64.StdEncoding.DecodeString(updated)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p[1], data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(work, "草稿.txt"), []byte("unregistered-draft"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := s.ControlChat(ctx, ControlRequest{Personal: true, ModelID: m.ID, Text: "按路径读取"})
	if err != nil || out.Text != "ok" || calls.Load() != 3 || len(out.Receipts) != 3 {
		t.Fatal(err, calls.Load(), len(out.Receipts))
	}
	for i, path := range []string{p[0], p[1], "草稿.txt"} {
		r := out.Receipts[i]
		if r.Status != "ok" || r.Target != "path="+strconv.Quote(path) || r.Summary != "" {
			t.Error("expected path-only successful receipt", r.Name, r.Status)
		}
	}
}

func TestControlWorkspacePrivateRead(t *testing.T) {
	var calls atomic.Int32
	wav := controlSilence(864)
	s, in := controlAudioGateway(t, config.ProtocolOpenAIResponses, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		raw, _ := io.ReadAll(r.Body)
		if calls.Add(1) == 1 {
			io.WriteString(w, `{"id":"resp_1","status":"completed","output":[{"type":"function_call","call_id":"audio_1","name":"read_audio","arguments":"{\"path\":\"local.wav\"}"}]}`)
			return
		}
		if strings.Count(string(raw), wav) != 1 || strings.Contains(string(raw), "prompt_cache") || gjson.GetBytes(raw, "store").Raw != "false" {
			t.Error("workspace audio not protected")
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, wav)
	})
	ctx := t.Context()
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax = 2
	if err = s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(settings.WorkDir, "local.wav"), DecodeControlWAV(wav), 0600); err != nil {
		t.Fatal(err)
	}
	in.Personal, in.Audio, in.Text = true, nil, "read local.wav"
	_, err = s.ControlChat(ctx, in)
	if err == nil || !strings.Contains(err.Error(), "未自动重试") || strings.Contains(err.Error(), wav) || calls.Load() != 2 {
		t.Fatal("unexpected retry or private error", calls.Load())
	}
}

func TestControlWorkspaceBoundaries(t *testing.T) {
	work, outside := t.TempDir(), t.TempDir()
	real, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	f := &controlFiles{shared: true, dir: t.TempDir(), workDir: work, realWorkDir: real, loader: media.NewLoader(), usedAudio: map[string]bool{}}
	creds := provider.Credentials{Protocol: config.ProtocolOpenAIChat}
	turn := controlDispatch{files: f, personal: &personalTurn{}}
	readers := turn.controlMediaTools(f, creds, "text,image,audio,video")
	for _, item := range []struct {
		name, tool string
		size       int64
	}{
		{"large.txt", "read", 2<<20 + 1}, {"large.png", "read_img", config.MaxImageBytes + 1},
		{"large.mp3", "read_audio", config.MaxAudioBytes + 1}, {"large.mp4", "read_video", config.MaxVideoBytes + 1},
		{"bad.mp3", "read", 1}, {"wrong.txt", "read_audio", 1}, {"missing.wav", "read_audio", -1},
	} {
		if item.size >= 0 {
			path := filepath.Join(work, item.name)
			if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(path, item.size); err != nil {
				t.Fatal(err)
			}
		}
		if item.tool == "read" {
			if _, err := f.readText(item.name); err == nil {
				t.Fatal("invalid text accepted", item.name)
			}
			continue
		}
		var reason string
		for _, tool := range readers {
			if tool.Name == item.tool {
				out, e := tool.Run(t.Context(), controlTestArgs(item.name))
				if e != nil {
					reason = e.Error()
				} else {
					reason = out
				}
			}
		}
		if reason == "" || strings.Contains(reason, "已读取") || strings.HasPrefix(item.name, "large") && !strings.Contains(reason, "超过") || f.private {
			t.Fatal(item.name, reason)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "file.txt"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(work, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip(err)
	}
	for _, path := range []string{"link/file.txt", filepath.Join(outside, "file.txt"), "../file.txt"} {
		if _, err := f.readText(path); err == nil {
			t.Fatal("escaped text root", path)
		}
		if _, err := f.readReference(path); err == nil {
			t.Fatal("escaped reference root", path)
		}
	}
	f.workDir = link
	if _, err := f.ReadRaw("file.txt"); err == nil {
		t.Fatal("accepted retargeted directory")
	}
}
