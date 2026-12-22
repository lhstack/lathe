package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestLoadDefaultsToPrivateHomeDirectory 验证数据目录默认位于用户主目录，并保留显式覆盖。
func TestLoadDefaultsToPrivateHomeDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir 在 Windows 使用 USERPROFILE。
	t.Setenv("AGENT_DATA_DIR", "")
	t.Setenv("AGENT_WORK_DIR", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if want := filepath.Join(home, ".lathe"); cfg.DataDir != want {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if want := filepath.Join(home, ".lathe", "working"); cfg.WorkDir != want {
		t.Fatalf("WorkDir = %q, want %q", cfg.WorkDir, want)
	}
	if cfg.WorkDirSource != "default" {
		t.Fatalf("WorkDirSource = %q, want default", cfg.WorkDirSource)
	}
	info, err := os.Stat(cfg.WorkDir)
	if err != nil {
		t.Fatalf("default work dir was not created: %v", err)
	}
	// Windows 的 os.FileMode 不表示 POSIX 目录权限。
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != 0o700 {
		t.Fatalf("default work dir mode = %04o, want 0700", got)
	}
	override := filepath.Join(home, "existing-lathe")
	t.Setenv("AGENT_DATA_DIR", override)
	t.Setenv("AGENT_WORK_DIR", override)
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() with overrides: %v", err)
	}
	if cfg.DataDir != override {
		t.Fatalf("DataDir override = %q, want %q", cfg.DataDir, override)
	}
	if cfg.WorkDir != override || cfg.WorkDirSource != "env" {
		t.Fatalf("work dir override = %q (%q), want %q (env)", cfg.WorkDir, cfg.WorkDirSource, override)
	}
}

// TestProtocolNormalizesEmptyToOpenAIChat 验证旧库的空协议按 OpenAI chat 处理。
func TestProtocolNormalizesEmptyToOpenAIChat(t *testing.T) {
	if got := Protocol(""); got != ProtocolOpenAIChat {
		t.Fatalf("Protocol(\"\") = %q, want %q", got, ProtocolOpenAIChat)
	}
	if got := Protocol("  "); got != ProtocolOpenAIChat {
		t.Fatalf("Protocol(\"  \") = %q, want %q", got, ProtocolOpenAIChat)
	}
}

// TestIsValidProtocol 验证协议是白名单：只有明确登记的取值合法。
func TestIsValidProtocol(t *testing.T) {
	for _, protocol := range []string{"", ProtocolOpenAIChat, ProtocolAnthropic, ProtocolOpenAIResponses, ProtocolDeepSeekResponses, ProtocolGemini} {
		if !IsValidProtocol(protocol) {
			t.Fatalf("IsValidProtocol(%q) = false, want true", protocol)
		}
	}
	for _, protocol := range []string{"unsupported", "OpenAI", "anthropic-messages"} {
		if IsValidProtocol(protocol) {
			t.Fatalf("IsValidProtocol(%q) = true, want false", protocol)
		}
	}
	// 首尾空白属于输入噪声，归一化后仍算合法（不是默认识别错误协议）。
	if !IsValidProtocol("  " + ProtocolAnthropic + "  ") {
		t.Fatal("padded protocol should be accepted after trim")
	}
}

// TestReasoningLevelsDifferPerProtocol 验证两个协议各自定义档位，接受 OpenAI 扩展后的 xhigh/max。
func TestReasoningLevelsDifferPerProtocol(t *testing.T) {
	openai := ReasoningLevelsFor(ProtocolOpenAIChat)
	anthropic := ReasoningLevelsFor(ProtocolAnthropic)

	// xhigh / max 现在两个协议都提供：驱动层把取值原样写进 reasoning_effort，
	// 不支持的服务端会自己返回 400，不需要在客户端提前裁剪。
	if !contains(openai, ReasoningXHigh) || !contains(openai, ReasoningMax) {
		t.Fatalf("openai levels = %v, want xhigh/max", openai)
	}
	if !contains(openai, ReasoningMinimal) {
		t.Fatalf("openai levels = %v, want minimal", openai)
	}
	if !contains(anthropic, ReasoningXHigh) || !contains(anthropic, ReasoningMax) {
		t.Fatalf("anthropic levels = %v, want xhigh/max", anthropic)
	}
	if contains(anthropic, ReasoningMinimal) {
		t.Fatalf("anthropic levels = %v, want no minimal", anthropic)
	}
	// 空协议必须与 OpenAI chat 一致，否则旧库的供应商会拿到 Anthropic 的档位。
	if strings.Join(ReasoningLevelsFor(""), ",") != strings.Join(openai, ",") {
		t.Fatalf("empty protocol levels = %v, want %v", ReasoningLevelsFor(""), openai)
	}
}

// TestIsValidReasoningFor 验证按协议拒绝不属于该协议的档位。
func TestIsValidReasoningFor(t *testing.T) {
	if IsValidReasoningFor(ProtocolAnthropic, ReasoningMinimal) {
		t.Fatal("minimal should be invalid for anthropic")
	}
	if !IsValidReasoningFor(ProtocolAnthropic, ReasoningMax) {
		t.Fatal("max should be valid for anthropic")
	}
	if IsValidReasoningFor(ProtocolOpenAIChat, ReasoningMinimal) == false {
		t.Fatal("minimal should be valid for openai chat")
	}
	// OpenAI 兼容协议现在也接受 xhigh / max。
	if !IsValidReasoningFor(ProtocolOpenAIChat, ReasoningMax) {
		t.Fatal("max should be valid for openai chat")
	}
	// 空值一律合法：表示跟随供应商默认。
	for _, protocol := range Protocols() {
		if !IsValidReasoningFor(protocol, "") {
			t.Fatalf("IsValidReasoningFor(%q, \"\") = false, want true", protocol)
		}
	}
	// 空白值同样按空值处理。
	if !IsValidReasoningFor(ProtocolAnthropic, "  ") {
		t.Fatal("blank reasoning should be treated as empty")
	}
}

// TestProtocolReasoningLevelsCoversAllProtocols 验证映射覆盖全部协议。,
func TestProtocolReasoningLevelsCoversAllProtocols(t *testing.T) {
	table := ProtocolReasoningLevels()
	if len(table) != len(Protocols()) {
		t.Fatalf("table has %d entries, want %d", len(table), len(Protocols()))
	}
	for _, protocol := range Protocols() {
		if len(table[protocol]) == 0 {
			t.Fatalf("protocol %q has no reasoning levels", protocol)
		}
	}
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
