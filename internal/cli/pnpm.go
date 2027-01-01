package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var errPNPMDir = errors.New("pnpm 未配置全局命令目录，请选择 Lathe 专用目录，或配置 PNPM_HOME 和 PATH 后重新检测")
var errPNPMPath = errors.New("pnpm 全局命令目录未加入 PATH，请检查运行账号的 PNPM_HOME 和登录 Shell 配置")

// Keep the login PATH unchanged for npm, node and the host. Only the two CLI
// clients can be resolved from this explicitly created per-instance directory.
func clientEnvironment(ctx context.Context, shell, dataDir string) (commandEnv, error) {
	env, err := resolveEnvironment(ctx, shell)
	if err != nil || dataDir == "" {
		return env, err
	}
	bin, err := managedPNPMDir(dataDir, false)
	if err != nil {
		return commandEnv{}, err
	}
	env.managedBin = bin
	return env, nil
}

func managedPNPMDir(dataDir string, create bool) (string, error) {
	if dataDir == "" {
		return "", errors.New("未配置 Lathe 数据目录，无法使用 pnpm 专用目录")
	}
	bin, err := filepath.Abs(filepath.Join(dataDir, "pnpm-cli"))
	if err != nil || strings.ContainsRune(bin, os.PathListSeparator) {
		return "", errors.New("Lathe 数据目录不适合作为命令路径")
	}
	if create {
		if err := os.Mkdir(bin, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", errors.New("无法创建 pnpm 专用目录，请检查 Lathe 数据目录权限")
		}
	}
	st, err := os.Lstat(bin)
	if !create && errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("pnpm 专用目录无效，请检查 Lathe 数据目录中的 pnpm-cli")
	}
	return bin, nil
}

func missingPNPMBin(text string) bool {
	return strings.Contains(text, "err_pnpm_no_global_bin_dir") || strings.Contains(text, "unable to find the global bin directory")
}

func pnpmPathMismatch(text string) bool {
	return strings.Contains(text, "err_pnpm_global_bin_dir_not_in_path") ||
		(strings.Contains(text, "configured global bin directory") && strings.Contains(text, "is not in path"))
}

// Return the actual directory for the install-time check, not for the UI.
// --version does not establish that add -g works. In particular pnpm 10 can
// exit successfully with empty stdout for `bin -g` on a fresh installation.
func probePNPM(parent context.Context, env commandEnv) (string, error) {
	x, err := env.locate("pnpm")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "lathe-pnpm-probe-*")
	if err != nil {
		return "", errors.New("无法创建 pnpm 检测临时目录")
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	vars := append(baseEnv(), "CI=1", "COREPACK_ENABLE_NETWORK=0", "COREPACK_DEFAULT_TO_LATEST=0", "NO_COLOR=1", "NPM_CONFIG_UPDATE_NOTIFIER=false", "npm_config_offline=true")
	cmd, err := x.packageCommand(dir, vars, "bin", "-g")
	if err != nil {
		return "", err
	}
	var out bounded
	err = runCommand(ctx, cmd, &out)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	bin := strings.TrimSpace(out.String())
	if err != nil {
		text := strings.ToLower(bin)
		switch {
		case pnpmPathMismatch(text):
			return "", errPNPMPath
		case installPermissionDenied(text):
			return "", errors.New("pnpm 全局命令目录检测权限不足，请检查运行账号的目录权限")
		case missingPNPMBin(text):
			return "", nil
		}
		return "", fmt.Errorf("pnpm bin -g 检测失败：%w，请检查全局目录配置", err)
	}
	if bin == "" {
		return "", nil
	}
	if !filepath.IsAbs(bin) || strings.ContainsAny(bin, "\r\n\x00") {
		return "", errors.New("pnpm 全局命令目录检测失败，请在运行账号的命令 Shell 中检查 pnpm bin -g 和目录权限")
	}
	for _, entry := range filepath.SplitList(env.path) {
		if sameDir(bin, entry) {
			return bin, nil
		}
	}
	return "", errPNPMPath
}

func (m *Manager) pnpmInstallEnv(ctx context.Context, env commandEnv, usePrivate bool) (commandEnv, error) {
	current, err := m.pnpmProbe(ctx, env)
	if err != nil {
		return commandEnv{}, err
	}
	if current != "" {
		if usePrivate {
			return commandEnv{}, errors.New("pnpm 全局目录已配置，请重新检测并确认安装位置")
		}
		return env, nil
	}
	if !usePrivate {
		return commandEnv{}, errPNPMDir
	}
	if err := ctx.Err(); err != nil {
		return commandEnv{}, err
	}
	bin, err := managedPNPMDir(m.dataDir, true)
	if err != nil {
		return commandEnv{}, err
	}
	// Append, never shadow the selected package manager or node interpreter.
	env.path += string(os.PathListSeparator) + bin
	tools := []string{"PNPM_HOME=" + bin}
	for _, entry := range env.tools {
		if !strings.HasPrefix(entry, "PNPM_HOME=") {
			tools = append(tools, entry)
		}
	}
	env.tools = tools
	if resolved, err := m.pnpmProbe(ctx, env); err != nil {
		return commandEnv{}, err
	} else if !sameDir(resolved, bin) {
		return commandEnv{}, errors.New("pnpm 未识别 Lathe 专用目录，未执行安装")
	}
	return env, nil
}
