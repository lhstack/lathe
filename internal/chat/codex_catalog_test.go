//go:build !web

package chat

import (
	"slices"
	"strings"
	"testing"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/media"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestCLICodexCatalogIsolation(t *testing.T) {
	ctx := t.Context()
	s, db, _, _ := newTestService(t)
	defer s.Close()
	p := store.Provider{ID: "p1", Name: "fixture", Protocol: config.ProtocolCodexCLI, Responses: config.ResponsesOptions{CLIAuth: config.CLIAuthOfficial}}
	if err := db.UpdateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	presets, err := db.ListModelCapabilityPresets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const name = "gpt-6.3-astra"
	publish := s.codexPublisher(p.ID)
	publish(cli.CodexCatalog{
		name:             {Efforts: []string{"low", "max", "ultra"}, Inputs: []string{"text", "audio"}},
		"unlisted-model": {Efforts: []string{}, Inputs: []string{}},
	})
	if levels, audio := s.ModelOptions(p, name, presets); !slices.Equal(levels, []string{"low", "max"}) || !audio {
		t.Fatal(levels, audio)
	}
	if levels, audio := s.ModelOptions(p, "unlisted-model", presets); levels == nil || len(levels) != 0 || audio {
		t.Fatal(levels, audio)
	}
	if levels, audio := s.ModelOptions(p, "unknown", presets); !slices.Equal(levels, []string{"low", "medium", "high", "xhigh"}) || audio {
		t.Fatal(levels, audio)
	}
	static := p
	static.Responses.CLIAuth = config.CLIAuthKey
	if levels, _ := s.ModelOptions(static, name, presets); !slices.Contains(levels, "persistent") {
		t.Fatal("official capabilities leaked to static source")
	}
	m, err := db.CreateModel(ctx, store.Model{ID: "astra", ProviderID: p.ID, Name: name, ContextWindow: 64000, Capabilities: "text,audio"})
	if err != nil {
		t.Fatal(err)
	}
	session := newSession(t, db, m.ID)
	for _, level := range []string{"max", "persistent", "ultra"} {
		m.Reasoning = level
		for _, err := range []error{
			s.UpdateModel(ctx, m),
			s.SetSessionModel(ctx, session.ID, p.ID, m.ID, level),
			s.SaveDefaultSessionModel(ctx, store.DefaultSessionModel{ModelID: m.ID, Reasoning: level}),
		} {
			if (err == nil) != (level == "max") {
				t.Fatalf("%s: %v", level, err)
			}
		}
	}
	if _, err := s.ControlChat(ctx, ControlRequest{ModelID: m.ID, Text: "invalid", Reasoning: "persistent", RunID: controlRunID}); err == nil || !strings.Contains(err.Error(), "推理级别") {
		t.Fatalf("control accepted stale effort: %v", err)
	}
	publish(cli.CodexCatalog{name: {Efforts: []string{"max"}, Inputs: []string{"text"}}})
	if _, err := s.resolveTurnModel(ctx, session, "max", 0); err == nil || !strings.Contains(err.Error(), "音频") {
		t.Fatalf("stale audio: %v", err)
	}
	if _, err := s.SyncModels(ctx, p.ID, []string{name}); err != nil {
		t.Fatal(err)
	}
	saved, err := db.GetModel(ctx, m.ID)
	if err != nil || saved.Reasoning != "max" || saved.Capabilities != "text,audio" {
		t.Fatal("refresh changed saved declarations", saved, err)
	}
	s.ForgetCodexCatalog(p.ID)
	publish(cli.CodexCatalog{name: {Efforts: []string{}, Inputs: []string{}}})
	if levels, audio := s.ModelOptions(p, name, presets); !audio || !slices.Contains(levels, "persistent") {
		t.Fatal("late refresh resurrected old source")
	}
}

func TestCLICodexAudioScope(t *testing.T) {
	for _, tt := range []struct {
		protocol   string
		main, want bool
	}{
		{config.ProtocolCodexCLI, true, true}, {config.ProtocolCodexCLI, false, false}, {config.ProtocolClaudeCLI, true, false},
	} {
		var main *turnModel
		if tt.main {
			main = &turnModel{}
		}
		creds := provider.Credentials{Protocol: tt.protocol}
		tools := modelMediaTools(creds, "text,image,audio,video", media.Options{Loader: media.NewLoader()}, main)
		var audio bool
		for _, tool := range tools {
			switch tool.Name {
			case media.ToolReadAudio:
				audio = true
			case media.ToolReadImage:
			default:
				t.Fatal("unexpected CLI media tool", tool.Name)
			}
		}
		if audio != tt.want || len(controlMediaTools(nil, creds, "text,image,audio,video")) != 0 {
			t.Fatal(tt)
		}
	}
}
