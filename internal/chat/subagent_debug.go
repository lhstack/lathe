package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"lathe/internal/events"
	"lathe/internal/store"
	"lathe/internal/subagent"
)

// 调试入口不接受工作目录、模型、工具授权或历史附件路径。
type SubagentDebugRequest struct {
	AgentID string       `json:"agentId"`
	Prompt  string       `json:"prompt"`
	Files   []Attachment `json:"files"`
}

func (s *Service) StartSubagentDebug(ctx context.Context, sessionID string, req SubagentDebugRequest) (events.Subagent, error) {
	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.Prompt == "" && len(req.Files) == 0 {
		return events.Subagent{}, errors.New("请输入调试任务或添加附件")
	}
	metadata, err := inspectAttachments(req.Files)
	if err != nil {
		return events.Subagent{}, err
	}
	def, err := s.debugDefinition(ctx, sessionID, req.AgentID)
	if err != nil {
		return events.Subagent{}, err
	}
	if len(metadata) != 0 {
		policy, err := s.selectedCodexMedia(ctx, def.ProviderID, def.ModelID)
		if err != nil {
			return events.Subagent{}, err
		}
		if err := policy.validate(metadata); err != nil {
			return events.Subagent{}, err
		}
	}
	s.mu.Lock()
	if run := s.sessions[sessionID]; s.closed.Load() || (run != nil && run.deleting) {
		s.mu.Unlock()
		return events.Subagent{}, errors.New("会话正在删除或服务已关闭")
	}
	if s.debugDone[sessionID] != nil {
		s.mu.Unlock()
		return events.Subagent{}, errors.New("当前会话已有子代理调试，请先取消或等待结束")
	}
	s.debugDone[sessionID] = make(chan struct{})
	run := func(runCtx context.Context, progress *subagent.Progress) (string, error) {
		defer s.finishSubagentDebug(sessionID)
		// 不保留无界的最终结果，也不把它投递给父会话。界面仅消费 Progress。
		return "", s.runSubagentDebug(runCtx, progress, def, req)
	}
	progress, _ := s.debugSubagents.Start(ctx, subagent.Request{
		SessionID: sessionID, AgentID: def.ID, AgentName: def.Name, Prompt: req.Prompt,
	}, run, func(view events.Subagent) {
		if !s.closed.Load() {
			s.emitter.Emit(events.NameSubagentDebug, view)
		}
	})
	s.mu.Unlock()
	progress.Show()
	view, visible := progress.Snapshot()
	if !visible {
		return events.Subagent{}, errors.New("调试已被清理，请重新打开调试窗口")
	}
	return view, nil
}

// 手动调试按定义 ID 选目标。会话勾选和 run_subagent 开关只限制主助手调用，
// 调试自身的工具和审批仍由 runSubAgentInput 按原会话与定义装配。
func (s *Service) debugDefinition(ctx context.Context, sessionID, agentID string) (store.SubAgent, error) {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return store.SubAgent{}, fmt.Errorf("请先选择有效会话：%w", err)
	}
	def, err := s.store.GetSubAgent(ctx, agentID)
	if err != nil {
		return store.SubAgent{}, fmt.Errorf("读取调试目标失败，请刷新子代理列表：%w", err)
	}
	return def, nil
}

func (s *Service) runSubagentDebug(ctx context.Context, progress *subagent.Progress, def store.SubAgent, req SubagentDebugRequest) (err error) {
	// 登记任务之后再读会话，避免删除会话期间仍以旧目录执行。
	workDir, err := s.effectiveWorkDir(ctx, progress.SessionID())
	if err != nil {
		return err
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return err
	}
	batch := outgoingAttachments{service: s, sessionID: progress.SessionID(), workDir: workDir}
	defer func() { err = errors.Join(err, batch.remove()) }()
	files, err := batch.save(ctx, req.Files)
	if err != nil {
		return err
	}
	_, err = s.runSubAgentInput(ctx, def, workDir, settings.CommandShell, req.Prompt, settings, progress, files)
	return err
}

func (s *Service) finishSubagentDebug(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.debugDone[sessionID])
	delete(s.debugDone, sessionID)
}

// SubagentDebugRuns 只回读该会话仍保留的有界快照，不读取聊天记录。
func (s *Service) SubagentDebugRuns(ctx context.Context, sessionID string) ([]events.Subagent, error) {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return nil, err
	}
	var runs []events.Subagent
	for _, progress := range s.debugSubagents.Runs(sessionID) {
		if view, visible := progress.Snapshot(); visible {
			runs = append(runs, view)
		}
	}
	return runs, nil
}

func (s *Service) StopSubagentDebug(ctx context.Context, sessionID, id string) error {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return err
	}
	accepted, err := s.debugSubagents.StopBackground(sessionID, id, true)
	if err != nil {
		return fmt.Errorf("本会话中找不到该调试任务：%w", err)
	}
	if !accepted {
		return errors.New("调试已结束或正在取消，请刷新调试窗口")
	}
	return nil
}

// DeleteSubagentDebugRuns 单条删除与清空都只接受用户确认时选定的记录 ID。
func (s *Service) DeleteSubagentDebugRuns(ctx context.Context, sessionID, agentID string, ids []string) ([]events.Subagent, error) {
	if _, err := s.store.GetSession(ctx, sessionID); err != nil {
		return nil, fmt.Errorf("请先选择有效会话：%w", err)
	}
	if agentID == "" || len(ids) == 0 {
		return nil, errors.New("请选择要删除的子代理调试记录")
	}
	removed, err := s.debugSubagents.DeleteFinishedRuns(sessionID, agentID, ids)
	if errors.Is(err, subagent.ErrRunning) {
		return nil, fmt.Errorf("调试仍在运行，请先取消或等待结束：%w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("找不到该子代理的调试记录，请重新打开调试窗口：%w", err)
	}
	return removed, nil
}
