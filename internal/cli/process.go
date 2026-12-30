package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"lathe/internal/config"
	"lathe/internal/winproc"
)

func program(protocol string) string {
	switch protocol {
	case config.ProtocolCodexCLI:
		return "codex"
	case config.ProtocolClaudeCLI:
		return "claude"
	}
	return ""
}

type executable struct {
	path, script string
	env          commandEnv
}

// Windows npm shims are batch scripts. Use the published entry point directly;
// neither prompts, tool names nor user input may be interpreted by cmd.exe.
func (e commandEnv) locate(name string) (executable, error) {
	if e.managedBin != "" && (name == "codex" || name == "claude") {
		if managed, err := (commandEnv{path: e.managedBin}).lookup(name); err == nil {
			if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(managed), ".exe") {
				return e.windowsEntry(name, managed)
			}
			return executable{path: managed, env: e}, nil
		} else if !errors.Is(err, errMissing) {
			return executable{}, err
		}
	}
	path, err := e.lookup(name)
	if err != nil {
		return executable{}, err
	}
	if runtime.GOOS != "windows" || strings.EqualFold(filepath.Ext(path), ".exe") {
		return executable{path: path, env: e}, nil
	}
	return e.windowsEntry(name, path)
}

func (e commandEnv) windowsEntry(name, path string) (executable, error) {
	dir := filepath.Dir(path)
	entries := map[string][]string{
		"codex":  {"@openai/codex/bin/codex.js"},
		"claude": {"@anthropic-ai/claude-code/bin/claude.exe", "@anthropic-ai/claude-code/cli.js"},
		"npm":    {"npm/bin/npm-cli.js"},
		"pnpm":   {"pnpm/bin/pnpm.cjs", "corepack/dist/pnpm.js"},
		"bun":    {"bun/bin/bun.exe"},
	}
	if dir == e.managedBin && (name == "codex" || name == "claude") {
		// pnpm places its published package under global/<layout>/node_modules.
		// Never execute the cmd shim or guess between multiple global layouts.
		layouts, err := os.ReadDir(filepath.Join(dir, "global"))
		if err != nil {
			return executable{}, errors.New("无法读取 pnpm 专用全局目录，请检查安装结果")
		}
		var found string
		for _, layout := range layouts {
			if !layout.IsDir() || strings.Trim(layout.Name(), "0123456789") != "" {
				continue
			}
			root := filepath.Join(dir, "global", layout.Name())
			for _, entry := range entries[name] {
				if st, err := os.Stat(filepath.Join(root, "node_modules", filepath.FromSlash(entry))); err == nil && st.Mode().IsRegular() {
					if found != "" {
						return executable{}, errors.New("pnpm 存在多套客户端入口，请检查专用全局目录")
					}
					found = root
					break
				}
			}
		}
		if found == "" {
			return executable{}, errors.New("pnpm 专用目录中未找到 Windows 客户端入口")
		}
		dir = found
	}
	for _, entry := range entries[name] {
		file := filepath.Join(dir, "node_modules", filepath.FromSlash(entry))
		if st, err := os.Stat(file); err != nil || !st.Mode().IsRegular() {
			continue
		}
		if strings.HasSuffix(file, ".exe") {
			return executable{path: file, env: e}, nil
		}
		node, err := e.lookup("node.exe")
		if err == nil {
			return executable{path: node, script: file, env: e}, nil
		}
	}
	return executable{}, fmt.Errorf("无法直接启动 %s 的 Windows 入口，请检查安装路径及 Node.js", name)
}

func (x executable) command(dir string, env []string, args ...string) *exec.Cmd {
	if x.script != "" {
		args = append([]string{x.script}, args...)
	}
	cmd := exec.Command(x.path, args...)
	cmd.Dir = dir
	cmd.Env = append(append(env, x.env.tools...), "PATH="+x.env.path)
	return cmd
}

// Construct an allowlist, rather than inheriting provider keys, runtime injection
// options, project shell startup files or other credentials from the host.
func baseEnv() []string {
	var env []string
	for _, k := range strings.Fields("HOME USER USERNAME USERPROFILE HOMEDRIVE HOMEPATH APPDATA LOCALAPPDATA PROGRAMDATA PROGRAMFILES PROGRAMFILES(X86) SystemRoot SystemDrive WINDIR COMSPEC PATHEXT TEMP TMP TMPDIR OS PROCESSOR_ARCHITECTURE NUMBER_OF_PROCESSORS LANG LC_ALL TZ XDG_RUNTIME_DIR DBUS_SESSION_BUS_ADDRESS SSL_CERT_FILE SSL_CERT_DIR") {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (x executable) clientEnv(protocol string, official bool, dir string) []string {
	env := append(baseEnv(), "NO_COLOR=1", "NO_PROXY=127.0.0.1,localhost", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "ENABLE_TOOL_SEARCH=false")
	if !official {
		// Keep static-key clients and version probes away from user profiles.
		env = append(env, "HOME="+dir, "USERPROFILE="+dir, "APPDATA="+dir, "LOCALAPPDATA="+dir,
			"XDG_CONFIG_HOME="+dir, "CODEX_HOME="+dir, "CLAUDE_CONFIG_DIR="+filepath.Join(dir, "config"))
	}
	if official {
		key := "CODEX_HOME"
		if protocol == config.ProtocolClaudeCLI {
			key = "CLAUDE_CONFIG_DIR"
		}
		if v := x.env.profiles[key]; filepath.IsAbs(v) {
			env = append(env, key+"="+v)
		}
	}
	if runtime.GOOS == "windows" && protocol == config.ProtocolClaudeCLI {
		if git, err := x.env.lookup("git.exe"); err == nil {
			bash := filepath.Join(filepath.Dir(filepath.Dir(git)), "bin", "bash.exe")
			if st, err := os.Stat(bash); err == nil && st.Mode().IsRegular() {
				env = append(env, "CLAUDE_CODE_GIT_BASH_PATH="+bash)
			}
		}
	}
	return env
}

type bounded struct{ bytes.Buffer }

func (b *bounded) Write(p []byte) (int, error) {
	if left := 65536 - b.Len(); left > 0 {
		b.Buffer.Write(p[:min(len(p), left)])
	}
	return len(p), nil
}

// Do not let io.Copy bypass Write via bytes.Buffer.ReadFrom.
func (b *bounded) ReadFrom(r io.Reader) (int64, error) { return io.Copy(struct{ io.Writer }{b}, r) }

// capture is only for version and status checks. Never propagate child diagnostics.
func capture(ctx context.Context, cmd *exec.Cmd) (string, error) {
	var out bounded
	if err := runCommand(ctx, cmd, &out); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}
func runCommand(ctx context.Context, cmd *exec.Cmd, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := winproc.StartCommand(cmd, out)
	if err != nil {
		return errProcess
	}
	var exit winproc.Exit
	select {
	case exit = <-p.Done():
		_ = p.Kill()
	case <-ctx.Done():
		_ = p.Kill()
		exit = p.WaitKilled()
	}
	closeErr := p.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if exit.Err != nil || closeErr != nil {
		return errProcess
	}
	return nil
}

// process keeps stdout (protocol frames) separate from stderr. A single owner
// waits and releases the process group/job, including on failed handshakes.
type process struct {
	in            io.WriteCloser
	out           *os.File
	tree          *winproc.Tree
	cmd           *exec.Cmd
	mu            sync.Mutex
	frames        chan []byte
	early         [][]byte // owner only: notifications racing the turn/start response
	done          chan struct{}
	cancel        context.CancelFunc
	loginFlow     bool   // only the dedicated sign-in process accepts owner changes
	expectedOwner string // pinned before any turn can start
	exited        chan struct{}
	diagnostic    *bounded
}

func start(ctx context.Context, cmd *exec.Cmd) (*process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, errProcess
	}
	out, write, err := os.Pipe()
	if err != nil {
		in.Close()
		return nil, errProcess
	}
	cmd.Stdout = write
	var diagnostic bounded
	cmd.Stderr = &diagnostic
	cmd.WaitDelay = 2 * time.Second
	winproc.Hide(cmd)
	winproc.SetProcessGroup(cmd)
	err = cmd.Start()
	write.Close()
	if err != nil {
		out.Close()
		in.Close()
		return nil, errProcess
	}
	tree, err := winproc.AttachTree(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		in.Close()
		out.Close()
		return nil, winproc.ErrTreeBind
	}
	life, cancel := context.WithCancel(ctx)
	p := &process{in: in, out: out, tree: tree, cmd: cmd, frames: make(chan []byte, 8), done: make(chan struct{}), cancel: cancel}
	p.diagnostic = &diagnostic
	p.exited = make(chan struct{})
	go p.read(life)
	go p.watch(life)
	return p, nil
}
func (p *process) read(ctx context.Context) {
	defer close(p.frames)
	s := bufio.NewScanner(p.out)
	s.Buffer(make([]byte, 64<<10), 32<<20)
	for s.Scan() {
		if len(s.Bytes()) == 0 {
			continue
		}
		select {
		case p.frames <- bytes.Clone(s.Bytes()):
		case <-ctx.Done():
			return
		}
	}
}
func (p *process) watch(ctx context.Context) {
	defer close(p.done)
	waited := p.exited
	go func() { _ = p.cmd.Wait(); close(waited) }()
	select {
	case <-ctx.Done():
	case <-waited:
	}
	if err := p.tree.Kill(); err != nil {
		_ = p.cmd.Process.Kill()
	}
	_ = p.tree.Close()
	select {
	case <-waited:
	case <-time.After(3 * time.Second):
		_ = p.cmd.Process.Kill()
	}
	// On normal exit let the reader drain trailing frames before closing its pipe.
	<-ctx.Done()
	_ = p.in.Close()
	_ = p.out.Close()
}
func (p *process) close() { p.cancel(); <-p.done }
func (p *process) send(v any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := json.NewEncoder(p.in).Encode(v); err != nil {
		return errProcess
	}
	return nil
}
func (p *process) next(ctx context.Context, timeout time.Duration) ([]byte, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errors.New("等待 CLI 协议响应超时")
	case frame, ok := <-p.frames:
		if !ok {
			return nil, errProcess
		}
		if !json.Valid(frame) {
			return nil, errProtocol
		}
		return frame, nil
	}
}
