package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"lathe/internal/config"
)

func TestCLIDailyCheckAndManualInstall(t *testing.T) {
	date := time.Date(2026, 2, 3, 6, 0, 0, 0, time.FixedZone("test", 8*60*60))
	if due(date.Add(-time.Second), "") || !due(date, "") || !due(date.Add(11*time.Hour), "2026-02-02") || due(date.Add(12*time.Hour), "2026-02-03") || !due(date.AddDate(0, 0, 1), "2026-02-03") {
		t.Fatal("06:00 schedule or resume deduplication")
	}
	versions := map[string]string{config.ProtocolCodexCLI: "0.9.0", "npm": "10.0.0", "pnpm": "9.0.0"}
	var checks atomic.Int32
	installs := 0
	m := fixtureManager(t, versions)
	m.latest = func(_ context.Context, p string) (string, error) { checks.Add(1); return "0.10.0", nil }
	m.install = func(_ context.Context, _ commandEnv, manager string, args []string) error {
		installs++
		if manager == "npm" && slices.Equal(args, []string{"install", "-g", "@openai/codex@latest"}) {
			versions[config.ProtocolCodexCLI] = "0.10.0"
			return nil
		}
		if manager == "pnpm" && slices.Equal(args, []string{"add", "-g", "@openai/codex@latest"}) {
			versions[config.ProtocolCodexCLI] = "0.10.0"
			return nil
		}
		return errors.New("unexpected installer")
	}
	if err := m.check(date); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(m.file)
	var cache versionCache
	if err != nil || json.Unmarshal(state, &cache) != nil || due(date, cache.Date) {
		t.Fatal("missing restart cache")
	}
	list, err := m.Status(false)
	if err != nil || len(list.Clients) != 1 || list.Clients[0].Protocol != config.ProtocolCodexCLI || !list.Clients[0].Update || checks.Load() != 4 || installs != 0 {
		t.Fatal(list, err)
	}
	for _, bad := range [][3]string{{"other", "npm", "install"}, {config.ProtocolCodexCLI, "sh", "update"}, {config.ProtocolCodexCLI, "npm", "uninstall"}, {"claude-cli", "pnpm", "update"}, {"claude-cli", "pnpm", "install"}, {config.ProtocolCodexCLI, "npm", "install"}} {
		if _, err := m.Install(bad[0], bad[1], bad[2]); err == nil {
			t.Error("accepted", bad)
		}
	}
	if installs != 0 {
		t.Fatal("unexpected install")
	}
	if list, err = m.Install(config.ProtocolCodexCLI, "npm", "update"); err != nil || list.Clients[0].Update || list.Clients[0].Installed != "0.10.0" {
		t.Fatal(list, err)
	}
	delete(versions, config.ProtocolCodexCLI)
	if list, err = m.Install(config.ProtocolCodexCLI, "pnpm", "install"); err != nil || list.Clients[0].Installed != "0.10.0" || installs != 2 {
		t.Fatal(list, err)
	}
	if args, err := installArgs(config.ProtocolCodexCLI, "bun", "install"); err != nil || !slices.Equal(args, []string{"add", "-g", "@openai/codex@latest"}) {
		t.Fatal(args, err)
	}
	if !hasUpdate("1.0.0-beta.1", "1.0.0") || hasUpdate("1.10.0", "1.9.0") || hasUpdate("1.10.0+build", "1.10.0") || hasUpdate("fault", "2.0.0") {
		t.Fatal("unexpected version comparison")
	}
}

func fixtureManager(t *testing.T, versions map[string]string) *Manager {
	t.Helper()
	bin := t.TempDir()
	return &Manager{ctx: t.Context(), file: filepath.Join(t.TempDir(), "state.json"),
		pnpmProbe:   func(context.Context, commandEnv) (string, error) { return bin, nil },
		environment: func(context.Context) (commandEnv, error) { return commandEnv{shell: "fixture"}, nil },
		detect: func(_ context.Context, _ commandEnv, key string) (string, error) {
			if v, ok := versions[key]; ok {
				return v, nil
			}
			return "", errMissing
		},
	}
}

func TestCLIManagerShutdownCancelsWork(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{}, 5)
	m := &Manager{ctx: ctx, cancel: cancel, done: make(chan struct{}), file: filepath.Join(t.TempDir(), "state"), latest: func(ctx context.Context, _ string) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return "", ctx.Err()
	}}
	m.cache.Date = time.Now().Format(time.DateOnly)
	go m.schedule()
	exited := make(chan error, 1)
	go func() { _, err := m.Status(true); exited <- err }()
	<-started
	m.Close()
	if !errors.Is(<-exited, context.Canceled) {
		t.Fatal("did not cancel version check")
	}
	if _, err := os.Stat(m.file); !os.IsNotExist(err) {
		t.Fatal("cancellation recorded as success")
	}
}

func TestCLILocalVersion(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires installed clients")
	}
	env, err := resolveEnvironment(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range clientProtocols {
		version, err := detectVersion(t.Context(), env, p)
		if err != nil {
			t.Error(p, err)
		} else {
			t.Log(p, version)
		}
	}
}
