//go:build web

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/shell"
	"lathe/internal/store"
)

func TestWebScheduleLifecycle(t *testing.T) {
	app, _ := newTestApp(t)
	app.startup(t.Context())
	t.Cleanup(func() { app.shutdown(t.Context()) })
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/call/{method}", webRPC(app))
	call := func(name string, out any, args ...any) {
		t.Helper()
		if args == nil {
			args = []any{}
		}
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/call/"+name, bytes.NewReader(b))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		if out != nil {
			if err = json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatal(name, err)
			}
		}
	}
	view, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat)
	if err != nil || len(view.Models) == 0 {
		t.Fatal(err)
	}
	var options []struct {
		ID string `json:"id"`
	}
	for _, kind := range []string{"skill", "mcp"} {
		call("ScheduleToolOptions", &options, "", view.ID, view.Models[0].ID, kind)
		if len(options) != 0 {
			t.Fatal(options)
		}
	}
	var interpreters []struct {
		ID string `json:"id"`
	}
	call("ScheduleInterpreters", &interpreters)
	available := false
	for _, option := range interpreters {
		if option.ID == shell.IDSh {
			available = true
		}
	}
	if !available {
		t.Skip("sh not available")
	}
	task := store.ScheduledTask{Name: "web", Type: "script", Config: store.ScheduleDefinition{Interpreter: shell.IDSh, Script: "printf 'web-result'", WorkDir: t.TempDir(), Trigger: store.ScheduleTrigger{Kind: "interval", Seconds: 3600}, TimeoutSeconds: 5, Condition: "never"}}
	var preview []int64
	call("SchedulePreview", &preview, task.Config.Trigger)
	if len(preview) != 5 {
		t.Fatal(preview)
	}
	call("SaveSchedule", &task, task)
	if task.ID == "" || task.Revision != 1 || task.Config.Tools == nil || task.Config.Targets == nil || task.Config.Trigger.Days == nil {
		t.Fatal(task)
	}
	var loaded store.ScheduledTask
	call("GetSchedule", &loaded, task.ID)
	if loaded.ID != task.ID || loaded.Config.Targets == nil || loaded.Config.Tools == nil || loaded.Config.Trigger.Days == nil {
		t.Fatalf("editor lists are not JSON arrays: %+v", loaded.Config)
	}
	call("EnableSchedule", &task, task.ID, task.Revision, true)
	var page store.SchedulePage
	call("ListSchedules", &page, "web", "script", 1, 10)
	if page.Total != 1 || page.Items[0].NextAt <= 0 {
		t.Fatal(page)
	}
	var id string
	call("RunSchedule", &id, task.ID)
	var detail store.ScheduleRun
	until := time.Now().Add(5 * time.Second)
	for {
		call("GetScheduleRun", &detail, id)
		if detail.Run.Status != "running" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if detail.Output.Text != "web-result" || detail.Run.Status != "succeeded" {
		t.Fatalf("detail %+v", detail)
	}
	var history store.ScheduleRunPage
	call("ListScheduleRuns", &history, task.ID, 1, 20)
	if history.Total != 1 || history.Items[0].ID != id {
		t.Fatal(history)
	}
	call("DeleteSchedule", nil, task.ID, task.Revision)
	call("ListSchedules", &page, "", "", 1, 10)
	if page.Total != 0 {
		t.Fatal(page)
	}
}
