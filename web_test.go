//go:build web

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWebHandlerScopesAPIToTokenAndLocalOrigin(t *testing.T) {
	const host = "127.0.0.1:43210"
	handler, err := webHandler(NewApp(nil, nil), host, "secret")
	if err != nil {
		t.Fatal(err)
	}
	call := func(origin, authorization, requestHost, method string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/api/call/"+method, bytes.NewBufferString("[]"))
		req.Host = requestHost
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", authorization)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response.Code, response.Body.String()
	}
	if status, _ := call("", "Bearer secret", host, "Protocols"); status != http.StatusForbidden {
		t.Fatalf("missing Origin: status=%d", status)
	}
	if status, _ := call("http://"+host, "Bearer wrong", host, "Protocols"); status != http.StatusForbidden {
		t.Fatalf("invalid token: status=%d", status)
	}
	if status, _ := call("http://"+host, "Bearer secret", "localhost:43210", "Protocols"); status != http.StatusForbidden {
		t.Fatalf("foreign Host: status=%d", status)
	}
	status, body := call("http://"+host, "Bearer secret", host, "Protocols")
	if status != http.StatusOK {
		t.Fatalf("Protocols status=%d body=%q", status, body)
	}
	var protocols []string
	if err := json.Unmarshal([]byte(body), &protocols); err != nil || len(protocols) == 0 {
		t.Fatalf("Protocols body=%q err=%v", body, err)
	}
	if status, _ := call("http://"+host, "Bearer secret", host, "Quit"); status != http.StatusNotFound {
		t.Fatalf("Quit must not be exposed, status=%d", status)
	}
}

func TestWebRPCRejectsWrongArgumentCount(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/call/{method}", webRPC(NewApp(nil, nil)))
	req := httptest.NewRequest(http.MethodPost, "/api/call/SetSessionPinned", bytes.NewBufferString("[]"))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, req)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
}
