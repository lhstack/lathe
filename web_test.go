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
	"time"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/provider"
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
	// 目录快捷入口只返回宿主路径，不开放桌面版的文件读取接口。
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	status, body = call("https://"+host, "Bearer secret", "DesktopDirectory")
	var desktop string
	if status != http.StatusOK || json.Unmarshal([]byte(body), &desktop) != nil || desktop == "" {
		t.Fatalf("DesktopDirectory did not return a path, status=%d", status)
	}
	for _, method := range []string{"Quit", "RevealWorkspace", "RevealWorkspaceEntry", "OpenExternalURL", "SaveFileSystemDownload", "SaveWorkspaceDownload", "SavePreviewDownload", "SaveSessionMarkdownDownload", "SaveModelCapabilityTemplateDownload", "SaveAttachmentDownload", "ResolveDownloadConflict", "BrowseModelCapabilityCSV", "ImportModelCapabilityPresetFile"} {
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

func TestWebRPCStopCodexTurn(t *testing.T) {
	app := NewApp(nil, nil)
	app.AttachService(&chat.Service{}) // no session: a valid call must reach the stale-card guard
	handler := webRPC(app)
	for _, tc := range []struct {
		body    string
		status  int
		message string
	}{
		{`["s","turn","codex:lookup"]`, 400, "未停止当前回合"},
		{`["s","turn"]`, 400, "参数"},
		{`["s","turn","codex:lookup",true]`, 400, "参数"},
		{strings.Repeat(" ", (8<<10)+1), 413, "8 KiB"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/call/StopCodexTurn", strings.NewReader(tc.body))
		req.SetPathValue("method", "StopCodexTurn")
		response := httptest.NewRecorder()
		handler(response, req)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.message) {
			t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
		}
	}
}

func TestWebRPCRejectsDesktopAttachmentActions(t *testing.T) {
	handler := webRPC(NewApp(nil, nil))
	for _, method := range []string{"CopyAttachmentFile", "RevealAttachment"} {
		req := httptest.NewRequest(http.MethodPost, "/api/call/"+method, bytes.NewBufferString(`["attachments/test.bin"]`))
		req.SetPathValue("method", method)
		response := httptest.NewRecorder()
		handler(response, req)
		if response.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d, want 404", method, response.Code)
		}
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
		{"StartSubagentDebug", int64(base64.StdEncoding.EncodedLen(config.MaxAttachmentBytes)) + 1024, http.StatusBadRequest},
		{"StartSubagentDebug", webAttachmentRequestBytes + 1, http.StatusRequestEntityTooLarge},
		{"SubagentDebugRuns", 2, http.StatusBadRequest},
		{"StopSubagentDebug", 2, http.StatusBadRequest},
		{"DeleteSubagentDebugRuns", 2, http.StatusBadRequest},
		{"SystemPromptPreview", 2, http.StatusBadRequest},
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

func TestWebDeleteSubagentDebugRuns(t *testing.T) {
	app, db := newTestApp(t)
	defer app.service.Close()
	stream := make(subagentEvents, 8)
	app.webEvents = stream
	if _, err := app.CreateProvider(provider.MockProviderName, "", "", "", config.ProtocolOpenAIChat); err != nil {
		t.Fatal(err)
	}
	session, err := app.CreateSession("debug", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// 未配置模型的定义会在本地失败，验证失败记录也能通过 Web 删除。
	def, err := db.CreateSubAgent(t.Context(), store.SubAgent{ID: "test", Name: "debug"})
	if err != nil {
		t.Fatal(err)
	}
	start, err := app.StartSubagentDebug(session.ID, chat.SubagentDebugRequest{AgentID: def.ID, Prompt: "private"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for start.Status == "running" {
		select {
		case frame := <-stream:
			start = frame.(events.Subagent)
		case <-deadline:
			t.Fatal("no final debug event")
		}
	}
	if start.Status != "failed" {
		t.Fatalf("unexpected debug state: %+v", start)
	}
	body, err := json.Marshal([]any{session.ID, def.ID, []string{start.ID}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/call/DeleteSubagentDebugRuns", bytes.NewReader(body))
	req.SetPathValue("method", "DeleteSubagentDebugRuns")
	out := httptest.NewRecorder()
	webRPC(app)(out, req)
	var removed []events.Subagent
	if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &removed) != nil || len(removed) != 1 ||
		!removed[0].Removed || removed[0].ID != start.ID || removed[0].Revision <= start.Revision || removed[0].Prompt != "" {
		t.Fatalf("deleting failed debug: %d %s", out.Code, out.Body)
	}
	if history, err := app.SubagentDebugRuns(session.ID); err != nil || len(history) != 0 {
		t.Fatalf("debug history after deletion: %+v, %v", history, err)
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

func TestWebModelCapabilityPresetsCreateImportAndDownload(t *testing.T) {
	app, _ := newTestApp(t)
	handler, err := webHandler(app, "secret")
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, token string, args []any, want int) []byte {
		t.Helper()
		body, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "https://lathe.example/api/call/"+method, strings.NewReader(string(body)))
		req.Header.Set("Origin", "https://lathe.example")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: HTTP %d, want %d: %s", method, w.Code, want, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var download struct{ Name, MimeType, Data string }
	if err := json.Unmarshal(call("DownloadModelCapabilityTemplate", "secret", []any{}, 200), &download); err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(download.Data)
	if err != nil || !strings.HasPrefix(string(data), "\ufeffmodel_id,") || download.Name != "model-capability-template.csv" {
		t.Fatalf("unexpected template: %+v, %v", download, err)
	}
	args := []any{store.ModelCapabilityPreset{ModelID: "web-example", Label: "新增", ContextWindow: 64000}}
	call("CreateModelCapabilityPreset", "wrong", args, 401)
	call("CreateModelCapabilityPreset", "secret", args, 200)
	if got := call("CreateModelCapabilityPreset", "secret", args, 400); !strings.Contains(string(got), "已存在") {
		t.Fatalf("unexpected duplicate error: %s", got)
	}
	var result store.ModelCapabilityImportResult
	csv := string(data) + "web-example,更新,,64000,,,,\nadded,新增,,64000,,,,\n"
	if err := json.Unmarshal(call("ImportModelCapabilityPresets", "secret", []any{csv}, 200), &result); err != nil ||
		result != (store.ModelCapabilityImportResult{Added: 2, Updated: 1}) {
		t.Fatalf("unexpected import: %+v, %v", result, err)
	}
	call("DeleteModelCapabilityPresets", "secret", []any{[]string{"deepseek-flash"}}, 200)
	call("SyncModelCapabilityPresets", "wrong", []any{}, 401)
	if err := json.Unmarshal(call("SyncModelCapabilityPresets", "secret", []any{}, 200), &result); err != nil || result.Added != 1 || result.Updated < 1 {
		t.Fatalf("unexpected default preset sync: %+v, %v", result, err)
	}
}
