package chat

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func controlSilence(size int) string {
	wav := make([]byte, size)
	copy(wav, "RIFF....WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data")
	binary.LittleEndian.PutUint32(wav[4:], uint32(size-8))
	binary.LittleEndian.PutUint32(wav[40:], uint32(size-44))
	return base64.StdEncoding.EncodeToString(wav)
}

func controlAudioGateway(t *testing.T, protocol string, handler http.HandlerFunc) (*Service, ControlRequest) {
	t.Helper()
	s, _, _ := contextGateway(t, protocol, 64000, handler)
	ctx := t.Context()
	m, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,audio"
	if err := s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	p, err := s.store.GetProvider(ctx, m.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	if protocol == config.ProtocolOpenAIResponses {
		p.Responses.CacheTTL, p.Responses.Diagnostics = "12h", true
		if err := s.store.UpdateProvider(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	return s, ControlRequest{ModelID: m.ID, Audio: &ControlAudio{
		ProviderID: p.ID, ProviderName: p.Name, Protocol: protocol, BaseURL: p.BaseURL, ModelName: m.Name,
		MimeType: "audio/wav", Base64Data: controlSilence(3244),
	}}
}

func TestControlAudioProtocols(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolGemini} {
		t.Run(protocol, func(t *testing.T) {
			var calls atomic.Int32
			wav := controlSilence(3244)
			s, in := controlAudioGateway(t, protocol, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				req := gjson.ParseBytes(raw)
				var parts []gjson.Result
				var response string
				switch protocol {
				case config.ProtocolOpenAIChat:
					parts = req.Get("messages.1.content").Array()
					response = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`
				case config.ProtocolOpenAIResponses:
					parts = req.Get("input.0.content").Array()
					if n < 3 && (req.Get("store").Raw != "false" || strings.Contains(req.Raw, "prompt_cache")) {
						t.Error("unexpected storage or cache setting")
					}
					response = `{"id":"resp_test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
				case config.ProtocolGemini:
					parts = req.Get("contents.0.parts").Array()
					response = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`
				}
				if n == 3 {
					if strings.Contains(req.Raw, wav) || !strings.Contains(req.Raw, "后续问题") {
						t.Error("recording replayed or missing follow-up")
					}
				} else if len(parts) != int(n) || (n == 2 && parts[0].Get("text").String() != "补充文字") {
					t.Errorf("unexpected part count or text on request %d: %d parts", n, len(parts))
				} else {
					part := parts[len(parts)-1]
					var valid bool
					switch protocol {
					case config.ProtocolOpenAIChat:
						valid = part.Get("type").String() == "input_audio" && part.Get("input_audio.format").String() == "wav" && part.Get("input_audio.data").String() == wav
					case config.ProtocolOpenAIResponses:
						valid = part.Get("type").String() == "input_audio" && part.Get("audio_url").String() == "data:audio/wav;base64,"+wav
					case config.ProtocolGemini:
						valid = part.Get("inlineData.mimeType").String() == "audio/wav" && part.Get("inlineData.data").String() == wav
					}
					if !valid || strings.Count(req.Raw, wav) != 1 || !strings.Contains(req.Raw, "model_catalog") {
						t.Error("incorrect audio payload or missing control tool")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, response)
			})
			ctx := t.Context()
			bus := newEventBus()
			s.emitter = bus
			for _, text := range []string{"", "补充文字", "后续问题"} {
				in.Text = text
				if text == "后续问题" {
					in.Audio = nil
					in.History = []ControlTurn{{Question: "［录音］", Answer: "ok"}}
				}
				if out, err := s.ControlChat(ctx, in); err != nil || out.Text != "ok" || out.Proposal != "" {
					t.Fatalf("unexpected control reply: %v", err)
				} else if in.Audio != nil {
					if out.Progress == nil || len(out.Progress.Tools) != 1 {
						t.Fatal("missing audio tool card")
					}
					card := out.Progress.Tools[0]
					if card.Name != "read_audio" || card.Status != "ok" || !strings.Contains(card.Arguments, "recording.wav") || !strings.Contains(card.Content, "已读取") || strings.Contains(card.Content+card.Arguments, wav) {
						t.Fatal("incorrect audio tool result")
					}
				}
			}
			if calls.Load() != 3 || len(bus.names()) != 0 {
				t.Fatal("unexpected request count or chat events")
			}
			if msgs, err := s.store.ListMessages(ctx, "s1"); err != nil || len(msgs) != 0 {
				t.Fatal("unexpected project messages", err)
			}
			files, err := filepath.Glob(filepath.Join(s.cfg.DataDir, "logs", "*.log"))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				if data, err := os.ReadFile(file); err != nil || strings.Contains(string(data), wav) {
					t.Fatal("unexpected recording in log or read failure", err)
				}
			}
		})
	}
}

func TestControlAudioAttachmentOnDemand(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIResponses, config.ProtocolGemini} {
		t.Run(protocol, func(t *testing.T) {
			var calls atomic.Int32
			first, second := controlSilence(864), controlSilence(3244)
			s, in := controlAudioGateway(t, protocol, func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				req := gjson.ParseBytes(raw)
				if strings.Contains(req.Raw, first) {
					t.Error("sent an unrequested attachment")
				}
				w.Header().Set("Content-Type", "application/json")
				isGemini := protocol == config.ProtocolGemini
				if !isGemini && (req.Get("store").Raw != "false" || strings.Contains(req.Raw, "prompt_cache")) {
					t.Error("unexpected storage or cache setting")
				}
				switch calls.Add(1) {
				case 1:
					tools := req.Get("tools")
					if isGemini {
						tools = tools.Get("#(functionDeclarations).functionDeclarations")
					}
					if !tools.Get(`#(name=="read_audio")`).Exists() || tools.Get(`#(name=="read_img")`).Exists() ||
						controlTestPath(t, req.Raw, "skip.wav") == "" ||
						strings.Contains(req.Raw, second) || strings.Contains(req.Raw, "inlineData") || strings.Contains(req.Raw, "input_audio") {
						t.Error("expected a metadata-only request and the matching reader")
					}
					args := controlTestArgs(controlTestPath(t, req.Raw, "listen.wav"))
					if isGemini {
						fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read_audio","args":%s}}]},"finishReason":"STOP"}]}`, args)
					} else {
						fmt.Fprintf(w, `{"id":"resp_1","status":"completed","output":[{"type":"function_call","call_id":"audio_1","name":"read_audio","arguments":%q}]}`, args)
					}
				case 2:
					if strings.Count(req.Raw, second) != 1 {
						t.Error("expected one copy of the selected attachment")
					}
					if isGemini {
						if !strings.Contains(req.Raw, "functionResponse") || !strings.Contains(req.Raw, "inlineData") || !strings.Contains(req.Raw, "audio/wav") {
							t.Error("missing Gemini audio tool response")
						}
						io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"heard"}]},"finishReason":"STOP"}]}`)
					} else {
						output := req.Get(`input.#(call_id=="audio_1")#`).Array()
						if len(output) != 2 || output[1].Get("type").String() != "function_call_output" ||
							output[1].Get(`output.#(type=="input_audio").audio_url`).String() != "data:audio/wav;base64,"+second {
							t.Error("missing Responses audio tool output")
						}
						io.WriteString(w, `{"id":"resp_2","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"heard"}]}]}`)
					}
				default:
					t.Error("unexpected retry or follow-up")
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			in.Audio, in.Personal = nil, true
			in.Files = []Attachment{
				{Name: "skip.wav", MimeType: "audio/wav", Base64Data: first},
				{Name: "listen.wav", MimeType: "audio/wav", Base64Data: second},
			}
			reply, err := s.ControlChat(t.Context(), in)
			if err != nil || calls.Load() != 2 || reply.Text != "heard" || len(reply.Receipts) != 1 || reply.Receipts[0].Name != "read_audio" {
				t.Fatalf("unexpected reply: requests=%d receipts=%d err=%v", calls.Load(), len(reply.Receipts), err)
			}
		})
	}
}

func TestControlAudioRejectedBeforeUpload(t *testing.T) {
	unexpected := func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected upload") }
	ctx := t.Context()
	s, in := controlAudioGateway(t, config.ProtocolOpenAIChat, unexpected)
	in.Text = "不能降级为纯文字"
	valid := *in.Audio
	for _, change := range []func(*ControlAudio){
		func(a *ControlAudio) { a.ProviderID = "changed" },
		func(a *ControlAudio) { a.ProviderName = "changed" },
		func(a *ControlAudio) { a.ModelName = "changed" },
		func(a *ControlAudio) { a.Protocol = config.ProtocolGemini },
		func(a *ControlAudio) { a.MimeType = "audio/webm" },
		func(a *ControlAudio) { a.Base64Data = "%%%" },
		func(a *ControlAudio) { a.Base64Data = controlSilence(44) },
		func(a *ControlAudio) { a.Base64Data = controlSilence(MaxControlAudioBytes + 2) },
		func(a *ControlAudio) { a.Base64Data = "AAAA" + a.Base64Data[4:] },
	} {
		*in.Audio = valid
		change(in.Audio)
		if _, err := s.ControlChat(ctx, in); err == nil {
			t.Fatal("invalid recording or stale selection accepted")
		}
	}
	if !validControlWAV(controlSilence(MaxControlAudioBytes)) {
		t.Fatal("60s clip refused")
	}
	*in.Audio = valid
	p, err := s.store.GetProvider(ctx, valid.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	p.BaseURL += "/new"
	if err := s.store.UpdateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlChat(ctx, in); err == nil || !strings.Contains(err.Error(), "接收方已变更") {
		t.Fatal("changed endpoint not rejected")
	}
	in.Audio.BaseURL = p.BaseURL
	m, err := s.store.GetModel(ctx, in.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text"
	if err := s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ControlChat(ctx, in); err == nil {
		t.Fatal("missing capability accepted")
	}
	for _, protocol := range []string{config.ProtocolAnthropic, config.ProtocolDeepSeekResponses} {
		other, req := controlAudioGateway(t, protocol, unexpected)
		if _, err := other.ControlChat(ctx, req); err == nil {
			t.Fatal("unsupported protocol accepted")
		}
	}
}

func TestControlAudioSingleUpload(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolGemini} {
		t.Run(protocol, func(t *testing.T) {
			var calls atomic.Int32
			s, in := controlAudioGateway(t, protocol, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					return
				}
				http.Error(w, "private-response", http.StatusServiceUnavailable)
			})
			ctx := t.Context()
			settings, err := s.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.RetryMax = 2
			if err := s.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			for n := int32(1); n <= 2; n++ {
				if _, err := s.ControlChat(ctx, in); err == nil || strings.Contains(err.Error(), "private-response") || calls.Load() != n {
					t.Fatalf("redirect, retry or unsafe error after %d confirmations; requests: %d", n, calls.Load())
				}
			}
		})
	}
}

func TestControlAudioActionGuard(t *testing.T) {
	s, in := controlAudioGateway(t, config.ProtocolOpenAIChat, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"propose_action","arguments":"{\"action\":\"command\"}"}}]},"finish_reason":"tool_calls"}]}`)
	})
	if _, err := s.ControlChat(t.Context(), in); err == nil || !strings.Contains(err.Error(), "操作无效") || len(s.procs) != 0 {
		t.Fatal("audio must not grant command access")
	}
}
