//go:build web

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/store"
)

// 从 Web JSON 入参经真实绑定走到本地多模态网关，确保手动重试不会先再发一次原生请求。
func TestWebPolishFunctionRetry(t *testing.T) {
	const image = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	const suggestions = `{"concise":"甲","structured":"乙","steps":"丙","constraints":"丁","acceptance":"戊"}`
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(body)
		if req.Get("messages.1.content.1.image_url.url").Str != image || !strings.Contains(req.Get("messages.1.content.0.text").Str, "PRIVATE-draft") {
			t.Error("missing multimodal draft")
		}
		w.Header().Set("Content-Type", "application/json")
		n := calls.Add(1)
		if n <= 2 {
			if req.Get("response_format.type").Str != "json_schema" || req.Get("tools.#").Int() != 0 {
				t.Error("expected native output")
			}
			text := "以下是五个版本：\n```json\n" + suggestions + "\n```"
			if n == 2 {
				text = "PRIVATE-broken"
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, text)
			return
		}
		if req.Get("response_format").Exists() || req.Get("tools.#").Int() != 1 || req.Get("tools.0.function.name").Str != "submit_polish" {
			t.Error("expected only submit_polish")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call","type":"function","function":{"name":"submit_polish","arguments":%q}}]},"finish_reason":"tool_calls"}]}`, suggestions)
	}))
	t.Cleanup(gateway.Close)
	app, db := newTestApp(t)
	t.Cleanup(app.service.Close)
	p, err := app.CreateProvider("fixture", gateway.URL, "fixture-key", "", config.ProtocolOpenAIChat)
	if err != nil {
		t.Fatal(err)
	}
	m, err := db.CreateModel(t.Context(), store.Model{ID: "vision", ProviderID: p.ID, Name: "fixture", Capabilities: "text,image", ContextWindow: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.SaveDefaultPolishModel(m.ID); err != nil {
		t.Fatal(err)
	}
	session, err := app.CreateSession("polish", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rpc := webRPC(app)
	input := map[string]any{"modelId": m.ID, "text": "PRIVATE-draft", "files": []any{map[string]string{"name": "fixture.png", "mimeType": "image/png", "base64Data": image}}}
	for i, status := range []int{200, 400, 200} {
		if i == 2 {
			input["useFunction"] = true
		}
		body, err := json.Marshal([]any{session.ID, input})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/call/PolishDraft", bytes.NewReader(body))
		r.SetPathValue("method", "PolishDraft")
		out := httptest.NewRecorder()
		rpc(out, r)
		text := out.Body.String()
		if out.Code != status || int(calls.Load()) != i+1 || strings.Contains(text, "PRIVATE-") {
			t.Fatalf("step %d: HTTP %d, calls=%d", i, out.Code, calls.Load())
		}
		if status == 400 && !strings.HasPrefix(text, "[POLISH_SCHEMA_INVALID] ") || status == 200 && text != `["甲","乙","丙","丁","戊"]` {
			t.Fatalf("unexpected RPC output at step %d: %s", i, text)
		}
	}
	body, err := json.Marshal([]any{input})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/call/PolishControlDraft", bytes.NewReader(body))
	r.SetPathValue("method", "PolishControlDraft")
	out := httptest.NewRecorder()
	rpc(out, r)
	if out.Code != 200 || out.Body.String() != `["甲","乙","丙","丁","戊"]` || calls.Load() != 4 {
		t.Fatalf("control polish: HTTP %d calls=%d", out.Code, calls.Load())
	}
}
