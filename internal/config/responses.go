package config

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// ResponsesOptions 仅用于 Responses；空 TTL 保留服务端原有的自动缓存策略。
type ResponsesOptions struct {
	Transport   string `json:"transport"`
	CacheTTL    string `json:"cacheTTL"`
	Diagnostics bool   `json:"diagnostics"`
}

const (
	TransportSSE = "sse"
	TransportWS  = "ws"
)

func (o ResponsesOptions) ForProtocol(protocol string) (ResponsesOptions, error) {
	if Protocol(protocol) != ProtocolOpenAIResponses {
		return ResponsesOptions{Transport: TransportSSE}, nil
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
