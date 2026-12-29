//go:build !web

package main

import (
	"errors"
	"fmt"
	"runtime"

	"github.com/pkg/browser"
	wails "github.com/wailsapp/wails/v2/pkg/runtime"
)

// 麦克风采集能力独立于系统语音包和语音识别授权。仅桌面绑定。
type ControlMicrophoneInfo struct {
	Platform string `json:"platform"`
	Native   bool   `json:"native"`
	Issue    string `json:"issue,omitempty"`
}

type ControlVoiceInfo struct {
	Native   bool `json:"native"`
	OnDevice bool `json:"onDevice"`
	// 识别器接收前端采集的 WAV，不拥有输入设备。
	WAVInput bool   `json:"wavInput,omitempty"`
	Issue    string `json:"issue,omitempty"`
}

type ControlVoiceState struct {
	ID         int    `json:"id"`
	Phase      string `json:"phase"`
	Text       string `json:"text,omitempty"`
	Issue      string `json:"issue,omitempty"`
	Level      *int   `json:"level,omitempty"`
	ActiveMS   int    `json:"activeMs,omitempty"`
	Processing bool   `json:"processing,omitempty"`
	Full       bool   `json:"full,omitempty"`
	// 单次结束或常驻分段时一次性交给本地界面，不写入全局快照、事件或历史。
	WAV string `json:"wav,omitempty"`
}

func (a *App) ControlMicrophoneInfo() ControlMicrophoneInfo {
	return a.microphoneInfo("microphone_check")
}

func (a *App) microphoneInfo(mode string) ControlMicrophoneInfo {
	native, issue, code := nativeMicrophoneInfo()
	if code != "" {
		a.microphoneCheckFailed(mode, code)
	}
	return ControlMicrophoneInfo{Platform: runtime.GOOS, Native: native, Issue: issue}
}

// Wails v2 在 Windows 上直接放行 WebView2 的权限请求。仅响应明确的收音操作，
// 在打开设备前询问用户；这不代替 Windows 隐私设置，也不代表设备已经可用。
func (a *App) ConfirmMicrophoneAccess() (bool, error) {
	if runtime.GOOS != "windows" || a.ctx == nil {
		return false, errors.New("麦克风确认仅适用于 Windows 桌面版")
	}
	answer, err := wails.MessageDialog(a.ctx, wails.MessageDialogOptions{
		Type: wails.QuestionDialog, Title: "Lathe · 麦克风访问", DefaultButton: "No",
		Message: "允许 Lathe 在本次语音对话中使用默认麦克风吗？\n\n只有点击录音或开启常驻麦克风后才会收音。选择“系统听写”但离线听写不可用时，仅测试设备并立即释放，不保存或上传测试音频。\n\n关闭语音对话、隐藏窗口或离开主控中心后需重新确认。",
	})
	if err != nil {
		return false, fmt.Errorf("无法请求麦克风访问: %w", err)
	}
	if answer != "Yes" && answer != "No" {
		return false, errors.New("无法完成麦克风访问确认，请重试")
	}
	return answer == "Yes", nil
}

// 不接受前端传入的 URI，也不放宽 OpenExternalURL 的协议限制。
func (a *App) OpenMicrophoneSettings() error {
	if runtime.GOOS != "windows" || a.ctx == nil {
		return errors.New("仅 Windows 桌面版支持打开麦克风隐私设置")
	}
	if err := browser.OpenURL("ms-settings:privacy-microphone"); err != nil {
		return fmt.Errorf("打开麦克风隐私设置失败，请在 Windows 设置中搜索“麦克风”: %w", err)
	}
	return nil
}

func (a *App) StartControlRecording() (ControlVoiceState, error) {
	const mode = "recording"
	info := a.microphoneInfo(mode)
	if info.Issue != "" {
		return ControlVoiceState{}, errors.New(info.Issue)
	}
	if !info.Native {
		return ControlVoiceState{}, errors.New("本平台使用 WebView 录音，不支持原生录音")
	}
	return a.nativeVoiceStart(mode, "", true)
}

func (a *App) ControlVoiceInfo(lang string) (ControlVoiceInfo, error) {
	return a.voiceInfo("speech_check", lang)
}

func (a *App) voiceInfo(mode, lang string) (ControlVoiceInfo, error) {
	if lang != "zh-CN" && lang != "en-US" {
		a.microphoneCheckFailed(mode, "unsupported_language")
		return ControlVoiceInfo{}, errors.New("请选择支持的听写语言")
	}
	info, code := nativeVoiceInfo(lang)
	if code != "" {
		a.microphoneCheckFailed(mode, code)
	}
	return info, nil
}

func (a *App) StartControlVoice(lang string) (ControlVoiceState, error) {
	const mode = "dictation"
	info, err := a.voiceInfo(mode, lang)
	if err != nil {
		return ControlVoiceState{}, err
	}
	if info.WAVInput {
		return ControlVoiceState{}, errors.New("Windows 本机听写需要先采集录音")
	}
	if !info.OnDevice {
		if info.Issue != "" {
			return ControlVoiceState{}, errors.New(info.Issue)
		}
		return ControlVoiceState{}, errors.New("系统听写不可用，请检查本机离线语言包和权限")
	}
	return a.nativeVoiceStart(mode, lang, false)
}

// StartControlListening 只由主控常驻开关触发。录音不要求 Speech 权限，远程识别不允许常驻。
func (a *App) StartControlListening(source, lang string) (ControlVoiceState, error) {
	switch source {
	case "local":
		info, err := a.voiceInfo("continuous_local", lang)
		if err != nil {
			return ControlVoiceState{}, err
		}
		if info.Issue != "" {
			return ControlVoiceState{}, errors.New(info.Issue)
		}
		if info.WAVInput {
			return ControlVoiceState{}, errors.New("Windows 常驻听写需要先采集录音分段")
		}
		if !info.Native || !info.OnDevice {
			return ControlVoiceState{}, errors.New("系统离线听写不可用")
		}
	case "direct", "whisper":
		info := a.microphoneInfo("continuous_" + source)
		if info.Issue != "" {
			return ControlVoiceState{}, errors.New(info.Issue)
		}
		if !info.Native {
			return ControlVoiceState{}, errors.New("本平台未提供原生常驻录音")
		}
	default:
		a.microphoneCheckFailed("continuous", "unsupported_source")
		return ControlVoiceState{}, errors.New("此输入方式不支持常驻麦克风")
	}
	return a.nativeListeningStart(source, lang)
}

// ReadControlListening 串行取走本轮已断句的结果；切段、清空和播放静音不关闭设备。
func (a *App) ReadControlListening(id int, action string) (ControlVoiceState, error) {
	if id <= 0 || id > 1<<31-1 {
		return ControlVoiceState{}, errors.New("无效的语音输入标识")
	}
	switch action {
	case "read", "cut", "discard", "mute", "resume":
		return nativeListeningRead(id, action)
	default:
		return ControlVoiceState{}, errors.New("未知常驻麦克风操作")
	}
}

func (a *App) PollControlVoice(id int) (ControlVoiceState, error) {
	return nativeVoiceState(id, false, false)
}

func (a *App) FinishControlVoice(id int) (ControlVoiceState, error) {
	return nativeVoiceState(id, true, false)
}

func (a *App) CancelControlVoice(id int) error {
	_, err := nativeVoiceState(id, false, true)
	return err
}
