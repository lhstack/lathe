package config

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// ResponsesOptions 沿用供应商选项的 RPC 契约。指令模式跨协议使用，传输和缓存选项仅用于 OpenAI Responses。
type ResponsesOptions struct {
	Transport       string `json:"transport"`
	CacheTTL        string `json:"cacheTTL"`
	Diagnostics     bool   `json:"diagnostics"`
	InstructionMode string `json:"instructionMode,omitempty"`
}

const (
	TransportSSE         = "sse"
	TransportWS          = "ws"
	InstructionNative    = "native"
	InstructionDeveloper = "developer"
	InstructionCompat    = "compat"
)

// SupportsDeveloperInstructions 只判断指令角色，不改变协议的端点或传输方式。
func SupportsDeveloperInstructions(protocol string) bool {
	return Protocol(protocol) == ProtocolOpenAIChat || IsResponsesProtocol(protocol)
}

func (o ResponsesOptions) ForProtocol(protocol string) (ResponsesOptions, error) {
	switch o.InstructionMode {
	case "", InstructionNative, InstructionCompat:
	case InstructionDeveloper:
		if !SupportsDeveloperInstructions(protocol) {
			return ResponsesOptions{}, errors.New("Developer 指令模式仅适用于 OpenAI Chat Completions、OpenAI Responses 和 DeepSeek Responses")
		}
	default:
		return ResponsesOptions{}, errors.New("不支持的系统指令模式")
	}
	if Protocol(protocol) != ProtocolOpenAIResponses {
		return ResponsesOptions{Transport: TransportSSE, InstructionMode: o.InstructionMode}, nil
	}
	if o.Transport == "" {
		o.Transport = TransportSSE
	}
	if o.Transport != TransportSSE && o.Transport != TransportWS {
		return ResponsesOptions{}, errors.New("Responses 传输方式必须是 SSE 或 WebSocket")
	}
	switch o.CacheTTL {
	case "", "30m", "12h":
	default:
		return ResponsesOptions{}, errors.New("Responses 缓存时长必须为默认、30 分钟或 12 小时")
	}
	return o, nil
}

// Base URL 始终使用 HTTP(S)，由 SDK 将握手地址转成 WS(S)。不回显可能含凭据的输入。
func ValidateResponsesURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		if u.Scheme == "https" || (u.Scheme == "http" && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback())) {
			return nil
		}
	}
	return errors.New("Responses 请填写不含凭据或参数的 HTTPS 地址，仅 localhost 和回环 IP 可使用 HTTP")
}
