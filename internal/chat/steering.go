package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"

	"lathe/internal/agent"
	"lathe/internal/events"
	"lathe/internal/store"
)

var errSteeringTurnChanged = errors.New("当前回合已变化，请重新引导或普通排队")

// 旧调用方没有带执行 ID 时，在校验草稿前固定目标。手动压缩等非对话操作
// 没有进行中的模型循环，等待项仍按新一轮的设置校验。
func (s *Service) steeringRunID(id string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run := s.sessions[id]; run != nil {
		return run.target.RunID
	}
	return 0
}

// 引导只追加输入，不会重建模型或工具。只按正在执行的模型校验附件，
// 不改消息原有的工具选项，避免准备失败后交接到新一轮时带出本轮授权。
func (run *runningSession) validateSteeringFiles(files []Attachment) error {
	if len(files) == 0 {
		return nil
	}
	if run.searchModel != nil {
		return validateSearchFiles(*run.searchModel, files)
	}
	if (run.target.NativeTools != 0 || run.target.WebSearch) && run.searches == nil {
		return errors.New("本轮联网工具正在准备中，请稍后再提交附件")
	}
	return nil
}

// 引导组成队头的一段 FIFO。仍在等待的消息可以编辑或撤回；工具、审批和提问
// 与引导队列无关，只有迭代器消费完工具结果才允许取走这一段。
func (s *Service) queueSteeringLocked(id string, msg QueuedMessage, index int) error {
	run := s.sessions[id]
	if run == nil || run.stopped || run.ended || run.sealed {
		return errors.New("当前回合已结束，无法插入引导，请正常发送")
	}
	if err := run.validateSteeringFiles(msg.Files); err != nil {
		return err
	}
	q := s.queue[id]
	if index >= 0 {
		if q[index].Steer {
			return nil
		}
		q = slices.Delete(q, index, index+1)
	}
	msg.Steer = true
	s.queue[id] = slices.Insert(q, steeringCount(q), msg)
	return nil
}

func steeringCount(q []QueuedMessage) int {
	n := 0
	for n < len(q) && q[n].Steer {
		n++
	}
	return n
}

// 收尾检查与入队互斥，防止已接受的引导滑到下一轮。如果本轮已停止或出错，
// 保留用户输入，但不再发起模型调用。
func (s *Service) takeSteering(id string, seq int64, ending, failed bool) []QueuedMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.sessions[id]
	if run == nil || run.activeUserSeq != seq || run.sealed {
		return nil
	}
	q := s.queue[id]
	n := steeringCount(q)
	if ending && (failed || n == 0 || run.stopped) {
		run.sealed = true
	}
	if n == 0 {
		return nil
	}
	batch := slices.Clone(q[:n])
	s.queue[id] = slices.Delete(q, 0, n)
	s.queueRevision++
	return batch
}

// 模型生产端不能直接落库。与 taskDelivery 一样经由有序事件交给消费端，
// 此时前一批中最慢的工具结果也已经写入，不会把用户消息夹进 tool_calls 中间。
type steeringDelivery struct {
	*adk.BaseChatModelAgentMiddleware
	service     *Service
	id          string
	remaining   int
	limit       int
	pending     func(string) []schema.MessageInputPart
	files       *turnAttachments
	searchModel *store.Model
	searches    *searchTurn
	// 仅由消费迭代器的 goroutine 在成功提交引导后推进，不改变模型和工具的执行。
	turn                     *assistantTurn
	batchStartSeq            int64
	contentPos, reasoningPos int
}

type steerBoundary chan steerReceipt

type steerReceipt struct {
	inputs []*schema.Message
	err    error
}

func (d *steeringDelivery) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState, _ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	// runner 在无工具的自然回答后可继续，但一轮只共享一个迭代预算。
	if d.remaining <= 0 {
		return ctx, nil, adk.ErrExceedMaxIterations
	}
	d.remaining--
	d.service.mu.Lock()
	q := d.service.queue[d.id]
	pending := len(q) > 0 && q[0].Steer
	d.service.mu.Unlock()
	after := *state
	if pending {
		boundary := make(steerBoundary, 1)
		if err := adk.SendEvent(ctx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: boundary}}); err != nil {
			return ctx, nil, fmt.Errorf("请求追加引导失败：%w", err)
		}
		select {
		case <-ctx.Done():
			return ctx, nil, ctx.Err()
		case result := <-boundary:
			if result.err != nil {
				return ctx, nil, result.err
			}
			after.Messages = append(slices.Clip(state.Messages), result.inputs...)
			used := agent.EstimateState(&after, d.pending)
			estimate := agent.EstimateEvent{Estimated: used, Messages: len(after.Messages), Threshold: agent.CompactionThreshold(d.limit)}
			if err := adk.SendEvent(ctx, &adk.AgentEvent{Action: &adk.AgentAction{CustomizedAction: estimate}}); err != nil {
				return ctx, nil, fmt.Errorf("更新引导上下文用量失败：%w", err)
			}
			if used >= d.limit {
				return ctx, nil, errors.New("追加引导后超过模型上下文窗口，请压缩会话后继续")
			}
		}
	}
	// 本轮第一份普通文件可能来自引导；未提供时不向模型暴露读取工具。
	if d.files != nil && !d.files.hasOrdinaryFile() {
		after.ToolInfos = slices.DeleteFunc(slices.Clone(state.ToolInfos), func(t *schema.ToolInfo) bool { return t.Name == toolReadAttachment })
	}
	return ctx, &after, ctx.Err()
}

func (d *steeringDelivery) appendInputs(ctx context.Context, seq int64, batch []QueuedMessage) (inputs []*schema.Message, err error) {
	if len(batch) == 0 {
		return nil, nil
	}
	s := d.service
	rows := make([]store.Message, 0, len(batch))
	defer func() {
		if err != nil {
			for _, row := range rows {
				for _, file := range row.Attachments {
					_ = s.files.Remove(file)
				}
			}
			for _, msg := range batch {
				s.emitter.Emit(events.NameAgentError, events.Error{SessionID: d.id, LocalID: msg.LocalID, Message: "追加引导失败：" + err.Error()})
			}
		}
		s.emitQueue(d.id, false)
	}()
	for _, msg := range batch {
		saved, err := s.saveAttachments(msg.Files)
		if err != nil {
			return nil, err
		}
		row := store.Message{ID: uuid.NewString(), SessionID: d.id, Role: store.RoleSteer, Content: msg.Content, Attachments: saved}
		rows = append(rows, row)
		input, err := s.toSchemaMessage(row)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, input)
		if d.searchModel != nil {
			if err := s.applySearchAttachments(row, inputs, *d.searchModel); err != nil {
				return nil, err
			}
		}
	}
	stored, err := s.store.AppendTurnBatch(context.WithoutCancel(ctx), rows, 0)
	if err != nil {
		return nil, fmt.Errorf("保存引导失败：%w", err)
	}
	d.batchStartSeq = stored[0].Seq
	d.searches.advanceSegment(len(stored))
	for i, row := range stored {
		if d.files != nil {
			d.files.items = append(d.files.items, row.Attachments...)
		}
		receipt := events.User{SessionID: d.id, InTurnSeq: seq, Seq: row.Seq, MessageID: row.ID, LocalID: batch[i].LocalID, Content: row.Content}
		receipt.CreatedAt = row.CreatedAt
		if d.turn != nil {
			text, thought := d.turn.content.String(), d.turn.reasoning.String()
			receipt.Preceding = &events.AssistantSegment{Content: text[d.contentPos:], Reasoning: thought[d.reasoningPos:]}
			d.contentPos, d.reasoningPos = len(text), len(thought)
		}
		for _, file := range row.Attachments {
			receipt.Attachments = append(receipt.Attachments, events.UserAttachment(file))
		}
		s.emitter.Emit(events.NameAgentUser, receipt)
	}
	return inputs, nil
}
