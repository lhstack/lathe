package terminal

import (
	"strings"
	"testing"
	"time"

	"lathe/internal/shell"
)

func TestInteractivePTYAcceptsInputAndReturnsOutput(t *testing.T) {
	_, choice, err := shell.ResolveEffective(shell.IDBash)
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	manager := NewManager()
	started, err := manager.Start(choice.ID, t.TempDir())
	if err != nil {
		t.Fatalf("start pty: %v", err)
	}
	defer manager.Close()
	if started.ShellID != choice.ID {
		t.Fatalf("shell id = %q, want %q", started.ShellID, choice.ID)
	}
	if err := manager.Write(started.ID, "printf 'PTY_MARKER_73\\n'\n"); err != nil {
		t.Fatalf("write input: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snapshot, err := manager.Poll(started.ID, 0)
		if err != nil {
			t.Fatalf("poll: %v", err)
		}
		if strings.Contains(snapshot.Output, "PTY_MARKER_73") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("PTY output did not contain command result")
}

func TestManagerReusesInteractiveSessionAfterReconnect(t *testing.T) {
	_, choice, err := shell.ResolveEffective(shell.IDBash)
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	manager := NewManager()
	first, err := manager.Start(choice.ID, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Write(first.ID, "echo RECONNECT_MARKER\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		current, err := manager.Poll(first.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(current.Output, "RECONNECT_MARKER") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	second, err := manager.Start(choice.ID, t.TempDir())
	if err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("reconnected id=%s want %s", second.ID, first.ID)
	}
	if !strings.Contains(second.Output, "RECONNECT_MARKER") {
		t.Fatal("reconnect snapshot did not include prior PTY output")
	}
}

func TestNormalizeTerminalInputMapsControlHToXtermBackspace(t *testing.T) {
	if got := normalizeTerminalInput("a\x08b"); got != "a\x7fb" {
		t.Fatalf("normalized input = %q", got)
	}
	if got := normalizeTerminalInput("a\x7fb"); got != "a\x7fb" {
		t.Fatalf("DEL input changed unexpectedly: %q", got)
	}
}

func TestInteractiveArgsPreserveShellInteractiveMode(t *testing.T) {
	if got := interactiveArgs(shell.IDBash); len(got) != 2 || got[0] != "-l" || got[1] != "-i" {
		t.Fatalf("bash args = %v", got)
	}
}

func TestManagerAllowsOnlyOneInteractiveSession(t *testing.T) {
	_, choice, err := shell.ResolveEffective(shell.IDBash)
	if err != nil {
		t.Skipf("bash unavailable: %v", err)
	}
	manager := NewManager()
	first, err := manager.Start(choice.ID, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	second, err := manager.Start(choice.ID, t.TempDir())
	if err != nil || second.ID != first.ID {
		t.Fatalf("second start did not attach to existing session: first=%+v second=%+v err=%v", first, second, err)
	}
}

func TestClearDropsHistoryAcrossPTYChunksAndReconnect(t *testing.T) {
	for _, seq := range []string{"\x1b[H\x1b[2J", "\x1b[2J\x1b[H", "\x1b[1;1H\x1b[2J"} {
		for split := 0; split < len(seq); split++ {
			s := &session{}
			s.appendOutputLocked([]byte("before" + seq[:split]))
			offset := s.offset
			s.appendOutputLocked([]byte(seq[split:] + "after"))
			for _, pos := range []int64{0, offset} {
				got := s.snapshot(pos)
				if !got.Cleared || got.OutputTruncated || got.Output != "after" || got.Offset != int64(11+len(seq)) {
					t.Fatalf("%q split %d: %+v", seq, split, got)
				}
			}
			if got := s.snapshot(s.offset); got.Cleared || got.Output != "" {
				t.Fatal("repeated clear")
			}
		}
	}
	s := &session{}
	for _, part := range []string{"original\x1b[?10", "49h\x1b[H\x1b[2J", "editor\x1b[?1049l"} {
		s.appendOutputLocked([]byte(part))
	}
	if got := s.snapshot(0); got.Cleared || !strings.HasPrefix(got.Output, "original") {
		t.Fatal("editor erased history")
	}
	s.appendOutputLocked([]byte("\x1b[H\x1b[2J" + strings.Repeat("x", maxOutputBytes+1)))
	if got := s.snapshot(0); !got.Cleared || !got.OutputTruncated || len(got.Output) != maxOutputBytes {
		t.Fatal("clear/truncation mismatch")
	}
}

func TestPTYClearAndReconnectAfterEditor(t *testing.T) {
	_, choice, err := shell.ResolveEffective(shell.IDBash)
	if err != nil || choice.ID != shell.IDBash {
		t.Skip("requires bash PTY")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	manager := NewManager()
	defer manager.Close()
	first, err := manager.Start(choice.ID, dir)
	if err != nil {
		t.Fatal(err)
	}
	// read 暂停 shell，保证在下一段输出前已从真正的 PTY 取到半截清屏序列。
	write := func(input string) {
		t.Helper()
		if err := manager.Write(first.ID, input); err != nil {
			t.Fatal(err)
		}
	}
	readUntil := func(offset int64, marker string) Snapshot {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			snapshot, err := manager.Poll(first.ID, offset)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(snapshot.Output, marker) {
				return snapshot
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("PTY marker %q missing", marker)
		return Snapshot{}
	}
	write(`printf 'PRE\033[?1049h\033[H\033[2JEDITOR\033[?1049l\033[H\033[2'; read -s; printf 'JNEW_%s\n' SCREEN` + "\n")
	partial := readUntil(0, "EDITOR\x1b[?1049l\x1b[H\x1b[2")
	if !strings.Contains(partial.Output, "PRE\x1b[?1049h") {
		t.Fatal("alternate screen discarded primary history")
	}
	write("\n")
	cleared := readUntil(partial.Offset, "NEW_SCREEN")
	reconnected, err := manager.Start(choice.ID, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range []Snapshot{cleared, reconnected} {
		if snapshot.ID != first.ID || !snapshot.Cleared || !strings.HasPrefix(snapshot.Output, "NEW_SCREEN") || strings.Contains(snapshot.Output, "EDITOR") {
			t.Fatal("PTY clear did not survive polling and reconnect")
		}
	}
}
