package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/shell"
	"lathe/internal/tools"
)

// RequestControlCommand 仅供用户表单发起，不注册给模型。借用目标会话的执行槽与
// 后台命令管理器，但既没有虚构的轮首，也不把工具结果投递给对话模型。
// 返回 true 仅代表启动成功，最终结果以后台任务事件为准。
func (s *Service) RequestControlCommand(ctx context.Context, id, command string) (bool, error) {
	command = strings.TrimSpace(command)
	if id == "" || command == "" || len(command) > 3000 || strings.ContainsRune(command, 0) {
		return false, errors.New("请选择会话并输入不超过 3000 字节的有效命令")
	}
	if _, err := s.store.GetSession(ctx, id); err != nil {
		return false, fmt.Errorf("目标会话不可用：%w", err)
	}
	run, err := s.claimRun(ctx, id)
	if err != nil {
		return false, err
	}
	defer s.finishRun(id, context.WithoutCancel(ctx))
	s.emitQueue(id, false)
	target, err := s.controlCommandTarget(run, id)
	if err != nil {
		return false, err
	}
	available := tools.BackgroundTools(target.directory, target.shellID, s.processManagerFor(id), nil)
	index := slices.IndexFunc(available, func(t agent.Tool) bool { return t.Name == "run_command_background" && t.Policy == agent.PolicyExec })
	if index < 0 {
		return false, errors.New("后台命令工具不可用")
	}
	args, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		return false, fmt.Errorf("无法编码命令：%w", err)
	}
	approve := func(ctx context.Context, req agent.ApprovalRequest) (agent.Decision, error) {
		req.Once = true
		req.Arguments = fmt.Sprintf("主控中心 · 后台命令，仅此一次\n会话：%s\n工作目录：%q\nShell：%s\n%s", id, target.directory, target.shellID, req.Arguments)
		if len(req.Arguments) > maxAuditArguments {
			return agent.Decision{}, errors.New("命令与路径过长，无法完整展示和审计")
		}
		wait, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		decision, err := s.approver.request(wait, id, config.ApprovalSuggest, req)
		if err != nil || !decision.Approved {
			return decision, err
		}
		current, err := s.controlCommandTarget(ctx, id)
		if err != nil {
			return agent.Decision{}, err
		}
		if current != target {
			return agent.Decision{}, errors.New("审批期间目录或命令环境已变更，请重新申请")
		}
		return decision, nil
	}
	result, err := agent.InvokeOnce(run, available[index], string(args), approve)
	if err != nil {
		return false, fmt.Errorf("后台命令请求未完成：%w", err)
	}
	if result.Err != nil {
		return false, fmt.Errorf("后台命令启动失败：%w", result.Err)
	}
	return !result.Denied, nil
}

type commandTarget struct{ directory, shellID, program string }

func (s *Service) controlCommandTarget(ctx context.Context, id string) (commandTarget, error) {
	prefs, err := s.sessionPreferences(ctx, id)
	if err != nil {
		return commandTarget{}, fmt.Errorf("无法读取会话工具权限：%w", err)
	}
	if slices.Contains(prefs.DisabledTools, "run_command_background") {
		return commandTarget{}, errors.New("目标会话已禁用后台命令工具")
	}
	dir, err := s.effectiveWorkDir(ctx, id)
	if err != nil {
		return commandTarget{}, err
	}
	if !filepath.IsAbs(dir) {
		return commandTarget{}, errors.New("会话没有有效的工作目录")
	}
	dir, err = s.createWorkDirSnapshot(ctx, dir)
	if err != nil {
		return commandTarget{}, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return commandTarget{}, fmt.Errorf("工作目录已失效：%w", err)
	}
	settings, err := s.store.LoadSettings(ctx)
	if err != nil {
		return commandTarget{}, fmt.Errorf("读取命令环境失败：%w", err)
	}
	program, effective, err := shell.ResolveEffective(settings.CommandShell)
	if err != nil {
		return commandTarget{}, fmt.Errorf("无法使用命令环境：%w", err)
	}
	return commandTarget{dir, effective.ID, program.Program}, nil
}
