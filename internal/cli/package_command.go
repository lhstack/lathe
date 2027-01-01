package cli

import (
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"lathe/internal/shell"
)

// Only locally planned package operations may cross the shell boundary. Never
// pass a prompt, client arguments, or a user-supplied command line here.
var packageWord = regexp.MustCompile(`^[a-zA-Z0-9_@./-]+$`)

func (x executable) packageCommand(dir string, vars []string, args ...string) (*exec.Cmd, error) {
	base := filepath.Base(x.path)
	name := strings.TrimSuffix(base, filepath.Ext(base))
	if (!isManager(name) && !isManagerInstaller(name)) || !packageWord.MatchString(base) || x.script != "" {
		return nil, errors.New("不支持的包管理命令")
	}
	for _, arg := range args {
		if !packageWord.MatchString(arg) {
			return nil, errors.New("包管理命令参数无效")
		}
	}

	// POSIX shells receive the exact resolved file and arguments as data, not
	// script text. On Windows use the lookup's explicit extension (e.g. npm.cmd,
	// not a different npm.ps1). No PATH component is interpolated into a script.
	script := `"$@"`
	switch shell.DialectOf(x.env.shellID) {
	case shell.DialectPowerShell:
		script = "& " + base
		for _, arg := range args {
			script += " '" + arg + "'"
		}
	case shell.DialectCmd:
		script = strings.Join(append([]string{base}, args...), " ")
	}
	inv, err := shell.BuildIsolatedInvocation(x.env.shellProgram, x.env.shellID, script)
	if err != nil {
		return nil, err
	}
	if inv.Dialect == shell.DialectPosix {
		inv.Args = append(inv.Args, "lathe-package", filepath.ToSlash(x.path))
		inv.Args = append(inv.Args, args...)
	}
	return x.configureCommand(exec.Command(inv.Program, inv.Args...), dir, vars), nil
}
