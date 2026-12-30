package chat

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/store"
)

// 只挂在主会话的压缩之后、媒体注入之前。生成端不能直接写库：前一批工具
// 可能已经执行完，但它们的事件尚未被消费。用同一迭代器的有序事件作交接。
type taskDelivery struct {
	*adk.BaseChatModelAgentMiddleware
	native            bool
	service           *Service
	sessionID         string
	limit             int
	extraPromptTokens int
	pending           func(string) []schema.MessageInputPart
}

type taskBoundary struct {
	budget int
	reply  chan taskReceipt
}

type taskReceipt struct {
	input *schema.Message
	err   error
}

func (d *taskDelivery) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	if !agent.AfterToolBatch(state) || !d.service.hasReadyTask(d.sessionID) {
		return ctx, state, nil
	}
	used := 0
	if !d.native {
		used = agent.EstimateState(state, d.pending, d.extraPromptTokens)
	}
	if used >= d.limit-1 {
		return ctx, state, nil
	}
	boundary := taskBoundary{budget: d.limit - used - 1, reply: make(chan taskReceipt, 1)}
	if err := adk.SendEvent(ctx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: boundary}}); err != nil {
		return ctx, nil, fmt.Errorf("发送后台结果交接事件失败：%w", err)
	}
	select {
	case <-ctx.Done():
		return ctx, nil, ctx.Err()
	case receipt := <-boundary.reply:
		if receipt.err != nil {
			return ctx, nil, receipt.err
		}
		if err := ctx.Err(); err != nil {
			return ctx, nil, err
		}
		if receipt.input == nil {
			return ctx, state, nil
		}
		after := *state
		after.Messages = append(slices.Clip(state.Messages), receipt.input)
		if d.native {
			return ctx, &after, nil
		}
		estimate := agent.EstimateEvent{Estimated: agent.EstimateState(&after, d.pending, d.extraPromptTokens), Messages: len(after.Messages), Threshold: agent.CompactionThreshold(d.limit)}
		if err := adk.SendEvent(ctx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: estimate}}); err != nil {
			return ctx, nil, fmt.Errorf("更新后台结果上下文用量失败：%w", err)
		}
		return ctx, &after, nil
	}
}

func (s *Service) hasReadyTask(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queue[id]
	return len(q) > 0 && q[0].task != nil
}

// 同一会话只有一个消费执行槽。读取快照不出队，失败时原顺序不变；不跨过用户输入。
func (s *Service) taskPrefix(id string) []QueuedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queue[id]
	n := 0
	for n < len(q) && q[n].task != nil {
		n++
	}
	return slices.Clone(q[:n])
}

func (s *Service) receiveTaskBoundary(ctx context.Context, id string, seq int64, boundary taskBoundary) {
	_, input, err := s.appendTaskResults(ctx, id, seq, nil, boundary.budget)
	// 即使生产端已经取消，缓冲回执也不会阻塞事件消费端。
	boundary.reply <- taskReceipt{input, err}
}

// 轮间首条已经由 enqueueOrClaim / finishRun 取走；轮内则全部来自仍在队列中的快照。
func (s *Service) appendTaskResults(ctx context.Context, id string, seq int64, first *QueuedMessage, budget int) (store.Message, *schema.Message, error) {
	queue := s.taskPrefix(id)
	var continued int64
	if first != nil {
		continued = first.continueSeq
		queue = append([]QueuedMessage{*first}, queue...)
	}
	var rows []store.Message
	var parts []string
	for _, msg := range queue {
		if err := ctx.Err(); err != nil {
			return store.Message{}, nil, err
		}
		exists, err := s.store.HasMessage(ctx, id, msg.originID)
		if err != nil {
			return store.Message{}, nil, fmt.Errorf("检查后台任务来源失败：%w", err)
		}
		if !exists {
			break // 无效来源仍由 finishRun 按原有规则跳过
		}
		row := store.Message{ID: uuid.NewString(), SessionID: id, Role: store.RoleTaskResult, Task: msg.task, Content: msg.Content}
		if first != nil && len(rows) == 0 {
			row.Role = store.RoleTask
		}
		text, err := taskInput(row)
		if err != nil {
			return store.Message{}, nil, err
		}
		cost := agent.EstimateMessageTokens(schema.UserMessage(text)) + 1
		if cost > budget && row.Role != store.RoleTask {
			break // 只投递完整通知，其余留到下一个工具边界或独立续跑
		}
		budget -= cost
		rows = append(rows, row)
		parts = append(parts, text)
	}
	if len(rows) == 0 {
		return store.Message{}, nil, nil
	}
	if err := ctx.Err(); err != nil {
		return store.Message{}, nil, err
	}
	if !s.taskBatchCurrent(id, seq, queue[:len(rows)]) {
		return store.Message{}, nil, context.Canceled
	}
	stored, err := s.store.AppendTurnBatch(context.WithoutCancel(ctx), rows, continued)
	if err != nil {
		return store.Message{}, nil, fmt.Errorf("保存后台任务结果失败：%w", err)
	}
	s.confirmTaskBatch(id, stored, seq, continued)
	return stored[0], schema.UserMessage(strings.Join(parts, "\n\n")), nil
}

func (s *Service) taskBatchCurrent(id string, seq int64, batch []QueuedMessage) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.sessions[id]
	if s.closed.Load() || run == nil || run.stopped || run.ended || run.activeUserSeq != seq {
		return false
	}
	for _, msg := range batch {
		if msg.taskVersion != s.taskVersions[id][msg.originID] {
			return false
		}
	}
	return true
}

func (s *Service) confirmTaskBatch(id string, stored []store.Message, seq, continued int64) {
	accepted := make(map[*events.TaskNotice]bool, len(stored))
	for _, row := range stored {
		accepted[row.Task] = true
	}
	s.mu.Lock()
	s.queue[id] = slices.DeleteFunc(s.queue[id], func(m QueuedMessage) bool { return accepted[m.task] })
	s.queueRevision++
	s.mu.Unlock()
	if seq == 0 {
		s.setActiveInput(stored[0])
	}
	for _, row := range stored {
		if row.Task.Kind == "subagent" {
			for _, run := range s.subagents.Runs(id) {
				if run.ID() == row.Task.ID {
					run.Delivered(row.ID)
					break
				}
			}
		}
		s.emitter.Emit(events.NameAgentTask, events.Task{
			SessionID: id, MessageID: row.ID, Seq: row.Seq, ContinuedSeq: continued,
			Task: *row.Task, Content: row.Content, InTurnSeq: seq,
		})
		if seq == 0 {
			seq, continued = row.Seq, 0
		}
	}
	s.emitQueue(id, false)
}
