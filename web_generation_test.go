//go:build web

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"lathe/internal/chat"
)

func TestWebGenerationRPC(t *testing.T) {
	call := responsesWebCaller(t)
	read := func() chat.GenerationView {
		var v chat.GenerationView
		if err := json.Unmarshal(call("GenerationSettings", ""), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	call("SaveGenerationProvider", "", "test", "https://fixture.invalid/v1", "fixture-never-return-key", false)
	v := read()
	if len(v.Providers) != 1 || !v.Providers[0].HasAPIKey || len(v.Presets) == 0 {
		t.Fatal("invalid provider or missing presets")
	}
	p := v.Providers[0]
	m := v.Presets[0]
	m.ProviderID = p.ID
	m.ID = ""
	call("SaveGenerationModel", m)
	v = read()
	if len(v.Models) != 1 {
		t.Fatal("missing model")
	}
	id := v.Models[0].ID
	call("SaveGenerationSelection", "", map[string]string{"image": id})
	if read().Effective["image"] != id {
		t.Fatal("global choice was not applied")
	}
	call("SaveGenerationProvider", p.ID, "renamed", p.BaseURL, "", false)
	if !read().Providers[0].HasAPIKey {
		t.Fatal("lost key")
	}
	call("SaveGenerationProvider", p.ID, "renamed", p.BaseURL, "", true)
	if read().Issues["image"] == "" {
		t.Fatal("missing key not reported")
	}
	call("DeleteGenerationEntry", p.ID, true)
	v = read()
	if len(v.Providers) > 0 || len(v.Models) > 0 || len(v.Effective) != 0 || v.Issues["image"] == "" {
		t.Fatal("delete result")
	}
}

func TestWebGenerationDiscovery(t *testing.T) {
	call := responsesWebCaller(t)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer demo-key" {
			t.Error("unexpected discovery request")
		}
		io.WriteString(w, `{"data":[{"id":"vendor/GPT-Image-2.6-Flare"},{"id":"chat-only"},{"id":"vendor/gpt-image-2.6-flare"}]}`)
	}))
	defer gateway.Close()
	call("SaveGenerationProvider", "", "demo", gateway.URL, "demo-key", false)
	read := func() chat.GenerationView {
		var v chat.GenerationView
		if err := json.Unmarshal(call("GenerationSettings", ""), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	p := read().Providers[0]
	var result chat.GenerationDiscovery
	if err := json.Unmarshal(call("ProbeGenerationModels", p.ID, p.BaseURL, "openai"), &result); err != nil {
		t.Fatal(err)
	}
	if result.Total != 2 || len(result.Matches) != 1 || result.Matches[0].PresetID != "builtin:gpt-image-2.6-flare" {
		t.Fatal(result)
	}
	call("ImportGenerationModels", p.ID, p.BaseURL, "openai", result.Matches)
	call("DeleteGenerationPresets", []string{result.Matches[0].PresetID})
	v := read()
	if len(v.Models) != 1 || v.Models[0].Name != "vendor/GPT-Image-2.6-Flare" || len(v.Presets) != len(v.Limits)-1 {
		t.Fatal("import or deletion failed")
	}
	call("RestoreGenerationPresets")
	if len(read().Presets) != len(v.Limits) {
		t.Fatal("restore failed")
	}
}
