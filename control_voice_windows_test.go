//go:build windows && !web

package main

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
	"time"
)

func silentWindowsWAV() string {
	b := make([]byte, 44+32000)
	copy(b, "RIFF....WAVEfmt ")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 32000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(len(b)-44))
	return base64.StdEncoding.EncodeToString(b)
}

func TestWindowsSpeechBoundary(t *testing.T) {
	a := new(App)
	if mic := a.ControlMicrophoneInfo(); mic.Native || mic.Platform != "windows" {
		t.Fatalf("capture must stay in WebView2: %+v", mic)
	}
	for _, lang := range []string{"zh-CN", "en-US"} {
		info, err := a.ControlVoiceInfo(lang)
		if err != nil || !info.Native || !info.WAVInput || info.OnDevice != (info.Issue == "") {
			t.Fatalf("%s: %+v, %v", lang, info, err)
		}
		if !info.OnDevice && !strings.Contains(info.Issue, lang) {
			t.Fatalf("missing language not explained: %s", info.Issue)
		}
	}
	if _, err := a.StartControlVoice("zh-CN"); err == nil {
		t.Fatal("started native microphone instead of accepting WAV")
	}
	if _, err := a.StartControlListening("local", "zh-CN"); err == nil {
		t.Fatal("started native continuous capture")
	}
	for _, input := range []struct{ lang, data string }{{"fr-FR", silentWindowsWAV()}, {"zh-CN", "not WAV"}, {"en-US", ""}} {
		if _, err := a.StartControlWAVDictation(input.lang, input.data); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
}

func TestWindowsSpeechLifecycle(t *testing.T) {
	t.Cleanup(shutdownControlVoice)
	a := new(App)
	wav := silentWindowsWAV()
	start := func() int {
		t.Helper()
		s, err := a.StartControlWAVDictation("zh-CN", wav)
		if err != nil || s.ID <= 0 || s.Phase != "transcribing" || s.WAV != "" {
			t.Fatalf("start: %+v, %v", s, err)
		}
		return s.ID
	}
	first := start()
	if _, err := a.StartControlWAVDictation("zh-CN", wav); err == nil {
		t.Fatal("overwrote pending job")
	}
	if err := a.CancelControlVoice(first); err != nil {
		t.Fatal(err)
	}
	second := start()
	if second == first {
		t.Fatal("reused canceled id")
	}
	if err := a.CancelControlVoice(first); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PollControlVoice(first); err == nil {
		t.Fatal("polled canceled job")
	}
	info, err := a.ControlVoiceInfo("zh-CN")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(12 * time.Second)
	for {
		state, err := a.PollControlVoice(second)
		if err != nil || state.ID != second || state.WAV != "" || state.Text != "" {
			t.Fatalf("poll: %+v, %v", state, err)
		}
		if state.Phase != "transcribing" {
			if info.OnDevice && (state.Phase != "finished" || state.Issue != "") || !info.OnDevice && (state.Phase != "error" || state.Issue == "") {
				t.Fatalf("unexpected terminal state: %+v", state)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("did not finish")
		}
		time.Sleep(30 * time.Millisecond)
	}
	if _, err := a.PollControlVoice(second); err == nil {
		t.Fatal("terminal state delivered twice")
	}
	last := start()
	shutdownControlVoice()
	if _, err := a.PollControlVoice(last); err == nil {
		t.Fatal("job survived shutdown")
	}
}
