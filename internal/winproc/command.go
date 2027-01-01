package winproc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

const (
	terminationWait = 2 * time.Second
	drainWait       = 300 * time.Millisecond
)

var (
	ErrTreeBind    = errors.New("无法绑定命令进程树")
	ErrWaitTimeout = errors.New("终止命令后等待进程退出超时")
)

// Command 独占子进程、进程树和合并的输出管道。调用方串行调用 Kill 和 Close。
// 不把 io.Writer 直接交给 exec.Cmd，否则孙进程继承写端会阻塞 Wait。
type Command struct {
	process  *os.Process
	tree     *Tree
	exited   chan Exit
	finished chan struct{}
	reader   *os.File
	copied   chan error
	stderr   *Command // Only the pipe fields are used for separate stderr capture.
}

// Exit 由唯一调用 Wait 的协程发布；等待超时后不能并发访问 cmd.ProcessState。
type Exit struct {
	Code int
	Err  error
}

func StartCommand(cmd *exec.Cmd, output io.Writer) (*Command, error) {
	return startCommand(cmd, output, AttachTree)
}

// StartCommandStreams keeps stderr distinct for callers that need the exit code
// and both output streams. The original merged-output API keeps its ordering.
func StartCommandStreams(cmd *exec.Cmd, stdout, stderr io.Writer) (*Command, error) {
	return startStreams(cmd, stdout, stderr, AttachTree)
}

func startCommand(cmd *exec.Cmd, output io.Writer, attach func(*exec.Cmd) (*Tree, error)) (*Command, error) {
	return startStreams(cmd, output, nil, attach)
}

func startStreams(cmd *exec.Cmd, output, stderr io.Writer, attach func(*exec.Cmd) (*Tree, error)) (*Command, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("创建命令输出管道失败：%w", err)
	}
	cmd.Stdout, cmd.Stderr = write, write
	var errRead, errWrite *os.File
	if stderr != nil {
		errRead, errWrite, err = os.Pipe()
		if err != nil {
			_ = read.Close()
			_ = write.Close()
			return nil, fmt.Errorf("创建错误输出管道失败：%w", err)
		}
		cmd.Stderr = errWrite
	}
	Hide(cmd)
	SetProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = read.Close()
		_ = write.Close()
		if errRead != nil {
			_ = errRead.Close()
			_ = errWrite.Close()
		}
		return nil, fmt.Errorf("启动命令失败：%w", err)
	}
	tree, bindErr := attach(cmd)
	_ = write.Close()
	p := &Command{process: cmd.Process, tree: tree, exited: make(chan Exit, 1), finished: make(chan struct{}), reader: read, copied: make(chan error, 1)}
	if errRead != nil {
		_ = errWrite.Close()
		p.stderr = &Command{reader: errRead, copied: make(chan error, 1)}
		go func() { _, err := io.Copy(stderr, errRead); p.stderr.copied <- err }()
	}
	go func() {
		_, err := io.Copy(output, read)
		p.copied <- err
	}()
	go func() {
		err := cmd.Wait()
		close(p.finished)
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		p.exited <- Exit{Code: code, Err: err}
	}()
	if bindErr != nil {
		killErr := p.killLeader()
		exit := p.WaitKilled()
		var waitErr error
		if errors.Is(exit.Err, ErrWaitTimeout) {
			waitErr = exit.Err
		}
		return nil, errors.Join(fmt.Errorf("%w：%w", ErrTreeBind, bindErr), killErr, waitErr, p.Close())
	}
	return p, nil
}

// Done 只发布一次。正常退出后仍须 Kill 清除继承管道或占用端口的子孙。
func (p *Command) Done() <-chan Exit { return p.exited }

// Exited 不消费退出结果，避免收到迟到的停止请求时把自然结束改为手动停止。
func (p *Command) Exited() bool {
	select {
	case <-p.finished:
		return true
	default:
		return false
	}
}

func (p *Command) Kill() error {
	if p.tree.IsZero() {
		return errors.Join(errors.New("命令进程树句柄不可用"), p.killLeader())
	}
	if err := p.tree.Kill(); err != nil {
		return errors.Join(fmt.Errorf("终止进程树失败，可能仍有子进程：%w", err), p.killLeader())
	}
	return nil
}

func (p *Command) killLeader() error {
	if err := p.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("终止主进程失败：%w", err)
	}
	return nil
}

// WaitKilled 在发出树杀后调用；即使操作系统未及时响应，Wait 仍由原协程负责回收。
func (p *Command) WaitKilled() Exit {
	select {
	case exit := <-p.exited:
		return exit
	case <-time.After(terminationWait):
	}
	err := p.killLeader()
	select {
	case exit := <-p.exited:
		return exit
	case <-time.After(terminationWait):
		return Exit{Code: -1, Err: errors.Join(ErrWaitTimeout, err)}
	}
}

func (p *Command) Close() error {
	err := errors.Join(p.tree.Close(), p.drainOutput())
	if p.stderr != nil {
		err = errors.Join(err, p.stderr.drainOutput())
	}
	return err
}

func (p *Command) drainOutput() error {
	select {
	case err := <-p.copied:
		return errors.Join(err, p.reader.Close())
	case <-time.After(drainWait):
		// 某些系统关闭阻塞中的管道也要等待 I/O；不能让它拖住对话。
		closed := make(chan error, 1)
		go func() {
			closeErr := p.reader.Close()
			copyErr := <-p.copied
			if errors.Is(copyErr, os.ErrClosed) {
				copyErr = nil
			}
			closed <- errors.Join(closeErr, copyErr)
		}()
		select {
		case err := <-closed:
			return errors.Join(errors.New("命令输出管道未及时结束，输出可能不完整"), err)
		case <-time.After(drainWait):
			return errors.New("关闭命令输出管道超时")
		}
	}
}
