package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"lathe/internal/agent"
	"lathe/internal/provider"
)

// 只随主回合的持续推理档位装配，不是用户可独立切换的常驻系统工具。
func (c *reasoningClock) tools() []agent.Tool {
	return []agent.Tool{
		{
			Name: provider.ClockTimeTool, Policy: agent.PolicyRead,
			Description: "Return the current time in UTC.",
			Params:      mustSchema(`{"type":"object","properties":{},"additionalProperties":false}`),
			Run:         c.currentTime,
		},
		{
			Name: provider.ClockSleepTool, Policy: agent.PolicyRead,
			Description: "Pause execution. New input for the active turn interrupts the wait. Returns elapsed wall time.",
			Params:      mustSchema(`{"type":"object","properties":{"duration_ms":{"type":"integer","minimum":1,"maximum":43200000,"description":"Milliseconds to wait (1–43200000)."}},"required":["duration_ms"],"additionalProperties":false}`),
			Run:         c.sleep,
		},
	}
}

func (c *reasoningClock) currentTime(ctx context.Context, arguments string) (string, error) {
	var args map[string]json.RawMessage
	if err := decodeToolArgs(arguments, &args); err != nil {
		return "", err
	}
	if args == nil || len(args) != 0 {
		return "", errors.New("curr_time 的参数必须是空对象 {}")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	result, err := json.Marshal(map[string]string{"current_time": c.now().UTC().Format(provider.UTCClockFormat)})
	if err != nil {
		return "", fmt.Errorf("编码当前时间失败: %w", err)
	}
	return string(result), nil
}

func (c *reasoningClock) sleep(ctx context.Context, arguments string) (string, error) {
	var args map[string]int64
	if err := decodeToolArgs(arguments, &args); err != nil {
		return "", err
	}
	ms := args["duration_ms"]
	if len(args) != 1 || ms < 1 || ms > (12*time.Hour).Milliseconds() {
		return "", errors.New("sleep 需要 duration_ms，取值为 1 至 43200000 的整数")
	}
	start := time.Now()
	activity, err := c.waitForInput()
	if err != nil {
		return "", err
	}
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	var message string
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-activity:
		message = "Sleep interrupted by new input."
	case <-timer.C:
		message = "Sleep completed."
	}
	return fmt.Sprintf("Wall time: %.4f seconds\n%s", time.Since(start).Seconds(), message), nil
}

// 检查待交接输入和订阅在同一把锁下，避免工具启动前后丢通知。普通排队属于下一轮。
func (c *reasoningClock) waitForInput() (<-chan struct{}, error) {
	s, id := c.service, c.state.SessionID
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clocks[id] != c || c.closed {
		return nil, errClockChanged
	}
	if q := s.queue[id]; len(q) > 0 && (q[0].Steer || q[0].task != nil) {
		ready := make(chan struct{})
		close(ready)
		return ready, nil
	}
	return c.activity, nil
}

// 调用者持有 Service.mu。广播给同批全部 sleep，不消费或改变队列顺序。
func (s *Service) wakeClockLocked(id string) {
	if c := s.clocks[id]; c != nil && !c.closed {
		close(c.activity)
		c.activity = make(chan struct{})
	}
}
