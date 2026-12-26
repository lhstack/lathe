//go:build web

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
)

// 通过真实绑定与 Web 白名单控制一条阻塞中的本机 SSE，不连接供应商。
func TestWebPersistentReasoningControls(t *testing.T) {
	app, _ := newTestApp(t)
	stream := make(subagentEvents, 128)
	app.webEvents = stream
	var calls atomic.Int32
	started := make(chan struct{})
	const legacyDeadline = "2026-01-02T03:04:05Z"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(body)
		if req.Get("reasoning.effort").Str != "disabled" || req.Get("reasoning.experimental").Exists() || req.Get(`tools.#(name=="clock").type`).Str != "namespace" {
			t.Error("unexpected persistent reasoning request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// 旧网关即使发来托管时钟项，也不得取代本地预算或暴露回放标识。
		io.WriteString(w, `data: {"type":"response.output_item.done","output_index":0,"item":{"id":"private","type":"reasoning_deadline","reason":"activated","deadline":"`+legacyDeadline+`"}}`+"\n\n")
		if calls.Add(1) == 1 {
			w.(http.Flusher).Flush()
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("stop did not cancel the in-flight request")
			}
			return
		}
		io.WriteString(w, `data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"reasoning_deadline_exceeded"}}}`+"\n\n")
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(app.service.Close)
	if _, err := app.CreateProvider("responses", upstream.URL, "fixture", "sample", config.ProtocolOpenAIResponses); err != nil {
		t.Fatal(err)
	}
	settings, err := app.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax = 0
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	rpc := webRPC(app)
	call := func(code int, method string, args ...any) []byte {
		t.Helper()
		body, _ := json.Marshal(args)
		req := httptest.NewRequest(http.MethodPost, "/api/call/"+method, bytes.NewReader(body))
		req.SetPathValue("method", method)
		out := httptest.NewRecorder()
		rpc(out, req)
		if out.Code != code || bytes.Contains(out.Body.Bytes(), []byte("private")) {
			t.Fatalf("%s status %d: %s", method, out.Code, out.Body)
		}
		return out.Body.Bytes()
	}
	for _, status := range []string{"stopped", "expired"} {
		session, err := app.CreateSession(status, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		id := session.ID
		if err := app.SendMessage(id, "检查", config.ReasoningPersistent, nil); err != nil {
			t.Fatal(err)
		}
		timeout := time.After(4 * time.Second)
		var done events.Done
		var refreshed string
		for done.SessionID == "" {
			select {
			case <-timeout:
				t.Fatalf("no terminal event for %s", status)
			case payload := <-stream:
				switch event := payload.(type) {
				case events.Queued:
					c := event.Persistent
					if event.SessionID != id || status != "stopped" || c == nil || c.Reason != "turn_start" || refreshed != "" {
						continue
					}
					select {
					case <-started:
					case <-timeout:
						t.Fatal("SSE request did not start")
					}
					if c.Deadline == "" || c.Deadline == legacyDeadline {
						t.Fatalf("missing local turn budget: %+v", c)
					}
					call(400, "StopPersistentReasoning", id, c.RunID+1)
					before := time.Now()
					call(200, "RenewPersistentReasoning", id, c.RunID, c.Deadline)
					call(400, "RenewPersistentReasoning", id, c.RunID, c.Deadline)
					var snapshot SessionRunState
					state := call(200, "SessionRunState", id)
					err := json.Unmarshal(state, &snapshot)
					if err != nil || snapshot.Persistent == nil || snapshot.Persistent.Reason != "manual" || snapshot.Persistent.RunID != c.RunID || gjson.GetBytes(state, "persistent.renewal").Exists() {
						t.Fatalf("snapshot %+v: %v", snapshot, err)
					}
					refreshed = snapshot.Persistent.Deadline
					deadline, err := time.Parse(time.RFC3339Nano, refreshed)
					if err != nil || deadline.Before(before.Add(24*time.Hour)) || deadline.After(time.Now().Add(24*time.Hour)) || calls.Load() != 1 {
						t.Fatalf("manual budget: %s, calls=%d", refreshed, calls.Load())
					}
					call(200, "StopPersistentReasoning", id, c.RunID)
				case events.Done:
					if event.SessionID == id {
						done = event
					}
				}
			}
		}
		if c := done.Persistent; c == nil || c.Status != status || c.Deadline == "" || c.Deadline == legacyDeadline ||
			(status == "stopped" && (!done.Stopped || done.Error != "" || c.Reason != "manual" || c.Deadline != refreshed)) ||
			(status == "expired" && (done.Error == "" || done.Stopped || c.Reason != "turn_start")) {
			t.Fatalf("terminal %s: %+v %+v", status, c, done)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected one upstream call per turn, got %d", calls.Load())
	}
}
