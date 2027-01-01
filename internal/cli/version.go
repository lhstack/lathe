package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"lathe/internal/config"
)

var releasePattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9a-zA-Z.-]+)?(\+[0-9a-zA-Z.-]+)?$`)

// Codex 0.180 warns on stderr when the isolated CODEX_HOME is under TMPDIR.
// The process-tree runner merges the streams. Accept only this specific preamble
// followed by the normal codex-cli line, never arbitrary banners or diagnostics.
var codexTempHomeVersion = regexp.MustCompile(`^WARNING: proceeding, even though we could not create PATH aliases: ` +
	`Cannot create Codex helper binaries because CODEX_HOME resolves to "[^\r\n]+" under the system temporary directory "[^\r\n]+"\. ` +
	`Set CODEX_HOME to an existing writable directory outside the system temporary directory\.\r?\ncodex-cli `)

// Only accept known version formats. Never expose arbitrary child output.
func installedVersion(parent context.Context, x executable, protocol string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "lathe-version-*")
	if err != nil {
		return "", errors.New("无法创建版本检测目录，请检查临时目录权限")
	}
	defer os.RemoveAll(dir)
	out, err := x.versionOutput(ctx, dir, protocol)
	if err != nil {
		return "", err
	}
	var v string
	switch protocol {
	case config.ProtocolCodexCLI:
		if prefix := codexTempHomeVersion.FindString(out); prefix != "" {
			v = out[len(prefix):]
		} else {
			v, _ = strings.CutPrefix(out, "codex-cli ")
		}
	case "npm", "pnpm", "bun":
		v = out
	}
	if !releasePattern.MatchString(v) || len(v) > 80 {
		if isManager(protocol) {
			return "", fmt.Errorf("无法识别 %s --version 的输出，请检查命令 Shell 中的版本", protocol)
		}
		return "", errors.New("无法识别 CLI 版本，请检查 PATH 中的客户端")
	}
	return v, nil
}

func (x executable) versionOutput(ctx context.Context, dir, protocol string) (string, error) {
	if !isManager(protocol) {
		out, err := capture(ctx, x.command(dir, x.clientEnv(false, dir), "--version"))
		if err != nil && ctx.Err() == nil {
			return "", errProcess
		}
		return out, err
	}
	// Use the running account's Corepack cache, but never bootstrap a missing
	// package manager or check for upgrades during --version.
	env := append(baseEnv(), "COREPACK_ENABLE_NETWORK=0", "COREPACK_DEFAULT_TO_LATEST=0", "COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "NO_UPDATE_NOTIFIER=1", "NPM_CONFIG_UPDATE_NOTIFIER=false", "NO_COLOR=1")
	cmd, err := x.packageCommand(dir, env, "--version")
	if err != nil {
		return "", err
	}
	out, err := capture(ctx, cmd)
	if err != nil {
		return "", fmt.Errorf("%s --version 在 %s 中运行失败：%w", protocol, x.env.shell, err)
	}
	return out, nil
}
