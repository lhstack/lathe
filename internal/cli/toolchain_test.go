//go:build !web

package cli

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/shell"
)

// The fake receives the final shell invocation, never runs an installer.
func fixtureManager(t *testing.T, id string, versions map[string]string, install func(string) error) *Manager {
	t.Helper()
	s := packageShell{program: "fixture-shell", option: shell.Option{ID: id, Dialect: shell.DialectOf(id), Label: "Fixture"}}
	s.run = func(ctx context.Context, inv shell.Invocation, installing bool) (string, error) {
		if _, ok := ctx.Deadline(); !ok || inv.Program != s.program || inv.Dialect != s.option.Dialect {
			t.Error("missing timeout or wrong shell")
		}
		script := inv.Args[len(inv.Args)-1]
		if s.option.Dialect == shell.DialectPowerShell && (!strings.Contains(script, "-CommandType Application") || strings.Contains(script, "ExecutionPolicy")) {
			t.Error("expected an executable application, not a policy change")
		}
		if installing {
			if install == nil {
				t.Fatal("unexpected installation")
			}
			return "", install(script)
		}
		for _, name := range []string{"node", "npm", "pnpm", "bun", "winget", "brew"} {
			want, err := s.invocation(name + " --version")
			if err == nil && script == want.Args[len(want.Args)-1] {
				if raw, ok := versions[name]; ok {
					return raw, nil
				}
				return "", errors.New("private-shell-error")
			}
		}
		t.Error("unexpected probe")
		return "", errors.New("unexpected probe")
	}
	m := &Manager{ctx: t.Context(), packageShell: func() (packageShell, error) { return s, nil }}
	m.detect = func(context.Context, string) (string, error) { return "", nil }
	m.install = m.installPackage
	return m
}

func probeTools(m *Manager) (Toolchain, error) {
	if err := m.RefreshLocal(); err != nil {
		return Toolchain{}, err
	}
	return m.Toolchain()
}

func TestToolchainProbesShellAndNodeDependency(t *testing.T) {
	for _, id := range []string{shell.IDPowerShell7, shell.IDWindowsPowerShell, shell.IDCmd, shell.IDGitBash, shell.IDBash, shell.IDZsh, shell.IDSh} {
		t.Run(id, func(t *testing.T) {
			versions := map[string]string{"npm": "10.1.0", "pnpm": "banner\n12.1.0\r\n", "bun": "private output"}
			versions["winget"], versions["brew"] = "v1.10.1", "Homebrew 4.6.1\nHomebrew/homebrew-core"
			m := fixtureManager(t, id, versions, nil)
			c, err := probeTools(m)
			if err != nil || c.ShellID != id || len(c.Tools) != 4 || c.lookup("pnpm").Version != "12.1.0" || c.lookup("npm").Version != "" || c.lookup("npm").Method != "" || c.lookup("node").Method == "" || c.lookup("bun").Method == "" {
				t.Fatal(c, err)
			}
			for _, v := range c.Tools {
				if strings.Contains(v.Problem+v.Version, "private") {
					t.Fatal("unexpected diagnostics")
				}
			}
			delete(versions, "pnpm")
			c, err = probeTools(m)
			if err != nil || !strings.Contains(c.lookup("pnpm").Problem, "Node.js") || c.lookup("pnpm").Method != "" {
				t.Fatal(c, err)
			}
			versions["node"] = "v22.1.2"
			c, err = probeTools(m)
			if err != nil || c.lookup("node").Version != "22.1.2" || c.lookup("pnpm").Method != "npm" {
				t.Fatal(c, err)
			}
			delete(versions, "npm")
			c, err = probeTools(m)
			if err != nil || !strings.Contains(c.lookup("npm").Plan, "修复") || c.lookup("pnpm").Method == "npm" {
				t.Fatal(c, err)
			}
		})
	}
}

func TestToolchainRecheckAndNoInstallerFallback(t *testing.T) {
	versions := map[string]string{"winget": "v1.10.1", "brew": "Homebrew 4.6.1"}
	var calls []string
	const id = shell.IDSh
	m := fixtureManager(t, id, versions, func(script string) error {
		calls = append(calls, script)
		switch len(calls) {
		case 1:
			return errors.New("private installation failure")
		case 3:
			versions["bun"] = "1.3.1"
		}
		return nil
	})
	c, err := probeTools(m)
	if err != nil {
		t.Fatal(err)
	}
	method := c.lookup("bun").Method
	for _, bad := range [][3]string{{"bun", "npm", id}, {"pnpm", method, id}, {"bun", method, shell.IDBash}, {"invalid", method, id}, {"bun", "", id}} {
		if _, err := m.InstallTool(bad[0], bad[1], bad[2]); err == nil {
			t.Fatal("invalid plan accepted")
		}
	}
	if len(calls) != 0 {
		t.Fatal("installed while detecting or validating")
	}
	if _, err = m.InstallTool("bun", method, id); err == nil || strings.Contains(err.Error(), "private") || len(calls) != 1 {
		t.Fatal("fallback or unredacted error")
	}
	if _, err = m.InstallTool("bun", method, id); err == nil || !strings.Contains(err.Error(), "PATH") || len(calls) != 2 {
		t.Fatal("unverified success")
	}
	c, err = m.InstallTool("bun", method, id)
	if err != nil || c.lookup("bun").Version != "1.3.1" || len(calls) != 3 || calls[2] != toolInstallPlan("bun", false, runtime.GOOS).command {
		t.Fatal(c, err)
	}
	if _, err = m.InstallTool("bun", method, id); err == nil || len(calls) != 3 {
		t.Fatal("installed twice")
	}
}

func TestToolchainInstallsOnlyConfirmedManager(t *testing.T) {
	versions := map[string]string{"node": "v22.11.0", "npm": "10.1.0", "bun": "1.0.0"}
	var calls []string
	m := fixtureManager(t, shell.IDPowerShell7, versions, func(script string) error {
		calls = append(calls, script)
		if strings.Contains(script, "-Name 'npm' -CommandType Application") && strings.Contains(script, ") install -g pnpm@latest") {
			versions["pnpm"] = "12.1.2"
			return nil
		}
		return errors.New("private")
	})
	c, err := m.InstallTool("pnpm", "npm", shell.IDPowerShell7)
	if err != nil || c.lookup("pnpm").Version != "12.1.2" || len(calls) != 1 {
		t.Fatal(c, err)
	}
	m.detect = func(context.Context, string) (string, error) { return "", nil }
	if _, err = m.Install(config.ProtocolCodexCLI, "pnpm", "install", shell.IDCmd); err == nil || len(calls) != 1 {
		t.Fatal("shell changed after confirmation")
	}
	if _, err = m.Install(config.ProtocolCodexCLI, "pnpm", "install", shell.IDPowerShell7); err == nil || strings.Contains(err.Error(), "private") || len(calls) != 2 || !strings.Contains(calls[1], "-Name 'pnpm' -CommandType Application") || !strings.Contains(calls[1], ") add -g '@openai/codex@latest'") {
		t.Fatal("wrong confirmed command or implicit fallback")
	}
	delete(versions, "pnpm")
	if _, err = m.Install(config.ProtocolCodexCLI, "pnpm", "install", shell.IDPowerShell7); err == nil || len(calls) != 2 {
		t.Fatal("stale choice accepted")
	}
}

func TestToolchainLocalProbes(t *testing.T) {
	if os.Getenv("LATHE_TEST_CLI") != "1" {
		t.Skip("requires installed shell and Node.js; version probes only")
	}
	s, err := resolvePackageShell("")
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.detect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range c.Tools {
		t.Log(c.Shell, tool.Name, tool.Version, tool.Problem)
	}
	if c.lookup("node").Version == "" {
		t.Fatal("node probe failed")
	}
}

func TestBunInstallerPreflightAndConfirmation(t *testing.T) {
	versions := map[string]string{"node": "v22.11.0"}
	var calls []string
	m := fixtureManager(t, shell.IDSh, versions, func(script string) error {
		calls = append(calls, script)
		versions["bun"] = "1.2.1"
		return nil
	})
	c, err := probeTools(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bun", "pnpm", "npm"} {
		tool := c.lookup(name)
		if tool.Method != "" || tool.Plan != "" || !strings.Contains(tool.Problem, "不可用") {
			t.Fatal(tool)
		}
	}
	delete(versions, "node")
	c, err = probeTools(m)
	if err != nil || c.lookup("node").Method != "" || !strings.Contains(c.lookup("node").Problem, "不可用") {
		t.Fatal(c, err)
	}
	versions["winget"], versions["brew"] = "v1.11.2", "Homebrew 4.6.1"
	c, err = probeTools(m)
	if err != nil || c.lookup("bun").Method == "" {
		t.Fatal(c, err)
	}
	standalone := c.lookup("bun").Method
	versions["node"], versions["npm"] = "v22.11.0", "10.9.0"
	if _, err := m.InstallTool("bun", standalone, shell.IDSh); err == nil || len(calls) != 0 {
		t.Fatal("changed installer was used")
	}
	delete(versions, "winget")
	delete(versions, "brew")
	c, err = probeTools(m)
	if err != nil || c.lookup("bun").Method != "npm" || !strings.Contains(c.lookup("bun").Plan, "npm install -g bun") {
		t.Fatal(c, err)
	}
	c, err = m.InstallTool("bun", "npm", shell.IDSh)
	if err != nil || c.lookup("bun").Version != "1.2.1" || len(calls) != 1 || calls[0] != "npm install -g bun" {
		t.Fatal(c, calls, err)
	}
}

func TestInstallDiagnosticsDoNotEchoOutput(t *testing.T) {
	for code, hint := range map[string]string{"EACCES": "权限", "EEXIST": "已存在", "ETIMEDOUT": "网络", "ENOSPC": "空间", "E404": "目标包", "OTHER": "安装工具"} {
		s := packageShell{program: "fixture", option: shell.Option{ID: shell.IDSh}, run: func(context.Context, shell.Invocation, bool) (string, error) {
			return "private-token https://private.example/ " + code, commandExit(17)
		}}
		err := s.install(t.Context(), "npm install -g bun", "安装 Bun")
		if err == nil || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), hint) || !strings.Contains(err.Error(), "退出码 17") || !strings.Contains(err.Error(), "未尝试其他方式") {
			t.Fatal(err)
		}
	}
}
