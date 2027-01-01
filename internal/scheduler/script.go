package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"lathe/internal/shell"
	"lathe/internal/store"
	"lathe/internal/winproc"
)

const outputLimit = 256 << 10

type Interpreter struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Path  string `json:"path"`
}

func Interpreters() []Interpreter {
	var list []Interpreter
	for _, option := range shell.CatalogQuery("").Choices {
		if !option.Available {
			continue
		}
		if path, err := shell.Resolve(option.ID); err == nil {
			list = append(list, Interpreter{option.ID, option.Label, path})
		}
	}
	for _, pair := range [][2]string{{"python3", "Python 3"}, {"python", "Python"}, {"node", "JavaScript · Node.js"}} {
		if path, err := exec.LookPath(pair[0]); err == nil && filepath.IsAbs(path) {
			list = append(list, Interpreter{pair[0], pair[1], path})
		}
	}
	return list
}

func interpreterPath(id string) (string, error) {
	for _, i := range Interpreters() {
		if i.ID == id {
			return i.Path, nil
		}
	}
	return "", fmt.Errorf("指定的解释器 %q 不可用，请重新选择", id)
}

func scriptArguments(id, path string) ([]string, string, error) {
	switch id {
	case shell.IDBash, shell.IDZsh, shell.IDSh, shell.IDGitBash:
		return []string{filepath.ToSlash(path + ".sh")}, ".sh", nil
	case shell.IDCmd:
		return []string{"/d", "/c", path + ".cmd"}, ".cmd", nil
	case shell.IDWindowsPowerShell, shell.IDPowerShell7:
		return []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-File", path + ".ps1"}, ".ps1", nil
	case "node":
		return []string{path + ".cjs"}, ".cjs", nil
	case "python", "python3":
		return []string{"-u", path + ".py"}, ".py", nil
	default:
		return nil, "", errors.New("不支持此脚本类型")
	}
}

func runScript(ctx context.Context, task store.ScheduledTask, run store.ScheduleRunSummary) (out store.ScheduleOutput, err error) {
	cfg := task.Config
	program, err := interpreterPath(cfg.Interpreter)
	if err != nil {
		return out, err
	}
	dir, err := os.MkdirTemp("", "lathe-script-")
	if err != nil {
		return out, fmt.Errorf("创建临时脚本目录：%w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	base := filepath.Join(dir, "task")
	args, ext, err := scriptArguments(cfg.Interpreter, base)
	if err != nil {
		return out, err
	}
	body := cfg.Script
	if runtime.GOOS == "windows" && cfg.Interpreter == shell.IDWindowsPowerShell {
		body = "\ufeff" + strings.TrimPrefix(body, "\ufeff")
	}
	if err = os.WriteFile(base+ext, []byte(body), 0600); err != nil {
		return out, fmt.Errorf("写入临时脚本：%w", err)
	}
	cmd := exec.Command(program, args...)
	cmd.Dir = cfg.WorkDir
	cmd.Env = cmd.Environ()
	keys := make([]string, 0, len(cfg.Env))
	for key := range cfg.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		cmd.Env = append(cmd.Env, key+"="+cfg.Env[key])
	}
	cmd.Env = append(cmd.Env, "LATHE_TASK_ID="+task.ID, "LATHE_TASK_NAME="+task.Name, "LATHE_RUN_ID="+run.ID, fmt.Sprintf("LATHE_SCHEDULED_AT=%d", run.ScheduledAt))
	return executeProcess(ctx, cmd)
}

func executeProcess(ctx context.Context, cmd *exec.Cmd) (store.ScheduleOutput, error) {
	var out store.ScheduleOutput
	if err := ctx.Err(); err != nil {
		return out, err
	}
	var stdout, stderr boundedBuffer
	p, err := winproc.StartCommandStreams(cmd, &stdout, &stderr)
	if err != nil {
		return out, err
	}
	var exit winproc.Exit
	select {
	case exit = <-p.Done():
		err = p.Kill()
	case <-ctx.Done():
		err = errors.Join(ctx.Err(), p.Kill())
		exit = p.WaitKilled()
	}
	err = errors.Join(err, p.Close())
	text, t1 := stdout.snapshot()
	diagnostic, t2 := stderr.snapshot()
	out.Text, out.Stderr, out.Truncated = text, diagnostic, t1 || t2
	if exit.Code >= 0 {
		out.ExitCode = &exit.Code
	}
	if exit.Err != nil {
		err = errors.Join(err, fmt.Errorf("脚本执行未完成：%w", exit.Err))
	}
	return out, err
}

type boundedBuffer struct {
	mu        sync.Mutex
	data      bytes.Buffer
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	size := min(len(p), outputLimit-b.data.Len())
	b.truncated = b.truncated || size < len(p)
	b.data.Write(p[:size])
	return len(p), nil
}
func (b *boundedBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.ToValidUTF8(b.data.String(), string(utf8.RuneError)), b.truncated
}
