package chat

import (
	"context"
	"errors"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/provider"
)

// reasoningClock 只由主模型持有，所有状态与执行槽共用 Service.mu。重做会复用
// userSeq，所以界面指令和流回调都用 RunID 核对目标。没有本地截止或续期定时器。
type reasoningClock struct {
	service *Service
	state   events.PersistentReasoning
	before  *events.PersistentReasoning // 当前尝试之前，已被成功的工具链确认的状态
	closed  bool
}

var errClockChanged = errors.New("本轮持久化推理已结束或发生变化，请查看当前会话状态")

// RenewPersistentReasoning 只登记意向。传入界面看到的截止点也能拦住另一窗口
// 在上一次续期已经生效之后才到达的重复操作。到点后仍允许随工具结果续期。
func (s *Service) RenewPersistentReasoning(id string, runID uint64, deadline string) error {
	return s.changeClock(id, runID, func(c *reasoningClock) error {
		state := &c.state
		if state.Deadline == "" || state.Deadline != deadline || state.Status == "finishing" {
			return errClockChanged
		}
		if state.Renewal == "queued" || state.Renewal == "submitted" {
			return errors.New("已申请续期，请等待工具返回和服务端确认")
		}
		state.Renewal = "queued"
		return nil
	})
}

// StopPersistentReasoning 与普通停止共用取消语义，但旧卡片不能停止排队接手的新一轮。
func (s *Service) StopPersistentReasoning(id string, runID uint64) error {
	var cancel context.CancelFunc
	err := s.changeClock(id, runID, func(c *reasoningClock) error {
		cancel = s.markStoppedLocked(id)
		c.state.Status = "stopping"
		return nil
	})
	if cancel != nil {
		cancel()
	}
	return err
}

func (s *Service) changeClock(id string, runID uint64, change func(*reasoningClock) error) error {
	s.mu.Lock()
	run, c := s.sessions[id], s.clocks[id]
	if runID == 0 || run == nil || run.target.RunID != runID || run.ended || run.stopped || run.sealed || c == nil || c.closed || c.state.RunID != runID {
		s.mu.Unlock()
		return errClockChanged
	}
	previous := c.state
	err := change(c)
	changed := previous != c.state
	if changed {
		s.queueRevision++
	}
	s.mu.Unlock()
	if changed {
		s.emitQueue(id, false)
	}
	return err
}

func (c *reasoningClock) start() {
	s, id := c.service, c.state.SessionID
	s.mu.Lock()
	run := s.sessions[id]
	if run == nil || run.stopped || run.target.RunID == 0 {
		s.mu.Unlock()
		return
	}
	c.state.RunID = run.target.RunID
	c.state.Status = "running"
	s.clocks[id] = c
	s.queueRevision++
	s.mu.Unlock()
	s.emitQueue(id, false)
}

// 已取消或已交接的执行不再接收供应商事件。
func (c *reasoningClock) update(change func(*events.PersistentReasoning)) {
	_ = c.service.changeClock(c.state.SessionID, c.state.RunID, func(clock *reasoningClock) error {
		change(&clock.state)
		return nil
	})
}

func (c *reasoningClock) Begin() (renew bool) {
	c.update(func(state *events.PersistentReasoning) {
		// 同一请求断流重试：丢弃失败尝试的时钟预览，按相同输入重发一次变更。
		// 若此前尚未提交，保留用户在流式等待期间刚登记的意向。
		if c.before != nil {
			state.Deadline, state.Reason = c.before.Deadline, c.before.Reason
			state.Status = c.before.Status
			if state.Renewal != "queued" {
				state.Renewal = c.before.Renewal
			}
		} else if state.Status == "finishing" {
			// 最终回答后追加的用户输入由服务端另开时钟，不沿用旧期限。
			state.Deadline, state.Reason, state.Renewal = "", "", ""
			state.Status = "running"
		}
		c.before = new(*state)
		// 只有本轮主模型的 Complete(true) 会进入 tools；下一次主请求就是
		// 该批次的续跑，即便工具结果已被交接摘要替换或末尾追加了引导。
		renew = state.Status == "tools" && state.Renewal == "queued"
		if renew {
			state.Renewal = "submitted"
		}
		state.Status = "running"
	})
	return renew
}

func (c *reasoningClock) Observe(deadline, reason string) {
	c.update(func(state *events.PersistentReasoning) {
		state.Deadline, state.Reason = deadline, reason
		if reason == "updated" && state.Renewal == "submitted" {
			state.Renewal = "confirmed"
		}
	})
}

func (c *reasoningClock) Complete(hasTools bool) {
	c.update(func(state *events.PersistentReasoning) {
		c.before = nil
		if state.Renewal == "submitted" {
			state.Renewal = "unconfirmed"
		}
		state.Status = "finishing"
		if hasTools {
			state.Status = "tools"
		}
	})
}

func (s *Service) clockSnapshotLocked(id string) *events.PersistentReasoning {
	if c := s.clocks[id]; c != nil {
		return new(c.state)
	}
	return nil
}

func (s *Service) finishClockLocked(id string, stopped bool, err error) *events.PersistentReasoning {
	c := s.clocks[id]
	if c == nil {
		return nil
	}
	c.closed, c.before = true, nil
	switch c.state.Renewal {
	case "queued":
		c.state.Renewal = "unused"
	case "submitted":
		c.state.Renewal = "unconfirmed"
	}
	switch {
	case stopped:
		c.state.Status = "stopped"
	case errors.Is(err, provider.ErrResponsesReasoningDeadline) && !errors.Is(err, agent.ErrAutoSummary):
		c.state.Status = "expired"
	case err != nil:
		c.state.Status = "failed"
	default:
		c.state.Status = "completed"
	}
	return new(c.state)
}
