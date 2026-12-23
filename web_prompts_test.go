//go:build web

package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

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
	if err := json.Unmarshal(call("SavePrompt", map[string]string{"name": "翻译", "content": "仅输出译文"}), &p); err != nil || p.ID == "" {
		t.Fatal(p, err)
	}
	if raw := string(call("PromptOptions")); !strings.Contains(raw, p.ID) || strings.Contains(raw, p.Content) {
		t.Fatal("prompt selector must receive only ID and name")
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
