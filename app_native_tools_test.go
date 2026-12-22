package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestNativeToolCatalogModelAndSession(t *testing.T) {
	app, db := newTestApp(t)
	p, err := app.CreateProvider("DeepSeek", "", "fixture", "", config.ProtocolDeepSeekResponses)
	if err != nil || p.BaseURL != config.DefaultDeepSeekBaseURL {
		t.Fatalf("provider: %s, %v", p.BaseURL, err)
	}
	if _, err := app.CreateModel(p.ID, config.DeepSeekPro, "", 64000, 0, []string{"read_url"}); err == nil {
		t.Fatal("Pro declared read_url")
	}
	if _, err := app.CreateModel(p.ID, "gw/deepseek-flash", "", 64000, 0, []string{"web_search"}); err == nil {
		t.Fatal("substring matched the protocol ID")
	}
	models, err := app.SyncModels(p.ID, []string{config.DeepSeekFlash, config.DeepSeekPro, "gw/deepseek-flash"})
	if err != nil || len(models) != 3 {
		t.Fatalf("import: %+v, %v", models, err)
	}
	byName := map[string]store.Model{}
	for _, m := range models {
		byName[m.Name] = m
	}
	flash, pro := byName[config.DeepSeekFlash], byName[config.DeepSeekPro]
	if flash.Capabilities != "text,image,web_search,read_url" || pro.Capabilities != "text,web_search" || byName["gw/deepseek-flash"].Capabilities != "text,image" {
		t.Fatalf("imported: %+v", byName)
	}
	if err := app.UpdateModel(pro.ID, config.DeepSeekFlash, 64000, 0, "", []string{"read_url"}); err == nil {
		t.Fatal("accepted a display label as protocol ID")
	}
	views, err := app.ListProviders()
	if err != nil || len(views) != 1 {
		t.Fatal(err)
	}
	for _, m := range views[0].Models {
		if m.SupportedNativeTools != config.DeclaredNativeTools(m.Capabilities) {
			t.Errorf("view: %+v", m)
		}
	}
	session, err := db.CreateSession(t.Context(), store.Session{ID: "test", ModelID: flash.ID, ProviderID: p.ID})
	if err != nil || session.EnabledNativeTools != 0 {
		t.Fatalf("session: %+v, %v", session, err)
	}
	if err := app.SetSessionNativeTools(session.ID, config.NativeReadURL); err != nil {
		t.Fatal(err)
	}
	got, err := app.GetSession(session.ID)
	if err != nil || got.WebSearch || got.EnabledNativeTools != config.NativeReadURL {
		t.Fatalf("saved: %+v, %v", got, err)
	}
	if err := app.UpdateModel(flash.ID, "", 64000, 0, "", []string{"read_url"}); err != nil {
		t.Fatal(err)
	}
	if err := app.SetSessionNativeTools(session.ID, config.NativeSearch); err == nil {
		t.Fatal("undeclared search")
	}
	again, err := app.SyncModels(p.ID, []string{config.DeepSeekFlash})
	if err != nil || !slices.ContainsFunc(again, func(m store.Model) bool { return m.ID == flash.ID && m.Capabilities == "text,read_url" }) {
		t.Fatalf("import overwrote model: %+v, %v", again, err)
	}
}

func TestNativeToolCatalogCSV(t *testing.T) {
	app, _ := newTestApp(t)
	const header = "model_id,label,aliases,context_window,max_output_tokens,capabilities,reasoning_levels,native_tools\n"
	const prefix = "deepseek-flash,自定义,,64000,0,text,high,"
	const multi = `"{""deepseek-responses"":[""read_url""],""openai-responses"":[""web_search""]}"`
	for _, bad := range []string{`[]`, `null`, `"{""unknown"":[""web_search""]}"`, `"{""openai-responses"":[""read_url""]}"`, `"{""deepseek-responses"":[""other""]}"`} {
		if _, err := app.ImportModelCapabilityPresets(header + prefix + bad); err == nil || !strings.Contains(err.Error(), "第 2 行") {
			t.Errorf("invalid preset %s: %v", bad, err)
		}
	}
	check := func(protocol, expected string) {
		t.Helper()
		p, err := app.CreateProvider(protocol+expected, "", "fixture", "", protocol)
		if err != nil {
			t.Fatal(err)
		}
		models, err := app.SyncModels(p.ID, []string{config.DeepSeekFlash})
		if err != nil || len(models) != 1 || models[0].Capabilities != expected {
			t.Fatalf("%s: %+v, %v", protocol, models, err)
		}
	}
	if _, err := app.ImportModelCapabilityPresets(header + prefix + multi); err != nil {
		t.Fatal(err)
	}
	check(config.ProtocolDeepSeekResponses, "text,read_url")
	check(config.ProtocolOpenAIResponses, "text,web_search")
	check(config.ProtocolOpenAIChat, "text")
	legacy := strings.Replace(header, "native_tools", "web_search_protocol", 1)
	if _, err := app.ImportModelCapabilityPresets(legacy + prefix + config.ProtocolDeepSeekResponses); err != nil {
		t.Fatal(err)
	}
	check(config.ProtocolDeepSeekResponses, "text,web_search")
	var preset store.ModelCapabilityPreset
	if err := json.Unmarshal([]byte(`{"modelId":"deepseek-flash","label":"none","contextWindow":64000,"nativeTools":{},"webSearchProtocol":"deepseek-responses"}`), &preset); err != nil {
		t.Fatal(err)
	}
	if err := app.UpdateModelCapabilityPreset(preset); err != nil {
		t.Fatal(err)
	}
	check(config.ProtocolDeepSeekResponses, "text")
}

func TestDeepSeekGatewayCustomIDImportAndExplicitTools(t *testing.T) {
	app, db := newTestApp(t)
	const csv = `model_id,label,aliases,context_window,max_output_tokens,capabilities,reasoning_levels,native_tools
custom-dsf,自定义 Flash,route-x,64000,0,text,high,"{""deepseek-responses"":[""web_search"",""read_url""]}"`
	if result, err := app.ImportModelCapabilityPresets(csv); err != nil || result.Added != 1 {
		t.Fatalf("custom preset: %+v, %v", result, err)
	}
	for _, tc := range []struct{ address, protocol, want string }{
		{"https://gateway.example.test/v1", config.ProtocolDeepSeekResponses, "text,web_search,read_url"},
		{"https://API.DEEPSEEK.COM:443/v1", config.ProtocolDeepSeekResponses, "text"},
		{"https://gateway.example.test/v1", config.ProtocolOpenAIResponses, "text"},
	} {
		p, err := app.CreateProvider(tc.address+tc.protocol, tc.address, "fixture", "", tc.protocol)
		if err != nil {
			t.Fatal(err)
		}
		models, err := app.SyncModels(p.ID, []string{"custom-dsf", "gw/route-x", "unknown"})
		if err != nil || len(models) != 3 {
			t.Fatalf("sync: %+v, %v", models, err)
		}
		for _, m := range models {
			want := tc.want
			if m.Name == "unknown" {
				want = "text"
			}
			if m.Capabilities != want {
				t.Fatalf("%s: %+v, want %s", tc.address, m, want)
			}
		}
		if tc.want == "text" {
			continue
		}
		if !p.NativeToolGateway {
			t.Fatal("custom gateway not advertised")
		}
		manual, err := app.CreateModel(p.ID, "unrelated-id", "", 64000, 0, []string{"read_url"})
		if err != nil {
			t.Fatal(err)
		}
		session, err := db.CreateSession(t.Context(), store.Session{ID: "gw", ModelID: manual.ID, ProviderID: p.ID})
		if err != nil || session.EnabledNativeTools != 0 {
			t.Fatalf("session: %+v, %v", session, err)
		}
		if err := app.SetSessionNativeTools(session.ID, config.NativeSearch); err == nil {
			t.Fatal("undeclared search enabled")
		}
		if err := app.UpdateModel(manual.ID, "", 64000, 0, "", []string{"read_url", "web_search"}); err != nil {
			t.Fatal(err)
		}
		if err := app.SetSessionNativeTools(session.ID, config.NativeSearch|config.NativeReadURL); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProviderSwitchProjectsOnlyCurrentToolDeclarations(t *testing.T) {
	app, _ := newTestApp(t)
	p, err := app.CreateProvider("Gateway", "https://gateway.example.test/v1", "fixture", "", config.ProtocolDeepSeekResponses)
	if err != nil {
		t.Fatal(err)
	}
	m, err := app.CreateModel(p.ID, config.DeepSeekFlash, "custom", 64000, 3000, []string{"image", "read_url", "web_search"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(protocol, want string) {
		t.Helper()
		if err := app.UpdateProvider(p.ID, p.Name, p.BaseURL, "", protocol); err != nil {
			t.Fatal(err)
		}
		views, err := app.ListProviders()
		if err != nil || len(views) != 1 || len(views[0].Models) != 1 {
			t.Fatalf("views: %+v, %v", views, err)
		}
		got := views[0].Models[0]
		if got.ID != m.ID || got.Capabilities != want || got.MaxOutputTokens != m.MaxOutputTokens || got.ContextWindow != m.ContextWindow || got.Label != m.Label {
			t.Fatalf("%s: %+v, want %s", protocol, got, want)
		}
	}
	check(config.ProtocolOpenAIResponses, "text,image")
	if err := app.UpdateModel(m.ID, m.Label, m.ContextWindow, m.MaxOutputTokens, "", []string{"image", "web_search"}); err != nil {
		t.Fatal(err)
	}
	check(config.ProtocolDeepSeekResponses, "text,image,web_search,read_url")
	check(config.ProtocolOpenAIResponses, "text,image,web_search")
}
