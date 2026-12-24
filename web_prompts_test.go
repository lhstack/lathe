//go:build web

package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"lathe/internal/chat"
	"lathe/internal/config"
	"lathe/internal/store"
)

func TestWebPromptLifecycle(t *testing.T) {
	call := responsesWebCaller(t)
	call("CreateProvider", "mock", "", "", "", config.ProtocolOpenAIChat)
	var session store.Session
	if err := json.Unmarshal(call("CreateSession", "测试提示词", ""), &session); err != nil || session.ID == "" {
		t.Fatal(session, err)
	}
	var p store.Prompt
	text := strings.Repeat("📝", 200) + "\n仅输出译文"
	if err := json.Unmarshal(call("SavePrompt", map[string]string{"name": "翻译", "content": text}), &p); err != nil || p.ID == "" || p.Content != text {
		t.Fatal(p, err)
	}
	if raw := string(call("PromptOptions")); !strings.Contains(raw, p.ID) || strings.Contains(raw, "译文") {
		t.Fatal("prompt selector must receive only ID and name")
	}
	var previews chat.PromptPreviewPage
	raw := call("ListPromptPreviews", "译文", 1, 10)
	if err := json.Unmarshal(raw, &previews); err != nil || previews.Total != 1 || len(previews.Items) != 1 || strings.Contains(string(raw), `"content"`) {
		t.Fatal("invalid preview page", err)
	}
	if item := previews.Items[0]; item.ID != p.ID || item.CharCount != 206 || !strings.HasSuffix(item.Excerpt, "仅输出译文") || item.Excerpt == text {
		t.Fatalf("invalid preview: %+v", item)
	}
	var full store.Prompt
	if err := json.Unmarshal(call("GetPrompt", p.ID), &full); err != nil || full != p {
		t.Fatal("full text changed", err)
	}
	call("SetSessionPrompt", session.ID, p.ID)
	if err := json.Unmarshal(call("GetSession", session.ID), &session); err != nil || session.PromptID != p.ID {
		t.Fatal(session, err)
	}
	var download struct{ Name, Data string }
	if err := json.Unmarshal(call("ExportPrompts", []string{p.ID}), &download); err != nil || download.Name != "prompts.json" {
		t.Fatal(download.Name, err)
	}
	data, err := base64.StdEncoding.DecodeString(download.Data)
	if err != nil || !json.Valid(data) {
		t.Fatal("invalid export", err)
	}
	call("DeletePrompts", []string{p.ID})
	if err := json.Unmarshal(call("GetSession", session.ID), &session); err != nil || session.PromptID != "" {
		t.Fatal(session, err)
	}
	call("ImportPrompts", string(data))
	var page store.PromptPage
	if err := json.Unmarshal(call("ListPrompts", "译文", 1, 10), &page); err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID == p.ID || page.Items[0].Content != p.Content {
		t.Fatal(page, err)
	}
	for _, method := range strings.Fields(webMethods) {
		switch method {
		case "BrowsePromptJSON", "ImportPromptFile", "SavePromptDownload":
			t.Fatalf("desktop-only method %s exposed to Web", method)
		}
	}
}
