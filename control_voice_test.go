//go:build !web

package main

import "testing"

// 只验证绑定边界，测试不得请求真实的麦克风或听写授权。
func TestControlListeningRejectsInvalidRequests(t *testing.T) {
	app := &App{}
	for _, source := range []string{"custom", "", "http", "unknown"} {
		if _, err := app.StartControlListening(source, "zh-CN"); err == nil {
			t.Errorf("unexpected listening source %q", source)
		}
	}
	if _, err := app.StartControlListening("local", ""); err == nil {
		t.Error("missing dictation language accepted")
	}
	for _, id := range []int{-1, 0} {
		if _, err := app.ReadControlListening(id, "cut"); err == nil {
			t.Errorf("invalid id %d accepted", id)
		}
	}
	for _, action := range []string{"", "submit", "finish", "upload"} {
		if _, err := app.ReadControlListening(1, action); err == nil {
			t.Errorf("unexpected listening action %q", action)
		}
	}
}

func TestMicrophoneActionsRequireWindowsHost(t *testing.T) {
	if granted, err := (&App{}).ConfirmMicrophoneAccess(); err == nil || granted {
		t.Fatalf("unexpected microphone confirmation without a host: %v %v", granted, err)
	}
	if err := (&App{}).OpenMicrophoneSettings(); err == nil {
		t.Fatal("unexpected microphone settings access without a host")
	}
}
