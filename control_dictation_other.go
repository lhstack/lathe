//go:build !web && !windows && (!darwin || !cgo)

package main

import "errors"

func nativeVoiceInfo(string) (ControlVoiceInfo, string) { return ControlVoiceInfo{}, "" }

func nativeVoiceState(int, bool, bool) (ControlVoiceState, error) {
	return ControlVoiceState{}, errors.New("本平台未提供原生听写")
}

func shutdownControlVoice() {}
