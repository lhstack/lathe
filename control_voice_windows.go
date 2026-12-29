//go:build windows && !web

package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"lathe/internal/chat"
	"lathe/internal/winspeech"
)

func nativeVoiceInfo(lang string) (ControlVoiceInfo, string) {
	info := ControlVoiceInfo{Native: true, WAVInput: true}
	if err := winspeech.Check(lang); err != nil {
		info.Issue = windowsSpeechIssue(lang, err)
		return info, "speech_unavailable"
	}
	info.OnDevice = true
	return info, ""
}

func windowsSpeechIssue(lang string, err error) string {
	switch {
	case errors.Is(err, winspeech.ErrNotInstalled):
		return fmt.Sprintf("未找到 %s 的 Windows 桌面听写引擎。请在 Windows 设置的“时间和语言”中安装对应的语音识别包，或选择本地 Whisper。", lang)
	case errors.Is(err, context.DeadlineExceeded):
		return "Windows 本机听写超时，请缩短录音后重试。"
	default:
		return fmt.Sprintf("Windows 本机听写失败，请检查离线语音组件（%v）。", err)
	}
}

// 单次录音和常驻分段共用一个槽。与 macOS 一样，终态只交付给对应 id 一次。
type windowsSpeechJob struct {
	state  ControlVoiceState
	cancel context.CancelFunc
	expiry *time.Timer
}

var windowsSpeech struct {
	sync.Mutex
	next int
	job  *windowsSpeechJob
}

// StartControlWAVDictation 仅 Windows 桌面绑定。调用方已经完成采音；本方法没有设备权限。
func (a *App) StartControlWAVDictation(lang, data string) (ControlVoiceState, error) {
	if lang != "zh-CN" && lang != "en-US" {
		return ControlVoiceState{}, errors.New("请选择支持的听写语言")
	}
	wav := chat.DecodeControlWAV(data)
	if wav == nil {
		return ControlVoiceState{}, errors.New("听写录音必须为 16 kHz 单声道 PCM16 WAV，最长 60 秒")
	}
	windowsSpeech.Lock()
	defer windowsSpeech.Unlock()
	if windowsSpeech.job != nil {
		return ControlVoiceState{}, errors.New("Windows 本机听写正在处理上一段录音")
	}
	windowsSpeech.next = windowsSpeech.next%(1<<31-1) + 1
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	job := &windowsSpeechJob{state: ControlVoiceState{ID: windowsSpeech.next, Phase: "transcribing"}, cancel: cancel}
	windowsSpeech.job = job
	// 即使页面在收到 id 前退出，也不无限期保留结果。
	job.expiry = time.AfterFunc(35*time.Second, func() {
		windowsSpeech.Lock()
		defer windowsSpeech.Unlock()
		if windowsSpeech.job == job {
			clearWindowsSpeech()
		}
	})
	go job.run(ctx, lang, wav[44:])
	return job.state, nil
}

func (job *windowsSpeechJob) run(ctx context.Context, lang string, pcm []byte) {
	defer job.cancel()
	defer clear(pcm)
	text, err := winspeech.Recognize(ctx, lang, pcm)
	windowsSpeech.Lock()
	defer windowsSpeech.Unlock()
	if windowsSpeech.job != job {
		return
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		job.state.Phase = "error"
		job.state.Issue = windowsSpeechIssue(lang, err)
		return
	}
	job.state.Phase = "finished"
	job.state.Text = text
}

func nativeVoiceState(id int, finish, cancel bool) (ControlVoiceState, error) {
	windowsSpeech.Lock()
	defer windowsSpeech.Unlock()
	job := windowsSpeech.job
	if job == nil || id != job.state.ID {
		if cancel { // 已交付、过期或重复取消，不能影响后来启动的任务。
			return ControlVoiceState{}, nil
		}
		return ControlVoiceState{}, errors.New("Windows 听写任务已失效")
	}
	if cancel {
		clearWindowsSpeech()
		return ControlVoiceState{}, nil
	}
	if finish {
		return ControlVoiceState{}, errors.New("Windows 听写录音已经结束")
	}
	state := job.state
	if state.Phase != "transcribing" {
		clearWindowsSpeech()
	}
	return state, nil
}

// 调用时持有 windowsSpeech 的锁。
func clearWindowsSpeech() {
	if job := windowsSpeech.job; job != nil {
		windowsSpeech.job = nil
		job.expiry.Stop()
		job.cancel()
		job.state = ControlVoiceState{}
	}
}

func shutdownControlVoice() {
	windowsSpeech.Lock()
	defer windowsSpeech.Unlock()
	clearWindowsSpeech()
}
