package provider

import (
	"bytes"
	"io"
	"net/http"
	"net/url"

	"lathe/internal/config"
	"lathe/internal/reqlog"
)

// promptTransport 在供应商 SDK 真正发出 HTTP 请求前复制请求体，记录实际 JSON，
// 然后把同一份字节交回底层传输。日志失败不能改变请求的成功或失败语义。
type promptTransport struct {
	base  http.RoundTripper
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
	return promptTransport{
		base: base,
		log:  creds.PromptLogger,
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
	if req == nil || req.Body == nil || req.Method != http.MethodPost || t.log == nil || !t.log.Enabled() {
		return t.base.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	if err == nil {
		entry := t.entry
		entry.Method = req.Method
		entry.URL = promptURL(req.URL)
		t.log.WritePrompt(entry, body)
	}
	return t.base.RoundTrip(req)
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
