//go:build web

package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/store"
)

func TestWebControlWorkerPolicy(t *testing.T) {
	handler, err := webHandler(NewApp(nil, nil), "isolated")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/assets/index-test.js", "/assets/voiceNetwork.worker-test.js", "/assets/whisper.worker-test.js"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		policy := w.Header().Get("Content-Security-Policy")
		if policy == "" || strings.Contains(policy, "'unsafe-eval'") ||
			strings.Contains(policy, "connect-src https:") != strings.Contains(path, "voiceNetwork.worker-") ||
			strings.Contains(policy, "'wasm-unsafe-eval'") != strings.Contains(path, "whisper.worker-") {
			t.Fatalf("unexpected policy for %q: %s", path, policy)
		}
	}
}

func TestWebCannotAccessNativeVoice(t *testing.T) {
	rpc := webRPC(&App{})
	for _, name := range []string{"ControlMicrophoneInfo", "ConfirmMicrophoneAccess", "OpenMicrophoneSettings", "StartControlRecording", "StartControlListening", "ReadControlListening", "ControlVoiceInfo", "StartControlVoice", "StartControlWAVDictation", "PollControlVoice", "FinishControlVoice", "CancelControlVoice", "EnableControlBash", "DisableControlBash", "ControlChatWithBash"} {
		r := httptest.NewRequest(http.MethodPost, "/api/call/"+name, nil)
		r.SetPathValue("method", name)
		w := httptest.NewRecorder()
		rpc(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s accessible from Web: %d", name, w.Code)
		}
	}
}

func TestWebControlRPC(t *testing.T) {
	call := responsesWebCaller(t)
	call("CreateProvider", "mock", "", "", "", config.ProtocolOpenAIChat)
	var session store.Session
	if err := json.Unmarshal(call("CreateSession", "隔离项目", ""), &session); err != nil || session.ModelID == "" {
		t.Fatal("missing mock model", err)
	}
	var snapshot chat.ControlSnapshot
	if err := json.Unmarshal(call("ControlStatus"), &snapshot); err != nil || snapshot.Approvals == nil || snapshot.Tasks == nil || snapshot.Asks == nil {
		t.Fatal("expected empty status lists", err)
	}
	var reply chat.ControlReply
	in := chat.ControlRequest{ModelID: session.ModelID, Text: "你好，主控中心"}
	if err := json.Unmarshal(call("ControlChat", in), &reply); err != nil || reply.Text == "" || reply.Proposal != "" {
		t.Fatal("missing isolated mock answer", err)
	}
	call("SaveDefaultPolishModel", session.ModelID)
	var polishID string
	if err := json.Unmarshal(call("ControlPolishModel"), &polishID); err != nil || polishID != session.ModelID {
		t.Fatal("missing global model", err)
	}
	in.ProgressID = "ab3427d7f8c92da2ac77792cc4d39710"
	if err := json.Unmarshal(call("ControlChat", in), &reply); err != nil || reply.Progress == nil || reply.Failure != "" || reply.Text == "" {
		t.Fatal("missing final progress", err, reply.Failure)
	}
	if string(call("ControlProgress", in.ProgressID, 0)) != "null" {
		t.Fatal("retained completed progress")
	}
	var sessions []store.Session
	if err := json.Unmarshal(call("ListSessions"), &sessions); err != nil || len(sessions) != 1 || sessions[0].ID != session.ID || sessions[0].Running {
		t.Fatal("control chat changed project sessions", err)
	}
}

func TestWebControlRecording(t *testing.T) {
	if webRPCBodyLimit("RequestControlCommand") != 2<<20 {
		t.Fatal("audio allowance leaked into command requests")
	}
	// 合成整分钟静音，编码后的请求大于原主控文字上限。
	wav := make([]byte, chat.MaxControlAudioBytes)
	copy(wav, "RIFF....WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data")
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8))
	binary.LittleEndian.PutUint32(wav[40:], uint32(len(wav)-44))
	data := base64.StdEncoding.EncodeToString(wav)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), data) {
			t.Error("missing recording")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	call := responsesWebCaller(t)
	var p ProviderView
	if err := json.Unmarshal(call("CreateProvider", "local", server.URL, "fixture-never-return-key", "", config.ProtocolOpenAIChat), &p); err != nil {
		t.Fatal(err)
	}
	var m store.Model
	if err := json.Unmarshal(call("CreateModel", p.ID, "voice-model", "", 64000, 0, []string{"text", "audio"}), &m); err != nil {
		t.Fatal(err)
	}
	body := call("ControlChat", map[string]any{
		"modelId": m.ID, "text": "", "history": []any{},
		"audio": map[string]string{"providerId": p.ID, "providerName": p.Name, "modelName": m.Name,
			"protocol": p.Protocol, "baseURL": p.BaseURL, "mimeType": "audio/wav", "base64Data": data},
	})
	var reply chat.ControlReply
	if err := json.Unmarshal(body, &reply); err != nil || reply.Text != "ok" || strings.Contains(string(body), data) {
		t.Fatal("unexpected audio response")
	}
}

func TestWebControlPersistentStopAndDisconnect(t *testing.T) {
	for _, mode := range []string{"stop", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			started, cancelled := make(chan struct{}), make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), "current_time_reminder") {
					t.Error("missing budget")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","delta":"private-preview"}`+"\n\n")
				w.(http.Flusher).Flush()
				close(started)
				select {
				case <-r.Context().Done():
					close(cancelled)
				case <-time.After(6 * time.Second):
					t.Error("upstream was left running")
				}
			}))
			defer upstream.Close()
			app, _ := newTestApp(t)
			defer app.service.Close()
			p, err := app.CreateProvider("local", upstream.URL, "fixture-never-return-key", "", config.ProtocolOpenAIResponses)
			if err != nil {
				t.Fatal(err)
			}
			m, err := app.CreateModel(p.ID, "cc-web-fixture", "", 64000, 0, []string{"text"})
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("POST /api/call/{method}", webRPC(app))
			call := func(ctx context.Context, method string, args ...any) *httptest.ResponseRecorder {
				data, err := json.Marshal(args)
				if err != nil {
					t.Error(err)
				}
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/call/"+method, strings.NewReader(string(data))))
				return response
			}
			const id = "a123456789abcdef0123456789abcdef"
			const progressID = "c123456789abcdef0123456789abcdef"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				result <- call(ctx, "ControlChat", chat.ControlRequest{ModelID: m.ID, Text: "问", Reasoning: "persistent", RunID: id, ProgressID: progressID})
			}()
			select {
			case <-started:
			case early := <-result:
				t.Fatalf("early response %d", early.Code)
			case <-time.After(4 * time.Second):
				t.Fatal("control request not received")
			}
			deadline := time.Now().Add(2 * time.Second)
			for !strings.Contains(call(t.Context(), "ControlProgress", progressID, 0).Body.String(), "private-preview") {
				if time.Now().After(deadline) {
					t.Fatal("missing live preview")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if got := call(t.Context(), "ControlProgress", id, 0); got.Code != http.StatusOK || got.Body.String() != "null" {
				t.Fatal("clock handle exposed preview")
			}
			if call(t.Context(), "StopControlReasoning", "unrelated").Code != http.StatusBadRequest {
				t.Fatal("invalid ID accepted")
			}
			if mode == "disconnect" {
				cancel()
			} else if call(t.Context(), "StopControlReasoning", id).Code != http.StatusOK {
				t.Fatal("stop refused")
			}
			select {
			case <-cancelled:
			case <-time.After(2 * time.Second):
				t.Fatal("stop did not reach upstream")
			}
			select {
			case rec := <-result:
				if mode == "stop" && (rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"stopped":true`)) {
					t.Fatal("expected stopped reply", rec.Code)
				}
				if mode == "disconnect" && rec.Code == http.StatusOK {
					t.Fatal("disconnection reported as success")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("RPC not released")
			}
			if call(t.Context(), "ControlProgress", progressID, 0).Body.String() != "null" {
				t.Fatal("progress not released")
			}
			if call(t.Context(), "StopControlReasoning", id).Code != http.StatusBadRequest {
				t.Fatal("retained completed turn")
			}
			if rec := call(t.Context(), "StopControlReasoning", strings.Repeat("b", 1025)); rec.Code != http.StatusRequestEntityTooLarge || strings.Count(rec.Body.String(), "超过") != 1 {
				t.Fatal("incorrect body limit")
			}
		})
	}
}
