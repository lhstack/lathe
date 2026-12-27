package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/generation"
)

func TestGenerationConversation(t *testing.T) {
	ctx := t.Context()
	var submitted, chatCalls atomic.Int32
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-generation-key" || r.URL.Path != "/images/generations" {
			t.Error("wrong generation destination or key")
		}
		submitted.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"b64_json": data.Bytes()}}})
	}))
	defer gateway.Close()
	s, id, dir := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		text := string(body)
		if strings.Contains(text, "test-generation-key") || strings.Contains(text, "b64_json") {
			t.Error("generation data leaked into chat request")
		}
		if chatCalls.Add(1) == 1 {
			if !strings.Contains(text, "generate_image") || !strings.Contains(text, "edit_image") || strings.Contains(text, "generate_video") {
				t.Error("wrong tool set")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"gen-1","type":"function","function":{"name":"generate_image","arguments":"{\"prompt\":\"fixture\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		if !strings.Contains(text, ".lathe/generated/images/") {
			t.Error("missing workspace output")
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "done", 100)
	})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.SetSessionApproval(ctx, id, config.ApprovalAutoEdit))
	tools, err := s.generationTools(ctx, id, dir, nil)
	must(err)
	if len(tools) != 0 {
		t.Fatal("unexpected default tools")
	}
	must(s.SaveGenerationProvider(ctx, "", "fixture", gateway.URL, "test-generation-key", false))
	view, err := s.GenerationSettings(ctx, id)
	must(err)
	for _, preset := range view.Presets {
		if preset.Protocol == generation.OpenAI || preset.Protocol == generation.Speech {
			preset.ProviderID = view.Providers[0].ID
			preset.ID = ""
			must(s.SaveGenerationModel(ctx, preset))
		}
	}
	view, err = s.GenerationSettings(ctx, id)
	must(err)
	var ids []string
	var audio string
	for _, m := range view.Models {
		if m.Kind == "image" {
			ids = append(ids, m.ID)
		} else {
			audio = m.ID
		}
	}
	must(s.SaveGenerationSelection(ctx, "", map[string]string{"image": ids[0], "audio": audio}))
	must(s.SaveGenerationSelection(ctx, id, map[string]string{"image": ids[1], "audio": ""}))
	view, err = s.GenerationSettings(ctx, id)
	must(err)
	if view.Effective["image"] != ids[1] || view.Effective["audio"] != "" {
		t.Fatal("selection precedence")
	}
	tools, err = s.generationTools(ctx, id, dir, nil)
	must(err)
	if len(tools) != 2 {
		t.Fatalf("expected exactly image tools, got %d", len(tools))
	}
	must(s.Send(ctx, id, "image test", "", nil))
	approval := waitForApproval(t, s.approver)
	if submitted.Load() != 0 {
		t.Fatal("bypassed approval")
	}
	pending := s.approver.pendingApprovals(id)
	if len(pending) != 1 || !strings.Contains(pending[0].Arguments, gateway.URL) || strings.Contains(pending[0].Arguments, "test-generation-key") {
		t.Fatal("approval target missing or credential exposed")
	}
	must(s.ResolveApproval(ctx, approval, true, false, ""))
	checkContextDone(t, s, id)
	if submitted.Load() != 1 || chatCalls.Load() != 2 {
		t.Fatalf("requests generation=%d chat=%d", submitted.Load(), chatCalls.Load())
	}
	rows, err := s.store.ListMessages(ctx, id)
	must(err)
	found := false
	for _, row := range rows {
		if row.Role == "tool" {
			path := gjson.Get(row.Content, "generated.0").String()
			if !strings.HasPrefix(path, ".lathe/generated/images/") || row.ToolCallID != "gen-1" {
				t.Fatal("unexpected tool replay", row.Content)
			}
			got, err := os.ReadFile(filepath.Join(dir, path))
			must(err)
			if !bytes.Equal(got, data.Bytes()) {
				t.Fatal("file mismatch")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("missing persisted tool result")
	}
	must(s.DeleteGenerationEntry(ctx, ids[1], false))
	view, err = s.GenerationSettings(ctx, id)
	must(err)
	if view.Issues["image"] == "" || view.Effective["image"] != "" {
		t.Fatal("deleted model silently switched")
	}
	missing, err := s.generationTools(ctx, id, dir, nil)
	must(err)
	if len(missing) != 0 {
		t.Fatal("invalid override registered a paid tool")
	}
	names := s.emitter.(*eventBus).names()
	if names[len(names)-1] != "generation:warning" {
		t.Fatalf("invalid model terminated conversation: %v", names)
	}
	must(s.SaveGenerationSelection(ctx, id, map[string]string{}))
	view, err = s.GenerationSettings(ctx, id)
	must(err)
	if view.Effective["image"] != ids[0] || view.Effective["audio"] != audio {
		t.Fatal("did not inherit")
	}
	if _, err = tools[0].Run(ctx, `{"prompt":"stale"}`); err == nil || submitted.Load() != 1 {
		t.Fatal("stale tool submitted")
	}
}
