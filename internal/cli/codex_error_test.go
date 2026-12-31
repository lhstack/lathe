package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestCodexReconnectDiagnostic(t *testing.T) {
	live := &turn{native: &CodexSession{}}
	var reports []error
	live.retry.policy = CodexRetryPolicy{
		Max:         2,
		OnReconnect: func(err error) { reports = append(reports, err) },
	}
	notice := gjson.Parse(`{"message":"HTTP 503 private-text","requestId":"private-id","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":503}}}`)
	if err := live.reconnecting(notice); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 || live.retry.attempts != 0 || !live.retry.blocked {
		t.Fatalf("reconnect replayed or unreported: reports=%d attempts=%d", len(reports), live.retry.attempts)
	}
	var failure *CodexError
	if !errors.As(reports[0], &failure) {
		t.Fatal("expected Codex failure")
	}
	d := failure.RequestDetail()
	if d.Status != 503 || !strings.Contains(d.Message, "503") || strings.Contains(d.Message, "private") || d.RequestID != "" {
		t.Fatal("unsafe or incomplete reconnect diagnostic")
	}
}
