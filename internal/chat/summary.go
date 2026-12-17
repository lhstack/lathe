package chat

import (
	"context"
	"fmt"
	"time"

	"github.com/cloudwego/eino/components/model"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func (s *Service) SetSessionCompactionSync(ctx context.Context, sessionID string, synchronous bool) error {
	return s.store.SetSessionCompactionSync(ctx, sessionID, synchronous)
}

// summaryModel 是自动和手动压缩共用的入口。与对话模型独立构造，
// 只在确实需要摘要时解析专用配置，不在配置失效时偷偷换用主模型。
func (s *Service) summaryModel(session store.Session, reasoning string, settings store.Settings, manual bool) model.BaseChatModel {
	progress := events.Compacting{SessionID: session.ID, Manual: manual}
	return &agent.SummaryModel{
		Resolve: func(ctx context.Context) (model.BaseChatModel, bool, error) {
			current, err := s.store.GetSession(ctx, session.ID)
			if err != nil {
				return nil, false, err
			}
			providerID, modelID, effort := session.ProviderID, session.ModelID, reasoning
			if current.CompactionProviderID != "" || current.CompactionModelID != "" {
				// 空推理档让 FromStore 采用专用模型自己的默认值，避免跨协议传参。
				providerID, modelID, effort = current.CompactionProviderID, current.CompactionModelID, ""
			}
			creds, _, err := s.credentials(ctx, providerID, modelID, effort)
			if err != nil {
				return nil, false, fmt.Errorf("压缩摘要模型配置无效，请检查会话右栏：%w", err)
			}
			// 两种模式都保留 Anthropic 摘要预算上限，实际请求方式由 SummaryModel 选择。
			creds.NonStreaming = true
			cm, err := provider.NewChatModel(ctx, creds)
			if err != nil {
				return nil, false, fmt.Errorf("初始化压缩摘要模型 %s：%w", creds.ModelName, err)
			}
			progress.Sync = current.CompactionSync
			progress.Model, progress.StartedAt, progress.Runes = creds.ModelName, time.Now().UnixMilli(), 0
			s.reportCompaction(progress)
			return provider.WithRetry(cm, s.modelRetryPolicy(session.ID, settings)), current.CompactionSync, nil
		},
		OnProgress: func(runes int) {
			progress.Runes = runes
			s.reportCompaction(progress)
		},
	}
}

// SessionCompaction 供面板重新挂载时恢复当前进度。快照发布后不再原地修改。
func (s *Service) SessionCompaction(sessionID string) *events.Compacting {
	_, progress := s.RunProgress(sessionID)
	return progress
}

// RunProgress 在同一个锁内读取执行与压缩状态，避免把压缩收尾误认为新对话。
func (s *Service) RunProgress(sessionID string) (bool, *events.Compacting) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.sessions[sessionID]
	if run == nil || run.ended {
		return false, nil
	}
	if run.compacting != nil {
		snapshot := *run.compacting
		return true, &snapshot
	}
	return true, nil
}

func (s *Service) reportCompaction(progress events.Compacting) {
	s.mu.Lock()
	run := s.sessions[progress.SessionID]
	if run != nil {
		run.compacting = &progress
	}
	s.mu.Unlock()
	if run != nil {
		s.emitter.Emit(events.NameAgentCompacting, progress)
	}
}

func (s *Service) finishCompaction(sessionID string) {
	s.mu.Lock()
	run := s.sessions[sessionID]
	if run == nil || run.compacting == nil {
		s.mu.Unlock()
		return
	}
	progress := *run.compacting
	run.compacting = nil
	// 手动压缩单独占用执行槽，不会再发 agent:done。自动压缩后主对话继续。
	if progress.Manual {
		run.ended = true
	}
	s.mu.Unlock()
	progress.Finished = true
	s.emitter.Emit(events.NameAgentCompacting, progress)
}
