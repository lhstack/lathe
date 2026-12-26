package chat

import (
	"context"
	"errors"
	"time"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/provider"
)

const (
	turnBudget            = 24 * time.Hour
	budgetRefreshInterval = 12 * time.Hour
)

// 每个主回合一个实例。重做可能复用 userSeq，时钟、工具和卡片都核对 RunID。
// 状态与会话执行槽共用 Service.mu。时间预算只提示模型，不是宿主超时。
type reasoningClock struct {
	service  *Service
	state    events.PersistentReasoning
	now      func() time.Time
	anchor   time.Time
	activity chan struct{}
	closed   bool
}

var errClockChanged = errors.New("本轮持久化推理已结束或发生变化，请查看当前会话状态")

func newReasoningClock(s *Service, id string) *reasoningClock {
	return &reasoningClock{service: s, state: events.PersistentReasoning{SessionID: id}, now: time.Now, activity: make(chan struct{})}
}

// 刷新只改变本轮预算，下一次请求携带新截止点，不额外发起模型调用。
func (s *Service) RenewPersistentReasoning(id string, runID uint64, deadline string) error {
	return s.changeClock(id, runID, func(c *reasoningClock) error {
		state := &c.state
		if state.Deadline == "" || state.Deadline != deadline || state.Status == "finishing" {
			return errClockChanged
		}
		c.refreshLocked(c.now(), "manual")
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
	c.refreshLocked(c.now(), "turn_start")
	s.clocks[id] = c
	s.queueRevision++
	s.mu.Unlock()
	s.emitQueue(id, false)
}

func (c *reasoningClock) refreshLocked(now time.Time, reason string) {
	c.anchor = now.UTC()
	c.state.Deadline = now.Add(turnBudget).UTC().Format(time.RFC3339Nano)
	c.state.Reason = reason
}

// 每次主请求（包括重试）检查实际经过的时间，不从压缩后输入或服务端输出推断。
func (c *reasoningClock) Begin() (provider.TurnTime, error) {
	var budget provider.TurnTime
	err := c.service.changeClock(c.state.SessionID, c.state.RunID, func(clock *reasoningClock) error {
		now := clock.now().UTC()
		if now.Sub(clock.anchor) >= budgetRefreshInterval {
			clock.refreshLocked(now, "automatic")
		}
		clock.state.Status = "running"
		// 无状态请求每次只带一条最新的秒级时间提醒，不累积旧时间，也不启动轮询。
		budget = provider.TurnTime{Current: now.Truncate(time.Second), Deadline: clock.anchor.Add(turnBudget)}
		return nil
	})
	return budget, err
}

func (c *reasoningClock) Complete(hasTools bool) {
	// 取消或交接后的迟到回调不再有权更新界面。
	_ = c.service.changeClock(c.state.SessionID, c.state.RunID, func(clock *reasoningClock) error {
		state := &clock.state
		state.Status = "finishing"
		if hasTools {
			state.Status = "tools"
		}
		return nil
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
	c.closed = true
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
