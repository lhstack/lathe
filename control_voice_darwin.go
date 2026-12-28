//go:build darwin && cgo && !web

package main

/*
#cgo LDFLAGS: -framework Speech -framework AVFoundation -framework CoreAudio -framework Cocoa
#include <stdlib.h>
#include <string.h>
#include "control_voice_darwin.h"
*/
import "C"

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime/cgo"
	"unsafe"

	"lathe/internal/reqlog"
)

func nativeMicrophoneInfo() (bool, string, string) {
	check := C.latheMicrophoneIssue()
	return true, C.GoString(check.issue), C.GoString(check.code)
}

func nativeVoiceInfo(lang string) (ControlVoiceInfo, string) {
	check := C.latheSpeechIssue(boolToCInt(lang == "en-US"))
	issue := C.GoString(check.issue)
	return ControlVoiceInfo{Native: true, OnDevice: issue == "", Issue: issue}, C.GoString(check.code)
}

func (a *App) nativeVoiceStart(mode, lang string, recording bool) (ControlVoiceState, error) {
	return decodeVoiceState(C.latheSpeechStart(boolToCInt(lang == "en-US"), boolToCInt(recording), a.startMicTrace(mode)))
}

func (a *App) nativeListeningStart(source, lang string) (ControlVoiceState, error) {
	return decodeVoiceState(C.latheListeningStart(boolToCInt(lang == "en-US"), boolToCInt(source != "local"), boolToCInt(source == "direct"), a.startMicTrace("continuous_"+source)))
}

func (a *App) startMicTrace(mode string) C.uintptr_t {
	if a.service == nil {
		return 0
	}
	trace := a.newMicTrace(mode)
	return C.uintptr_t(cgo.NewHandle(trace))
}

// 每个句柄串行投递，stop 后原生侧不再持有句柄。不保留 C 指针。
//
//export latheMicDiagnostic
func latheMicDiagnostic(handle C.uintptr_t, event C.LatheMicEvent) {
	h := cgo.Handle(handle)
	trace := h.Value().(*micTrace)
	entry := reqlog.DiagnosticEntry{
		Phase: C.GoString(event.phase), Attempt: int(event.attempt),
		ErrorCode: C.GoString(event.code), SystemCode: int64(event.systemCode),
	}
	if entry.Phase == "format" {
		entry.InputFormat = &reqlog.MicrophoneFormat{
			HardwareHz: float64(event.hardwareHz), HardwareChannels: uint32(event.hardwareChannels),
			EngineHz: float64(event.engineHz), EngineChannels: uint32(event.engineChannels),
		}
	}
	trace.record(entry)
	if entry.Phase == "stop" {
		h.Delete()
	}
}

func nativeListeningRead(id int, action string) (ControlVoiceState, error) {
	command := C.CString(action)
	defer C.free(unsafe.Pointer(command))
	return decodeVoiceState(C.latheListeningRead(C.int(id), command))
}

func nativeVoiceState(id int, finish, cancel bool) (ControlVoiceState, error) {
	if id <= 0 || id > 1<<31-1 {
		return ControlVoiceState{}, errors.New("无效的语音输入标识")
	}
	return decodeVoiceState(C.latheSpeechState(C.int(id), boolToCInt(finish), boolToCInt(cancel)))
}

func decodeVoiceState(data *C.char) (ControlVoiceState, error) {
	if data == nil {
		return ControlVoiceState{}, errors.New("无法读取原生语音状态")
	}
	defer C.free(unsafe.Pointer(data))
	return decodeVoiceJSON(C.GoBytes(unsafe.Pointer(data), C.int(C.strlen(data))))
}

func decodeVoiceJSON(data []byte) (ControlVoiceState, error) {
	var state ControlVoiceState
	if err := json.Unmarshal(data, &state); err != nil {
		return ControlVoiceState{}, fmt.Errorf("原生语音状态无效：%w", err)
	}
	return state, nil
}

func shutdownControlVoice() { C.latheSpeechShutdown() }
