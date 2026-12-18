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
