package provider

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"

	"lathe/internal/config"
	"lathe/internal/reqlog"
)

// promptTransport 在供应商 SDK 真正发出 HTTP 请求前复制请求体，记录实际 JSON，
// 然后把同一份字节交回底层传输。日志失败不能改变请求的成功或失败语义。
type promptTransport struct {
	base http.RoundTripper
	promptObserver
}

type promptObserver struct {
	entry reqlog.PromptEntry
	log   *reqlog.Logger
}

func newPromptTransport(creds Credentials, transport string, base http.RoundTripper) http.RoundTripper {
	if creds.PromptLogger == nil || !creds.PromptLogger.Enabled() {
		return base
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return promptTransport{base: base, promptObserver: newPromptObserver(creds, transport)}
}

func newPromptObserver(creds Credentials, transport string) promptObserver {
	return promptObserver{
		log: creds.PromptLogger,
		entry: reqlog.PromptEntry{
			SessionID: creds.PromptSessionID,
			Purpose:   creds.PromptPurpose,
			Provider:  creds.ProviderName,
			Protocol:  config.Protocol(creds.Protocol),
			Model:     creds.ModelName,
			Transport: transport,
		},
	}
}

func (t promptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.observe(req, t.base.RoundTrip)
}

func (t promptObserver) observe(req *http.Request, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if req == nil || req.Body == nil || req.Method != http.MethodPost || t.log == nil || !t.log.Enabled() {
		return next(req)
	}
	if body, err := copyPromptBody(req); err == nil {
		t.write(req.Context(), req.Method, promptURL(req.URL), body)
	}
	resp, err := next(req)
	if meta := metadataForAttempt(req.Context()); meta != nil && resp != nil {
		meta.status.Store(int32(resp.StatusCode))
	}
	return resp, err
}

func (t promptObserver) write(ctx context.Context, method, url string, body []byte) {
	if t.log == nil || !t.log.Enabled() {
		return
	}
	entry := t.entry
	metadataForAttempt(ctx).linkPrompt(&entry)
	entry.Method, entry.URL = method, url
	t.log.WritePrompt(entry, body)
}

func copyPromptBody(req *http.Request) ([]byte, error) {
	// SDK 已提供可重放的 JSON 时只读副本，不碰它持有的请求流。
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		defer body.Close()
		return io.ReadAll(body)
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return body, err
}

func (m *attemptMetadata) linkPrompt(entry *reqlog.PromptEntry) {
	if m != nil && m.requestID != "" {
		entry.RequestID, entry.Attempt = m.requestID, m.attempt
	}
}

func promptURL(raw *url.URL) string {
	if raw == nil {
		return ""
	}
	copyURL := *raw
	copyURL.User = nil
	copyURL.RawQuery = ""
	copyURL.ForceQuery = false
	copyURL.Fragment = ""
	return copyURL.String()
}
