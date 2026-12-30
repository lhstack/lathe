package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"lathe/internal/config"
	"lathe/internal/shell"
)

func TestCLIEnvironmentAllowlist(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a bin")
	path := strings.Join([]string{"", ".", "relative", dir, dir, ""}, string(os.PathListSeparator))
	raw := "banner\r\nLATHE_ENV_BEGIN\r\nPath=" + path + "\r\nPATHEXT=.EXE;.CMD\r\nPNPM_HOME=" + dir + "\r\nBUN_INSTALL=relative\r\nPRIVATE_KEY=not-forwarded\r\nLATHE_ENV_END\r\ntrailer"
	env, err := parseEnvironment("fixture", raw)
	if err != nil || env.path != dir || !slices.Equal(env.tools, []string{"PNPM_HOME=" + dir}) {
		t.Fatalf("unexpected environment: %v, %v", env, err)
	}
	for _, bad := range []string{"secret", "LATHE_ENV_BEGIN\nPATH=.\nLATHE_ENV_END", "LATHE_ENV_BEGIN\nPATH=" + dir, "LATHE_ENV_BEGIN\nPATH=" + dir + "\nPATH=secret\nLATHE_ENV_END"} {
		if _, err := parseEnvironment("fixture", bad); err == nil || errors.Is(err, errMissing) || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe or missing probe error", err)
		}
	}
	for _, tc := range []struct{ id, fragment string }{
		{shell.IDCmd, "set PATH&"}, {shell.IDWindowsPowerShell, "$env:PATH"}, {shell.IDPowerShell7, "$env:PATH"}, {shell.IDGitBash, `cygpath -wp "$PATH"`}, {shell.IDSh, `${PATH-}`},
	} {
		script := environmentProbe(shell.Option{ID: tc.id, Dialect: shell.DialectOf(tc.id)})
		if !strings.Contains(script, tc.fragment) || strings.Contains(script, "API_KEY") || strings.Contains(script, "%PATH%") {
			t.Fatalf("unexpected %s probe", tc.id)
		}
	}
}

func fixtureFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestCLILoginShellAndNodeShebang(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX profiles")
	}
	for _, tc := range []struct{ id, profile string }{{shell.IDBash, ".bash_profile"}, {shell.IDZsh, ".zprofile"}} {
		t.Run(tc.id, func(t *testing.T) {
			if _, err := shell.Resolve(tc.id); err != nil {
				t.Skip("shell unavailable")
			}
			home, empty := t.TempDir(), t.TempDir()
			bin := filepath.Join(home, "bin with spaces")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			t.Setenv("PATH", empty)
			t.Setenv("LATHE_WEB_TOKEN", "fixture-private")
			t.Setenv("NODE_OPTIONS", "unexpected-option")
			fixtureFile(t, filepath.Join(home, tc.profile), `printf 'profile output\n'
export PATH=".:$HOME/bin with spaces:$HOME/bin with spaces:"
export PNPM_HOME="$HOME/pnpm" NPM_CONFIG_PREFIX="$HOME/npm" CODEX_HOME="$HOME/config"
export ANTHROPIC_API_KEY='fixture-secret'
export LATHE_PROFILE_FIXTURE_API_KEY='test-only-value'
`)
			fixtureFile(t, filepath.Join(bin, "node"), `#!/bin/sh
[ "$2" = --version ] && [ -z "$LATHE_WEB_TOKEN$ANTHROPIC_API_KEY$NODE_OPTIONS" ] || exit 2
[ "$PNPM_HOME" = "${PATH%/*}/pnpm" ] && [ "$NPM_CONFIG_PREFIX" = "${PATH%/*}/npm" ] || exit 3
case "$1" in
  "$PATH/npm") [ "$COREPACK_ENABLE_NETWORK" = 0 ] && printf '10.2.1\n' ;;
  "$PATH/codex") [ "$CODEX_HOME" != "${PATH%/*}/config" ] && printf 'codex-cli 1.2.3\n' ;;
  *) exit 4 ;;
esac
`)
			for _, name := range []string{"npm", "codex"} {
				fixtureFile(t, filepath.Join(bin, name), "#!/usr/bin/env node\n")
			}
			plain, err := resolveEnvironment(t.Context(), shell.IDSh)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := plain.locate("npm"); !errors.Is(err, errMissing) {
				t.Fatal("unexpected npm without login", err)
			}
			env, err := resolveEnvironment(t.Context(), tc.id)
			if err != nil || env.path != bin || os.Getenv("PATH") != empty {
				t.Fatal("profile or PATH isolation failed", err)
			}
			if dir, err := env.configDir(config.ProtocolCodexCLI); err != nil || dir != filepath.Join(home, "config") {
				t.Fatal("login config unavailable", err)
			}
			if v, err := detectVersion(t.Context(), env, "npm"); err != nil || v != "10.2.1" {
				t.Fatal("npm shebang", v, err)
			}
			options := Options{CommandShell: tc.id, Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, BaseURL: "http://127.0.0.1:1/v1", APIKey: "synthetic"}
			if err := Check(t.Context(), options); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(home, "config"), 0700); err != nil {
				t.Fatal(err)
			}
			fixtureFile(t, filepath.Join(home, "config", "config.toml"), `base_url="http://127.0.0.1:1/v1"
env_key="LATHE_PROFILE_FIXTURE_API_KEY"`)
			local, _, err := prepare(t.Context(), Options{CommandShell: tc.id, Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthLocal})
			if err != nil || local.APIKey != "test-only-value" {
				t.Fatal("configured profile variable was not resolved", err)
			}
			if _, err := env.localKey(t.Context(), "unapproved name"); !errors.Is(err, errSource) {
				t.Fatal("accepted bad env_key")
			}
			fixtureFile(t, filepath.Join(home, tc.profile), "printf 'fixture-secret'\nexit 1\n")
			if _, err := resolveEnvironment(t.Context(), tc.id); err == nil || errors.Is(err, errMissing) || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatal("unsafe probe error", err)
			}
		})
	}
}

func TestCodexIsolatedVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	const warning = `WARNING: proceeding, even though we could not create PATH aliases: Cannot create Codex helper binaries because CODEX_HOME resolves to "/tmp/fixture-secret" under the system temporary directory "/tmp". Set CODEX_HOME to an existing writable directory outside the system temporary directory.`
	const version = "codex-cli 0.180.0"
	bin := t.TempDir()
	x := executable{path: filepath.Join(bin, "codex"), env: commandEnv{path: bin}}
	for _, tc := range []struct{ name, stderr, stdout, exit, want string }{
		{"clean", "", version, "0", "0.180.0"},
		{"isolated", warning + "\r\n", version, "0", "0.180.0"},
		{"unknown", "WARNING: fixture-secret\n", version, "0", ""},
		{"extra", warning + "\nfixture-secret\n", version, "0", ""},
		{"wrong client", warning + "\n", "other-cli 0.180.0", "0", ""},
		{"multiple versions", warning + "\n", version + "\n" + version, "0", ""},
		{"failed", warning + "\n", version, "1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixtureFile(t, x.path, "#!/bin/sh\nprintf '%s' '"+tc.stderr+"' >&2\nprintf '%s\\n' '"+tc.stdout+"'\nexit "+tc.exit+"\n")
			got, err := installedVersion(t.Context(), x, config.ProtocolCodexCLI)
			if got != tc.want || (err == nil) != (tc.want != "") || (err != nil && strings.Contains(err.Error(), "fixture-secret")) {
				t.Fatal("incorrect version or unredacted diagnostic")
			}
		})
	}
}

func TestCLIIsolatedInstallAndRecheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executables")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	t.Setenv("ZDOTDIR", dir)
	t.Setenv("NPM_CONFIG_PREFIX", dir)
	t.Setenv("LATHE_WEB_TOKEN", "fixture-secret")
	fixtureFile(t, filepath.Join(dir, "npm"), `#!/bin/sh
[ "$PATH" = "$HOME" ] && [ "$NPM_CONFIG_PREFIX" = "$HOME" ] && [ -z "$LATHE_WEB_TOKEN" ] || exit 1
case "$*" in
  --version) echo 10.0.1 ;;
  'install -g bun@latest') printf '#!/bin/sh\necho 1.2.3\n' > "$HOME/bun" && /bin/chmod 700 "$HOME/bun" ;;
  'install -g pnpm@latest') echo 'EACCES: fixture-secret' >&2; exit 1 ;;
  'install -g @openai/codex@latest') exit 0 ;;
  *) exit 1 ;;
esac
`)
	fixtureFile(t, filepath.Join(dir, "claude"), "#!/bin/sh\necho 'fixture-secret'\n")
	resolves := 0
	m := &Manager{ctx: t.Context(), detect: detectVersion, install: installPackage, environment: func(ctx context.Context) (commandEnv, error) { resolves++; return resolveEnvironment(ctx, shell.IDSh) }}
	view, err := m.Status(false)
	if err != nil || resolves != 1 || !view.Clients[0].Missing || view.Clients[1].Missing || view.Clients[1].Problem == "" || view.Managers[2].Command != "npm install -g bun@latest" {
		t.Fatal(view, err)
	}
	if data, err := json.Marshal(view); err != nil || strings.Contains(string(data), dir) || strings.Contains(string(data), "fixture-secret") {
		t.Fatal("private probe data returned")
	}
	view, err = m.InstallManager("bun", "npm", "install")
	if err != nil || resolves != 3 || view.Managers[2].Installed != "1.2.3" {
		t.Fatal("recheck", view, err)
	}
	if _, err = m.InstallManager("pnpm", "npm", "install"); err == nil || !strings.Contains(err.Error(), "权限不足") || strings.Contains(err.Error(), "fixture-secret") {
		t.Fatal(err)
	}
	if _, err = m.Install(config.ProtocolCodexCLI, "npm", "install"); err == nil || !strings.Contains(err.Error(), "复检") {
		t.Fatal(err)
	}
	if _, err = m.Install(config.ProtocolClaudeCLI, "npm", "install"); err == nil || !strings.Contains(err.Error(), "无法确认") {
		t.Fatal(err)
	}
}

func TestCLIProbeCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX profiles")
	}
	if _, err := shell.Resolve(shell.IDBash); err != nil {
		t.Skip("bash unavailable")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("ZDOTDIR", dir)
	fixtureFile(t, filepath.Join(dir, ".bash_profile"), "/bin/sleep 15\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := resolveEnvironment(ctx, shell.IDBash); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatal("probe failed to cancel", err)
	}
}

func TestCLIWindowsShimEntries(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "program files")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	env := commandEnv{path: bin}
	node := filepath.Join(bin, "node.exe")
	fixtureFile(t, node, "")
	for _, tc := range []struct{ name, entry string }{
		{"npm", "npm/bin/npm-cli.js"}, {"pnpm", "corepack/dist/pnpm.js"}, {"pnpm", "pnpm/bin/pnpm.cjs"},
		{"claude", "@anthropic-ai/claude-code/cli.js"}, {"claude", "@anthropic-ai/claude-code/bin/claude.exe"},
		{"codex", "@openai/codex/bin/codex.js"}, {"bun", "bun/bin/bun.exe"},
	} {
		file := filepath.Join(bin, "node_modules", filepath.FromSlash(tc.entry))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		fixtureFile(t, file, "")
		x, err := env.windowsEntry(tc.name, filepath.Join(bin, tc.name+".cmd"))
		if err != nil {
			t.Fatal(tc.name, err)
		}
		cmd := x.command(bin, nil, "--version")
		want := []string{node, file, "--version"}
		if filepath.Ext(file) == ".exe" {
			want = []string{file, "--version"}
		}
		if !slices.Equal(cmd.Args, want) {
			t.Fatal(tc.name, cmd.Args)
		}
	}
	if _, err := env.windowsEntry("unknown", filepath.Join(bin, "unknown.cmd")); err == nil {
		t.Fatal("unknown batch shim accepted")
	}
}

func TestCLIWindowsPrivatePNPMEntry(t *testing.T) {
	bin, managed := t.TempDir(), t.TempDir()
	env := commandEnv{path: bin, managedBin: managed}
	node, shim := filepath.Join(bin, "node.exe"), filepath.Join(managed, "codex.cmd")
	fixtureFile(t, node, "")
	fixtureFile(t, filepath.Join(managed, "node.exe"), "not the selected interpreter")
	fixtureFile(t, shim, "never execute the shim")
	if _, err := env.windowsEntry("codex", shim); err == nil {
		t.Fatal("unrecognized shim accepted")
	}
	for _, layout := range []string{"5", "6"} {
		entry := filepath.Join(managed, "global", layout, "node_modules", "@openai", "codex", "bin", "codex.js")
		if err := os.MkdirAll(filepath.Dir(entry), 0700); err != nil {
			t.Fatal(err)
		}
		fixtureFile(t, entry, "")
		x, err := env.windowsEntry("codex", shim)
		if layout == "6" {
			if err == nil {
				t.Fatal("ambiguous global layout accepted")
			}
			continue
		}
		if err != nil || x.path != node || x.script != entry || x.env.path != bin {
			t.Fatal("wrong pnpm entry or PATH", err)
		}
	}
}
