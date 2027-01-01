package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/shell"
)

func TestCLIInstallCancelAndRetry(t *testing.T) {
	versions := map[string]string{"npm": "10.0.0"}
	m := fixtureManager(t, versions)
	started, draining, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.install = func(ctx context.Context, _ commandEnv, _ string, _ []string) error {
		close(started)
		<-ctx.Done()
		close(draining)
		<-release
		return ctx.Err()
	}
	begin := func() (InstallState, error) { return m.StartInstall(config.ProtocolCodexCLI, "npm", "install", false) }
	job, err := begin()
	if err != nil || job.ID == "" || job.Phase != "running" {
		t.Fatal(job, err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("install not started")
	}
	if _, err := begin(); err == nil {
		t.Fatal("second install started")
	}
	if _, err := m.CancelInstall("stale"); err == nil {
		t.Fatal("accepted stale ID")
	}
	finished := make(chan InstallState, 1)
	go func() { result, _ := m.CancelInstall(job.ID); finished <- result }()
	select {
	case <-draining:
	case <-time.After(3 * time.Second):
		t.Fatal("cancel not delivered")
	}
	if m.InstallStatus().Phase != "cancelling" {
		t.Fatal("cancellation not visible")
	}
	select {
	case <-finished:
		t.Fatal("released before cleanup")
	default:
	}
	if _, err := begin(); err == nil {
		t.Fatal("started during cleanup")
	}
	close(release)
	if result := <-finished; result.Phase != "cancelled" || result.Problem != "" {
		t.Fatal(result)
	}
	m.install = func(context.Context, commandEnv, string, []string) error {
		versions[config.ProtocolCodexCLI] = "1.0.0"
		return nil
	}
	next, err := begin()
	if err != nil || next.ID == job.ID {
		t.Fatal(next, err)
	}
	if _, err := m.CancelInstall(job.ID); err == nil {
		t.Fatal("old ID affected retry")
	}
	<-m.job.done
	if got := m.InstallStatus(); got.Phase != "succeeded" {
		t.Fatal(got)
	}
}

func TestCLIPrivatePNPMInstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	base, tools := t.TempDir(), t.TempDir()
	t.Setenv("HOME", base)
	t.Setenv("PATH", tools)
	t.Setenv("PNPM_HOME", "")
	t.Setenv("ZDOTDIR", base)
	fixtureFile(t, filepath.Join(tools, "pnpm"), `# No shebang, including for bin -g and add -g.
case "$*" in
  --version) echo '10.26.2' ;;
  'bin -g') printf '%s\n' "$PNPM_HOME" ;;
  'add -g @openai/codex@latest')
    [ "$PNPM_HOME" = "$HOME/pnpm-cli" ] || exit 1
    case ":$PATH:" in *":$PNPM_HOME:"*) ;; *) exit 2 ;; esac
    printf '#!/bin/sh\necho codex-cli 0.180.0\n' > "$PNPM_HOME/codex" && /bin/chmod 700 "$PNPM_HOME/codex" ;;
  *) exit 3 ;;
esac
`)
	m := &Manager{ctx: t.Context(), dataDir: base, pnpmProbe: probePNPM, install: installPackage, detect: detectVersion,
		environment: func(ctx context.Context) (commandEnv, error) { return clientEnvironment(ctx, shell.IDSh, base) }}
	s, err := m.Status(false)
	if err != nil || s.Managers[1].PNPMDir != "missing" {
		t.Fatal(s, err)
	}
	if _, err = m.Install(config.ProtocolCodexCLI, "pnpm", "install"); !errors.Is(err, errPNPMDir) {
		t.Fatal("missing opt-in", err)
	}
	if _, err = os.Stat(filepath.Join(base, "pnpm-cli")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("directory created without consent")
	}
	if _, err = m.StartInstall(config.ProtocolCodexCLI, "npm", "install", true); err == nil {
		t.Fatal("private npm accepted")
	}
	if _, err = m.StartInstall(config.ProtocolCodexCLI, "pnpm", "install", true); err != nil {
		t.Fatal(err)
	}
	<-m.job.done
	if got := m.InstallStatus(); got.Phase != "succeeded" {
		t.Fatal(got)
	}
	o, exe, err := prepare(t.Context(), Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, BaseURL: "https://example.invalid/v1", APIKey: "fixture", CommandShell: shell.IDSh, DataDir: base})
	if err != nil || exe.path != filepath.Join(base, "pnpm-cli", "codex") || exe.env.path != tools || os.Getenv("PATH") != tools || os.Getenv("PNPM_HOME") != "" {
		t.Fatal("managed lookup or host isolation", err)
	}
	if v, err := installedVersion(t.Context(), exe, o.Protocol); v != "0.180.0" || err != nil {
		t.Fatal(v, err)
	}
	fixtureFile(t, filepath.Join(tools, "pnpm"), "#!/bin/sh\necho 'ERR_PNPM_NO_GLOBAL_BIN_DIR fixture-secret' >&2; exit 1\n")
	if bin, err := probePNPM(t.Context(), exe.env); bin != "" || err != nil {
		t.Fatal(bin, err)
	}
	for _, tc := range []struct{ output, want string }{
		{"The configured global bin directory fixture-secret is not in PATH", "未加入 PATH"},
		{"ERR_PNPM_GLOBAL_BIN_DIR_NOT_IN_PATH fixture-secret", "未加入 PATH"},
		{"EACCES fixture-secret", "权限不足"},
	} {
		fixtureFile(t, filepath.Join(tools, "pnpm"), "#!/bin/sh\necho '"+tc.output+"' >&2; exit 1\n")
		for _, err := range []error{
			func() error { _, err := probePNPM(t.Context(), exe.env); return err }(),
			installPackage(t.Context(), exe.env, "pnpm", []string{"fixture"}),
		} {
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatal("incorrect or unredacted pnpm diagnostic", err)
			}
		}
	}
	fixtureFile(t, filepath.Join(tools, "pnpm"), "#!/bin/sh\nif [ -n \"$PNPM_HOME\" ]; then echo \"${PATH%%:*}\"; fi\n")
	if _, err := m.pnpmInstallEnv(t.Context(), exe.env, true); err == nil || !strings.Contains(err.Error(), "未识别 Lathe 专用目录") {
		t.Fatal("accepted a different directory on PATH", err)
	}
	fixtureFile(t, filepath.Join(tools, "pnpm"), "#!/bin/sh\necho 'unexpected fixture-secret' >&2; exit 1\n")
	if _, err := probePNPM(t.Context(), exe.env); err == nil || !strings.Contains(err.Error(), "退出码 1") || strings.Contains(err.Error(), "fixture-secret") {
		t.Fatal("missing exit code or unredacted probe", err)
	}
}

func TestCLIInstallCancelsProcessTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	fixtureFile(t, filepath.Join(dir, "npm"), `#!/bin/sh
(/bin/sleep 1; echo leaked > "$HOME/late") &
echo started > "$HOME/started"
wait
`)
	m := fixtureManager(t, map[string]string{"npm": "10.0.0"})
	t.Setenv("PATH", dir)
	m.environment = func(ctx context.Context) (commandEnv, error) { return resolveEnvironment(ctx, shell.IDSh) }
	m.install = installPackage
	job, err := m.StartInstall("bun", "npm", "install", false)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("installer did not start", m.InstallStatus())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if result, err := m.CancelInstall(job.ID); err != nil || result.Phase != "cancelled" {
		t.Fatal(result, err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("child survived cancellation")
	}
}
