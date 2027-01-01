//go:build !web

package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/mcps"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// Explicit opt-in: the installed Codex CLI, but never the user's account or an
// upstream model. The test server scripts SSE only; it cannot execute tools.
func TestLiveCLI(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires a local Codex CLI and node; set LATHE_TEST_CLI=1")
	}
	t.Run(config.ProtocolCodexCLI, exerciseCLI)
}

// A real native sleep is not a Lathe dynamic tool. Release the background
// command only after the CLI has started sleeping; never race a fixed delay.
func TestLiveCodexTaskSleep(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires a local Codex CLI; set LATHE_TEST_CLI=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const model = "gpt-6.3-astra"
	command, err := json.Marshal(cliJSON{"command": gatedCommand()})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil || r.URL.Path != "/v1/responses" || !gjson.ValidBytes(body) {
			t.Error("unexpected request to offline gateway")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch requests.Add(1) {
		case 1:
			cliSSE(w, model, "launch", "run_command_background", string(command))
		case 2:
			if !strings.Contains(cliOutput(gjson.ParseBytes(body), "launch"), "任务 id") {
				t.Error("background tool did not start")
			}
			cliSSE(w, model, "pause", "clock.sleep", `{"duration_ms":60000}`)
		case 3:
			input := gjson.GetBytes(body, "input").Raw
			if !strings.Contains(input, "Sleep interrupted by new input.") || strings.Count(input, "[后台任务通知") != 1 ||
				strings.Count(input, "gated-report") != 1 {
				t.Error("sleep returned without exactly one background result")
			}
			cliSSE(w, model, "finish", "", "received")
		default:
			t.Error("unexpected follow-up request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	work := t.TempDir()
	s, session := newLiveCodexSession(t, ctx, server.URL, model, store.Session{ID: "sleep", WorkDir: work, Reasoning: config.ReasoningPersistent})
	defer s.Close()
	queue := make(chan any, 64)
	s.emitter = queueHook(func(_ string, v any) {
		switch v.(type) {
		case events.Tool, events.Task, events.Approval, events.Done:
			queue <- v
		}
	})
	s.approver = newApprovalRequester(s.emitter, s.store)
	if err := s.Send(ctx, session.ID, "task-sleep", config.ReasoningPersistent, nil); err != nil {
		t.Fatal(err)
	}
	var started time.Time
	var notices int
	for {
		select {
		case <-ctx.Done():
			_ = s.Stop(session.ID)
			t.Fatal(ctx.Err())
		case event := <-queue:
			switch v := event.(type) {
			case events.Approval:
				if v.ToolName != "run_command_background" || v.CallID != "launch" {
					t.Fatal("unexpected approval")
				}
				if err := s.ResolveApproval(ctx, v.RequestID, true, false, ""); err != nil {
					t.Fatal(err)
				}
			case events.Tool:
				if v.ToolName != "codex_wait" {
					continue
				}
				if v.Status == events.ToolStatusRunning {
					started = time.Now()
					if err := os.WriteFile(filepath.Join(work, "release"), []byte("gated-report"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					t.Logf("native sleep: %s in %v", v.Status, time.Since(started))
				}
			case events.Task:
				if v.InTurnSeq == 0 || v.SessionID != session.ID || !strings.Contains(v.Content, "gated-report") {
					t.Fatal("background notification not delivered to the original turn")
				}
				notices++
			case events.Done:
				if v.Error != "" || v.Stopped || v.More || v.TaskTurn || notices != 1 || v.Content != "received" || requests.Load() != 3 {
					t.Fatalf("wrong outcome: error=%q more=%v notices=%d requests=%d", v.Error, v.More, notices, requests.Load())
				}
				waitIdleSession(t, s, session.ID)
				rows, err := s.store.ListMessages(ctx, session.ID)
				if err != nil || len(rows) != 5 || rows[3].Role != store.RoleTaskResult || rows[4].Content != "received" {
					t.Fatalf("unexpected history: rows=%d err=%v", len(rows), err)
				}
				return
			}
		}
	}
}

// The Code Mode model advertises tools in additional_tools. A nested ask
// would let exec yield to the model while the question is still pending.
func TestLiveCodexBlockingAsk(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires a local Codex CLI; set LATHE_TEST_CLI=1")
	}
	for _, action := range []string{"answer", "skip", "cancel", "stop"} {
		t.Run(action, func(t *testing.T) { exerciseBlockingAsk(t, action) })
	}
}

func exerciseBlockingAsk(t *testing.T, action string) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const model = "gpt-6.3-astra"
	want := map[string]string{"answer": "answer-marker", "skip": "用户跳过此回答", "cancel": "用户手动取消"}[action]
	var requests atomic.Int32
	var released atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil || r.URL.Path != "/v1/responses" || !gjson.ValidBytes(body) {
			t.Error("unexpected request to offline gateway")
			w.WriteHeader(400)
			return
		}
		req := gjson.ParseBytes(body)
		w.Header().Set("Content-Type", "text/event-stream")
		switch requests.Add(1) {
		case 1:
			tools := req.Get(`input.#(type=="additional_tools").tools`)
			ask := tools.Get(`#(name=="lathe_ui").tools.#(name=="ask_user")`)
			exec := tools.Get(`#(name=="functions").tools.#(name=="exec")`)
			if !ask.Exists() || strings.Contains(exec.Raw, "ask_user") || !strings.Contains(exec.Raw, "run_command_background") {
				t.Error("ask_user must be direct-only, with other tools still in exec")
				cliSSE(w, model, "invalid", "", "missing direct question")
				return
			}
			cliSSE(w, model, "ask1", "lathe_ui.ask_user", `{"question":"choose?","options":["A","B"]}`)
		case 2:
			if !released.Load() || action == "stop" || strings.Count(cliOutput(req, "ask1"), want) != 1 {
				t.Error("advanced before reply or lost/duplicated the tool result")
			}
			cliSSE(w, model, "finish", "", "continued")
		default:
			t.Error("unexpected follow-up request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	s, session := newLiveCodexSession(t, ctx, server.URL, model, store.Session{ID: "ask", WorkDir: t.TempDir()})
	defer s.Close()
	queue := make(chan any, 8)
	s.emitter = queueHook(func(_ string, v any) {
		switch v.(type) {
		case events.Ask, events.Done:
			queue <- v
		}
	})
	s.asker = newSessionAsker(s.emitter, s.store)
	if err := s.Send(ctx, session.ID, "ask-probe", "", nil); err != nil {
		t.Fatal(err)
	}
	next := func() any {
		t.Helper()
		select {
		case v := <-queue:
			return v
		case <-ctx.Done():
			_ = s.Stop(session.ID)
			t.Fatal(ctx.Err())
			return nil
		}
	}
	first := next()
	ask, ok := first.(events.Ask)
	if !ok || ask.SessionID != session.ID || ask.CallID != "ask1" || len(ask.Options) != 2 {
		t.Fatalf("expected one question, got %+v", first)
	}
	if action == "answer" {
		select {
		case v := <-queue:
			t.Fatalf("advanced before answer: %+v", v)
		case <-time.After(time.Second):
		}
	}
	if pending := s.PendingInteractions(session.ID).Asks; len(pending) != 1 || pending[0].RequestID != ask.RequestID || requests.Load() != 1 {
		t.Fatal("question no longer blocking the original turn")
	}
	released.Store(true)
	var err error
	switch action {
	case "cancel":
		err = s.CancelTool(session.ID, ask.CallID)
	case "stop":
		err = s.Stop(session.ID)
	default:
		err = s.ResolveAsk(ctx, ask.RequestID, want)
	}
	if err != nil {
		t.Fatal(err)
	}
	last := next()
	done, ok := last.(events.Done)
	if !ok || done.Error != "" || done.More || done.Stopped != (action == "stop") || len(s.PendingInteractions(session.ID).Asks) != 0 {
		t.Fatalf("unexpected end: %+v", last)
	}
	waitIdleSession(t, s, session.ID)
	if action == "stop" {
		if requests.Load() != 1 {
			t.Fatal("stopped question resumed")
		}
		return
	}
	rows, err := s.store.ListMessages(ctx, session.ID)
	if err != nil || requests.Load() != 2 || done.Content != "continued" || len(rows) != 4 ||
		len(rows[1].ToolCalls) != 1 || rows[1].ToolCalls[0].Name != "ask_user" || rows[2].ToolCallID != ask.CallID ||
		strings.Count(rows[2].Content, want) != 1 || rows[3].Content != "continued" {
		t.Fatalf("expected one question, one answer and one continuation: rows=%d requests=%d err=%v", len(rows), requests.Load(), err)
	}
}

func newLiveCodexSession(t *testing.T, ctx context.Context, url, model string, session store.Session) (*Service, store.Session) {
	t.Helper()
	s, db, _, _ := newTestService(t)
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "offline", Protocol: config.ProtocolCodexCLI,
		BaseURL: url + "/v1", APIKey: "synthetic-local", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}); err != nil {
		t.Fatal(err)
	}
	m, err := db.CreateModel(ctx, store.Model{ID: "fixture", Name: model, ProviderID: "p1", ContextWindow: 200000})
	if err != nil {
		t.Fatal(err)
	}
	session.ProviderID, session.ModelID = m.ProviderID, m.ID
	session.Title, session.Approval = session.ID, config.ApprovalSuggest
	session, err = db.CreateSession(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	return s, session
}

// A local API-key profile with a text-only catalog must keep its own routing
// and instructions, but pick up changes to the Flash preset on thread resume.
func TestLiveCodexLocalInputCatalog(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex CLI and loopback fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const model = "deepseek-flash"
	home, work := t.TempDir(), t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "ZDOTDIR", "XDG_CONFIG_HOME", "CODEX_HOME"} {
		t.Setenv(key, home)
	}
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(work, "sample.png")
	if err := os.WriteFile(path, imageData.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(cliJSON{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer fixture-local-only" ||
			gjson.GetBytes(body, "model").Str != model || !bytes.Contains(body, []byte("lathe-local-catalog-marker")) {
			t.Error("local endpoint, auth, model or catalog instructions not preserved")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		n := calls.Add(1)
		switch n {
		case 1, 3:
			cliSSE(w, model, fmt.Sprintf("photo%d", n), "view_image", string(args))
		case 2, 4:
			result := cliOutput(gjson.ParseBytes(body), fmt.Sprintf("photo%d", n-1))
			if n == 2 && !strings.Contains(result, "do not support image inputs") {
				t.Error("text-only preset did not reject the native image tool")
			}
			if n == 4 && (!strings.Contains(result, "input_image") || !strings.Contains(result, "data:image/")) {
				t.Error("native view_image did not return image data on resume")
			}
			cliSSE(w, model, fmt.Sprintf("done%d", n), "", "finished")
		default:
			t.Error("unexpected request")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	catalog := `{"models":[{"slug":"deepseek-flash","display_name":"Flash","supported_reasoning_levels":[],
		"shell_type":"unified_exec","visibility":"list","supported_in_api":true,"priority":1,
		"base_instructions":"lathe-local-catalog-marker","support_verbosity":false,
		"truncation_policy":{"mode":"tokens","limit":10000},"context_window":128000,
		"experimental_supported_tools":[],"input_modalities":["text"]}]}`
	profile := fmt.Sprintf(`model_provider = "test"
model_catalog_json = %q
cli_auth_credentials_store = "file"
[model_providers.test]
name = "Fixture"
base_url = %q
wire_api = "responses"
experimental_bearer_token = "fixture-local-only"
requires_openai_auth = false
supports_websockets = false
`, filepath.Join(home, "models.json"), server.URL+"/v1")
	files := map[string]string{"config.toml": profile, "models.json": catalog}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(home, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, session := newLiveCodexSession(t, ctx, server.URL, model, store.Session{ID: "catalog", WorkDir: work})
	defer s.Close()
	if err := s.store.UpdateProvider(ctx, store.Provider{ID: session.ProviderID, Name: "local", Protocol: config.ProtocolCodexCLI,
		Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthLocal}}); err != nil {
		t.Fatal(err)
	}
	bus := newEventBus()
	s.emitter = bus
	presets, err := s.store.ListModelCapabilityPresets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	preset := matchModelPreset(model, presets)
	if preset == nil || preset.Capabilities != "text,image" {
		t.Fatal("missing Flash image preset")
	}
	for i, caps := range []string{"text", preset.Capabilities} {
		preset.Capabilities = caps
		if err := s.UpdateModelCapabilityPreset(ctx, *preset); err != nil {
			t.Fatal(err)
		}
		if err := s.Send(ctx, session.ID, "inspect sample.png", "", nil); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, s, session.ID)
		end, _ := bus.last(events.NameAgentDone)
		if done, ok := end.(events.Done); !ok || done.Error != "" || done.Content != "finished" || calls.Load() != int32(2*(i+1)) {
			t.Fatalf("local turn %d failed after %d requests: %s", i+1, calls.Load(), done.Error)
		}
	}
	for name, data := range files {
		if got, err := os.ReadFile(filepath.Join(home, name)); err != nil || string(got) != data {
			t.Fatalf("changed local %s", name)
		}
	}
}

// Exercise both persistent Code Mode and the isolated debug tool catalog.
// The server only requests the second file, and never receives the first.
func TestLiveCodexAudioOnDemand(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex CLI and loopback fixture")
	}
	for _, mode := range []string{"session", "debug"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			const model = "gpt-6.3-astra"
			other, selected := controlSilence(864), controlSilence(3244)
			files := []Attachment{{Name: "ignore.wav", MimeType: "audio/wav", Base64Data: other},
				{Name: "listen.wav", MimeType: "audio/x-wav", Base64Data: selected}}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
				if err != nil || r.URL.Path != "/v1/responses" || !gjson.ValidBytes(raw) {
					t.Error("unexpected offline request")
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				req := gjson.ParseBytes(raw)
				if strings.Contains(req.Raw, other) {
					t.Error("unrequested audio was sent")
				}
				switch calls.Add(1) {
				case 1:
					match := regexp.MustCompile(`listen\.wav[^\n]*?，path=(\.lathe/attachments/[^，]+)，工具=read_audio`).FindStringSubmatch(req.Get("input").Raw)
					if len(match) != 2 || strings.Contains(req.Raw, selected) || strings.Contains(req.Raw, "input_audio") {
						t.Error("expected metadata only and an audio reference")
						cliSSE(w, model, "invalid", "", "invalid")
						return
					}
					ns := req.Get(`input.#(type=="additional_tools").tools`)
					namespace, name := "functions", "read_audio"
					if mode == "session" {
						namespace, name = "lathe_media", "lathe_media.read_audio"
					}
					if !ns.Get(`#(name=="`+namespace+`").tools.#(name=="read_audio")`).Exists() ||
						strings.Contains(ns.Get(`#(name=="functions").tools.#(name=="exec")`).Raw, "read_audio") {
						t.Error("missing direct audio declaration or duplicate exec tool")
						cliSSE(w, model, "invalid", "", "invalid")
						return
					}
					args, _ := json.Marshal(cliJSON{"path": match[1]})
					cliSSE(w, model, "audio", name, string(args))
				case 2:
					if !strings.Contains(cliOutput(req, "audio"), "data:audio/wav;base64,"+selected) || strings.Count(req.Raw, selected) != 1 {
						t.Error("audio missing from the selected tool call or sent more than once")
					}
					cliSSE(w, model, "finish", "", "heard")
				default:
					t.Error("unexpected follow-up")
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			s, session := newLiveCodexSession(t, ctx, server.URL, model, store.Session{ID: "audio", WorkDir: t.TempDir()})
			defer s.Close()
			bus := newEventBus()
			s.emitter = bus
			if mode == "session" {
				if err := s.Send(ctx, session.ID, "listen to the second file", "", files); err != nil {
					t.Fatal(err)
				}
				waitIdleSession(t, s, session.ID)
				end, _ := bus.last(events.NameAgentDone)
				if done, ok := end.(events.Done); !ok || done.Error != "" || done.Content != "heard" {
					t.Fatalf("normal session did not finish after the audio tool: %s", done.Error)
				}
				rows, err := s.store.ListMessages(ctx, session.ID)
				stored, e := json.Marshal(rows)
				if err != nil || e != nil || len(rows) != 4 || rows[2].ToolName != "read_audio" || bytes.Contains(stored, []byte(selected)) || bytes.Contains(stored, []byte(other)) {
					t.Fatal("incorrect audio tool rows or media leaked into local history")
				}
			} else {
				def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "audio-debug", ProviderID: session.ProviderID, ModelID: session.ModelID, Instruction: "Listen"})
				if err != nil {
					t.Fatal(err)
				}
				start, err := s.StartSubagentDebug(ctx, session.ID, SubagentDebugRequest{AgentID: def.ID, Prompt: "listen to the second file", Files: files})
				if err != nil {
					t.Fatal(err)
				}
				last := waitForDebug(t, bus, start.ID, "success", "heard")
				if len(last.Tools) != 1 || last.Tools[0].ToolName != "read_audio" || last.Tools[0].Status != "ok" {
					t.Fatal("missing debug read_audio tool result")
				}
			}
			if calls.Load() != 2 {
				t.Fatalf("expected metadata + tool result, got %d requests", calls.Load())
			}
		})
	}
}

// Exercise a real Responses Lite client with the personal tool catalog,
// media tool results and a second isolated thread using the saved conversation.
func TestLivePersonalCodex(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex CLI and loopback fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const model = "gpt-6.3-astra"
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	img, audio := base64.StdEncoding.EncodeToString(buf.Bytes()), controlSilence(3244)
	var requests atomic.Int32
	var audioArgs atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil || r.URL.Path != "/v1/responses" || !gjson.ValidBytes(data) {
			t.Error("unexpected offline request")
			w.WriteHeader(400)
			return
		}
		req := gjson.ParseBytes(data)
		w.Header().Set("Content-Type", "text/event-stream")
		switch requests.Add(1) {
		case 1:
			checkPersonalCodexTools(t, req, "functions")
			input := req.Get("input").Raw
			tools := req.Get(`input.#(type=="additional_tools").tools.#(name=="functions").tools`)
			if !tools.Get(`#(name=="read_img")`).Exists() || !tools.Get(`#(name=="read_audio")`).Exists() || tools.Get(`#(name=="read_video")`).Exists() ||
				!strings.Contains(input, "image/png") || !strings.Contains(input, "audio/wav") ||
				strings.Contains(input, img) || strings.Contains(input, audio) || strings.Contains(input, "input_image") || strings.Contains(input, "input_audio") {
				t.Error("expected only metadata and matching media tools")
			}
			audioArgs.Store(controlTestArgs(controlTestPath(t, input, "sample.wav")))
			cliSSE(w, model, "ctl-img", "read_img", controlTestArgs(controlTestPath(t, input, "sample.png")))
		case 2:
			if !strings.Contains(cliOutput(req, "ctl-img"), img) || strings.Contains(req.Raw, audio) {
				t.Error("incorrect or unrequested image/audio result")
			}
			cliSSE(w, model, "ctl-audio", "read_audio", audioArgs.Load().(string))
		case 3:
			if !strings.Contains(cliOutput(req, "ctl-audio"), "data:audio/wav;base64,"+audio) || strings.Contains(cliOutput(req, "ctl-audio"), img) {
				t.Error("missing or mismatched audio tool result")
			}
			cliSSE(w, model, "ctl-list", "session_list", "{}")
		case 4:
			if !strings.Contains(cliOutput(req, "ctl-list"), "personal-probe") {
				t.Error("missing session result")
			}
			cliSSE(w, model, "ctl-done", "", "第一轮完成")
		case 5:
			input := req.Get("input").Raw
			if strings.Contains(input, img) || strings.Contains(input, audio) || strings.Contains(input, "input_image") || strings.Contains(input, "input_audio") || !strings.Contains(input, "第一轮完成") {
				t.Error("unexpected personal replay")
			}
			question := cliPreviousUserText(req)
			if !strings.Contains(question.Str, "核对附件与会话") || !strings.Contains(question.Str, "sample.png") || !strings.Contains(input, "read_audio path=") {
				t.Error("missing previous user attachment metadata or read receipt")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			args := controlTestArgs(controlTestPath(t, question.Raw, "sample.wav"))
			if args != audioArgs.Load().(string) {
				t.Error("changed historical attachment path")
			}
			cliSSE(w, model, "ctl-again", "read_audio", args)
		case 6:
			if !strings.Contains(cliOutput(req, "ctl-again"), "data:audio/wav;base64,"+audio) || strings.Contains(req.Raw, img) {
				t.Error("historical audio was not selectively loaded")
			}
			cliSSE(w, model, "ctl-next", "", "已延续")
		default:
			t.Error("unexpected retry")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	s, session := newLiveCodexSession(t, ctx, server.URL, model, store.Session{ID: "personal-probe", WorkDir: t.TempDir()})
	defer s.Close()
	prefs, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prefs.WorkDir = session.WorkDir
	if err = s.SaveSettings(ctx, prefs); err != nil {
		t.Fatal(err)
	}
	reply, err := s.DesktopControl(ctx, ControlRequest{Personal: true, ProgressID: controlProgressID, ModelID: session.ModelID, Text: "核对附件与会话", Files: []Attachment{
		{Name: "sample.png", MimeType: "image/png", Base64Data: img},
		{Name: "sample.wav", MimeType: "audio/wav", Base64Data: audio},
	}})
	if err != nil || reply.Text != "第一轮完成" || len(reply.Receipts) != 3 || reply.Receipts[0].Name != "read_img" || reply.Receipts[1].Name != "read_audio" {
		t.Fatalf("first: %v requests=%d receipts=%d", err, requests.Load(), len(reply.Receipts))
	}
	reply, err = s.DesktopControl(ctx, ControlRequest{Personal: true, ModelID: session.ModelID, Text: "重听上轮的音频"})
	if err != nil || reply.Text != "已延续" || requests.Load() != 6 {
		t.Fatal(err, requests.Load())
	}
	history, err := s.ControlHistory(ctx, 0)
	raw, e := json.Marshal(history)
	if err != nil || e != nil || len(history) != 2 || bytes.Contains(raw, []byte(img)) || bytes.Contains(raw, []byte(audio)) {
		t.Fatal("unexpected media in personal history")
	}
}

// prepareRequest 把历史编码在本轮输入之前的一行 JSON 中，文件引用保留在对应的历史用户消息内。
func cliPreviousUserText(req gjson.Result) gjson.Result {
	for _, msg := range req.Get(`input.#(role=="user")#`).Array() {
		for _, part := range msg.Get(`content.#(type=="input_text")#`).Array() {
			prefix, _, ok := strings.Cut(part.Get("text").Str, "\n本轮输入：\n")
			if !ok {
				continue
			}
			history := prefix[strings.LastIndexByte(prefix, '\n')+1:]
			if gjson.Valid(history) {
				return gjson.Get(history, `#(role=="user").text`)
			}
		}
	}
	return gjson.Result{}
}

// Observe real CLI requests, not the presence of the word "web.run" in a prompt.
func TestLivePersonalCodexSearch(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex CLI and loopback fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const model = "gpt-6.3-astra"
	var requests, searches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil || r.Method != http.MethodPost || !gjson.ValidBytes(data) {
			t.Error("invalid offline request")
			w.WriteHeader(400)
			return
		}
		req := gjson.ParseBytes(data)
		switch r.URL.Path {
		case "/v1/alpha/search":
			if searches.Add(1) != 1 || req.Get("commands.search_query.0.q").Str != "lathe-probe" {
				t.Error("unexpected native search")
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"output":"offline-search-result-731"}`)
			return
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
		default:
			t.Error("unexpected route")
			w.WriteHeader(404)
			return
		}
		tools := req.Get(`input.#(type=="additional_tools").tools`)
		web := tools.Get(`#(name=="web").tools.#(name=="run")`).Exists()
		switch requests.Add(1) {
		case 1:
			checkPersonalCodexTools(t, req, "lathe_control")
			if !web {
				t.Error("missing native web.run declaration")
			}
			native := tools.Get(`#(name=="functions").tools`)
			for _, tool := range native.Array() {
				switch tool.Get("name").Str {
				case "exec_command", "shell_command", "apply_patch", "view_image", "read_mcp_resource", "list_mcp_resources":
					t.Errorf("unexpected native tool: %s", tool.Get("name").Str)
				}
			}
			cliSSE(w, model, "lookup", "web.run", `{"search_query":[{"q":"lathe-probe"}]}`)
		case 2:
			if !strings.Contains(cliOutput(req, "lookup"), "offline-search-result-731") {
				t.Error("model did not receive the search result")
			}
			cliSSE(w, model, "dispatch", "lathe_control.session_list", "{}")
		case 3:
			if !strings.Contains(cliOutput(req, "dispatch"), "search-probe") {
				t.Error("missing control tool result after search")
			}
			cliSSE(w, model, "online", "", "搜索完成")
		case 4:
			checkPersonalCodexTools(t, req, "functions")
			if web || req.Get(`tools.#(type=="web_search")`).Exists() {
				t.Error("search leaked into next disabled turn")
			}
			cliSSE(w, model, "offline", "", "离线完成")
		default:
			t.Error("unexpected retry")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	s, session := newLiveCodexSession(t, ctx, server.URL, model, store.Session{ID: "search-probe", WorkDir: t.TempDir()})
	defer s.Close()
	prefs, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prefs.WorkDir = session.WorkDir
	if err = s.SaveSettings(ctx, prefs); err != nil {
		t.Fatal(err)
	}
	m, err := s.store.GetModel(ctx, session.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,web_search"
	if err := s.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	in := ControlRequest{Personal: true, ModelID: m.ID, NativeTools: config.NativeSearch, Text: "查询", ProgressID: controlProgressID}
	reply, err := s.DesktopControl(ctx, in)
	if err != nil || reply.Text != "搜索完成" || requests.Load() != 3 || searches.Load() != 1 {
		t.Fatalf("enabled: %v responses=%d searches=%d", err, requests.Load(), searches.Load())
	}
	if reply.Progress == nil || len(reply.Progress.Searches) != 1 || reply.Progress.Searches[0].Status != "ok" {
		t.Error("missing completed search in control progress")
	}
	in.NativeTools, in.Text, in.ProgressID = 0, "仅离线", "7185a5b3ef5fcce5adabbd27d26e9099"
	reply, err = s.DesktopControl(ctx, in)
	if err != nil || reply.Text != "离线完成" || requests.Load() != 4 || searches.Load() != 1 || reply.Progress == nil || len(reply.Progress.Searches) != 0 {
		t.Fatalf("disabled: %v responses=%d searches=%d", err, requests.Load(), searches.Load())
	}
}

// Non-Lite models receive the hosted search declaration instead of web.run.
func TestLiveControlCodexHostedSearch(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires local Codex CLI and loopback fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const model = "gpt-5.4"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil || r.URL.Path != "/v1/responses" || requests.Add(1) != 1 {
			t.Error("unexpected hosted request")
			w.WriteHeader(400)
			return
		}
		req := gjson.ParseBytes(data)
		if !req.Get(`tools.#(type=="web_search").external_web_access`).Bool() {
			t.Error("missing live hosted search declaration")
		}
		if req.Get(`tools.#(name=="exec_command")`).Exists() || req.Get(`tools.#(name=="shell_command")`).Exists() {
			t.Error("unexpected native shell")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		cliSSE(w, model, "hosted", "", "确认")
	}))
	defer server.Close()
	s, session := newLiveCodexSession(t, ctx, server.URL, model, store.Session{ID: "hosted", WorkDir: t.TempDir()})
	defer s.Close()
	m, err := s.store.GetModel(ctx, session.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	m.Capabilities = "text,web_search"
	if err := s.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	reply, err := s.ControlChat(ctx, ControlRequest{Personal: true, ModelID: m.ID, NativeTools: config.NativeSearch, Text: "核查", ProgressID: controlProgressID})
	if err != nil || reply.Text != "确认" || requests.Load() != 1 || reply.Progress == nil || len(reply.Progress.Searches) != 0 {
		t.Fatalf("hosted: %v responses=%d", err, requests.Load())
	}
}

func checkPersonalCodexTools(t *testing.T, req gjson.Result, namespace string) {
	t.Helper()
	// Responses Lite declares functions in developer input. Tool names
	// mentioned in prompts are not declarations.
	declaration := req.Get(`input.#(type=="additional_tools")`)
	ns := declaration.Get(`tools.#(name=="` + namespace + `")`)
	if declaration.Get("role").Str != "developer" || ns.Get("type").Str != "namespace" || !ns.Get("tools").IsArray() {
		t.Error("missing Responses Lite developer tool namespace")
		return
	}
	declared := make(map[string]int)
	for _, spec := range ns.Get("tools").Array() {
		if spec.Get("type").Str == "function" && spec.Get("parameters.type").Str == "object" {
			declared[spec.Get("name").Str]++
		}
	}
	for _, name := range []string{"session_list", "session_append", "session_enqueue", "control_admin", "control_memory", "bash", "run_command_background"} {
		if declared[name] != 1 {
			t.Errorf("expected one declaration for %s, got %d", name, declared[name])
		}
	}
}

// Exercise the zero-tool path used by non-agent requests. A 401 must end the
// request even when the caller configured normal HTTP retries.
func TestLiveCLIWithoutTools(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires a local Codex CLI; set LATHE_TEST_CLI=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const model, path, header, key = "gpt-5.4", "/v1/responses", "Authorization", "Bearer synthetic-key"
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || r.URL.Path != path || r.Header.Get(header) != key || !gjson.ValidBytes(body) || len(gjson.GetBytes(body, "tools").Array()) != 0 {
			t.Error("unexpected endpoint, credentials or tools in text-only request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if bytes.Contains(body, []byte("reject-fixture")) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"fixture-private-error"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		cliSSE(w, model, "text", "", "text-only-ok")
	}))
	defer srv.Close()
	endpoint := srv.URL + "/v1"
	cm, err := provider.NewChatModel(ctx, provider.Credentials{ProviderName: "fixture", Protocol: config.ProtocolCodexCLI, ModelName: model, BaseURL: endpoint, APIKey: "synthetic-key", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}})
	if err != nil {
		t.Fatal(err)
	}
	cm = provider.WithRetry(cm, provider.RetryPolicy{Max: 2})
	defer provider.CloseModel(cm)
	out, err := cm.Generate(ctx, []*schema.Message{schema.UserMessage("plain-fixture")})
	if err != nil || out == nil || out.Content != "text-only-ok" || len(out.ToolCalls) != 0 || requests.Load() != 1 {
		t.Fatalf("text-only: %v, requests=%d", err, requests.Load())
	}
	_, err = cm.Generate(ctx, []*schema.Message{schema.UserMessage("reject-fixture")})
	if err == nil || ctx.Err() != nil || strings.Contains(err.Error(), "fixture-private-error") || requests.Load() != 2 {
		t.Fatalf("401 not handled as a single redacted failure, requests=%d", requests.Load())
	}
}

type cliJSON = map[string]any
type cliStep struct {
	name string
	args cliJSON
	want string
}

func exerciseCLI(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	work := t.TempDir()
	s, db, _, _ := newTestService(t)
	const modelName = "gpt-5.4"
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 32, 32))); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{".lathe/skills/cli-probe/SKILL.md": "---\nname: cli-probe\ndescription: probe-index\n---\nprobe-body\n", ".lathe/skills/cli-probe/references/check.md": "probe-resource\n", "pic.png": img.String()}
	for name, body := range files {
		path := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mini, err := filepath.Abs("../mcps/testdata/mini-server.cjs")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveMCPServer(ctx, work, mcps.ServerConfig{Name: "mini", Transport: mcps.TransportStdio, Command: "node", Args: []string{mini}}, string(mcps.ScopeProject)); err != nil {
		t.Fatal(err)
	}
	steps := []cliStep{
		{"ask_user", cliJSON{"question": "cancel?"}, "用户手动取消"},
		{"ask_user", cliJSON{"question": "choose?", "options": []string{"yes", "no"}}, "yes"},
		{"mcp__mini__echo", cliJSON{"text": "cli-mcp"}, "echo: cli-mcp"},
		{"list_subagents", cliJSON{}, "cli-child"},
		{"run_subagent", cliJSON{"name": "cli-child", "prompt": "child-request"}, "child-done"},
		{"run_command_background", cliJSON{"command": "echo cli-background"}, "id"},
	}
	var mu sync.Mutex
	step := 0
	id := func(n int) string { return fmt.Sprintf("call_lathe_%d", n) }
	controlCalls := 0
	stopStarted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
		if err != nil || !gjson.ValidBytes(body) || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer synthetic-local" {
			t.Errorf("wrong request path or fixture authentication: %s", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		if (bytes.Contains(body, []byte("control-request")) || bytes.Contains(body, []byte("wait-for-stop"))) && r.Header.Get("X-Lathe-Fixture") != "native" {
			t.Error("native provider header was not preserved")
		}
		if bytes.Contains(body, []byte("wait-for-stop")) {
			stopStarted <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-time.After(12 * time.Second):
				t.Error("CLI not stopped")
			}
			return
		}
		mu.Lock()
		defer mu.Unlock()
		req := gjson.ParseBytes(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if bytes.Contains(body, []byte("fixture-private")) {
			t.Error("private input sent")
			w.WriteHeader(400)
			return
		}
		if bytes.Contains(body, []byte("control-request")) {
			controlCalls++
			if !bytes.Contains(body, []byte("history-answer")) {
				t.Error("control history missing")
			}
			if controlCalls == 1 {
				cliSSE(w, modelName, "control1", "control", `{"command":"status"}`, cliStep{"tasks", cliJSON{"command": "pending"}, "control2"})
			} else {
				if !strings.Contains(cliOutput(req, "control1"), "runningSessions") || !strings.Contains(cliOutput(req, "control2"), "approvals") {
					t.Error("missing control tool results by id")
				}
				cliSSE(w, modelName, "control3", "", "control-done")
			}
			return
		}
		if !strings.Contains(string(body), "root-request") && strings.Contains(string(body), "child-request") {
			cliSSE(w, req.Get("model").String(), "child", "", "child-done")
			return
		}
		n := step
		step++
		if n > len(steps) {
			if n != len(steps)+1 || !bytes.Contains(body, []byte("cli-background")) || bytes.Count(body, []byte("[后台任务通知")) != 1 {
				t.Error("missing background continuation")
			}
			cliSSE(w, modelName, id(n), "", "task-done")
			return
		}
		if !bytes.Contains(body, []byte("root-request")) || !bytes.Contains(body, []byte("probe-index")) {
			t.Error("missing prompt or skill index")
		}
		if n == 0 && (bytes.Contains(body, []byte("probe-body")) || bytes.Contains(body, []byte("probe-resource"))) {
			t.Error("eager skill content")
		}
		if n == 0 {
			if bytes.Contains(body, []byte("attachment-value")) {
				t.Error("text attachment was inlined")
			}
			match := regexp.MustCompile(`path=(\.lathe/attachments/[^，\\"\s]+)`).FindSubmatch(body)
			if len(match) != 2 {
				t.Error("attachment path missing")
				w.WriteHeader(400)
				return
			}
		}
		if n > 0 {
			last := steps[n-1]
			output := cliOutput(req, id(n-1))
			if !strings.Contains(output, last.want) {
				t.Errorf("%s: missing result for %s (%d bytes)", last.name, id(n-1), len(output))
			}
		}
		if n == len(steps) {
			if bytes.Contains(body, []byte("[后台任务通知")) {
				if bytes.Count(body, []byte("[后台任务通知")) != 1 {
					t.Error("repeated in-turn notification")
				}
				cliSSE(w, modelName, id(n), "", "task-done")
				return
			}
			cliSSE(w, modelName, id(n), "", "root-done")
			return
		}
		call := steps[n]
		name := call.name
		if strings.HasPrefix(name, "mcp__") {
			name = fmt.Sprintf("lathe_%x", sha256.Sum256([]byte(name)))[:31]
		}
		if name == "ask_user" {
			name = "lathe_ui.ask_user"
		}
		found := false
		for _, tool := range req.Get("tools").Array() {
			wire := tool.Get("name").String()
			if wire == "lathe_ui" && tool.Get(`tools.#(name=="ask_user")`).Exists() {
				wire = "lathe_ui.ask_user"
			}
			if wire == name {
				found = true
			}
			switch wire {
			case "ask_user", "read", "write", "edit", "glob", "grep", "bash", "todo_write", "skill_list", "read_skill", "read_img", "read_video", "request_user_input", "spawn_agent", "image_generation":
				t.Errorf("unexpected duplicate tool %q", wire)
			}
		}
		if !found {
			t.Errorf("missing tool %s", name)
			w.WriteHeader(400)
			return
		}
		raw, _ := json.Marshal(call.args)
		cliSSE(w, modelName, id(n), name, string(raw))
	}))
	defer server.Close()
	defer s.Close()
	url := server.URL + "/v1"
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "cli-test", Protocol: config.ProtocolCodexCLI, BaseURL: url, APIKey: "synthetic-local", Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthKey}}); err != nil {
		t.Fatal(err)
	}
	m, err := db.CreateModel(ctx, store.Model{ID: "fixture", ProviderID: "p1", Name: modelName, ContextWindow: 200000, Capabilities: config.CapabilityImage})
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.CreateSession(ctx, store.Session{ID: "cli", ProviderID: "p1", ModelID: m.ID, Title: "cli", WorkDir: work, Approval: config.ApprovalSuggest})
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "cli-child", ProviderID: "p1", ModelID: m.ID, Instruction: "child system"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetSessionSubAgents(ctx, session.ID, []string{child.ID}); err != nil {
		t.Fatal(err)
	}
	queue := make(chan any, 256)
	status := map[string]string{}
	s.emitter = queueHook(func(name string, payload any) {
		switch payload.(type) {
		case events.Approval, events.Ask, events.Tool, events.Task, events.Done:
			queue <- payload
		}
	})
	s.approver = newApprovalRequester(s.emitter, db)
	s.asker = newSessionAsker(s.emitter, db)
	fileInput := Attachment{Name: "sample.txt", MimeType: "text/plain", Base64Data: base64.StdEncoding.EncodeToString([]byte("attachment-value"))}
	if err := s.Send(ctx, session.ID, "root-request", "", []Attachment{fileInput}); err != nil {
		t.Fatal(err)
	}
	// A fast command may complete before the native turn closes. Only a
	// genuine handoff should create a second turn.
	wantTurns, notices := 2, 0
	for finished := 0; finished < wantTurns; {
		var payload any
		select {
		case <-ctx.Done():
			_ = s.Stop(session.ID)
			t.Fatal(ctx.Err())
		case payload = <-queue:
		}
		switch v := payload.(type) {
		case events.Approval:
			if err := s.ResolveApproval(ctx, v.RequestID, true, false, ""); err != nil {
				t.Error(err)
			}
		case events.Ask:
			if v.CallID == id(0) {
				if err := s.CancelTool(session.ID, v.CallID); err != nil {
					t.Error(err)
				}
			} else if err := s.ResolveAsk(ctx, v.RequestID, "yes"); err != nil {
				t.Error(err)
			}
		case events.Tool:
			if v.Status != events.ToolStatusRunning {
				if status[v.CallID] != "" {
					t.Errorf("duplicate end event: %s", v.CallID)
				}
				status[v.CallID] = v.Status
				t.Log(v.ToolName, v.Status)
			}
		case events.Task:
			notices++
			if v.InTurnSeq != 0 {
				wantTurns = 1
			}
		case events.Done:
			finished++
			if v.Error != "" {
				t.Fatal(v.Error)
			}
		}
	}
	waitIdleSession(t, s, session.ID)
	for n, call := range steps {
		want := events.ToolStatusOK
		if n == 0 {
			want = events.ToolStatusCancelled
		}
		if status[id(n)] != want {
			t.Errorf("%s: %s, want %s", call.name, status[id(n)], want)
		}
	}
	if audits, err := s.ListApprovals(ctx, session.ID, 20); err != nil || len(audits) == 0 {
		t.Fatal("missing approval log", err)
	}
	rows, err := s.ListMessages(ctx, session.ID)
	if err != nil || notices != 1 || len(rows) < 3 || !strings.HasSuffix(rows[len(rows)-1].Content, "task-done") {
		t.Fatal("wrong task history", err)
	}
	if wantTurns == 1 {
		if rows[len(rows)-2].Role != store.RoleTaskResult {
			t.Fatal("missing in-turn result")
		}
	} else if rows[len(rows)-2].Role != store.RoleTask || rows[len(rows)-3].Content != "root-done" {
		t.Fatal("missing task handoff")
	}
	// Run the control center via a synthetic local config rather than an
	// explicit key. The mock server checks both URL and credentials again.
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	body := fmt.Sprintf(`model_provider = "test"
[model_providers.test]
name = "Fixture"
base_url = %q
wire_api = "responses"
experimental_bearer_token = "synthetic-local"
http_headers = { "X-Lathe-Fixture" = "native" }
requires_openai_auth = false
supports_websockets = false
`, url)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "cli-test", Protocol: config.ProtocolCodexCLI, Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthLocal}}); err != nil {
		t.Fatal(err)
	}
	for _, private := range []ControlRequest{{ModelID: m.ID, Text: "fixture-private", Audio: &ControlAudio{}}, {ModelID: m.ID, Text: "fixture-private", Files: []Attachment{{Name: "private"}}}} {
		if _, err := s.ControlChat(ctx, private); err == nil || !strings.Contains(err.Error(), "仅上传一次") {
			t.Fatalf("privacy check: %v", err)
		}
	}
	reply, err := s.ControlChat(ctx, ControlRequest{ModelID: m.ID, Text: "control-request", History: []ControlTurn{{Question: "history-question", Answer: "history-answer"}}})
	if err != nil || reply.Text != "control-done" || len(reply.Queries) != 2 {
		t.Fatalf("control reply failed: %v (queries %d)", err, len(reply.Queries))
	}
	t.Log("control: two calls in one model response, both returned by ID")
	if err = s.Send(ctx, session.ID, "wait-for-stop", "", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopStarted:
	case <-time.After(12 * time.Second):
		t.Fatal("no model request to stop")
	}
	if err = s.Stop(session.ID); err != nil {
		t.Fatal(err)
	}
	waitIdleSession(t, s, session.ID)
}

func cliOutput(r gjson.Result, id string) string {
	for _, m := range r.Get("input").Array() {
		if m.Get("type").String() == "function_call_output" && m.Get("call_id").String() == id {
			return m.Get("output").String()
		}
	}
	return ""
}

func cliSSE(w http.ResponseWriter, model, id, name, value string, extra ...cliStep) {
	seq := 0
	emit := func(kind string, fields cliJSON) {
		fields["type"] = kind
		fields["sequence_number"] = seq
		seq++
		raw, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
	}
	usage := cliJSON{"input_tokens": 321, "output_tokens": 23, "total_tokens": 344}
	response := cliJSON{"id": "resp_" + id, "object": "response", "created_at": time.Now().Unix(), "model": model, "status": "in_progress", "output": []any{}}
	emit("response.created", cliJSON{"response": response})
	item := cliJSON{"type": "message", "role": "assistant", "content": []any{}, "id": "msg_" + id, "status": "in_progress"}
	if name != "" {
		item = cliJSON{"type": "function_call", "name": name, "call_id": id, "arguments": "", "id": "fc_" + id, "status": "in_progress"}
		if namespace, tool, ok := strings.Cut(name, "."); ok {
			item["name"], item["namespace"] = tool, namespace
		}
	}
	emit("response.output_item.added", cliJSON{"output_index": 0, "item": item})
	if name != "" {
		item["arguments"] = value
		emit("response.function_call_arguments.delta", cliJSON{"output_index": 0, "item_id": item["id"], "delta": value})
		emit("response.function_call_arguments.done", cliJSON{"output_index": 0, "item_id": item["id"], "arguments": value})
	} else {
		part := cliJSON{"type": "output_text", "text": "", "annotations": []any{}}
		emit("response.content_part.added", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "part": part})
		emit("response.output_text.delta", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "delta": value})
		part["text"] = value
		item["content"] = []any{part}
		emit("response.output_text.done", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "text": value})
		emit("response.content_part.done", cliJSON{"output_index": 0, "content_index": 0, "item_id": item["id"], "part": part})
	}
	item["status"] = "completed"
	emit("response.output_item.done", cliJSON{"output_index": 0, "item": item})
	items := []cliJSON{item}
	for i, call := range extra {
		raw, _ := json.Marshal(call.args)
		next := cliJSON{"type": "function_call", "name": call.name, "call_id": call.want, "arguments": "", "id": "fc_" + call.want, "status": "in_progress"}
		emit("response.output_item.added", cliJSON{"output_index": i + 1, "item": next})
		next["arguments"], next["status"] = string(raw), "completed"
		emit("response.function_call_arguments.delta", cliJSON{"output_index": i + 1, "item_id": next["id"], "delta": string(raw)})
		emit("response.function_call_arguments.done", cliJSON{"output_index": i + 1, "item_id": next["id"], "arguments": string(raw)})
		emit("response.output_item.done", cliJSON{"output_index": i + 1, "item": next})
		items = append(items, next)
	}
	response["status"], response["output"], response["usage"] = "completed", items, usage
	emit("response.completed", cliJSON{"response": response})
}
