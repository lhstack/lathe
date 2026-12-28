package generation

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func preset(t *testing.T, protocol string) Model {
	t.Helper()
	for _, m := range Presets() {
		if m.Protocol == protocol {
			return m
		}
	}
	t.Fatal(protocol)
	return Model{}
}
func fixturePNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func gatewayClient(t *testing.T, protocol string, handler http.HandlerFunc) Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return Client{Model: preset(t, protocol), Provider: Provider{Name: "fixture", BaseURL: srv.URL, Key: "test-key"}, pollInterval: time.Millisecond}
}
func parseRequest(t *testing.T, r *http.Request) gjson.Result {
	t.Helper()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
	}
	return gjson.ParseBytes(b)
}

func TestGenerationParameterContracts(t *testing.T) {
	for _, m := range Presets() {
		if err := m.Validate(); err != nil {
			t.Fatalf("%s: %v", m.Name, err)
		}
	}
	for _, tc := range []struct{ protocol, tool, raw string }{
		{OpenAI, ImageTool, `{"prompt":"a","n":11}`}, {OpenAI, ImageTool, `{"prompt":"a","n":1.5}`},
		{OpenAI, ImageTool, `{"prompt":"a","size":"1080x1080"}`}, {OpenAI, ImageEdit, `{"prompt":"a"}`},
		{OpenAI, ImageTool, `{"prompt":"a","format":"jpeg","background":"transparent"}`},
		{OpenAI, ImageTool, `{"prompt":"a","images":["x.png"]}`}, {OpenAI, ImageEdit, `{"prompt":"a","images":[]}`},
		{Gemini, ImageTool, `{"prompt":"a","n":2}`}, {Gemini, ImageTool, `{"prompt":"a","resolution":"24K"}`},
		{Speech, SpeechTool, `{"prompt":"a"}`}, {Speech, SpeechTool, `{"prompt":"a","voice":"male-qn-qingse","speed":3}`},
		{Sound, SoundTool, `{"prompt":"a","duration":31}`}, {Sound, SoundTool, `{"prompt":"a","loop":"yes"}`},
		{Omni, VideoEdit, `{"prompt":"a"}`}, {Omni, VideoTool, `{"prompt":"a","duration":2}`},
		{Omni, VideoTool, `{"prompt":"a","images":["1","2"],"keyframes":true,"duration":11,"resolution":"720p"}`},
		{Omni, VideoTool, `{"prompt":"a","images":["1"],"keyframes":true,"duration":5,"resolution":"720p"}`},
		{Sound, SoundTool, `{"prompt":"rain","loop":true,"format":"wav_48000"}`},
	} {
		if _, err := preset(t, tc.protocol).parse(tc.tool, tc.raw); err == nil {
			t.Errorf("accepted %s %s", tc.tool, tc.raw)
		}
	}
	m := preset(t, OpenAI)
	m.Caps.Sizes = []string{"1920x1088"}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"16x16", "1000x1000", "3840x256", "3840x3840", "4096x2048"} {
		m.Caps.Sizes = []string{bad}
		if m.Validate() == nil {
			t.Fatal(bad)
		}
	}
	m = preset(t, OpenAI)
	m.Caps.Tools = []string{VideoTool}
	if m.Validate() == nil {
		t.Fatal("cross-protocol capability")
	}
	for _, bad := range []string{"http://example.com", "https://x@y", "https://example.com?q=x", "file:///etc", "http://127.0.0.1.example"} {
		if (Provider{Name: "test", BaseURL: bad}).Validate() == nil {
			t.Fatal(bad)
		}
	}
}

func TestGenerationImageMultiEditAndMask(t *testing.T) {
	pngData := fixturePNG(t)
	var requests atomic.Int32
	c := gatewayClient(t, OpenAI, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/images/edits" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("edit route")
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		if len(r.MultipartForm.File["image[]"]) != 2 || len(r.MultipartForm.File["mask"]) != 1 || r.FormValue("n") != "2" || r.FormValue("output_format") != "png" || r.FormValue("quality") != "high" {
			t.Error("multipart fields")
		}
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"b64_json": pngData}, {"b64_json": pngData}}})
	})
	c.Read = func(path string) ([]byte, error) { return pngData, nil }
	files, err := c.Run(t.Context(), ImageEdit, `{"prompt":"edit","images":["a.png","b.png"],"mask":"m.png","n":2,"format":"png","quality":"high"}`)
	if err != nil || len(files) != 2 || files[1].Ext != "png" {
		t.Fatal(err, len(files))
	}
	for _, p := range []string{"../a.png", "/outside.png", "https://invalid", "data:image/png;base64,abc"} {
		if _, err = c.Run(t.Context(), ImageEdit, `{"prompt":"x","images":["`+p+`"]}`); err == nil {
			t.Fatal(p)
		}
	}
	if requests.Load() != 1 {
		t.Fatal("invalid input submitted")
	}
}

func TestGenerationAudioAndGemini(t *testing.T) {
	audio := []byte("ID3\x03\x00\x00\x00\x00\x00\x00fixture")
	c := gatewayClient(t, Speech, func(w http.ResponseWriter, r *http.Request) {
		b := parseRequest(t, r)
		if r.URL.Path != "/t2a_v2" || b.Get("voice_setting.speed").Float() != 1.2 || b.Get("voice_setting.pitch").Int() != -2 || b.Get("audio_setting.format").String() != "mp3" || b.Get("output_format").String() != "hex" {
			t.Error("speech fields")
		}
		json.NewEncoder(w).Encode(map[string]any{"base_resp": map[string]int{"status_code": 0}, "data": map[string]string{"audio": hex.EncodeToString(audio)}})
	})
	files, err := c.Run(t.Context(), SpeechTool, `{"prompt":"test","voice":"male-qn-qingse","speed":1.2,"pitch":-2,"format":"mp3"}`)
	if err != nil || len(files) != 1 || !bytes.Equal(files[0].Data, audio) {
		t.Fatal(err)
	}
	c = gatewayClient(t, Sound, func(w http.ResponseWriter, r *http.Request) {
		b := parseRequest(t, r)
		if r.URL.Path != "/sound-generation" || r.URL.Query().Get("output_format") != "mp3_44100_128" || !b.Get("loop").Bool() || b.Get("duration_seconds").Float() != 2.5 || r.Header.Get("xi-api-key") != "test-key" {
			t.Error("sound fields")
		}
		w.Write(audio)
	})
	files, err = c.Run(t.Context(), SoundTool, `{"prompt":"rain","loop":true,"duration":2.5,"format":"mp3_44100_128"}`)
	if err != nil || files[0].Ext != "mp3" {
		t.Fatal(err)
	}
	p := fixturePNG(t)
	c = gatewayClient(t, Gemini, func(w http.ResponseWriter, r *http.Request) {
		b := parseRequest(t, r)
		if r.URL.Path != "/interactions" || r.Header.Get("x-goog-api-key") != "test-key" || b.Get("input.0.type").String() != "image" || b.Get("response_format.image_size").String() != "2K" || b.Get("response_format.aspect_ratio").String() != "4:3" || b.Get("store").Bool() {
			t.Error("image fields")
		}
		if !b.Get("response_format.vendor").Bool() || b.Get("response_format.type").Str != "image" || b.Get("generateOnly").Exists() {
			t.Error("missing or conflicting image edit defaults", b)
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "completed", "steps": []any{map[string]any{"type": "model_output", "content": []any{map[string]any{"type": "image", "data": p}}}}})
	})
	c.Model.Caps.GenerateExtra = `{"generateOnly":true}`
	c.Model.Caps.EditExtra = `{"input":"override","store":true,"response_format":{"vendor":true,"type":"text","image_size":"4K"}}`
	c.Read = func(string) ([]byte, error) { return p, nil }
	files, err = c.Run(t.Context(), ImageEdit, `{"prompt":"blue","images":["test.png"],"resolution":"2K","aspect_ratio":"4:3"}`)
	if err != nil || files[0].Ext != "png" {
		t.Fatal(err)
	}
}

func TestGenerationVideoJob(t *testing.T) {
	var submits, polls atomic.Int32
	mp4 := []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
	// moov/mvhd version 0, timescale 1000, duration 8000 ticks.
	mp4 = append(mp4, []byte("\x00\x00\x00\x24moov\x00\x00\x00\x1cmvhd")...)
	mp4 = append(mp4, make([]byte, 12)...)
	mp4 = append(mp4, 0, 0, 3, 232, 0, 0, 31, 64)
	if validateVideoDuration(mp4[:24]) == nil {
		t.Fatal("missing movie header")
	}
	long := bytes.Clone(mp4)
	long[len(long)-2] = 80
	if validateVideoDuration(long) == nil {
		t.Fatal("long video accepted")
	}
	c := gatewayClient(t, Omni, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload/v1beta/files":
			if r.URL.Query().Get("upload_id") == "" {
				if r.Header.Get("X-Goog-Upload-Command") != "start" || r.Header.Get("x-goog-api-key") != "test-key" {
					t.Error("upload start")
				}
				w.Header().Set("X-Goog-Upload-URL", "http://"+r.Host+"/upload/v1beta/files?upload_id=temp")
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(body, mp4) || r.Header.Get("x-goog-api-key") != "" || r.Header.Get("X-Goog-Upload-Command") != "upload, finalize" {
				t.Error("upload payload")
			}
			io.WriteString(w, `{"file":{"uri":"http://`+r.Host+`/v1beta/files/input-1"}}`)
		case "/v1beta/files/input-1":
			io.WriteString(w, `{"state":"ACTIVE"}`)
		case "/v1beta/interactions":
			submits.Add(1)
			b := parseRequest(t, r)
			if b.Get("input.0.uri").String() != "http://"+r.Host+"/v1beta/files/input-1" || b.Get("input.0.data").Exists() {
				t.Error("missing file reference")
			}
			if !b.Get("background").Bool() || !b.Get("store").Bool() || b.Get("response_format.duration").String() != "8s" || b.Get("response_format.delivery").String() != "uri" || b.Get("input.0.type").String() != "video" {
				t.Error("video fields")
			}
			io.WriteString(w, `{"id":"job_1","status":"in_progress"}`)
		case "/v1beta/interactions/job_1":
			if polls.Add(1) == 1 {
				io.WriteString(w, `{"id":"job_1","status":"in_progress"}`)
				return
			}
			io.WriteString(w, `{"id":"job_1","status":"completed","steps":[{"type":"model_output","content":[{"type":"video","uri":"http://`+r.Host+`/v1beta/files/clip-1:download?alt=media"}]}]}`)
		case "/v1beta/files/clip-1":
			io.WriteString(w, `{"state":"ACTIVE"}`)
		case "/v1beta/files/clip-1:download":
			if r.URL.Query().Get("alt") != "media" {
				t.Error("no media query")
			}
			w.Write(mp4)
		default:
			t.Errorf("unexpected URL %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	c.Provider.BaseURL += "/v1beta"
	c.Read = func(string) ([]byte, error) { return mp4, nil }
	out, err := c.Run(t.Context(), VideoEdit, `{"prompt":"winter","video":"fixture.mp4","duration":8,"resolution":"720p"}`)
	if err != nil || len(out) != 1 || out[0].Ext != "mp4" || submits.Load() != 1 || polls.Load() != 2 {
		t.Fatal(err, len(out), submits.Load(), polls.Load())
	}
	for _, uri := range []string{"https://untrusted.invalid/files/x", c.Provider.BaseURL + "/files/../key", c.Provider.BaseURL + "/files/name?token=xx"} {
		if _, err = c.fetchVideo(t.Context(), uri); err == nil {
			t.Fatal("external URI")
		}
	}
}

func TestGenerationCancellationAndNoRetry(t *testing.T) {
	var submits, cancels atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := gatewayClient(t, Omni, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/interactions":
			submits.Add(1)
			io.WriteString(w, `{"id":"job","status":"in_progress"}`)
		case "/interactions/job":
			cancel()
			<-r.Context().Done()
		case "/interactions/job/cancel":
			cancels.Add(1)
			io.WriteString(w, `{"status":"cancelled"}`)
		default:
			t.Error("unknown route")
		}
	})
	_, err := c.Run(ctx, VideoTool, `{"prompt":"test","duration":5,"resolution":"720p"}`)
	if !errors.Is(err, context.Canceled) || submits.Load() != 1 || cancels.Load() != 1 {
		t.Fatal(err, submits.Load(), cancels.Load())
	}
	for _, status := range []int{302, 429, 500} {
		var calls atomic.Int32
		c = gatewayClient(t, OpenAI, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Location", "/retry")
			w.WriteHeader(status)
			io.WriteString(w, "test-key private data")
		})
		_, err = c.Run(t.Context(), ImageTool, `{"prompt":"test"}`)
		if err == nil || strings.Contains(err.Error(), "test-key") || calls.Load() != 1 {
			t.Fatal(err, calls.Load())
		}
	}
}

func TestGenerationRejectsUploadRedirectAndJobFailure(t *testing.T) {
	c := gatewayClient(t, Omni, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/upload/v1beta/files" {
			t.Error("unapproved upload")
		}
		w.Header().Set("X-Goog-Upload-URL", "http://127.0.0.1:1/upload/v1beta/files?upload_id=never")
	})
	c.Provider.BaseURL += "/v1beta"
	if _, err := c.uploadVideo(t.Context(), []byte("private")); err == nil || !strings.Contains(err.Error(), "不可信") {
		t.Fatal(err)
	}
	for _, status := range []string{"failed", "cancelled", "other"} {
		c = gatewayClient(t, Omni, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				io.WriteString(w, `{"id":"job1","status":"in_progress"}`)
				return
			}
			io.WriteString(w, `{"id":"job1","status":"`+status+`"}`)
		})
		if _, err := c.Run(t.Context(), VideoTool, `{"prompt":"video","duration":5,"resolution":"720p"}`); err == nil {
			t.Fatalf("accepted %s", status)
		}
	}
}

func TestGenerationTimeoutAbortsJob(t *testing.T) {
	var aborted atomic.Bool
	c := gatewayClient(t, Omni, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/interactions/job/cancel" {
			t.Error("unexpected request")
		}
		aborted.Store(true)
		io.WriteString(w, `{"status":"cancelled"}`)
	})
	c.pollInterval = time.Minute
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	_, err := c.wait(ctx, "job")
	if !errors.Is(err, context.DeadlineExceeded) || !aborted.Load() {
		t.Fatal(err)
	}
}
