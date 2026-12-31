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
	if _, held := s.held[id]; held {
		return false
	}
	q := s.queue[id]
	return len(q) > 0 && q[0].readyTask()
}

func (m *QueuedMessage) readyTask() bool {
	return m.task != nil && m.codexTaskSeq == 0
}

// 同一会话只有一个消费执行槽。读取快照不出队，失败时原顺序不变；不跨过用户输入。
func (s *Service) taskPrefix(id string) []QueuedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.held[id]; held {
		return nil
	}
	q := s.queue[id]
	n := 0
	for n < len(q) && q[n].readyTask() {
		n++
	}
	return slices.Clone(q[:n])
}

func (s *Service) receiveTaskBoundary(ctx context.Context, id string, seq int64, boundary taskBoundary) {
	_, input, err := s.appendTaskResults(ctx, id, seq, nil, boundary.budget)
	// 即使生产端已经取消，缓冲回执也不会阻塞事件消费端。
	boundary.reply <- taskReceipt{input, err}
}

func (s *Service) appendTaskResults(ctx context.Context, id string, seq int64, first *QueuedMessage, budget int) (store.Message, *schema.Message, error) {
	batch, err := s.prepareTaskBatch(ctx, id, seq, first, budget)
	if err != nil || batch == nil {
		return store.Message{}, nil, err
	}
	row, err := s.commitTaskBatch(ctx, id, seq, batch)
	if err != nil {
		return store.Message{}, nil, err
	}
	return row, batch.input, nil
}

type taskBatch struct {
	rows      []store.Message
	input     *schema.Message
	continued int64
}

// 轮间首条已经由 enqueueOrClaim / finishRun 取走；轮内则全部来自仍在队列中的快照。
// 准备阶段不出队、不写库。Codex 要等对应的 turn/steer 回执才能提交同一份快照。
func (s *Service) prepareTaskBatch(ctx context.Context, id string, seq int64, first *QueuedMessage, budget int) (*taskBatch, error) {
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
			return nil, err
		}
		exists, err := s.store.HasMessage(ctx, id, msg.originID)
		if err != nil {
			return nil, fmt.Errorf("检查后台任务来源失败：%w", err)
		}
		if !exists {
			break // 无效来源仍由 finishRun 按原有规则跳过
		}
		row := msg.taskResultRow(id)
		if first != nil && len(rows) == 0 {
			row.Role = store.RoleTask
		}
		text, err := taskInput(row)
		if err != nil {
			return nil, err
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
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.taskBatchCurrent(id, seq, queue[:len(rows)]) {
		return nil, context.Canceled
	}
	return &taskBatch{rows: rows, continued: continued, input: schema.UserMessage(strings.Join(parts, "\n\n"))}, nil
}

func (m *QueuedMessage) taskResultRow(id string) store.Message {
	return store.Message{ID: uuid.NewString(), SessionID: id, Role: store.RoleTaskResult, Task: m.task, Content: m.Content}
}

func (s *Service) commitTaskBatch(ctx context.Context, id string, seq int64, batch *taskBatch) (store.Message, error) {
	stored, err := s.store.AppendTurnBatch(context.WithoutCancel(ctx), batch.rows, batch.continued)
	if err != nil {
		return store.Message{}, fmt.Errorf("保存后台任务结果失败：%w", err)
	}
	s.confirmTaskBatch(id, stored, seq, batch.continued)
	return stored[0], nil
}

func (s *Service) taskBatchCurrent(id string, seq int64, batch []QueuedMessage) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.held[id]; held {
		return false
	}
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
	if run := s.sessions[id]; run != nil && accepted[run.deferredTask] {
		run.deferredTask = nil
	}
	s.queueRevision++
	// 等待回执期间到达的新结果没有成为队首，必须在这里重新通知。
	s.wakeCodexLocked(id)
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
