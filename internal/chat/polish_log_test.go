package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/reqlog"
)

func TestPolishRetryValidationDiagnostics(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			fmt.Fprint(w, `{"error":{"type":"server_error","message":"PRIVATE-response test-key"}}`)
			return
		}
		invalid := strings.NewReplacer("一", "PRIVATE-version", "二", "PRIVATE-version").Replace(validPolish)
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, invalid)
	})
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 100
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	_, err = s.PolishDraft(ctx, id, PolishRequest{ModelID: "m1", Text: "PRIVATE-draft", Extra: "PRIVATE-extra"})
	if !errors.Is(err, errPolishOutput) || calls.Load() != 2 {
		t.Fatalf("requests=%d, error=%v", calls.Load(), err)
	}
	rows := polishDiagnostics(t, s)
	assertPolishPhases(t, rows, "request,result,retry,request,result,validate,finish")
	for i, row := range rows {
		if row.RequestID != rows[0].RequestID || row.OperationID != rows[0].OperationID || (i < 3 && row.Attempt != 1) || (i >= 3 && row.Attempt != 2) {
			t.Fatal(rows)
		}
	}
	if rows[1].HTTPStatus != 503 || rows[2].ErrorCode != "http_503" || rows[3].HTTPStatus != 0 || rows[4].HTTPStatus != 200 || rows[4].Outcome != "success" || rows[5].ErrorCode != "duplicate_version" || rows[6].Outcome != "failed" || rows[6].DurationMs < 1 {
		t.Fatal(rows)
	}
	checkPromptAssociations(t, s, []reqlog.DiagnosticEntry{rows[0], rows[3]})
}

func TestPolishRetryThenFallbackWithPersistentDefault(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	s, id, _ := contextGateway(t, config.ProtocolOpenAIResponses, 100000, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(data)
		if req.Get("reasoning.effort").Str != "disabled" || strings.Contains(req.Get("input").Raw, "<current_time_reminder>") || strings.Contains(req.Get("input").Raw, "The task deadline is ") {
			t.Error("independent polish request changed effort or inherited turn time")
		}
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1, 2:
			checkNativePolish(t, config.ProtocolOpenAIResponses, req, false)
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"text.format is not supported PRIVATE-response"}}`)
		case 3:
			checkPolishFunction(t, config.ProtocolOpenAIResponses, req)
			writePolishResponse(w, config.ProtocolOpenAIResponses, true)
		default:
			t.Error("unexpected extra request")
		}
	})
	m, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	m.Reasoning = config.ReasoningPersistent
	if err := s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDefaultPolishModel(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 1, 100
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	file := Attachment{Name: "PRIVATE-file.txt", MimeType: "text/plain", Base64Data: "UFJJVkFURS1maWxl"}
	got, err := s.PolishDraft(ctx, id, PolishRequest{ModelID: m.ID, Text: "PRIVATE-draft", Files: []Attachment{file}})
	if err != nil || len(got) != 5 || calls.Load() != 3 {
		t.Fatalf("calls=%d, versions=%d, err=%v", calls.Load(), len(got), err)
	}
	rows := polishDiagnostics(t, s)
	assertPolishPhases(t, rows, "request,result,retry,request,result,fallback,request,result,validate,finish")
	for i, row := range rows {
		if row.OperationID == "" || row.OperationID != rows[0].OperationID || row.RequestID == "" {
			t.Fatal("missing correlation", row)
		}
		if i < 6 {
			if row.RequestID != rows[0].RequestID || row.OutputMode != "json_schema" || row.Attempt != 1+i/3 {
				t.Fatal("wrong native attempt", row)
			}
		} else if row.RequestID == rows[0].RequestID || row.RequestID != rows[6].RequestID || row.OutputMode != polishFunction || row.Attempt != 1 {
			t.Fatal("wrong fallback attempt", row)
		}
	}
	if rows[1].HTTPStatus != 400 || rows[4].HTTPStatus != 400 || rows[6].HTTPStatus != 0 || rows[9].HTTPStatus != 200 || rows[9].Outcome != "success" {
		t.Fatal("stale HTTP status across attempts", rows)
	}
	checkPromptAssociations(t, s, []reqlog.DiagnosticEntry{rows[0], rows[3], rows[6]})
}

func TestPolishEarlyFailureDiagnostics(t *testing.T) {
	s, id, _ := contextGateway(t, config.ProtocolOpenAIResponses, 100000, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected model request") })
	ctx := t.Context()
	if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	m, err := s.store.GetModel(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	m.ContextWindow = 1024
	if err := s.store.UpdateModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	input := PolishRequest{ModelID: "m1", Text: strings.Repeat("PRIVATE-draft", 5000)}
	if _, err := s.PolishDraft(ctx, id, input); !errors.Is(err, errPolishWindow) {
		t.Fatal(err)
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if _, err := s.PolishDraft(expired, id, input); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err := s.PolishDraft(stopped, id, input); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	rows := polishDiagnostics(t, s)
	assertPolishPhases(t, rows, "finish,finish,finish")
	if rows[0].Stage != "preflight" || rows[0].ErrorCode != "context_window_exceeded" || rows[1].ErrorCode != "timeout" || rows[2].Outcome != "cancelled" || rows[0].OperationID == rows[1].OperationID {
		t.Fatal(rows)
	}
	for _, row := range rows {
		if row.HTTPStatus != 0 || row.Attempt != 0 {
			t.Fatal("invented request", row)
		}
	}
}

func checkPolishDiagnostics(t *testing.T, s *Service, id, protocol string, fallback bool) {
	t.Helper()
	rows := polishDiagnostics(t, s)
	want := "request,result,validate,finish"
	if fallback {
		want = "request,result,fallback," + want
	}
	assertPolishPhases(t, rows, want)
	var requests []reqlog.DiagnosticEntry
	for i, row := range rows {
		if row.Phase == "request" {
			requests = append(requests, row)
		}
		if row.OperationID == "" || row.OperationID != rows[0].OperationID || row.RequestID == "" || row.SessionID != id || row.Attempt != 1 || row.Protocol != protocol {
			t.Fatal(row)
		}
		if !fallback || i < 3 {
			if row.OutputMode != "json_schema" || row.RequestID != rows[0].RequestID {
				t.Fatal(row)
			}
		} else if row.OutputMode != polishFunction || row.RequestID != rows[3].RequestID || row.RequestID == rows[0].RequestID {
			t.Fatal(row)
		}
	}
	if fallback && (rows[1].HTTPStatus != 400 || rows[1].Outcome != "failed" || rows[2].ErrorCode != "unsupported_output_schema") {
		t.Fatal(rows)
	}
	for _, row := range rows[len(rows)-3:] {
		if row.Outcome != "success" || row.HTTPStatus != 200 || row.ErrorCode != "" {
			t.Fatal(row)
		}
	}
	checkPromptAssociations(t, s, requests)
}

func checkPromptAssociations(t *testing.T, s *Service, requests []reqlog.DiagnosticEntry) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(s.cfg.DataDir, "logs", "prompts-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	var count int
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var p reqlog.PromptEntry
			if err := json.Unmarshal([]byte(line), &p); err != nil {
				t.Fatal(err)
			}
			if p.Purpose != "polish" {
				continue
			}
			if count >= len(requests) || p.RequestID != requests[count].RequestID || p.Attempt != requests[count].Attempt {
				t.Fatalf("unmatched prompt %d: id=%s attempt=%d", count, p.RequestID, p.Attempt)
			}
			count++
		}
	}
	if count != len(requests) {
		t.Fatalf("got %d prompt links, want %d", count, len(requests))
	}
}

func polishDiagnostics(t *testing.T, s *Service) []reqlog.DiagnosticEntry {
	t.Helper()
	var rows []reqlog.DiagnosticEntry
	for _, row := range readDiagnostics(t, s) {
		if row.Kind == "polish" {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		t.Fatal("missing polish diagnostic")
	}
	return rows
}

func assertPolishPhases(t *testing.T, rows []reqlog.DiagnosticEntry, want string) {
	t.Helper()
	var phases []string
	for _, row := range rows {
		phases = append(phases, row.Phase)
	}
	if strings.Join(phases, ",") != want {
		t.Fatalf("want %s, got %+v", want, rows)
	}
}
