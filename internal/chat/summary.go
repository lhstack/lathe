package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// 与工具、任务通知和引导走同一条迭代器。生产端必须等前面的工具全部落库，
// 并收到摘要提交回执，才可以继续发主请求。取消后消费端也不会阻塞。
type summaryCommit struct {
	text  string
	reply chan error
}

func commitAutoSummary(ctx context.Context, text string) error {
	commit := summaryCommit{text: text, reply: make(chan error, 1)}
	if err := adk.SendEvent(ctx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: commit}}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-commit.reply:
		return err
	}
}

func (s *Service) SetSessionCompactionSync(ctx context.Context, sessionID string, synchronous bool) error {
	return s.store.SetSessionCompactionSync(ctx, sessionID, synchronous)
}

// summaryModel 是自动和手动压缩共用的入口。与对话模型独立构造，
// 只在确实需要摘要时解析专用配置，不在配置失效时偷偷换用主模型。
func (s *Service) summaryModel(session store.Session, reasoning string, settings store.Settings, manual bool, trace *requestTrace) model.BaseChatModel {
	progress := events.Compacting{SessionID: session.ID, Manual: manual}
	report := func(runes, reasoning int) {
		// 最终消费可能重放探读过的块，不能累加两遍或倒退。
		if runes <= progress.Runes && reasoning <= progress.ReasoningRunes {
			return
		}
		progress.Runes = max(progress.Runes, runes)
		progress.ReasoningRunes = max(progress.ReasoningRunes, reasoning)
		s.reportCompaction(progress)
	}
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
			// 摘要中间件统一调用 Generate，但只有同步模式实际发送非流式请求。
			creds.NonStreaming = current.CompactionSync
			creds.Compaction = true
			policy := s.modelRetryPolicy(session.ID, settings)
			s.trackRequests(&policy, trace, providerID, creds)
			cm, err := s.newSessionModel(ctx, creds, session.ID, "summary")
			if err != nil {
				return nil, false, fmt.Errorf("初始化压缩摘要模型 %s：%w", creds.ModelName, err)
			}
			progress.Sync, progress.Model = current.CompactionSync, creds.ModelName
			policy, preview := summaryRetryPolicy(policy, report)
			onAttempt := policy.OnAttempt
			policy.OnAttempt = func(attempt int) {
				onAttempt(attempt)
				progress.AttemptStartedAt = time.Now().UnixMilli()
				if attempt == 1 {
					progress.StartedAt = progress.AttemptStartedAt
				}
				progress.Attempt, progress.WaitingRetry = attempt, false
				progress.Runes, progress.ReasoningRunes = 0, 0
				s.reportCompaction(progress)
			}
			onRetry := policy.OnRetry
			policy.OnRetry = func(attempt, max int, cause error, wait time.Duration) {
				// 等待期间仍属于刚失败的请求。取消等待不能多报一次实际请求。
				progress.WaitingRetry = true
				progress.Runes, progress.ReasoningRunes = preview.Runes, preview.ReasoningRunes
				s.reportCompaction(progress)
				onRetry(attempt, max, cause, wait)
			}
			return provider.WithRetry(cm, policy), current.CompactionSync, nil
		},
		OnProgress: report,
	}
}

// 子代理用本任务选定的模型快照生成摘要，不读主会话的专用模型，也不发布主会话事件。
func (s *Service) subAgentSummaryModel(creds provider.Credentials, taskID string, base provider.RetryPolicy) model.BaseChatModel {
	creds.Compaction = true
	return &agent.SummaryModel{Resolve: func(ctx context.Context) (model.BaseChatModel, bool, error) {
		cm, err := s.newSessionModel(ctx, creds, taskID, "summary")
		if err != nil {
			return nil, false, fmt.Errorf("初始化子代理摘要模型 %s：%w", creds.ModelName, err)
		}
		policy, _ := summaryRetryPolicy(base, nil)
		return provider.WithRetry(cm, policy), creds.NonStreaming, nil
	}}
}

// 每次压缩独立分配重试目标和计数。摘要不能沿用对话预览，否则会把交接内容发给用户。
func summaryRetryPolicy(policy provider.RetryPolicy, report func(int, int)) (provider.RetryPolicy, *agent.SummaryProgress) {
	policy.OnPreview = nil
	policy.PreserveOutputLimit = true
	policy.RetryInput = retrySummaryInput()
	var preview agent.SummaryProgress
	policy.CheckComplete = preview.Validate
	onAttempt := policy.OnAttempt
	policy.OnAttempt = func(attempt int) {
		preview = agent.SummaryProgress{}
		if onAttempt != nil {
			onAttempt(attempt)
		}
	}
	policy.CheckOutput = func(chunk *schema.Message) error {
		_, changed := preview.Add(chunk)
		if err := preview.CheckOutputLimit(chunk); err != nil {
			return err
		}
		if changed && report != nil {
			report(preview.Runes, preview.ReasoningRunes)
		}
		return nil
	}
	return policy, &preview
}

// Eino 的默认摘要输入是系统指令、待压缩历史、最后一条摘要指令。
// 仅供应商报告输出截断时收紧提示词，完整的长摘要和普通网络错误不触发缩短。
func retrySummaryInput() func([]*schema.Message, error) []*schema.Message {
	target := agent.SummaryTargetRunes
	return func(input []*schema.Message, cause error) []*schema.Message {
		limit := errors.Is(cause, provider.ErrResponsesOutputLimit) || errors.Is(cause, agent.ErrSummaryOutputLimit)
		if !limit || len(input) < 3 {
			return input
		}
		last := len(input) - 1
		if input[last] == nil || input[last].Role != schema.User {
			return input
		}
		target = max(512, target/2)
		out := slices.Clone(input)
		out[last] = schema.UserMessage(agent.SummaryInstruction(target))
		return out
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
	return s.runProgressLocked(sessionID)
}

func (s *Service) runProgressLocked(sessionID string) (bool, *events.Compacting) {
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
	// 手动压缩单独占用执行槽，自动压缩由主回合的 agent:done 结算。
	if progress.Manual {
		run.ended = true
	}
	s.mu.Unlock()
	progress.Finished = true
	s.emitter.Emit(events.NameAgentCompacting, progress)
}
