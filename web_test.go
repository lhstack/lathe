//go:build web

package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestWebHandlerScopesAPIToTokenAndOrigin(t *testing.T) {
	const host = "lathe.example:43210"
	handler, err := webHandler(NewApp(nil, nil), "secret")
	if err != nil {
		t.Fatal(err)
	}
	call := func(origin, authorization, method string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "https://"+host+"/api/call/"+method, bytes.NewBufferString("[]"))
		req.Host = host
		req.Header.Set("Origin", origin)
		req.Header.Set("Authorization", authorization)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response.Code, response.Body.String()
	}
	if status, _ := call("", "Bearer secret", "Protocols"); status != http.StatusForbidden {
		t.Fatalf("missing Origin: status=%d", status)
	}
	if status, _ := call("https://lathe.example:43210", "Bearer wrong", "Protocols"); status != http.StatusUnauthorized {
		t.Fatalf("invalid token: status=%d", status)
	}
	if status, _ := call("https://lathe.example:43210/path", "Bearer secret", "Protocols"); status != http.StatusForbidden {
		t.Fatalf("invalid Origin URL path: status=%d", status)
	}
	if status, _ := call("https://attacker.example", "Bearer secret", "Protocols"); status != http.StatusForbidden {
		t.Fatalf("foreign Host: status=%d", status)
	}
	status, body := call("https://"+host, "Bearer secret", "Protocols")
	if status != http.StatusOK {
		t.Fatalf("Protocols status=%d body=%q", status, body)
	}
	var protocols []string
	if err := json.Unmarshal([]byte(body), &protocols); err != nil || len(protocols) == 0 {
		t.Fatalf("Protocols body=%q err=%v", body, err)
	}
	for _, method := range []string{"Quit", "RevealWorkspace", "RevealWorkspaceEntry"} {
		if status, _ := call("https://"+host, "Bearer secret", method); status != http.StatusNotFound {
			t.Fatalf("%s must not be exposed, status=%d", method, status)
		}
	}
	auth := httptest.NewRequest(http.MethodPost, "https://"+host+"/api/auth", bytes.NewBufferString("[]"))
	auth.Host = host
	auth.Header.Set("Origin", "https://"+host)
	auth.Header.Set("Authorization", "Bearer wrong")
	denied := httptest.NewRecorder()
	handler.ServeHTTP(denied, auth)
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("wrong login token: status=%d", denied.Code)
	}
	auth.Header.Set("Authorization", "Bearer secret")
	accepted := httptest.NewRecorder()
	handler.ServeHTTP(accepted, auth)
	if accepted.Code != http.StatusNoContent {
		t.Fatalf("valid login token: status=%d", accepted.Code)
	}
}

func TestWebListenAddressDefaultsAndOverrides(t *testing.T) {
	t.Setenv("LATHE_WEB_ADDR", "")
	t.Setenv("LATHE_WEB_PORT", "")
	addr, port, err := webListenAddress()
	if err != nil || addr != "127.0.0.1" || port != "3210" {
		t.Fatalf("defaults = %q:%q, err=%v", addr, port, err)
	}
	t.Setenv("LATHE_WEB_ADDR", "0.0.0.0")
	t.Setenv("LATHE_WEB_PORT", "4321")
	addr, port, err = webListenAddress()
	if err != nil || addr != "0.0.0.0" || port != "4321" {
		t.Fatalf("overrides = %q:%q, err=%v", addr, port, err)
	}
}

func TestWebListenAddressRejectsInvalidPort(t *testing.T) {
	for _, port := range []string{"-1", "0", "65536", "not-a-port", " 3210 "} {
		t.Setenv("LATHE_WEB_PORT", port)
		if _, _, err := webListenAddress(); err == nil {
			t.Errorf("webListenAddress accepted port %q", port)
		}
	}
}

func TestWebListenRejectsPortConflict(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	_, port, err := net.SplitHostPort(occupied.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := listenWeb("127.0.0.1", port); err == nil {
		t.Fatal("listenWeb succeeded while the configured port was occupied")
	}
}

func TestWebAccessTokenUsesConfiguredValueOrRandomSecret(t *testing.T) {
	configured := "a-secure-token-with-32-characters"
	t.Setenv("LATHE_WEB_TOKEN", configured)
	got, err := webAccessToken()
	if err != nil || got != configured {
		t.Fatalf("configured token = %q, err=%v", got, err)
	}
	for _, token := range []string{"short", " surrounding-whitespace ", "line\nbreak", ""} {
		t.Setenv("LATHE_WEB_TOKEN", token)
		if _, err := webAccessToken(); err == nil {
			t.Errorf("webAccessToken accepted %q", token)
		}
	}
	os.Unsetenv("LATHE_WEB_TOKEN")
	first, err := webAccessToken()
	if err != nil {
		t.Fatal(err)
	}
	second, err := webAccessToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 64 || first == second {
		t.Fatalf("random tokens malformed or repeated: %q, %q", first, second)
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
