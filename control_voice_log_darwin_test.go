//go:build darwin && cgo && !web

package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/reqlog"
)

func micTestApp(t *testing.T) (*App, string) {
	t.Helper()
	cfg := &config.Config{DataDir: t.TempDir()}
	svc := chat.NewService(nil, nil, cfg)
	t.Cleanup(svc.Close)
	return &App{service: svc}, filepath.Join(cfg.DataDir, "logs")
}

// 将独立模拟引擎的回调经实际诊断队列写入隔离目录，再检查落盘的 JSONL。
func checkMicEvents(t *testing.T, path string) {
	app, dir := micTestApp(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	traces := make(map[int]*micTrace)
	for line := range bytes.Lines(raw) {
		var event struct {
			Trace int `json:"trace"`
			reqlog.DiagnosticEntry
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		trace := traces[event.Trace]
		if trace == nil {
			trace = app.newMicTrace(event.CaptureMode)
			traces[event.Trace] = trace
		}
		if trace.mode != event.CaptureMode {
			t.Fatal("mixed microphone operations")
		}
		trace.record(event.DiagnosticEntry)
	}
	for _, trace := range traces {
		waitForMicTrace(t, trace)
	}
	logged := readMicLog(t, dir)
	if len(logged) != len(traces) {
		t.Fatalf("%d operations for %d starts", len(logged), len(traces))
	}
	seen := map[string]bool{}
	for _, events := range logged {
		first, last := events[0], events[len(events)-1]
		if first.Phase != "preflight" || first.Outcome != "passed" || last.Phase != "stop" || len(events) > 32 {
			t.Fatalf("incomplete or noisy trace: %s ... %s, %d events", first.Phase, last.Phase, len(events))
		}
		var frames, stable, retries int
		var formats []reqlog.MicrophoneFormat
		for _, e := range events {
			if e.CaptureMode != first.CaptureMode {
				t.Fatal("capture mode changed during operation")
			}
			seen[e.Phase], seen[e.ErrorCode], seen[e.Outcome] = true, true, true
			switch e.Phase {
			case "first_frame":
				frames++
			case "stable":
				stable++
			case "retry":
				retries++
			case "format":
				if e.InputFormat == nil {
					t.Fatal("missing hardware and engine parameters")
				}
				formats = append(formats, *e.InputFormat)
			}
			if e.SystemCode == -10868 && e.ErrorCode == "engine_start_failed" {
				seen["engine_system_code"] = true
			}
			if e.SystemCode == -50 && e.ErrorCode == "default_query_failed" {
				seen["device_system_code"] = true
			}
		}
		if frames > last.Attempt || stable > 1 || stable > frames || retries > 2 {
			t.Fatal("unexpected duplicate frame or retry events")
		}
		if last.ErrorCode == "rate_mismatch" {
			want := []reqlog.MicrophoneFormat{
				{HardwareHz: 0, HardwareChannels: 1, EngineHz: 16000, EngineChannels: 1},
				{HardwareHz: 16000, HardwareChannels: 1, EngineHz: 16000, EngineChannels: 0},
				{HardwareHz: 16000, HardwareChannels: 1, EngineHz: 48000, EngineChannels: 2},
			}
			if !slices.Equal(formats, want) || last.Attempt != 3 || retries != 2 || last.Outcome != "failed" || frames != 0 {
				t.Fatalf("lost startup attempt: formats=%+v, retries=%d", formats, retries)
			}
		}
		if last.Outcome == "finished" && (first.CaptureMode != "recording" || retries != 1 || frames != 1 || stable != 1) {
			t.Fatal("missing single recording startup recovery")
		}
	}
	for _, key := range strings.Fields(`mic_authorized speech_authorized device_online first_frame stable recover recovered recovery_limit
		engine_system_code device_system_code hardware_rate_zero engine_channels_zero rate_mismatch channels_mismatch
		mic_denied mic_revoked speech_revoked device_offline device_changed no_first_frame unstable_frames no_new_frames
		busy window_hidden reader_timeout shutdown finished cancelled conversion_failed`) {
		if !seen[key] {
			t.Errorf("missing diagnostic %q", key)
		}
	}
	t.Logf("%d microphone operations checked", len(logged))
}

func waitForMicTrace(t *testing.T, trace *micTrace) {
	t.Helper()
	select {
	case <-trace.done:
	case <-time.After(5 * time.Second):
		t.Fatal("microphone diagnostic writer did not exit")
	}
}

func readMicLog(t *testing.T, dir string) map[string][]reqlog.DiagnosticEntry {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "diagnostics-*.log"))
	if err != nil || len(files) == 0 {
		t.Fatalf("missing diagnostic file: %v", err)
	}
	groups := map[string][]reqlog.DiagnosticEntry{}
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("unsafe file mode: %v, %v", info, err)
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("PRIVATE")) {
			t.Fatal("private text in diagnostic log")
		}
		for line := range bytes.Lines(raw) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(line, &fields); err != nil {
				t.Fatal(err)
			}
			for field := range fields {
				switch field {
				case "time", "kind", "phase", "operationId", "captureMode", "attempt", "outcome", "durationMs", "errorCode", "systemCode", "inputFormat":
				default:
					t.Fatalf("unexpected microphone field %s", field)
				}
			}
			var e reqlog.DiagnosticEntry
			dec := json.NewDecoder(bytes.NewReader(line))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&e); err != nil {
				t.Fatal(err)
			}
			if id, err := hex.DecodeString(e.OperationID); err != nil || len(id) != 8 || e.Kind != "microphone" || e.Time == "" || e.CaptureMode == "" {
				t.Fatal("invalid microphone identity")
			}
			groups[e.OperationID] = append(groups[e.OperationID], e)
		}
	}
	return groups
}

func TestControlVoicePreflightDiagnostics(t *testing.T) {
	app, dir := micTestApp(t)
	if _, err := app.StartControlListening("PRIVATE-source", "zh-CN"); err == nil {
		t.Fatal("invalid source accepted")
	}
	if _, err := app.StartControlVoice("PRIVATE-language"); err == nil {
		t.Fatal("invalid language accepted")
	}
	groups := readMicLog(t, dir)
	if len(groups) != 2 {
		t.Fatalf("got %d preflight failures", len(groups))
	}
	for _, events := range groups {
		if len(events) != 1 || events[0].Phase != "preflight" || events[0].Outcome != "failed" || events[0].ErrorCode == "" {
			t.Fatal("missing preflight failure")
		}
	}
}

func TestControlVoiceUnwritableDiagnostics(t *testing.T) {
	app, dir := micTestApp(t)
	// 以文件占用日志目录路径，即便测试以管理员权限运行也无法写入子文件。
	if err := os.WriteFile(dir, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.StartControlVoice("PRIVATE-language"); err == nil || err.Error() != "请选择支持的听写语言" {
		t.Fatalf("preflight error replaced: %v", err)
	}
	trace := app.newMicTrace("recording")
	trace.record(reqlog.DiagnosticEntry{Phase: "first_frame", Attempt: 1})
	trace.record(reqlog.DiagnosticEntry{Phase: "stop", Attempt: 1, ErrorCode: "cancelled"})
	waitForMicTrace(t, trace)
	if raw, err := os.ReadFile(dir); err != nil || string(raw) != "unchanged" {
		t.Fatal("non-directory was modified")
	}
}
