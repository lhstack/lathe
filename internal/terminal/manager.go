package terminal

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	pty "github.com/aymanbagabas/go-pty"
	"github.com/google/uuid"

	"lathe/internal/shell"
)

const maxOutputBytes = 512 << 10

// Snapshot is the public state of one interactive terminal.
type Snapshot struct {
	ID              string `json:"id"`
	ShellID         string `json:"shellId"`
	WorkDir         string `json:"workDir"`
	Output          string `json:"output"`
	Offset          int64  `json:"offset"`
	Exited          bool   `json:"exited"`
	OutputTruncated bool   `json:"outputTruncated"`
	Cleared         bool   `json:"cleared,omitempty"`
	ExitText        string `json:"exitText,omitempty"`
}

type session struct {
	mu        sync.Mutex
	id        string
	shellID   string
	workDir   string
	pty       pty.Pty
	cmd       *pty.Cmd
	closeOnce sync.Once
	readDone  chan struct{}
	done      chan struct{}
	output    []byte
	base      int64
	offset    int64
	clearEnd  int64
	alternate bool
	exited    bool
	exit      string
	changed   chan struct{}
}

// Manager owns interactive PTY processes and their bounded output buffers.
type Manager struct {
	mu           sync.Mutex
	sessions     map[string]*session
	starting     bool
	startingDone chan struct{}
}

func NewManager() *Manager { return &Manager{sessions: make(map[string]*session)} }

// Start launches the configured effective shell in an interactive PTY.
func (m *Manager) Start(configured, workDir string) (Snapshot, error) {
	for {
		m.mu.Lock()
		if m.starting {
			done := m.startingDone
			m.mu.Unlock()
			<-done
			continue
		}
		for id, existing := range m.sessions {
			existing.mu.Lock()
			exited := existing.exited
			existing.mu.Unlock()
			if !exited {
				m.mu.Unlock()
				return existing.snapshot(0), nil
			}
			delete(m.sessions, id)
		}
		m.starting = true
		m.startingDone = make(chan struct{})
		m.mu.Unlock()
		break
	}
	reserved := true
	defer func() {
		if reserved {
			m.mu.Lock()
			m.starting = false
			close(m.startingDone)
			m.startingDone = nil
			m.mu.Unlock()
		}
	}()
	invocation, option, err := shell.ResolveEffective(configured)
	if err != nil {
		return Snapshot{}, err
	}
	if strings.TrimSpace(workDir) == "" {
		return Snapshot{}, errors.New("终端启动目录为空")
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return Snapshot{}, fmt.Errorf("解析终端启动目录失败：%w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Snapshot{}, fmt.Errorf("访问终端启动目录失败：%w", err)
	}
	if !info.IsDir() {
		return Snapshot{}, errors.New("终端启动路径不是目录")
	}
	terminal, err := pty.New()
	if err != nil {
		return Snapshot{}, fmt.Errorf("创建 PTY 失败：%w", err)
	}
	args := interactiveArgs(option.ID)
	cmd := terminal.Command(invocation.Program, args...)
	cmd.Dir = abs
	cmd.Env = terminalEnvironment(os.Environ())
	if err := terminal.Resize(100, 30); err != nil {
		_ = terminal.Close()
		return Snapshot{}, fmt.Errorf("设置终端尺寸失败：%w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = terminal.Close()
		return Snapshot{}, fmt.Errorf("启动交互式 shell 失败：%w", err)
	}
	// Unix 的子进程已有从端副本。宿主继续持有从端会使退出后的读取永远等不到 EOF。
	if unix, ok := terminal.(interface{ Slave() *os.File }); ok {
		_ = unix.Slave().Close()
	}
	s := &session{id: uuid.NewString(), shellID: option.ID, workDir: abs, pty: terminal, cmd: cmd, readDone: make(chan struct{}), done: make(chan struct{}), changed: make(chan struct{})}
	m.mu.Lock()
	if m.sessions == nil {
		m.sessions = make(map[string]*session)
	}
	m.sessions[s.id] = s
	m.starting = false
	close(m.startingDone)
	m.startingDone = nil
	m.mu.Unlock()
	reserved = false
	go s.readOutput()
	go s.wait()
	return s.snapshot(0), nil
}

func terminalEnvironment(environment []string) []string {
	out := make([]string, 0, len(environment)+2)
	for _, pair := range environment {
		key, _, _ := strings.Cut(pair, "=")
		if !strings.EqualFold(key, "TERM") && !strings.EqualFold(key, "COLORTERM") {
			out = append(out, pair)
		}
	}
	return append(out, "TERM=xterm-256color", "COLORTERM=truecolor")
}

func normalizeTerminalInput(input string) string {
	return strings.ReplaceAll(input, "\x08", "\x7f")
}

// interactiveArgs returns the selected shell's interactive invocation.
func interactiveArgs(id string) []string {
	switch id {
	case shell.IDWindowsPowerShell, shell.IDPowerShell7:
		return []string{"-NoLogo", "-NoProfile", "-NoExit"}
	case shell.IDCmd:
		return []string{"/Q"}
	case shell.IDGitBash:
		return []string{"--login", "-i"}
	case shell.IDSh:
		return []string{"-i"}
	default:
		return []string{"-l", "-i"}
	}
}

func (s *session) readOutput() {
	defer close(s.readDone)
	buf := make([]byte, 16<<10)
	for {
		n, err := s.pty.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.appendOutputLocked(buf[:n])
			s.signalChangedLocked()
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// 只识别主屏上的整屏清除。保留短前缀以处理被 PTY 拆开的控制序列；
// 仍使用绝对字节偏移，旧读者与重新连接的读者都从清屏点开始。
func (s *session) appendOutputLocked(data []byte) {
	previous := len(s.output)
	s.output = append(s.output, data...)
	s.offset += int64(len(data))
	const clear = "\x1b[H\x1b[2J"
	const homeClear = "\x1b[1;1H\x1b[2J"
	const reverse = "\x1b[2J\x1b[H"
	drop := 0
	for i := max(0, previous-12); i < len(s.output); i++ {
		if s.output[i] != '\x1b' {
			continue
		}
		for _, seq := range []string{"\x1b[?1049h", "\x1b[?1049l", "\x1b[?47h", "\x1b[?47l", "\x1b[?1047h", "\x1b[?1047l", clear, homeClear, reverse} {
			end := i + len(seq)
			if end <= previous || !bytes.HasPrefix(s.output[i:], []byte(seq)) {
				continue
			}
			switch seq[len(seq)-1] {
			case 'h':
				s.alternate = true
			case 'l':
				s.alternate = false
			default:
				if !s.alternate {
					drop = end
					s.clearEnd = s.base + int64(end)
				}
			}
			break
		}
	}
	drop = max(drop, len(s.output)-maxOutputBytes)
	if drop > 0 {
		s.output = append([]byte(nil), s.output[drop:]...)
		s.base += int64(drop)
	}
}

func (s *session) closePTY() { s.closeOnce.Do(func() { _ = s.pty.Close() }) }

func (s *session) wait() {
	err := s.cmd.Wait()
	select {
	case <-s.readDone:
	case <-time.After(300 * time.Millisecond):
	}
	s.closePTY()
	s.mu.Lock()
	s.exited = true
	if err != nil {
		s.exit = err.Error()
	}
	s.signalChangedLocked()
	s.mu.Unlock()
	close(s.done)
}

// Write sends user input to the terminal.
func (m *Manager) Write(id, input string) error {
	s, err := m.get(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	exited := s.exited
	s.mu.Unlock()
	if exited {
		return errors.New("终端进程已退出")
	}
	if _, err := s.pty.Write([]byte(normalizeTerminalInput(input))); err != nil {
		return fmt.Errorf("写入终端失败：%w", err)
	}
	return nil
}

// Resize updates the PTY dimensions.
func (m *Manager) Resize(id string, cols, rows int) error {
	if cols < 2 || rows < 1 || cols > 500 || rows > 300 {
		return errors.New("终端尺寸无效")
	}
	s, err := m.get(id)
	if err != nil {
		return err
	}
	if err := s.pty.Resize(cols, rows); err != nil {
		return fmt.Errorf("调整终端尺寸失败：%w", err)
	}
	return nil
}

// Poll returns output after the caller's byte offset.
func (m *Manager) Poll(id string, offset int64) (Snapshot, error) {
	s, err := m.get(id)
	if err != nil {
		return Snapshot{}, err
	}
	return s.snapshot(offset), nil
}

// PollWait waits briefly for new PTY output before returning. It keeps the Web
// transport from issuing a request every 100 ms while still waking immediately
// when the shell emits output.
func (m *Manager) PollWait(id string, offset int64, wait time.Duration) (Snapshot, error) {
	s, err := m.get(id)
	if err != nil {
		return Snapshot{}, err
	}
	if wait < 0 {
		wait = 0
	} else if wait > 500*time.Millisecond {
		wait = 500 * time.Millisecond
	}
	return s.snapshotAfter(offset, wait), nil
}

func (s *session) snapshotAfter(offset int64, wait time.Duration) Snapshot {
	if wait <= 0 {
		return s.snapshot(offset)
	}
	deadline := time.Now().Add(wait)
	for {
		s.mu.Lock()
		snapshot := s.snapshotLocked(offset)
		if snapshot.Offset > offset || snapshot.Exited || snapshot.OutputTruncated {
			s.mu.Unlock()
			return snapshot
		}
		changed := s.changed
		s.mu.Unlock()

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return s.snapshot(offset)
		}
		timer := time.NewTimer(remaining)
		select {
		case <-changed:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
			return s.snapshot(offset)
		}
	}
}

func (s *session) snapshot(offset int64) Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked(offset)
}

func (s *session) snapshotLocked(offset int64) Snapshot {
	cleared := offset < s.clearEnd
	if cleared {
		offset = s.clearEnd
	}
	outputTruncated := offset < s.base
	if outputTruncated {
		offset = s.base
	}
	if offset > s.offset {
		offset = s.offset
	}
	start := offset - s.base
	return Snapshot{ID: s.id, ShellID: s.shellID, WorkDir: s.workDir, Cleared: cleared,
		Output: string(s.output[start:]), Offset: s.offset, Exited: s.exited, OutputTruncated: outputTruncated, ExitText: s.exit}
}

func (s *session) signalChangedLocked() {
	if s.changed == nil {
		s.changed = make(chan struct{})
		return
	}
	close(s.changed)
	s.changed = make(chan struct{})
}

// Stop terminates a PTY session and removes it from the manager.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	s := m.sessions[id]
	if s != nil {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if s == nil {
		return errors.New("终端会话不存在或已关闭")
	}
	s.mu.Lock()
	alreadyExited := s.exited
	s.mu.Unlock()
	if !alreadyExited && s.cmd.Process != nil {
		if err := s.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Errorf("停止终端失败：%w", err)
		}
	}
	s.closePTY()
	<-s.done
	return nil
}

// Close terminates all terminal processes when the application shuts down.
func (m *Manager) Close() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		_ = m.Stop(id)
	}
}

func (m *Manager) get(id string) (*session, error) {
	m.mu.Lock()
	s := m.sessions[id]
	m.mu.Unlock()
	if s == nil {
		return nil, errors.New("终端会话不存在或已关闭")
	}
	return s, nil
}
