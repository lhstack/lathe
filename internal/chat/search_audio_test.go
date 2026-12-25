package chat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mcps"
	"lathe/internal/store"
)

func TestResponsesSearchAndAudioTurn(t *testing.T) {
	const answer = "answer\ue200cite\ue202turn1search2\ue201"
	ctx := t.Context()
	service, st, _, modelID := newTestService(t)
	bus := newEventBus()
	service.emitter = bus
	var calls atomic.Int32
	const audio = "UklGRgAAAABXQVZFZm10IA=="
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		n := calls.Add(1)
		search := gjson.GetBytes(body, `tools.#(type=="web_search")`).Exists()
		if search != (n <= 2) {
			t.Errorf("request %d: search=%t", n, search)
		}
		if !gjson.GetBytes(body, `tools.#(name=="read_audio")`).Exists() || !gjson.GetBytes(body, `tools.#(name=="read_video")`).Exists() {
			t.Error("wrong media tool registration")
		}
		if strings.Contains(string(body), audio) != (n == 2) {
			t.Errorf("request %d: unexpected audio presence", n)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			path := ""
			for _, item := range gjson.GetBytes(body, "input").Array() {
				if item.Get("role").String() == "user" {
					_, rest, _ := strings.Cut(item.Get("content").String(), "path=")
					path, _, _ = strings.Cut(rest, "，工具=")
				}
			}
			if path == "" {
				t.Error("missing audio attachment path")
				return
			}
			args, _ := json.Marshal(map[string]string{"path": path})
			item := map[string]string{"type": "function_call", "call_id": "call_1", "name": "read_audio", "arguments": string(args)}
			raw, _ := json.Marshal(item)
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[`+string(raw)+`]}}`+"\n\n")
			return
		}
		if n == 2 {
			got := gjson.GetBytes(body, `input.#(type=="function_call_output").output.#(type=="input_audio").audio_url`).String()
			if got != "data:audio/wav;base64,"+audio {
				t.Errorf("audio tool output %q", got)
			}
		}
		io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"`+answer+`","annotations":[{"type":"url_citation","url":"https://example.org/source","title":"Source","ref_id":"turn1search2"}]}]}]}}`+"\n\n")
	}))
	defer server.Close()
	if err := st.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIResponses}); err != nil {
		t.Fatal(err)
	}
	session := newSession(t, st, modelID)
	opts := TurnOptions{WebSearch: true}
	if err := service.SendWithOptions(ctx, session.ID, "no permission", "", "", nil, opts); err == nil {
		t.Fatal("unexpected search without capability")
	}
	m, err := st.GetModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,video,audio,web_search"
	if err := st.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	settings, err := service.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.WorkDir, settings.RetryMax = t.TempDir(), 0
	if err := service.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	files := []Attachment{{Name: "clip.wav", MimeType: "audio/wav", Base64Data: audio}}
	if err := service.SendWithOptions(ctx, session.ID, "listen", "", "", files, opts); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, service, session.ID)
	payload, _ := bus.last(events.NameAgentDone)
	done, ok := payload.(events.Done)
	if !ok || done.Error != "" || done.Content != answer || len(done.Searches) != 1 ||
		done.Searches[0].Status != "ok" || len(done.Searches[0].Citations) != 1 || done.Searches[0].Citations[0].URL != "https://example.org/source" {
		t.Fatalf("turn: %+v", payload)
	}
	if err := service.Send(ctx, session.ID, "next", "", nil); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, service, session.ID)
	if calls.Load() != 3 {
		t.Fatalf("unexpected request count %d", calls.Load())
	}
	history, err := st.ListMessages(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundCitation := false
	for _, message := range history {
		if len(message.Searches) == 1 && len(message.Searches[0].Citations) == 1 {
			refs := message.Searches[0].Citations[0].RefIDs
			foundCitation = message.Content == answer && len(refs) == 1 && refs[0] == "turn1search2"
		}
		if strings.Contains(message.Content, "https://example.org/source") {
			t.Fatal("search citation leaked into message content")
		}
	}
	if !foundCitation {
		t.Fatal("history must preserve the original reply and the separate citation ID")
	}
	raw, err := json.Marshal(history)
	if err != nil || strings.Contains(string(raw), audio) || !strings.Contains(string(raw), "https://example.org/source") {
		t.Fatalf("history missing sources or leaking audio: %v", err)
	}
}

func TestSearchTurnAcceptsQueuedAndSteeringAttachmentsDuringSetup(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	session := newSession(t, db, model)
	enableSteeringSearch(t, s, session)
	id := session.ID
	opts := TurnOptions{NativeTools: config.NativeSearch}
	run, err := s.claimRunWithOptions(ctx, id, &opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, message := range s.QueuedMessages(id) {
			_ = s.CancelQueued(ctx, id, message.LocalID)
		}
		s.finishRun(id, ctx)
		s.Close()
	}()

	// 本轮尚未发出模型请求，附件走通用校验，不受联网工具初始化或媒体能力影响。
	audio := []Attachment{{Name: "sound.wav", MimeType: "audio/wav", Base64Data: "UklGRgAAAABXQVZFZm10IA=="}}
	if err := s.SendWithOptions(ctx, id, "later", "", "queued", audio, opts); err != nil {
		t.Fatal(err)
	}
	if err := s.EditQueued(ctx, id, "queued", "edited queue", audio); err != nil {
		t.Fatal(err)
	}
	if err := s.SteerQueued(ctx, id, "queued"); err != nil {
		t.Fatal(err)
	}
	if err := s.SendTracked(ctx, id, "now", "", "direct", audio, true); err != nil {
		t.Fatal(err)
	}
	if err := s.EditQueued(ctx, id, "direct", "edited steer", audio); err != nil {
		t.Fatal(err)
	}
	state, _, _, _ := s.RunSnapshot(id)
	q := state.Items
	if run.Err() != nil || state.SteeringTarget == nil || state.SteeringTarget.NativeTools != config.NativeSearch || len(q) != 2 ||
		!q[0].Steering || q[0].NativeTools != config.NativeSearch || q[0].Content != "edited queue" || len(q[0].Attachments) != 1 ||
		!q[1].Steering || q[1].NativeTools != 0 || q[1].Content != "edited steer" || len(q[1].Attachments) != 1 {
		t.Fatalf("attachments or tool authorization changed: %+v", state)
	}
}

// 联网、工作区读取和媒体工具应共存，普通附件仅传元数据，重做也一样。
func TestNativeSearchWithLocalToolsOnSendAndRegenerate(t *testing.T) {
	const (
		fileText = "fixture attachment text"
		image    = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
		source   = "https://example.org/source"
		chatCall = `{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_read","type":"function","function":{"name":"read","arguments":"{\"path\":\"local.txt\"}"}}]},"finish_reason":"tool_calls"}]}`
		chatDone = `{"choices":[{"index":0,"delta":{"role":"assistant","content":"answer","annotations":[{"type":"url_citation","url_citation":{"url":"` + source + `","title":"Fixture"}}]},"finish_reason":"stop"}]}`
		gemCall  = `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read","args":{"path":"local.txt"}}}]},"finishReason":"STOP"}]}`
		gemDone  = `{"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["fixture"],"groundingSupports":[{"groundingChunkIndices":[0]}],"groundingChunks":[{"web":{"title":"Fixture","uri":"` + source + `"}}]}}]}`
	)
	for _, tc := range []struct {
		protocol, model, search, function, result, call, done string
	}{
		{config.ProtocolOpenAIChat, "fixture-chat", "web_search_options", `tools.#(function.name==%q)`, `messages.#(tool_call_id=="call_read").content`, chatCall, chatDone},
		{config.ProtocolGemini, "gemini-2.5-flash", `tools.#(googleSearch)`, `tools.#(functionDeclarations).functionDeclarations.#(name==%q)`, `contents.#(parts.#(functionResponse.name=="read")).parts.#(functionResponse.name=="read").functionResponse.response`, gemCall, gemDone},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			ctx := t.Context()
			s, db, _, _ := newTestService(t)
			bus := newEventBus()
			s.emitter = bus
			mcp := newLocalMCP(t, "inspect")
			encoded := base64.StdEncoding.EncodeToString([]byte(fileText))
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				n := requests.Add(1)
				body := gjson.ParseBytes(raw)
				if !body.Get(tc.search).Exists() {
					t.Errorf("request %d: missing native search", n)
				}
				for _, tool := range []string{"glob", "read", "read_img", "mcp__fixture__inspect"} {
					if !body.Get(fmt.Sprintf(tc.function, tool)).Exists() {
						t.Errorf("request %d: missing local tool %s", n, tool)
					}
				}
				if strings.Contains(string(raw), "read_attachment") || strings.Contains(string(raw), fileText) || strings.Contains(string(raw), image) || strings.Contains(string(raw), encoded) {
					t.Errorf("request %d: unexpected attachment bytes", n)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch n {
				case 1, 3:
					if !strings.Contains(string(raw), "notes.txt") || !strings.Contains(string(raw), "shot.png") || strings.Contains(string(raw), fileText) {
						t.Errorf("request %d: expected attachment metadata only", n)
					}
					fmt.Fprintf(w, "data: %s\n\n", tc.call)
				case 2, 4:
					if got := body.Get(tc.result); !strings.Contains(got.Raw, "workspace-result") {
						t.Errorf("request %d: missing workspace tool result: %s", n, got.Raw)
					}
					fmt.Fprintf(w, "data: %s\n\n", tc.done)
				default:
					t.Errorf("unexpected request %d", n)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				if tc.protocol == config.ProtocolOpenAIChat {
					io.WriteString(w, "data: [DONE]\n\n")
				}
			}))
			t.Cleanup(upstream.Close)
			t.Cleanup(s.Close)
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "native", BaseURL: upstream.URL, Protocol: tc.protocol}); err != nil {
				t.Fatal(err)
			}
			model, err := db.CreateModel(ctx, store.Model{ID: "mixed", ProviderID: "p1", Name: tc.model, ContextWindow: 64000, Capabilities: "text,image,web_search"})
			if err != nil {
				t.Fatal(err)
			}
			const id = "mixed-search"
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "local.txt"), []byte("workspace-result"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := db.CreateSession(ctx, store.Session{ID: id, Title: "联网测试", ProviderID: "p1", ModelID: model.ID, WorkDir: dir}); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveMCPServer(ctx, "", mcps.ServerConfig{Name: "fixture", Transport: mcps.TransportHTTP, URL: mcp.URL}, string(mcps.ScopeGlobal)); err != nil {
				t.Fatal(err)
			}
			files := []Attachment{{Name: "notes.txt", Base64Data: encoded}, {Name: "shot.png", MimeType: "image/png", Base64Data: image}}
			opts := TurnOptions{NativeTools: config.NativeSearch}
			checkDone := func(wantRequests int32) {
				t.Helper()
				waitIdleSession(t, s, id)
				payload, _ := bus.last(events.NameAgentDone)
				done, ok := payload.(events.Done)
				if requests.Load() != wantRequests || !ok || done.Error != "" || done.Content != "answer" || len(done.Searches) != 1 ||
					done.Searches[0].Status != "ok" || len(done.Searches[0].Citations) != 1 || done.Searches[0].Citations[0].URL != source {
					t.Fatalf("after %d requests: %+v", requests.Load(), payload)
				}
			}
			if err := s.SendWithOptions(ctx, id, "search and read my notes", "", "", files, opts); err != nil {
				t.Fatal(err)
			}
			checkDone(2)
			if err := s.RegenerateWithOptions(ctx, id, opts); err != nil {
				t.Fatal(err)
			}
			checkDone(4)
		})
	}
}

func TestSearchEventsBeforeTextAndAfterRetry(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "stop"}[stop], func(t *testing.T) {
			ctx := t.Context()
			service, db, _, modelID := newTestService(t)
			bus := newEventBus()
			service.emitter = bus
			var requests atomic.Int32
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 {
					io.WriteString(w, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"w1","action":{"type":"search","query":"first search"}}}`+"\n\n")
					w.(http.Flusher).Flush()
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					io.WriteString(w, `data: {"type":"response.failed","response":{"status":"failed","error":{"message":"disconnected"}}}`+"\n\n")
					return
				}
				if !stop && n == 2 {
					io.WriteString(w, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","id":"w2","action":{"type":"search","queries":["retry search"]}}}`+"\n\n")
				}
				io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"answer"}]}]}}`+"\n\n")
			}))
			defer server.Close()
			defer server.CloseClientConnections()
			if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: server.URL, Protocol: config.ProtocolOpenAIResponses}); err != nil {
				t.Fatal(err)
			}
			m, err := db.GetModel(ctx, modelID)
			if err != nil {
				t.Fatal(err)
			}
			m.Capabilities = "text,web_search"
			if err := db.UpdateModel(ctx, m); err != nil {
				t.Fatal(err)
			}
			settings, err := service.Settings(ctx)
			if err != nil {
				t.Fatal(err)
			}
			settings.WorkDir, settings.RetryMax, settings.RetryDelayMs = t.TempDir(), 1, 10
			if err := service.SaveSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			session := newSession(t, db, modelID)
			opts := TurnOptions{WebSearch: true}
			if err := service.SendWithOptions(ctx, session.ID, "question", "", "", nil, opts); err != nil {
				t.Fatal(err)
			}
			event := bus.waitFor(t, events.NameAgentSearch).(events.Search)
			snapshot, _, _, searches := service.RunSnapshot(session.ID)
			if event.SessionID != session.ID || event.UserSeq != 1 || event.Search.Status != "running" || len(event.Search.Steps) != 1 || event.Search.Steps[0].Query != "first search" || !snapshot.Running || len(searches) != 1 || searches[0].Search.ID != event.Search.ID {
				t.Fatalf("live event=%+v snapshot=%+v", event, searches)
			}
			if _, ok := bus.find(events.NameAgentDelta); ok {
				t.Fatal("unexpected delta")
			}
			if stop {
				service.Stop(session.ID)
			} else {
				close(release)
			}
			waitIdleSession(t, service, session.ID)
			payload, _ := bus.last(events.NameAgentDone)
			done := payload.(events.Done)
			if stop {
				if !done.Stopped || len(done.Searches) != 1 || done.Searches[0].Status != "interrupted" {
					t.Fatalf("stop: %+v", done)
				}
			} else if done.Error != "" || len(done.Searches) != 2 || done.Searches[0].Status != "retried" || done.Searches[1].Status != "ok" || done.Searches[1].ID == event.Search.ID || done.Searches[1].Steps[0].Query != "retry search" {
				t.Fatalf("retry: %+v", done)
			}
			page, err := db.ListMessagesPage(ctx, session.ID, 0, 80)
			if err != nil {
				t.Fatal(err)
			}
			last := page.Messages[len(page.Messages)-1]
			if len(last.Searches) != len(done.Searches) || last.Searches[0].ID != event.Search.ID || last.Searches[0].Status != done.Searches[0].Status {
				t.Fatalf("history: %+v", page)
			}
			branch, err := db.BranchSession(ctx, session.ID, "copy", "copy", last.Seq)
			if err != nil {
				t.Fatal(err)
			}
			copied, err := db.ListMessages(ctx, branch.ID)
			if err != nil || len(copied[len(copied)-1].Searches) != len(done.Searches) {
				t.Fatalf("branch: %+v %v", copied, err)
			}
			if err := service.RegenerateWithOptions(ctx, session.ID, opts); err != nil {
				t.Fatal(err)
			}
			waitIdleSession(t, service, session.ID)
			rows, err := db.ListMessages(ctx, session.ID)
			if err != nil || len(rows) != 2 || len(rows[0].Searches)+len(rows[1].Searches) != 0 {
				t.Fatalf("regenerated without search: %+v %v", rows, err)
			}
		})
	}
}
