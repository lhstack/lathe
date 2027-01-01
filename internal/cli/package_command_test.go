package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"lathe/internal/shell"
)

func TestPackageInstallRecheckThroughShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	for _, id := range []string{shell.IDSh, shell.IDBash, shell.IDZsh} {
		t.Run(id, func(t *testing.T) {
			if _, err := shell.Resolve(id); err != nil {
				t.Skip("shell unavailable")
			}
			home := t.TempDir()
			bin := filepath.Join(home, "tools ' $(exit 9) & more")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			t.Setenv("PATH", bin)
			t.Setenv("NODE_OPTIONS", "fixture-secret")
			for _, profile := range []string{".bash_profile", ".zprofile"} {
				fixtureFile(t, filepath.Join(home, profile), `export PATH="$HOME/tools ' \$(exit 9) & more" PRIVATE_FIXTURE=secret
printf 'profile noise\n'
`)
			}
			fixtureFile(t, filepath.Join(bin, "npm"), `# npm shim without shebang
[ -z "$NODE_OPTIONS$PRIVATE_FIXTURE" ] || exit 9
case "$*" in
  --version) echo 12.2.3 ;;
  'install -g pnpm@latest')
    [ "$CI" = 1 ] || exit 7
    /bin/cp "$HOME/next" "$PATH/pnpm" && /bin/chmod 700 "$PATH/pnpm" ;;
  *) exit 8 ;;
esac
`)
			m := &Manager{ctx: t.Context(), detect: detectVersion, install: installPackage, pnpmProbe: probePNPM,
				environment: func(ctx context.Context) (commandEnv, error) { return resolveEnvironment(ctx, id) }}
			before, err := m.Status(false)
			if err != nil || !before.Managers[1].Missing {
				t.Fatal("pnpm must start missing", before, err)
			}
			fixtureFile(t, filepath.Join(home, "next"), `# pnpm wrapper without shebang
[ -z "$NODE_OPTIONS$PRIVATE_FIXTURE" ] && [ "$COREPACK_ENABLE_NETWORK" = 0 ] || exit 9
case "$*" in
  --version) echo 12.31.0 ;;
  'bin -g') echo ERR_PNPM_GLOBAL_BIN_DIR_NOT_IN_PATH >&2; exit 1 ;;
  *) exit 8 ;;
esac
`)
			after, err := m.InstallManager("pnpm", "npm", "install")
			if err != nil || m.InstallStatus().Phase != "succeeded" {
				t.Fatal("pnpm install", err)
			}
			pm := after.Managers[1]
			if pm.Installed != "12.31.0" || pm.Missing || pm.Problem != "" || pm.PNPMDir != "error" || !strings.Contains(pm.Hint, "未加入 PATH") {
				t.Fatal("global bin failure must not hide an installed version", pm)
			}
			m.cache.Latest = map[string]string{"pnpm": "12.32.0"}
			fixtureFile(t, filepath.Join(home, "next"), `case "$*" in
  --version) echo 12.32.0 ;;
  'bin -g') echo "$PATH" ;;
  *) exit 8 ;;
esac
`)
			updated, err := m.InstallManager("pnpm", "npm", "update")
			if err != nil || updated.Managers[1].Installed != "12.32.0" || updated.Managers[1].Update || updated.Managers[1].PNPMDir != "configured" {
				t.Fatal("expected a refreshed version and global directory", updated, err)
			}
			m.cache.Latest["pnpm"] = "12.33.0"
			fixtureFile(t, filepath.Join(home, "next"), "echo fixture-secret >&2; exit 17\n")
			_, err = m.InstallManager("pnpm", "npm", "update")
			if err == nil || !strings.Contains(err.Error(), "复检失败") || !strings.Contains(err.Error(), "退出码 17") || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatal("failed update check lost or exposed diagnostics", err)
			}
			failed, err := m.Status(false)
			if err != nil || failed.Managers[1].Missing || !strings.Contains(failed.Managers[1].Problem, "pnpm --version") {
				t.Fatal("a broken command is not missing", failed, err)
			}
		})
	}
}

func TestPackageCommandWindowsDialects(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "tools & more")
	for _, id := range []string{shell.IDCmd, shell.IDWindowsPowerShell, shell.IDPowerShell7, shell.IDGitBash} {
		for _, name := range managerNames {
			env := commandEnv{shellProgram: filepath.Join(bin, "shell.exe"), shellID: id, path: bin}
			x := executable{path: filepath.Join(bin, name+".cmd"), env: env}
			verb := "add"
			if name == "npm" {
				verb = "install"
			}
			args := []string{verb, "-g", "@openai/codex@latest"}
			cmd, err := x.packageCommand(bin, nil, args...)
			if err != nil || cmd.Path != env.shellProgram {
				t.Fatal(id, name, err)
			}
			got := strings.Join(cmd.Args[1:], " ")
			want := name + ".cmd " + verb + " -g @openai/codex@latest"
			if shell.DialectOf(id) == shell.DialectPowerShell {
				want = "& " + name + ".cmd '" + verb + "' '-g' '@openai/codex@latest'"
			}
			if !strings.Contains(got, want) || (id != shell.IDGitBash && strings.Contains(got, bin)) {
				t.Fatal(id, got)
			}
			if _, err := x.packageCommand(bin, nil, "add", "foo&bar"); err == nil {
				t.Fatal("accepted shell metacharacters", id)
			}
		}
	}
}
