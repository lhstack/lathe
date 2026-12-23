package provider

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/reqlog"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPromptTransportPreservesBodyAndLogsRequest(t *testing.T) {
	dir := t.TempDir()
	logger := reqlog.New(filepath.Join(dir, "logs"))
	body := `{"model":"test-model","instructions":"系统提示","input":"用户内容"}`
	var received string
	transport := newPromptTransport(Credentials{
		ProviderName:    "test-provider",
		Protocol:        config.ProtocolDeepSeekResponses,
		ModelName:       "test-model",
		PromptLogger:    logger,
		PromptSessionID: "session-1",
		PromptPurpose:   "subagent",
	}, "sse", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		received = string(raw)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header), Request: req}, nil
	}))

	req := &http.Request{Method: http.MethodPost, URL: &url.URL{Scheme: "https", Host: "gateway.example", Path: "/responses", RawQuery: "token=must-not-log"}, Body: io.NopCloser(strings.NewReader(body))}
	if _, err := transport.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if received != body {
		t.Fatalf("received body = %q, want %q", received, body)
	}
	files, err := filepath.Glob(filepath.Join(dir, "logs", "prompts-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("prompt log files = %v, %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "must-not-log") || !strings.Contains(string(raw), "用户内容") || !strings.Contains(string(raw), "subagent") {
		t.Fatalf("prompt log = %s", raw)
	}
}
