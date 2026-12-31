package chat

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/google/uuid"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/shell"
)

// 桌面宿主独有的窗口授权。普通 ControlChat、Web RPC 和项目会话都不接受该权限。
type ControlBashGrant struct {
	ID      string `json:"id"`
	WorkDir string `json:"workDir"`
	Shell   string `json:"shell"`
}

type controlBashWindow struct {
	grant   ControlBashGrant
	model   bashModelKey
	target  commandTarget
	cancel  context.CancelFunc
	done    chan struct{}
	closing bool
}

func (s *Service) EnableControlBash(ctx context.Context, modelID string) (ControlBashGrant, error) {
	model, err := s.controlModelIdentity(ctx, modelID)
	if err != nil {
		return ControlBashGrant{}, err
	}
	target, err := s.bashTarget(ctx)
	if err != nil {
		return ControlBashGrant{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() || s.controlBash != nil {
		return ControlBashGrant{}, errors.New("主控命令已开启或应用正在退出，请先关闭授权")
	}
	grant := ControlBashGrant{ID: uuid.NewString(), WorkDir: target.directory, Shell: target.shellID}
	s.controlBash = &controlBashWindow{grant: grant, model: model, target: target}
	return grant, nil
}

func (s *Service) DisableControlBash(id string) {
	s.mu.Lock()
	window := s.controlBash
	if window == nil || (id != "" && window.grant.ID != id) {
		s.mu.Unlock()
		return
	}
	// 关闭期间保留槽位，让并发退出也等待同一个进程完成回收。
	window.closing = true
	done := window.done
	if window.cancel != nil {
		window.cancel()
	}
	s.mu.Unlock()
	if done != nil {
		<-done
	}
	s.mu.Lock()
	if s.controlBash == window {
		s.controlBash = nil
	}
	s.mu.Unlock()
}

func (s *Service) ControlChatWithBash(ctx context.Context, id string, in ControlRequest) (reply ControlReply, err error) {
	s.mu.Lock()
	window := s.controlBash
	if window == nil || window.closing || window.grant.ID != id || s.closed.Load() {
		s.mu.Unlock()
		return ControlReply{BashRevoked: true}, errors.New("主控 Bash 未开启或授权已失效，请重新开启")
	}
	if window.done != nil {
		s.mu.Unlock()
		return ControlReply{}, errors.New("已有主控命令请求正在执行")
	}
	run, cancel := context.WithCancel(ctx)
	window.cancel, window.done = cancel, make(chan struct{})
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		close(window.done)
		window.done, window.cancel = nil, nil
		reply.BashRevoked = window.closing
		if window.closing && s.controlBash == window {
			s.controlBash = nil
		}
		s.mu.Unlock()
	}()
	return s.controlChat(run, in, window)
}

type bashModelKey struct {
	id, name, providerID, providerName, protocol, baseURL string
}

func (s *Service) controlModelIdentity(ctx context.Context, id string) (bashModelKey, error) {
	m, err := s.store.GetModel(ctx, id)
	if err != nil {
		return bashModelKey{}, fmt.Errorf("主控模型已失效：%w", err)
	}
	p, err := s.store.GetProvider(ctx, m.ProviderID)
	if err != nil {
		return bashModelKey{}, fmt.Errorf("主控供应商已失效：%w", err)
	}
	return bashModelKey{m.ID, m.Name, p.ID, p.Name, config.Protocol(p.Protocol), p.BaseURL}, nil
}

func (s *Service) bashTarget(ctx context.Context) (commandTarget, error) {
	_, dir, err := s.controlWorkDir(ctx)
	if err != nil {
		return commandTarget{}, err
	}
	return s.commandTargetForDir(ctx, dir)
}

// 命令、生成输出和共享文件读取使用同一个默认目录快照。读文件不依赖 Shell 可用。
func (s *Service) controlWorkDir(ctx context.Context) (dir, real string, err error) {
	dir, err = s.createWorkDirSnapshot(ctx, "")
	if err != nil {
		return "", "", err
	}
	real, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", fmt.Errorf("主控工作目录已失效：%w", err)
	}
	return dir, real, nil
}

func (s *Service) commandTargetForDir(ctx context.Context, dir string) (commandTarget, error) {
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return commandTarget{}, fmt.Errorf("无法读取主控命令环境：%w", err)
	}
	program, effective, err := shell.ResolveEffective(settings.CommandShell)
	if err != nil {
		return commandTarget{}, fmt.Errorf("无法使用命令环境：%w", err)
	}
	return commandTarget{dir, effective.ID, program.Program}, nil
}

// 每次执行都使用当前模型和命令环境核对窗口授权，不按工具调用次数授权。
func (s *Service) controlBashApprover(window *controlBashWindow) agent.Approver {
	return func(ctx context.Context, req agent.ApprovalRequest) (agent.Decision, error) {
		if req.ToolName != "bash" || req.Policy != agent.PolicyExec {
			return agent.Decision{}, errControlAction
		}
		if window == nil {
			return agent.Decision{Reason: "本轮没有主控命令授权，未执行命令"}, nil
		}
		model, err := s.controlModelIdentity(ctx, window.model.id)
		if err != nil {
			return agent.Decision{}, err
		}
		if err := s.checkControlBash(ctx, window, model); err != nil {
			return agent.Decision{}, err
		}
		return s.approver.request(ctx, "", config.ApprovalFullAuto, req)
	}
}

func (s *Service) checkControlBash(ctx context.Context, window *controlBashWindow, model bashModelKey) error {
	target, err := s.bashTarget(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.controlBash != window || window.closing || s.closed.Load() {
		return errors.New("主控 Bash 授权已失效，请重新开启")
	}
	if err != nil || target != window.target || model != window.model {
		window.closing = true
		if err != nil {
			return fmt.Errorf("主控命令环境不可用，请重新开启 Bash：%w", err)
		}
		return errors.New("主控模型、供应商或命令环境已变更，请重新开启 Bash")
	}
	return nil
}
