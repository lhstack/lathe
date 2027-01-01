package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/store"
)

func serveCodexCatalogFixture() {
	dir := filepath.Dir(os.Args[0])
	home := os.Getenv("CODEX_HOME")
	args := strings.Join(os.Args, " ")
	work, err := os.Getwd()
	if err != nil || home == "" || home == dir || strings.Contains(args, "codex-stdio-fixture") || strings.Contains(args, "model_catalog_json") {
		os.Exit(3)
	}
	switch {
	case os.Getenv("LATHE_MODEL_API_KEY") == "codex-stdio-fixture":
		if home != os.Getenv("HOME") || !strings.Contains(args, `model_provider="lathe"`) || !strings.Contains(args, `env_key="LATHE_MODEL_API_KEY"`) {
			os.Exit(3)
		}
	case filepath.Base(filepath.Dir(home)) == "codex-accounts":
		if !strings.Contains(args, `model_provider="openai"`) || !strings.Contains(args, `cli_auth_credentials_store="file"`) || os.Getenv("LATHE_MODEL_API_KEY") != "" {
			os.Exit(3)
		}
	case home == filepath.Join(dir, "local-profile"):
		if strings.Contains(args, "model_provider") || strings.Contains(args, "cli_auth_credentials_store") || os.Getenv("LATHE_MODEL_API_KEY") != "" {
			os.Exit(3)
		}
	default:
		os.Exit(3)
	}
	mode, _ := os.ReadFile(filepath.Join(dir, "catalog-mode"))
	marker := filepath.Join(dir, "catalog-dir")
	if _, err := os.Stat(marker); string(mode) == "once" && !errors.Is(err, os.ErrNotExist) {
		os.Exit(4)
	}
	if os.WriteFile(filepath.Join(dir, "catalog-home"), []byte(home), 0600) != nil || os.WriteFile(marker, []byte(work), 0600) != nil {
		os.Exit(4)
	}
	fmt.Fprintln(os.Stderr, "fixture diagnostic: codex-stdio-fixture")
	switch string(mode) {
	case "blocked":
		time.Sleep(time.Minute)
		return
	case "broken":
		fmt.Print(`{"models":`)
		return
	case "failed":
		fmt.Print(`{"models":[]}`)
		os.Exit(5)
	case "empty":
		fmt.Print(`{"models":[]}`)
		return
	}
	// Larger than a version probe, with unknown fields that must survive.
	fmt.Printf(`{
		"models":[
			{"slug":"unrelated","input_modalities":["text","audio"],"instructions":"%s"},
			{"slug":"deepseek-flash","input_modalities":["text"],"extra":{"n":9007199254740993}},
			{"slug":"deepseek-v4.1-flash","input_modalities":["text"],"extra":{"n":9007199254740993}},
			{"slug":"gpt-6.3-astra","input_modalities":["text"],"extra":{"n":9007199254740993}},
			{"slug":"gpt-6-astra","input_modalities":["text","image","audio"],"extra":{"n":9007199254740993}}
		]
	}`, strings.Repeat("x", 70<<10))
}

func serveCodexMetadataFixture(start gjson.Result, read func(string) gjson.Result, reply func(gjson.Result, frame), check func(bool, string)) {
	home, err := filepath.EvalSymlinks(os.Getenv("CODEX_HOME"))
	check(err == nil, "metadata path")
	path := filepath.Join(home, "metadata.jsonl")
	p := start.Get("params")
	check(os.Getenv("LATHE_MODEL_API_KEY") == "" && !strings.Contains(strings.Join(os.Args, " "), "base_url"), "provider credentials reached offline metadata probe")
	check(p.Get("sandbox").Str == "read-only" && p.Get("approvalPolicy").Str == "never" && !p.Get("input").Exists(), "unsafe metadata request")
	reply(start, frame{"thread": frame{"id": "metadata", "path": path}, "modelProvider": "lathe", "model": p.Get("model").Str, "sandbox": frame{"type": "readOnly"}})
	item := read("thread/inject_items")
	check(item.Get("params.threadId").Str == "metadata" && item.Get("params.items.0.content.0.text").Raw == `""`, "user content in metadata probe")
	check(os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"metadata","base_instructions":{"text":"native generic instructions"}}}`+"\n"), 0600) == nil, "header")
	reply(item, frame{})
}

// Check what the real app-server would receive, including native resumes and isolated clients.
func checkCodexInputCatalog(model string, check func(bool, string)) {
	dir := filepath.Dir(os.Args[0])
	var path string
	for _, arg := range os.Args {
		if value, ok := strings.CutPrefix(arg, "model_catalog_json="); ok {
			check(path == "" && json.Unmarshal([]byte(value), &path) == nil, "invalid catalog argument")
		}
	}
	if model == "gpt-5.4" {
		check(path == "", "unmatched model received an override")
		return
	}
	want, _ := os.ReadFile(filepath.Join(dir, "catalog-want"))
	if len(want) == 0 {
		switch model {
		case "gpt-6.3-astra":
			want = []byte("text,image,audio")
		case "gpt-6-astra":
			want = []byte("text,image")
		default:
			return
		}
	}
	work, err := os.ReadFile(filepath.Join(dir, "catalog-dir"))
	check(err == nil && filepath.IsAbs(path), "missing catalog discovery")
	base, err := filepath.EvalSymlinks(filepath.Dir(path))
	check(err == nil && base == string(work), "override outside turn directory")
	if os.Getenv("LATHE_MODEL_API_KEY") == "" {
		home, err := os.ReadFile(filepath.Join(dir, "catalog-home"))
		check(err == nil && string(home) == os.Getenv("CODEX_HOME") && string(home) != base, "profile differs between discovery and request")
	}
	info, err := os.Stat(path)
	check(err == nil && (runtime.GOOS == "windows" || info.Mode().Perm() == 0600), "catalog permissions")
	data, err := os.ReadFile(path)
	check(err == nil && json.Valid(data) && !strings.Contains(string(data), "codex-stdio-fixture"), "unsafe catalog")
	var found bool
	for _, row := range gjson.GetBytes(data, "models").Array() {
		if row.Get("slug").Str == "unrelated" {
			check(row.Get("input_modalities").Raw == `["text","audio"]` && len(row.Get("instructions").Str) == 70<<10, "modified unrelated metadata")
		}
		if row.Get("slug").Str != model {
			continue
		}
		found = true
		var inputs []string
		check(json.Unmarshal([]byte(row.Get("input_modalities").Raw), &inputs) == nil && strings.Join(inputs, ",") == string(want), "wrong input modalities for "+model)
		check(row.Get("extra.n").Raw == "9007199254740993" || row.Get("base_instructions").Str == "native generic instructions", "lost model metadata")
	}
	check(found, "remote model ID changed")
}

func TestCodexInputCatalogTracksPresetOnResume(t *testing.T) {
	for _, tc := range []struct{ source, name string }{
		{config.CLIAuthKey, "deepseek-flash"}, {config.CLIAuthKey, "deepseek-v4.1-flash"},
		{config.CLIAuthOfficial, "deepseek-flash"}, {config.CLIAuthLocal, "deepseek-v4.1-flash"},
	} {
		t.Run(tc.source+"/"+tc.name, func(t *testing.T) {
			f := newCodexFixture(t)
			dir, name := os.Getenv("PATH"), tc.name
			switch tc.source {
			case config.CLIAuthOfficial:
				f.selectOfficialAccount()
			case config.CLIAuthLocal:
				home := filepath.Join(dir, "local-profile")
				f.check(os.Mkdir(home, 0700))
				t.Setenv("CODEX_HOME", home)
				f.check(f.db.UpdateProvider(f.ctx, store.Provider{ID: "p1", Name: "local", Protocol: config.ProtocolCodexCLI, Responses: config.ResponsesOptions{CLIAuth: tc.source}}))
			}
			m, err := f.db.CreateModel(f.ctx, store.Model{ID: "flash", ProviderID: "p1", Name: name, Capabilities: "text"})
			f.check(err)
			f.check(f.s.SetSessionModel(f.ctx, "main", "p1", m.ID, ""))
			f.check(os.WriteFile(filepath.Join(dir, "catalog-want"), []byte("text,image"), 0600))
			f.run("main", "anchor")
			path, err := os.ReadFile(filepath.Join(dir, "catalog-dir"))
			f.check(err)
			if _, err := os.Stat(string(path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("turn directory was retained", err)
			}
			presets, err := f.db.ListModelCapabilityPresets(f.ctx)
			f.check(err)
			p := matchModelPreset(name, presets)
			if p == nil || p.ModelID != "deepseek-flash" {
				t.Fatal("missing flash preset")
			}
			p.Capabilities = "text,audio,video"
			f.check(f.s.UpdateModelCapabilityPreset(f.ctx, *p))
			f.check(os.WriteFile(filepath.Join(dir, "catalog-want"), []byte("text,audio"), 0600))
			f.run("main", "redo")
			saved, err := f.db.GetModel(f.ctx, m.ID)
			f.check(err)
			if saved.Capabilities != m.Capabilities {
				t.Fatal("preset was written back to the model")
			}
			f.check(f.s.SetSessionModel(f.ctx, "main", "p1", "fixture", ""))
			f.check(os.Remove(filepath.Join(dir, "catalog-dir")))
			f.run("main", "catalog-switch")
			if _, err := os.Stat(filepath.Join(dir, "catalog-dir")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unmatched model triggered discovery")
			}
		})
	}
}

func TestCodexInputCatalogWithoutModelInfo(t *testing.T) {
	for _, tc := range []struct{ name, inputs string }{{"deepseek-v4-pro", "text"}, {"deepseek-flash", "text,image"}, {"gpt-6.3-astra", "text,image,audio"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexFixture(t)
			dir := os.Getenv("PATH")
			f.check(os.WriteFile(filepath.Join(dir, "catalog-mode"), []byte("empty"), 0600))
			f.check(os.WriteFile(filepath.Join(dir, "catalog-want"), []byte(tc.inputs), 0600))
			m, err := f.db.CreateModel(f.ctx, store.Model{ID: "missing", ProviderID: "p1", Name: tc.name, Capabilities: config.CapabilityText})
			f.check(err)
			f.check(f.s.SetSessionModel(f.ctx, "main", "p1", m.ID, ""))
			f.run("main", "anchor")
		})
	}
}

func TestCodexInputCatalogFailure(t *testing.T) {
	for _, mode := range []string{"broken", "failed"} {
		t.Run(mode, func(t *testing.T) {
			f := newCodexFixture(t)
			f.selectAudio()
			dir := os.Getenv("PATH")
			f.check(os.WriteFile(filepath.Join(dir, "catalog-mode"), []byte(mode), 0600))
			f.check(f.s.Send(f.ctx, "main", "anchor", "", nil))
			for {
				select {
				case <-f.ctx.Done():
					f.check(f.ctx.Err())
				case event := <-f.queue:
					if d, ok := event.(events.Done); ok {
						if !strings.Contains(d.Error, "模型目录") || strings.Contains(d.Error, "codex-stdio-fixture") {
							t.Fatalf("unexpected error %q", d.Error)
						}
						path, err := os.ReadFile(filepath.Join(dir, "catalog-dir"))
						f.check(err)
						if _, err := os.Stat(string(path)); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("failed discovery left files")
						}
						return
					}
				}
			}
		})
	}
}

func TestCodexInputCatalogOnRetry(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	settings, err := f.db.LoadSettings(f.ctx)
	f.check(err)
	settings.RetryMax, settings.RetryDelayMs = 2, 20
	f.check(f.db.SaveSettings(f.ctx, settings))
	f.check(os.WriteFile(filepath.Join(os.Getenv("PATH"), "catalog-mode"), []byte("once"), 0600))
	f.run("main", "test-retry-temporary-503")
	trace, err := os.ReadFile(filepath.Join(f.work, "test-attempts"))
	f.check(err)
	if strings.Count(string(trace), "\n") != 2 {
		t.Fatal("expected a single retry")
	}
}

func TestCodexInputCatalogStop(t *testing.T) {
	f := newCodexFixture(t)
	f.selectAudio()
	dir := os.Getenv("PATH")
	f.check(os.WriteFile(filepath.Join(dir, "catalog-mode"), []byte("blocked"), 0600))
	f.check(f.s.Send(f.ctx, "main", "anchor", "", nil))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		work, err := os.ReadFile(filepath.Join(dir, "catalog-dir"))
		if err == nil && len(work) != 0 {
			f.check(f.s.Stop("main"))
			f.wait("main", "stop")
			if _, err := os.Stat(string(work)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("turn directory survived cancellation", err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("catalog probe did not start")
}
