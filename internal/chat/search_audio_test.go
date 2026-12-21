package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/events"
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

func TestSteerLocalTurnIgnoresDraftSearchAttachmentLimits(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	session := newSession(t, db, model)
	enableSteeringSearch(t, s, session)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: "http://localhost", Protocol: config.ProtocolOpenAIChat}); err != nil {
		t.Fatal(err)
	}
	id := session.ID
	if _, err := s.claimRunWithOptions(ctx, id, &TurnOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	audio := []Attachment{{Name: "sound.wav", MimeType: "audio/wav", Base64Data: "UklGRgAAAABXQVZFZm10IA=="}}
	// 同一个附件，独立搜索轮不支持，追加到当前普通轮则可以作为文件使用。
	if err := s.SendWithOptions(ctx, id, "later", "", "later", audio, TurnOptions{WebSearch: true}); err == nil {
		t.Fatal("ordinary queue bypassed search-only attachment validation")
	}
	if err := s.SendWithOptions(ctx, id, "now", "", "now", audio, TurnOptions{WebSearch: true, Steer: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.EditQueued(ctx, id, "now", "edited", audio); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelQueued(ctx, id, "now"); err != nil {
		t.Fatal(err)
	}
	s.finishRun(id, ctx)
}

func TestSearchOnlyDirectImageAndUnsupportedSteer(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	bus := newEventBus()
	s.emitter = bus
	const image = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	id := newSession(t, db, model).ID
	audio := []Attachment{{Name: "sound.wav", MimeType: "audio/wav", Base64Data: "UklGRgAAAABXQVZFZm10IA=="}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if !gjson.GetBytes(b, "web_search_options").Exists() || len(gjson.GetBytes(b, "tools").Array()) != 0 || !strings.Contains(string(b), image) || strings.Contains(string(b), "read_img") {
			t.Error("expected search with direct image and no local tools")
		}
		// 非搜索消息本可排队；改为引导时必须按本轮实际的仅搜索模型重新验证附件。
		if err := s.SendTracked(ctx, id, "listen", "", "audio", audio, false); err != nil {
			t.Error(err)
		}
		if err := s.SteerQueued(ctx, id, "audio"); err == nil || !strings.Contains(err.Error(), "不支持这种附件") {
			t.Errorf("unsupported queued audio: %v", err)
		}
		if err := s.SendTracked(ctx, id, "listen now", "", "direct", audio, true); err == nil {
			t.Error("unsupported audio accepted as search guidance")
		}
		if q := s.QueuedMessages(id); len(q) != 1 || q[0].WebSearch || q[0].Steering || len(q[0].Attachments) != 1 {
			t.Errorf("rejected conversion changed queued message: %+v", q)
		}
		if err := s.CancelQueued(ctx, id, "audio"); err != nil {
			t.Error(err)
		}
		if err := s.SendTracked(ctx, id, "text only", "", "edit", nil, true); err != nil {
			t.Error(err)
		}
		if err := s.EditQueued(ctx, id, "edit", "listen", audio); err == nil {
			t.Error("unsupported edit accepted as search guidance")
		}
		if q := s.QueuedMessages(id); len(q) != 1 || !q[0].Steering || q[0].Content != "text only" || len(q[0].Attachments) != 0 {
			t.Errorf("rejected edit changed guidance: %+v", q)
		}
		if err := s.CancelQueued(ctx, id, "edit"); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"answer"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "test", BaseURL: srv.URL, Protocol: config.ProtocolOpenAIChat}); err != nil {
		t.Fatal(err)
	}
	m, err := db.GetModel(ctx, model)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,image,web_search"
	if err := db.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.WorkDir = t.TempDir()
	cfg.RetryMax = 0
	if err := s.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	run, err := s.claimRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	err = s.SendWithOptions(ctx, id, "listen", "", "q", audio, TurnOptions{WebSearch: true, Steer: true})
	if err == nil || run.Err() != nil || s.PendingMessages(id) > 0 {
		t.Fatalf("unsupported search input err=%v, run=%v", err, run.Err())
	}
	s.finishRun(id, ctx)
	err = s.SendWithOptions(ctx, id, "look at photo", "", "q", []Attachment{{Name: "shot.png", MimeType: "image/png", Base64Data: image}}, TurnOptions{WebSearch: true})
	if err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, id)
	done, _ := bus.last(events.NameAgentDone)
	if _, ok := bus.find(events.NameAgentSearch); ok {
		t.Fatal("no native search evidence, unexpected search event")
	}
	if done == nil || done.(events.Done).Content != "answer" {
		t.Fatalf("done=%+v", done)
	}
	history, err := s.loadHistory(ctx, id)
	if err != nil || len(history) != 2 || len(history[0].UserInputMultiContent) != 0 || strings.Contains(history[0].Content, image) {
		t.Fatalf("unexpected history: %v, %v", history, err)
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
