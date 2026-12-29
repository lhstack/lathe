//go:build windows && !web

package winspeech

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestInvalidAudioAndCancellation(t *testing.T) {
	for _, pcm := range [][]byte{nil, {1}, make([]byte, 60*32000+2)} {
		if _, err := Recognize(t.Context(), "zh-CN", pcm); err == nil {
			t.Fatal("invalid PCM accepted")
		}
	}
	if err := Check("zh-TW"); err == nil {
		t.Fatal("unsupported language accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if text, err := Recognize(ctx, "zh-CN", []byte{0, 0}); !errors.Is(err, context.Canceled) || text != "" {
		t.Fatalf("canceled recognition: %q, %v", text, err)
	}
}

func TestInstalledDictation(t *testing.T) {
	for _, lang := range []string{"zh-CN", "en-US"} {
		t.Run(lang, func(t *testing.T) {
			if err := Check(lang); errors.Is(err, ErrNotInstalled) {
				t.Skip(err)
			} else if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			text, err := Recognize(ctx, lang, make([]byte, 32000))
			if err != nil || text != "" {
				t.Fatalf("silence: %q, %v", text, err)
			}
		})
	}
}

// 仅显式启用的实机测试用系统合成器生成 PCM。测试和产品都不需要音频设备或录音文件。
func TestMandarinDictation(t *testing.T) {
	if os.Getenv("LATHE_TEST_WINDOWS_SPEECH") != "1" {
		t.Skip("requires Windows desktop zh-CN speech recognition and synthesis")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	const synth = `
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Speech
$voice = New-Object System.Speech.Synthesis.SpeechSynthesizer
$stream = New-Object System.IO.MemoryStream
try {
  $voice.SelectVoiceByHints('NotSet','NotSet',0,[cultureinfo]'zh-CN')
  $format = New-Object System.Speech.AudioFormat.SpeechAudioFormatInfo(16000,16,1)
  $voice.SetOutputToAudioStream($stream,$format)
  $voice.Speak('今天天气很好')
  $voice.SetOutputToNull()
  $stream.WriteTo([Console]::OpenStandardOutput())
} finally { $voice.Dispose(); $stream.Dispose() }`
	pcm, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", synth).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Logf("synthesis: %s", exit.Stderr)
		}
		t.Fatal(err)
	}
	// 短句之间插入静音，检查应用读取到流尾而不是只保留第一条结果。
	sample := append(append(append([]byte{}, pcm...), make([]byte, 48000)...), pcm...)
	text, err := Recognize(ctx, "zh-CN", sample)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Windows SAPI: %q", text)
	if strings.Count(strings.ReplaceAll(text, " ", ""), "天气") < 2 {
		t.Fatalf("expected two weather phrases, got %q", text)
	}
}
