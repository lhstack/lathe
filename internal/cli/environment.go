package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"lathe/internal/shell"
)

// commandEnv is a per-operation snapshot, never a process-wide PATH change.
// A CLI and its interpreter (e.g. #!/usr/bin/env node) must see the same PATH.
type commandEnv struct {
	shell      string
	shellID    string
	path       string
	tools      []string
	managedBin string            // Only explicit Lathe-managed client lookups may use this directory.
	profiles   map[string]string // only for the explicitly selected local/official source
}

var toolDirs = []string{"PNPM_HOME", "BUN_INSTALL", "NPM_CONFIG_PREFIX", "VOLTA_HOME", "NVM_BIN", "FNM_MULTISHELL_PATH"}
var profileDirs = []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR"}

// Use the same shell, login flags and Windows dialect as the command tool.
// Only this fixed probe runs through a shell, never prompts, keys or RPC input.
func resolveEnvironment(parent context.Context, configured string) (commandEnv, error) {
	program, effective, err := shell.ResolveEffective(configured)
	if err != nil {
		return commandEnv{}, err
	}
	out, err := runProbe(parent, program.Program, effective, environmentProbe(effective))
	if err != nil {
		return commandEnv{}, err
	}
	env, err := parseEnvironment(effective.Label, out)
	env.shellID = effective.ID
	return env, err
}

func runProbe(parent context.Context, program string, effective shell.Option, script string) (string, error) {
	inv, err := shell.BuildInvocation(program, effective.ID, script)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "lathe-cli-env-*")
	if err != nil {
		return "", errors.New("无法创建 CLI 环境检测目录，请检查临时目录权限")
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command(inv.Program, inv.Args...)
	cmd.Dir = dir
	cmd.Env = baseEnv()
	keys := append([]string{"PATH", "SHELL", "LOGNAME", "ZDOTDIR", "XDG_CONFIG_HOME", "NVM_DIR"}, toolDirs...)
	for _, key := range append(keys, profileDirs...) {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	out, err := capture(ctx, cmd)
	if err != nil {
		return "", fmt.Errorf("%s 环境检测失败，请检查命令 Shell 的启动配置：%w", effective.Label, err)
	}
	return out, nil
}

// Read exactly the static config's env_key, only for an opted-in local
// provider. Do not include it in the version/installer snapshot or argv.
func (e commandEnv) localKey(ctx context.Context, key string) (string, error) {
	if !envKeyPattern.MatchString(key) {
		return "", errSource
	}
	if value, ok := os.LookupEnv(key); ok {
		return value, nil
	}
	if e.shellID != shell.IDBash && e.shellID != shell.IDZsh {
		return "", nil
	}
	program, err := shell.Resolve(e.shellID)
	if err != nil {
		return "", err
	}
	// The identifier is restricted to upper-case ASCII letters, digits and
	// underscores. Only expanded data inside double quotes reaches printf.
	script := `printf '\nLATHE_KEY_BEGIN\n%s\nLATHE_KEY_END\n' "${` + key + `-}"`
	out, err := runProbe(ctx, program, shell.Option{ID: e.shellID, Label: e.shell}, script)
	if err != nil {
		return "", err
	}
	_, raw, ok := strings.Cut("\n"+out, "\nLATHE_KEY_BEGIN\n")
	if !ok {
		return "", errSource
	}
	value, _, ok := strings.Cut(raw+"\n", "\nLATHE_KEY_END\n")
	if !ok || strings.ContainsAny(value, "\x00\r\n") {
		return "", errSource
	}
	return value, nil
}

// Delimit the result so arbitrary startup messages are neither interpreted as
// executable paths nor returned to the settings UI. cmd's SET reads variables
// without interpolating their values into the command line.
func environmentProbe(opt shell.Option) string {
	var b strings.Builder
	keys := append([]string{"PATH"}, toolDirs...)
	keys = append(keys, profileDirs...)
	switch opt.Dialect {
	case shell.DialectPowerShell:
		b.WriteString("'LATHE_ENV_BEGIN'; ")
		for _, key := range keys {
			fmt.Fprintf(&b, `"%s=$env:%s"; `, key, key)
		}
		b.WriteString("'LATHE_ENV_END'")
	case shell.DialectCmd:
		b.WriteString("echo LATHE_ENV_BEGIN&")
		for _, key := range keys[1:] {
			fmt.Fprintf(&b, "set %s 2>nul&", key)
		}
		b.WriteString("set PATH&echo LATHE_ENV_END&exit /b 0")
	default:
		b.WriteString(`printf '\nLATHE_ENV_BEGIN\n'; `)
		for _, key := range keys {
			if opt.ID == shell.IDGitBash {
				flag := "-w"
				if key == "PATH" {
					flag = "-wp"
				}
				fmt.Fprintf(&b, `if [ -n "${%s-}" ]; then v=$(/usr/bin/cygpath %s "$%s") || exit 1; printf '%s=%%s\n' "$v"; fi; `, key, flag, key, key)
			} else {
				fmt.Fprintf(&b, `printf '%s=%%s\n' "${%s-}"; `, key, key)
			}
		}
		b.WriteString(`printf 'LATHE_ENV_END\n'`)
	}
	return b.String()
}

func parseEnvironment(label, output string) (commandEnv, error) {
	invalid := fmt.Errorf("无法读取 %s 的命令环境，请检查 PATH 和 Shell 启动配置", label)
	_, raw, ok := strings.Cut("\n"+strings.ReplaceAll(output, "\r\n", "\n")+"\n", "\nLATHE_ENV_BEGIN\n")
	if !ok {
		return commandEnv{}, invalid
	}
	raw, _, ok = strings.Cut(raw, "\nLATHE_ENV_END\n")
	if !ok || strings.ContainsAny(raw, "\x00\r") {
		return commandEnv{}, invalid
	}
	values := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return commandEnv{}, invalid
		}
		key = strings.ToUpper(key)
		if _, seen := values[key]; seen {
			return commandEnv{}, invalid
		}
		values[key] = value
	}
	// Ignore empty/relative PATH entries so neither probing nor a subsequent
	// shebang can pick an executable out of the working directory.
	var paths []string
	seen := map[string]bool{}
	for _, p := range filepath.SplitList(values["PATH"]) {
		if !filepath.IsAbs(p) {
			continue
		}
		id := p
		if runtime.GOOS == "windows" {
			id = strings.ToLower(p)
		}
		if !seen[id] {
			paths = append(paths, p)
			seen[id] = true
		}
	}
	if len(paths) == 0 {
		return commandEnv{}, invalid
	}
	e := commandEnv{shell: label, path: strings.Join(paths, string(os.PathListSeparator)), profiles: map[string]string{}}
	for _, key := range profileDirs {
		if v := values[key]; v != "" {
			e.profiles[key] = v
		}
	}
	for _, key := range toolDirs {
		if v := values[key]; filepath.IsAbs(v) {
			e.tools = append(e.tools, key+"="+v)
		}
	}
	return e, nil
}

var errMissing = errors.New("未找到")

func (e commandEnv) lookup(name string) (string, error) {
	var denied bool
	for _, dir := range filepath.SplitList(e.path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if path, err := exec.LookPath(candidate); err == nil && filepath.IsAbs(path) {
			return path, nil
		}
		if st, statErr := os.Stat(candidate); statErr == nil && st.Mode().IsRegular() && runtime.GOOS != "windows" {
			denied = true
		}
	}
	if denied {
		return "", fmt.Errorf("%s 文件不可执行，请检查权限", name)
	}
	return "", fmt.Errorf("%w %s，请检查 %s 的 PATH 或在设置中安装", errMissing, name, e.shell)
}
