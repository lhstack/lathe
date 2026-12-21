//go:build web

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lathe/internal/config"
)

func TestWebResponsesOptionsRoundTrip(t *testing.T) {
	app, _ := newTestApp(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/call/{method}", webRPC(app))
	call := func(method string, args ...any) []byte {
		t.Helper()
		if args == nil {
			args = []any{}
		}
		body, _ := json.Marshal(args)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/call/"+method, strings.NewReader(string(body))))
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "fixture-never-return-key") {
			t.Fatalf("%s: invalid response HTTP %d", method, rec.Code)
		}
		return rec.Body.Bytes()
	}
	opts := config.ResponsesOptions{Transport: "ws", CacheTTL: "30m", Diagnostics: true}
	var p ProviderView
	if err := json.Unmarshal(call("CreateProviderWithOptions", "provider", "", "fixture-never-return-key", "", config.ProtocolOpenAIResponses, opts), &p); err != nil || p.Responses != opts {
		t.Fatalf("create: %+v %v", p, err)
	}
	opts.Transport = "sse"
	call("UpdateProviderWithOptions", p.ID, p.Name, p.BaseURL, "", p.Protocol, opts)
	var views []ProviderView
	if err := json.Unmarshal(call("ListProviders"), &views); err != nil || len(views) != 1 || views[0].Responses != opts || !views[0].HasAPIKey {
		t.Fatalf("update: %+v %v", views, err)
	}
}
