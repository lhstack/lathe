package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"lathe/internal/store"
)

var errStaleAsk = errors.New("这次提问已经结束或不存在，请刷新后重试")

// 同一批并行提问共享会话快照。调用者持有 asker.mu，不保存已经结束的批次。
func (a *asker) addPending(ctx context.Context, id string, item store.SessionAsk) error {
	group, err := a.store.SessionAsks(ctx, id)
	if err != nil {
		return fmt.Errorf("读取待回答问题失败：%w", err)
	}
	if len(group) > 0 && group[0].InputID != item.InputID {
		return errStaleAsk
	}
	if err := a.store.SaveSessionAsks(ctx, id, append(group, item)); err != nil {
		return fmt.Errorf("保存提问失败：%w", err)
	}
	return nil
}

func (a *asker) finishPending(ctx context.Context, id, requestID, answer string) error {
	group, err := a.store.SessionAsks(ctx, id)
	if err != nil {
		return fmt.Errorf("读取待回答问题失败：%w", err)
	}
	i := pendingIndex(group, requestID)
	if i < 0 {
		return errStaleAsk
	}
	if answer == "" {
		group = slices.Delete(group, i, i+1)
	} else {
		group[i].Answer = answer
	}
	if !waiting(group) {
		group = nil
	}
	if err := a.store.SaveSessionAsks(ctx, id, group); err != nil {
		return fmt.Errorf("更新提问失败：%w", err)
	}
	return nil
}

func pendingIndex(group []store.SessionAsk, requestID string) int {
	return slices.IndexFunc(group, func(q store.SessionAsk) bool { return q.RequestID == requestID && q.Answer == "" })
}
func waiting(group []store.SessionAsk) bool {
	return slices.ContainsFunc(group, func(q store.SessionAsk) bool { return q.Answer == "" })
}

// 恢复请求不重建等待通道。最后一个答案到齐后只续调模型，不再调用原来的工具。
func (s *Service) answerAfterRestart(ctx context.Context, requestID, answer string) error {
	if s.store == nil || !strings.HasPrefix(requestID, "ask-") {
		return errStaleAsk
	}
	id, err := s.store.SessionForAsk(ctx, requestID)
	if errors.Is(err, store.ErrNotFound) {
		return errStaleAsk
	}
	if err != nil {
		return fmt.Errorf("定位待回答问题失败：%w", err)
	}
	// 部分回答不启动或结束执行槽，避免空闲事件关闭其余提问。
	s.asker.mu.Lock()
	if s.asker.closing || s.IsRunning(id) {
		s.asker.mu.Unlock()
		return errors.New("会话正在执行或关闭")
	}
	group, err := s.store.SessionAsks(ctx, id)
	if err != nil {
		s.asker.mu.Unlock()
		return fmt.Errorf("读取待回答问题失败：%w", err)
	}
	i := pendingIndex(group, requestID)
	if i < 0 {
		s.asker.mu.Unlock()
		return errStaleAsk
	}
	previous := slices.Clone(group)
	group[i].Answer = answer
	if waiting(group) {
		err := s.store.AnswerSessionAsk(ctx, id, previous, group)
		s.asker.mu.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return errStaleAsk
		}
		if err != nil {
			return fmt.Errorf("保存回答失败：%w", err)
		}
		return nil
	}
	opts := TurnOptions{NativeTools: group[i].NativeTools}
	runCtx, err := s.claimRunWithOptions(ctx, id, &opts, nil)
	s.asker.mu.Unlock()
	if err != nil {
		return err
	}
	launched := false
	defer func() {
		if !launched {
			s.finishRun(id, context.WithoutCancel(ctx))
		}
	}()

	session, err := s.store.GetSession(runCtx, id)
	if err != nil {
		return err
	}
	if session.ModelID != group[i].ModelID {
		return errors.New("会话模型已改变，请切回原模型再回答")
	}
	summary, err := s.store.LoadSummary(runCtx, id)
	if err != nil {
		return err
	}
	messages, err := s.store.ListMessagesAfter(runCtx, id, summary.CoveredUntil())
	if err != nil {
		return err
	}
	input, assistant, results, err := applyAnswers(messages, group)
	if err != nil {
		return err
	}
	for _, result := range results {
		if result.Seq == 0 {
			messages = append(messages, result)
		}
	}
	history, err := s.replayMessages(runCtx, id, summary, messages)
	if err != nil {
		return err
	}
	prepared, err := s.resolveTurnModel(runCtx, session, group[i].Reasoning, opts.tools())
	if err != nil {
		return err
	}
	if err := s.initTurnModel(runCtx, id, prepared); err != nil {
		return err
	}
	if err := s.store.ResumeAsks(runCtx, assistant, previous, results, interruptedToolResult); err != nil {
		return fmt.Errorf("恢复问答失败：%w", err)
	}
	s.setActiveInput(input)
	s.emitQueue(id, false)
	launched = true
	s.launch(runCtx, session, prepared.creds.Reasoning, "", history, input, opts, prepared)
	return nil
}

// 只处理原轮末尾的工具组。别轮同名调用、已正常结束的结果一律不能被覆盖。
func applyAnswers(messages []store.Message, group []store.SessionAsk) (input, assistant store.Message, changes []store.Message, err error) {
	i := len(messages) - 1
	for i >= 0 && messages[i].Role == "tool" {
		i--
	}
	if i < 0 || messages[i].Role != "assistant" {
		return input, assistant, nil, errStaleAsk
	}
	for j := i - 1; j >= 0; j-- {
		if messages[j].Role == "user" || messages[j].Role == store.RoleTask {
			input = messages[j]
			break
		}
	}
	if input.ID == "" {
		return input, assistant, nil, errStaleAsk
	}
	messages[i].Stopped = false
	assistant = messages[i]
	answers := map[string]string{}
	for _, q := range group {
		if q.InputID != input.ID || q.CallID == "" || q.Answer == "" {
			return input, assistant, nil, errStaleAsk
		}
		answers[q.CallID] = "用户的回答：" + q.Answer
	}
	for _, row := range pairedTools(assistant, messages[i+1:]) {
		text, ok := answers[row.ToolCallID]
		if ok {
			if row.ToolName != "ask_user" || (row.ID != "" && row.Content != interruptedToolResult && row.Content != text) {
				return input, assistant, nil, errStaleAsk
			}
			delete(answers, row.ToolCallID)
			if row.Content == text {
				continue
			}
			row.Content = text
		} else if row.ID != "" {
			continue
		}
		if row.ID == "" {
			row.ID = uuid.NewString()
		} else {
			for j := i + 1; j < len(messages); j++ {
				if messages[j].ID == row.ID {
					messages[j] = row
					break
				}
			}
		}
		changes = append(changes, row)
	}
	if len(answers) > 0 {
		return input, assistant, nil, errStaleAsk
	}
	return input, assistant, changes, nil
}
