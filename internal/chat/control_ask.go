package chat

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"lathe/internal/agent"
	"lathe/internal/events"
)

// 复用普通提问的参数校验、选项和等待逻辑。主控每轮单独创建 asker，没有项目
// 会话、数据库或全局事件出口，只有持有本轮进度标识的窗口可以查询和回答。
func (p *controlProgress) askTool() agent.Tool {
	tool := askTool(p.asker, "")
	if !p.live {
		tool.Run = func(context.Context, string) (string, error) {
			return "", errors.New("本轮未连接交互窗口，请直接在回复中提问")
		}
		return tool
	}
	run := tool.Run
	tool.Run = func(ctx context.Context, arguments string) (string, error) {
		if p.hasMedia(arguments) {
			return "", errors.New("主控提问包含原始媒体数据，已拦截")
		}
		return run(ctx, arguments)
	}
	return tool
}

func (p *controlProgress) Emit(name string, payload any) {
	ask, ok := payload.(events.Ask)
	if name != events.NameAgentAsk || !ok {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ask.CallID = "" // 不转发供应商的调用标识。
	p.view.Ask = &ask
	p.view.Revision++
}

func (s *Service) ResolveControlAsk(ctx context.Context, progressID, requestID, answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" || utf8.RuneCountInString(answer) > 8192 {
		return errors.New("请填写回答或选择跳过，回答最多 8192 个字符")
	}
	s.mu.Lock()
	p := s.controlProgress[progressID]
	s.mu.Unlock()
	if p != nil {
		handled, err := p.asker.resolve(ctx, requestID, answer)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
	}
	return errors.New("该主控提问已结束或不存在")
}
