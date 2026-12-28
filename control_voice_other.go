//go:build !web && (!darwin || !cgo)

package main

import "errors"

func nativeMicrophoneInfo() (bool, string, string) { return false, "", "" }

func nativeVoiceInfo(string) (ControlVoiceInfo, string) { return ControlVoiceInfo{}, "" }

func (*App) microphoneCheckFailed(string, string) {}

func (*App) nativeVoiceStart(string, string, bool) (ControlVoiceState, error) {
	return ControlVoiceState{}, errors.New("本平台未提供原生听写")
}

func nativeVoiceState(int, bool, bool) (ControlVoiceState, error) {
	return ControlVoiceState{}, errors.New("本平台未提供原生听写")
}

func (*App) nativeListeningStart(string, string) (ControlVoiceState, error) {
	return ControlVoiceState{}, errors.New("本平台未提供原生常驻麦克风")
}

func nativeListeningRead(int, string) (ControlVoiceState, error) {
	return ControlVoiceState{}, errors.New("本平台未提供原生常驻麦克风")
}

func shutdownControlVoice() {}
