package winproc

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestCommandChild(t *testing.T) {
	if os.Getenv("LATHE_WINPROC_CHILD") == "1" {
		time.Sleep(10 * time.Second)
	}
}

func newTestCommand(t *testing.T) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestCommandChild$")
	cmd.Env = append(os.Environ(), "LATHE_WINPROC_CHILD=1")
	cmd.Dir = t.TempDir()
	return cmd
}

func TestTreeBindFailureReapsChild(t *testing.T) {
	cmd := newTestCommand(t)
	denied := errors.New("bind denied")
	p, err := startCommand(cmd, io.Discard, func(*exec.Cmd) (*Tree, error) { return nil, denied })
	if p != nil || !errors.Is(err, denied) || !errors.Is(err, ErrTreeBind) || errors.Is(err, ErrWaitTimeout) {
		t.Fatalf("bind: %v, %v", p, err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatal("started process was not terminated and reaped")
	}
}

func TestMissingTreeReportsFailureAndReapsLeader(t *testing.T) {
	p, err := StartCommand(newTestCommand(t), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	tree := p.tree
	p.tree = nil
	killErr := p.Kill()
	p.tree = tree
	exit := p.WaitKilled()
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if killErr == nil || !p.Exited() || exit.Err == nil || errors.Is(exit.Err, ErrWaitTimeout) || !tree.IsZero() {
		t.Fatalf("kill=%v, exit=%+v, tree=%v", killErr, exit, tree)
	}
	if _, err := p.reader.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("output pipe not closed: %v", err)
	}
}

func TestDrainWithOpenWriterIsBounded(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	p := &Command{reader: reader, copied: make(chan error, 1)}
	finished := make(chan struct{})
	go func() {
		_, err := io.Copy(io.Discard, reader)
		p.copied <- err
		close(finished)
	}()
	start := time.Now()
	if err := p.Close(); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("open writer: %v, %v", err, time.Since(start))
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("copy goroutine did not exit")
	}
}
