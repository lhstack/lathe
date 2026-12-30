//go:build !web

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
	"lathe/internal/shell"
)

func TestCLIDailyCheckAndManualInstall(t *testing.T) {
	date := time.Date(2026, 2, 3, 6, 0, 0, 0, time.FixedZone("test", 8*60*60))
	if due(date.Add(-time.Second), "") || !due(date, "") || !due(date.Add(11*time.Hour), "2026-02-02") || due(date.Add(12*time.Hour), "2026-02-03") || !due(date.AddDate(0, 0, 1), "2026-02-03") {
		t.Fatal("06:00 schedule or resume deduplication")
	}
	versions := map[string]string{config.ProtocolCodexCLI: "0.9.0"}
	checks, installs := 0, 0
	m := Manager{ctx: t.Context(), file: filepath.Join(t.TempDir(), "state.json"), latest: func(_ context.Context, p string) (string, error) { checks++; return "0.10.0", nil }, detect: func(_ context.Context, p string) (string, error) { return versions[p], nil }}
	m.install = func(_ context.Context, manager, shellID string, args []string) error {
		if shellID != "fixture" {
			t.Fatal("lost confirmed shell")
		}
		installs++
		if manager == "npm" && slices.Equal(args, []string{"install", "-g", "@openai/codex@latest"}) {
			versions[config.ProtocolCodexCLI] = "0.10.0"
			return nil
		}
		if manager == "pnpm" && slices.Equal(args, []string{"add", "-g", "@anthropic-ai/claude-code@latest"}) {
			versions[config.ProtocolClaudeCLI] = "0.10.0"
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
	m.refreshClients()
	list, err := m.Status(false)
	if err != nil || !list[0].Update || list[1].Installed != "" || checks != 2 || installs != 0 {
		t.Fatal(list, err)
	}
	for _, bad := range [][3]string{{"other", "npm", "install"}, {config.ProtocolCodexCLI, "sh", "update"}, {config.ProtocolCodexCLI, "npm", "uninstall"}, {config.ProtocolClaudeCLI, "pnpm", "update"}, {config.ProtocolCodexCLI, "npm", "install"}} {
		if _, err := m.Install(bad[0], bad[1], bad[2], "fixture"); err == nil {
			t.Error("accepted", bad)
		}
	}
	if installs != 0 {
		t.Fatal("unexpected install")
	}
	if list, err = m.Install(config.ProtocolCodexCLI, "npm", "update", "fixture"); err != nil || list[0].Update || list[0].Installed != "0.10.0" {
		t.Fatal(list, err)
	}
	if list, err = m.Install(config.ProtocolClaudeCLI, "pnpm", "install", "fixture"); err != nil || list[1].Installed != "0.10.0" || installs != 2 {
		t.Fatal(list, err)
	}
	if args, err := installArgs(config.ProtocolClaudeCLI, "bun", "install"); err != nil || !slices.Equal(args, []string{"add", "-g", "@anthropic-ai/claude-code@latest"}) {
		t.Fatal(args, err)
	}
	if !hasUpdate("1.0.0-beta.1", "1.0.0") || hasUpdate("1.10.0", "1.9.0") || hasUpdate("1.10.0+build", "1.10.0") || hasUpdate("fault", "2.0.0") {
		t.Fatal("unexpected version comparison")
	}
}

func TestCLIManagerShutdownCancelsWork(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	m := &Manager{ctx: ctx, cancel: cancel, done: make(chan struct{}), file: filepath.Join(t.TempDir(), "state"), latest: func(ctx context.Context, _ string) (string, error) {
		close(started)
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
	for _, p := range clientProtocols {
		version, err := detectVersion(t.Context(), p)
		if err != nil {
			t.Error(p, err)
		} else {
			t.Log(p, version)
		}
	}
}

func TestCLIStartupCacheAndIndependentChecks(t *testing.T) {
	versions := map[string]string{"node": "v22.11.0", "npm": "10.9.0"}
	m := fixtureManager(t, shell.IDSh, versions, nil)
	m.ctx, m.cancel = context.WithCancel(t.Context())
	m.ready, m.done = make(chan struct{}), make(chan struct{})
	m.cache.Date = time.Now().Format(time.DateOnly)
	m.file = filepath.Join(t.TempDir(), "state.json")
	var probes, clients, registry atomic.Int32
	resolve := m.packageShell
	m.packageShell = func() (packageShell, error) {
		probes.Add(1)
		return resolve()
	}
	m.detect = func(context.Context, string) (string, error) {
		clients.Add(1)
		return "1.0.0", nil
	}
	started, release := make(chan struct{}), make(chan struct{})
	m.latest = func(ctx context.Context, protocol string) (string, error) {
		if registry.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return "2.0.0", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	go m.start()
	t.Cleanup(m.Close)
	for range 4 {
		chain, err := m.Toolchain()
		if err != nil || chain.lookup("node").Version != "22.11.0" {
			t.Fatal(chain, err)
		}
		chain.lookup("node").Version = "changed by caller"
		list, err := m.Status(false)
		if err != nil || len(list) != 2 || list[0].Installed != "1.0.0" {
			t.Fatal(list, err)
		}
		list[0].Installed = "changed by caller"
	}
	if probes.Load() != 1 || clients.Load() != 2 || registry.Load() != 0 {
		t.Fatal("repeated detection or early registry check")
	}
	finished := make(chan error, 1)
	go func() { _, err := m.Status(true); finished <- err }()
	<-started
	read := make(chan bool, 1)
	go func() {
		list, err := m.Status(false)
		chain, toolErr := m.Toolchain()
		read <- err == nil && toolErr == nil && len(list) == 2 && !list[0].Update && chain.ShellID == shell.IDSh
	}()
	select {
	case ok := <-read:
		if !ok {
			t.Fatal("inconsistent local cache")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cached settings blocked by registry request")
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	list, err := m.Status(false)
	if err != nil || !list[0].Update || probes.Load() != 1 || clients.Load() != 2 || registry.Load() != 2 {
		t.Fatal("registry check launched local probes", list, err)
	}
	versions["bun"] = "1.4.0"
	resolve = fixtureManager(t, shell.IDBash, versions, nil).packageShell
	if err := m.RefreshLocal(); err != nil {
		t.Fatal(err)
	}
	chain, err := m.Toolchain()
	if err != nil || chain.lookup("bun").Version != "1.4.0" || chain.ShellID != shell.IDBash || probes.Load() != 2 || clients.Load() != 4 || registry.Load() != 2 {
		t.Fatal("local refresh did not replace cached shell", chain, err)
	}
}

func TestCLIStartupCancelReleasesReaders(t *testing.T) {
	m := fixtureManager(t, shell.IDSh, map[string]string{}, nil)
	m.ctx, m.cancel = context.WithCancel(t.Context())
	m.ready, m.done = make(chan struct{}), make(chan struct{})
	started := make(chan struct{})
	m.detect = func(ctx context.Context, _ string) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	go m.start()
	<-started
	returned := make(chan error, 1)
	go func() { _, err := m.Toolchain(); returned <- err }()
	m.Close()
	if !errors.Is(<-returned, context.Canceled) {
		t.Fatal("startup reader did not observe cancellation")
	}
}

func TestCLIStartupRejectsPrematureInstalls(t *testing.T) {
	m := fixtureManager(t, shell.IDSh, map[string]string{"node": "22.11.0", "npm": "10.9.0"}, nil)
	m.ready = make(chan struct{}) // Startup goroutine has not yet acquired the operation lock.
	if _, err := m.InstallTool("bun", "npm", shell.IDSh); err == nil {
		t.Fatal("accepted tool install without a snapshot")
	}
	if _, err := m.Install(config.ProtocolCodexCLI, "npm", "install", shell.IDSh); err == nil {
		t.Fatal("accepted client install without a snapshot")
	}
}
