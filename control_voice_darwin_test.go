//go:build darwin && cgo && !web

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"testing"
)

// 模拟引擎生成真实的 Objective-C JSON，必须能被桌面实际使用的 Go 类型严格解码。
func TestControlListeningNativeBridge(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "listening")
	build := exec.CommandContext(t.Context(), "clang", "-fblocks", "-fno-objc-arc", "-I.",
		"testdata/control_listening.m", "control_pcm_darwin.m", "-framework", "Cocoa", "-framework", "AVFoundation",
		"-framework", "Speech", "-framework", "CoreAudio", "-o", bin)
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile simulated engine: %v\n%s", err, output)
	}
	var diagnostic bytes.Buffer
	events := filepath.Join(t.TempDir(), "mic-events.jsonl")
	probe := exec.CommandContext(t.Context(), bin, events)
	probe.Stderr = &diagnostic
	data, err := probe.Output()
	if err != nil {
		t.Fatalf("simulated engine: %v\n%s", err, diagnostic.String())
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var processing, full, resumed, segment bool
	var count int
	for {
		var wire json.RawMessage
		if err := decoder.Decode(&wire); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		state, err := decodeVoiceJSON(wire)
		if err != nil || state.ID <= 0 {
			t.Fatalf("state %d: id=%d err=%v", count, state.ID, err)
		}
		count++
		if state.Phase != "listening" {
			if state.WAV != "" || state.Text != "" {
				t.Fatal("audio or text delivered before stable start or after stop")
			}
			continue
		}
		if state.Level == nil || *state.Level < 0 || *state.Level > 100 {
			t.Fatal("invalid input level")
		}
		processing = processing || state.Processing
		resumed = resumed || (processing && !state.Processing && state.ID == 1)
		full = full || state.Full
		segment = segment || (state.WAV != "" && !state.Full)
	}
	if !resumed || !full || !segment {
		t.Fatalf("missing transitions: processed=%t full=%t segment=%t", resumed, full, segment)
	}
	t.Logf("%d native states decoded", count)
	t.Run("microphone diagnostics", func(t *testing.T) { checkMicEvents(t, events) })
}

func TestControlListeningRejectsNumericFlags(t *testing.T) {
	for _, field := range []string{"full", "processing"} {
		_, err := decodeVoiceJSON([]byte(`{"id":1,"phase":"listening","` + field + `":0}`))
		var mismatch *json.UnmarshalTypeError
		if !errors.As(err, &mismatch) || mismatch.Field != field {
			t.Fatalf("numeric %s must fail without weakening the wire contract: %v", field, err)
		}
	}
}
