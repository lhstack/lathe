//go:build darwin && cgo && !web

package main

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"lathe/internal/reqlog"
)

// 预检也可能直接阻止前端发起启动，失败时单独记录，不记录周期性能力查询的成功结果。
func (a *App) microphoneCheckFailed(mode, code string) {
	if a.service == nil {
		return
	}
	a.service.LogMicrophoneDiagnostic(reqlog.DiagnosticEntry{
		OperationID: micOperationID(), CaptureMode: mode, Phase: "preflight", Outcome: "failed", ErrorCode: code,
	})
}

func micOperationID() string {
	var id [8]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// 每次启动独立排队，原生侧串行投递；磁盘慢或不可写不能卡住授权、重试或释放设备。
type micTrace struct {
	id, mode string
	start    time.Time
	events   chan reqlog.DiagnosticEntry
	done     chan struct{}
}

func (a *App) newMicTrace(mode string) *micTrace {
	t := &micTrace{
		id: micOperationID(), mode: mode, start: time.Now(),
		events: make(chan reqlog.DiagnosticEntry, 64), done: make(chan struct{}),
	}
	go func() {
		defer close(t.done)
		for event := range t.events {
			a.service.LogMicrophoneDiagnostic(event)
		}
	}()
	t.record(reqlog.DiagnosticEntry{Phase: "preflight", Outcome: "passed"})
	return t
}

func (t *micTrace) record(event reqlog.DiagnosticEntry) {
	event.OperationID, event.CaptureMode = t.id, t.mode
	event.DurationMs = time.Since(t.start).Milliseconds()
	if event.Phase == "stop" {
		switch event.ErrorCode {
		case "finished", "cancelled", "shutdown", "window_hidden":
			event.Outcome, event.ErrorCode = event.ErrorCode, ""
		default:
			event.Outcome = "failed"
		}
		defer close(t.events)
	} else if len(t.events) >= cap(t.events)-1 {
		// 诊断是旁路；即便磁盘阻塞也始终为停止原因预留一位。
		return
	}
	t.events <- event
}
