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
	"lathe/internal/provider"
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

func TestPolishManualFunctionRetry(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	const malformed = "建议：\n```json\n{\"steps\":\"PRIVATE-返回内容\",}\n```"
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(body)
		for _, part := range []string{"PRIVATE-draft", "PRIVATE-extra", "PRIVATE-file", "PRIVATE-history"} {
			if !strings.Contains(req.Get("messages").Raw, part) {
				t.Error("missing original input")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			checkNativePolish(t, config.ProtocolOpenAIChat, req, false)
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"PRIVATE-untrusted"}]}`, malformed)
		case 2:
			checkPolishFunction(t, config.ProtocolOpenAIChat, req)
			writePolishResponse(w, config.ProtocolOpenAIChat, true)
		default:
			t.Error("unexpected resubmission")
		}
	})
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax, settings.RetryDelayMs = 2, 100
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, s.store, id, "u", "user", "PRIVATE-history")
	in := PolishRequest{ModelID: "m1", Text: "PRIVATE-draft", Extra: "PRIVATE-extra", Files: []Attachment{{Name: "notes.txt", MimeType: "text/plain", Base64Data: "UFJJVkFURS1maWxl"}}}
	rev, err := s.SaveComposerDraft(ctx, id, DraftChange{Text: in.Text, Files: in.Files, ReplaceFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.PolishDraft(ctx, id, in)
	if got != nil || !errors.Is(err, errPolishOutput) || !strings.HasPrefix(err.Error(), "[POLISH_SCHEMA_INVALID] ") || strings.Contains(err.Error(), "PRIVATE-") || calls.Load() != 1 {
		t.Fatalf("calls=%d, err=%v", calls.Load(), err)
	}
	in.UseFunction = true
	got, err = s.PolishDraft(ctx, id, in)
	if err != nil || len(got) != 5 || calls.Load() != 2 {
		t.Fatalf("calls=%d, versions=%d, err=%v", calls.Load(), len(got), err)
	}
	rows := polishDiagnostics(t, s)
	assertPolishPhases(t, rows, "request,result,validate,finish,request,result,validate,finish")
	for _, row := range rows[2:4] {
		if row.ErrorCode != "invalid_json" || row.ResponseBytes == nil || *row.ResponseBytes != len(malformed) || row.FinishReason != "other" || row.JSONErrorOffset != int64(strings.IndexByte(malformed, '}')+1) {
			t.Fatalf("incorrect or unsafe native diagnostics: %+v", row)
		}
	}
	last := rows[7]
	if last.OperationID == rows[0].OperationID || last.OutputMode != polishFunction || last.ResponseBytes == nil || *last.ResponseBytes != len(validPolish) || last.FinishReason != "tool_calls" || last.JSONErrorOffset != 0 || last.Outcome != "success" {
		t.Fatalf("incorrect function diagnostics: %+v", last)
	}
	draft, err := s.ComposerDraft(ctx, id)
	if err != nil || draft.Text != in.Text || draft.Revision != rev || len(draft.Files) != 1 {
		t.Fatal("original draft was changed", err)
	}
	history, err := s.store.ListMessages(ctx, id)
	if err != nil || len(history) != 1 || history[0].Content != "PRIVATE-history" {
		t.Fatal("history polluted", err)
	}
}

func TestPolishEmptyAndTruncatedDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		protocol, response, code, reason, hint string
		size                                   *int
		cause                                  error
	}{
		{config.ProtocolOpenAIChat, `{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`, "empty_result", "stop", "空响应", new(0), errPolishOutput},
		{config.ProtocolOpenAIChat, `{"choices":[{"message":{"role":"assistant","content":"PRIVATE-残缺"},"finish_reason":"length"}]}`, "output_limit", "length", "截断", new(len("PRIVATE-残缺")), provider.ErrOutputLimit},
		{config.ProtocolOpenAIChat, `{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"content_filter"}]}`, "output_refused", "content_filter", "拒绝", new(0), errPolishRefused},
		{config.ProtocolOpenAIChat, `{"choices":[{"message":{"role":"assistant","content":"{"},"finish_reason":"max_output_tokens"}]}`, "output_limit", "max_output_tokens", "截断", new(1), provider.ErrOutputLimit},
		{config.ProtocolOpenAIResponses, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, "max_output_tokens", "max_output_tokens", "截断", nil, provider.ErrResponsesOutputLimit},
	} {
		t.Run(tc.protocol+"/"+tc.reason, func(t *testing.T) {
			ctx := t.Context()
			var calls atomic.Int32
			s, id, _ := contextGateway(t, tc.protocol, 100000, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.response)
			})
			if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
				t.Fatal(err)
			}
			_, err := s.PolishDraft(ctx, id, PolishRequest{ModelID: "m1", Text: "PRIVATE-draft"})
			if !errors.Is(err, tc.cause) || !strings.Contains(err.Error(), tc.hint) || strings.HasPrefix(err.Error(), "[POLISH_SCHEMA_INVALID] ") != (tc.cause == errPolishOutput) || calls.Load() != 1 {
				t.Fatalf("calls=%d, error=%v", calls.Load(), err)
			}
			rows := polishDiagnostics(t, s)
			last := rows[len(rows)-1]
			if rows[0].ResponseBytes != nil || last.ErrorCode != tc.code || last.FinishReason != tc.reason || (last.ResponseBytes == nil) != (tc.size == nil) || (tc.size != nil && *last.ResponseBytes != *tc.size) {
				t.Fatalf("incorrect response metadata: %+v", rows)
			}
		})
	}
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
