package chat

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
	"lathe/internal/provider"
)

// 主控只有本轮的预算和取消句柄，没有项目会话、队列或历史时钟。仅在内存中存活。
type controlClock struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	anchor time.Time
}

var errControlStopped = errors.New("主控推理已停止")

// StopControlReasoning 只认本轮随机标识，不接受会话 ID、模型 ID 或“停止全部”。
func (s *Service) StopControlReasoning(runID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.controlProgress[runID]; p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.stop != nil && !p.closed && (p.personal || p.view.Ask != nil) {
			p.stop(errControlStopped)
			return nil
		}
	}
	clock := s.controlClocks[runID]
	if clock == nil || clock.ctx.Err() != nil {
		return errors.New("该轮主控推理已结束或不存在")
	}
	clock.cancel(errControlStopped)
	return nil
}

func (s *Service) controlTurnContext(parent context.Context, runID string, creds *provider.Credentials, bash bool) (context.Context, context.CancelFunc, error) {
	if !usesClientClock(*creds) {
		if creds.Reasoning == config.ReasoningPersistent && creds.Protocol != config.ProtocolCodexCLI {
			return nil, nil, errors.New("该主控供应商不支持持久化推理，请重新选择推理级别")
		}
		if runID != "" {
			return nil, nil, errors.New("主控模型或推理档位已变更，请重新选择")
		}
		if bash || (creds.Protocol == config.ProtocolCodexCLI && creds.Reasoning == config.ReasoningPersistent) {
			// 模型请求仍单独限时，执行时间由普通 bash 的 timeout_seconds 决定。
			ctx, cancel := context.WithCancel(parent)
			return ctx, cancel, nil
		}
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		return ctx, cancel, nil
	}
	if len(runID) != 32 {
		return nil, nil, errors.New("持久化推理需要独立的本轮标识，请刷新主控后重试")
	}
	if _, err := hex.DecodeString(runID); err != nil {
		return nil, nil, errors.New("主控推理标识无效，请重新发送")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() || s.controlClocks[runID] != nil {
		return nil, nil, errors.New("主控正在退出或本轮已在执行")
	}
	if s.controlClocks == nil {
		s.controlClocks = make(map[string]*controlClock)
	}
	ctx, cancel := context.WithCancelCause(parent)
	clock := &controlClock{ctx: ctx, cancel: cancel, done: make(chan struct{}), anchor: time.Now().UTC()}
	s.controlClocks[runID] = clock
	creds.Clock = clock
	return ctx, func() {
		s.mu.Lock()
		delete(s.controlClocks, runID)
		close(clock.done)
		s.mu.Unlock()
		cancel(nil)
	}, nil
}

// dispatchControl 串行发送；复用会话预算规则，但不将主控挂入会话执行槽。
func (c *controlClock) Begin() (provider.TurnTime, error) {
	if err := c.ctx.Err(); err != nil {
		return provider.TurnTime{}, err
	}
	now := time.Now().UTC()
	if now.Sub(c.anchor) >= budgetRefreshInterval {
		c.anchor = now
	}
	return provider.TurnTime{Current: now.Truncate(time.Second), Deadline: c.anchor.Add(turnBudget)}, nil
}

// 主控的结束状态由同步请求返回，不发布普通会话的事件。
func (*controlClock) Complete(bool) {}

func controlClockTools() []*schema.ToolInfo {
	return []*schema.ToolInfo{
		{Name: provider.ClockTimeTool, Desc: "Return the current time in UTC.", ParamsOneOf: schema.NewParamsOneOfByJSONSchema(mustSchema(`{"type":"object","properties":{},"additionalProperties":false}`))},
		{Name: provider.ClockSleepTool, Desc: "Pause until elapsed, stopped, or a background command started in this turn finishes. Call separately.", ParamsOneOf: schema.NewParamsOneOfByJSONSchema(mustSchema(`{"type":"object","properties":{"duration_ms":{"type":"integer","minimum":1,"maximum":43200000}},"required":["duration_ms"],"additionalProperties":false}`))},
	}
}

func isControlClock(name string) bool {
	return name == provider.ClockTimeTool || name == provider.ClockSleepTool
}

func runControlClock(ctx context.Context, call schema.ToolCall, completed <-chan string) ([]*schema.Message, error) {
	if call.Type != "function" || strings.TrimSpace(call.ID) == "" || len(call.ID) > 256 || len(call.Function.Arguments) > 512 {
		return nil, errControlAction
	}
	name := call.Function.Name
	// 与主控菜单一样拒绝重复键、多余参数、非整数和第二个 JSON 值。
	d := json.NewDecoder(strings.NewReader(call.Function.Arguments))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errControlAction
	}
	var ms int64
	if name == provider.ClockSleepTool {
		key, err := d.Token()
		if err != nil || key != "duration_ms" || d.Decode(&ms) != nil || ms < 1 || ms > (12*time.Hour).Milliseconds() {
			return nil, errControlAction
		}
	} else if name != provider.ClockTimeTool {
		return nil, errControlAction
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, errControlAction
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errControlAction
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	value := fmt.Sprintf(`{"current_time":%q}`, time.Now().UTC().Format(provider.UTCClockFormat))
	if ms > 0 {
		start := time.Now()
		timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case result := <-completed:
			value = fmt.Sprintf("Wall time: %.4f seconds\nSleep interrupted by background command: %s. Use control_background_list for output.", time.Since(start).Seconds(), result)
		case <-timer.C:
			value = fmt.Sprintf("Wall time: %.4f seconds\nSleep completed.", time.Since(start).Seconds())
		}
	}
	return []*schema.Message{schema.ToolMessage(value, call.ID, schema.WithToolName(name))}, nil
}
