//go:build web

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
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
	for _, method := range []string{"Quit", "RevealWorkspace", "RevealWorkspaceEntry", "OpenExternalURL", "SaveFileSystemDownload", "SaveWorkspaceDownload", "SavePreviewDownload", "SaveSessionMarkdownDownload"} {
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

func TestWebRPCBodyLimitAllowsBase64Attachment(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/call/{method}", webRPC(NewApp(nil, nil)))
	for _, test := range []struct {
		method string
		length int64
		status int
	}{
		{"SendTrackedMessage", int64(base64.StdEncoding.EncodedLen(config.MaxAttachmentBytes)) + 1024, http.StatusBadRequest},
		{"EditQueuedMessage", int64(base64.StdEncoding.EncodedLen(config.MaxAttachmentBytes)) + 1024, http.StatusBadRequest},
		{"SendTrackedMessageWithOptions", webAttachmentRequestBytes + 1, http.StatusRequestEntityTooLarge},
		{"SetSessionPinned", (128 << 20) + 1, http.StatusRequestEntityTooLarge},
	} {
		// 用参数数量错误的短请求探测是否通过了 Content-Length 门槛，不分配整个请求体。
		req := httptest.NewRequest(http.MethodPost, "/api/call/"+test.method, bytes.NewBufferString("[]"))
		req.ContentLength = test.length
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		if response.Code != test.status {
			t.Errorf("%s: status=%d want %d body=%q", test.method, response.Code, test.status, response.Body.String())
		}
	}
}

func TestWebDefaultSessionModelRoundTrip(t *testing.T) {
	app, st := newTestApp(t)
	ctx := t.Context()
	p, err := st.CreateProvider(ctx, store.Provider{ID: "p", Name: "provider", Protocol: config.ProtocolOpenAIChat})
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.CreateModel(ctx, store.Model{ID: "m", ProviderID: p.ID, Name: "glm-5.3"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/call/{method}", webRPC(app))
	call := func(method, body string) []byte {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/call/"+method, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%q", method, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	// 选择器通过 ListProviders 一次获取模型 ID 及已筛选的档位，不需要额外 RPC。
	var views []ProviderView
	if err := json.Unmarshal(call("ListProviders", `[]`), &views); err != nil || len(views) != 1 || len(views[0].Models) != 1 {
		t.Fatalf("provider views = %+v, err=%v", views, err)
	}
	if got := views[0].Models[0]; got.ID != m.ID || strings.Join(got.ReasoningLevels, ",") != "low,high,max" {
		t.Fatalf("wrong model or reasoning levels: %+v", got)
	}
	call("SaveDefaultSessionModel", `[{"modelId":"m","reasoning":"high"}]`)
	var got store.DefaultSessionModel
	if err := json.Unmarshal(call("GetDefaultSessionModel", `[]`), &got); err != nil || got.ModelID != m.ID || got.Reasoning != "high" {
		t.Fatalf("preference = %+v, err=%v", got, err)
	}
	var session store.Session
	if err := json.Unmarshal(call("CreateSession", `["测试",""]`), &session); err != nil || session.ProviderID != p.ID || session.ModelID != m.ID || session.Reasoning != "high" {
		t.Fatalf("new session = %+v, err=%v", session, err)
	}
}

func TestWebDeleteModelCapabilityPresets(t *testing.T) {
	app, _ := newTestApp(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/call/{method}", webRPC(app))
	before, err := app.ListModelCapabilityPresets()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/call/DeleteModelCapabilityPresets", strings.NewReader(`[["glm-5.3","hy4"]]`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("delete presets: %d %s", w.Code, w.Body.String())
	}
	after, err := app.ListModelCapabilityPresets()
	if err != nil || len(after) != len(before)-2 {
		t.Fatalf("presets after deletion: %d, %v", len(after), err)
	}
	for _, preset := range after {
		if preset.ModelID == "glm-5.3" || preset.ModelID == "hy4" {
			t.Fatalf("unexpected preset after deletion: %+v", preset)
		}
	}
}

func TestWebMarkdownDownloadReturnsUTF8Content(t *testing.T) {
	app, st := newTestApp(t)
	session, err := st.CreateSession(app.ctx, store.Session{ID: "web-export", Title: "会话/摘要"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(app.ctx, store.Message{ID: "msg", SessionID: session.ID, Role: "assistant", Content: "你好", Reasoning: "内部思考"}); err != nil {
		t.Fatal(err)
	}
	handler, err := webHandler(app, "secret")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://lathe.example/api/call/DownloadSessionMarkdown", strings.NewReader(`["web-export"]`))
	req.Header.Set("Origin", "https://lathe.example")
	req.Header.Set("Authorization", "Bearer secret")
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("download: status = %d, body = %s", resp.Code, resp.Body)
	}
	var download struct{ Name, MimeType, Data string }
	if err := json.Unmarshal(resp.Body.Bytes(), &download); err != nil {
		t.Fatal(err)
	}
	got, err := base64.StdEncoding.DecodeString(download.Data)
	if err != nil || download.Name != "会话_摘要.md" || download.MimeType != "text/markdown;charset=utf-8" ||
		!strings.Contains(string(got), "## 助手\n\n你好") || strings.Contains(string(got), "内部思考") {
		t.Fatalf("download: name = %q, mime = %q, content = %q, err = %v", download.Name, download.MimeType, got, err)
	}
}
