package cli

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"time"

	"lathe/internal/config"
)

var releasePattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9a-zA-Z.-]+)?(\+[0-9a-zA-Z.-]+)?$`)

// Only parse the version field of the known clients. Never expose arbitrary output.
func installedVersion(parent context.Context, x executable, protocol string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "lathe-version-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	out, err := capture(ctx, x.command(dir, clientEnv(protocol, false, dir), "--version"))
	if err != nil {
		return "", err
	}
	var v string
	switch protocol {
	case config.ProtocolCodexCLI:
		v, _ = strings.CutPrefix(out, "codex-cli ")
	case config.ProtocolClaudeCLI:
		v, _ = strings.CutSuffix(out, " (Claude Code)")
	}
	if !releasePattern.MatchString(v) || len(v) > 80 {
		return "", errors.New("无法识别 CLI 版本，请检查 PATH 中的客户端")
	}
	return v, nil
}
