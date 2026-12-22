package provider

import (
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/store"
)

// PersistentClock 只属于一次主回合。Complete 标明主模型是否发起了工具批次；
// Begin 按该次执行的进度决定是否续期，不从可能已压缩的输入或历史工具推断。
type PersistentClock interface {
	Begin() bool
	Observe(deadline, reason string)
	Complete(hasTools bool)
}

const persistentDeadline = "24h"

func renewalItem(id string) responses.ResponseMediaInputItemUnionParam {
	update := &responses.ResponseConfigurationUpdateItemParam{}
	update.Reasoning.Experimental.Persistent.Deadline = persistentDeadline
	if id != "" {
		update.ID = param.NewOpt(id)
	}
	return responses.ResponseMediaInputItemUnionParam{OfResponseInputItemUnion: &responses.ResponseInputItemUnionParam{OfConfigurationUpdate: update}}
}

// 当前请求的更新总在输入末尾，历史中已确认的更新后面还有对应的服务端输出。
type responseClock struct {
	observer PersistentClock
	renewing bool
}

func (m *responsesModel) requestClock(req responses.ResponseNewParams) responseClock {
	items := req.Input.OfMediaInputItemList
	if m.clock == nil || len(items) == 0 || req.Reasoning.Experimental.Persistent.Deadline == "" {
		return responseClock{}
	}
	last := items[len(items)-1].OfResponseInputItemUnion
	return responseClock{observer: m.clock, renewing: last != nil && last.OfConfigurationUpdate != nil}
}

func (c responseClock) observe(item responses.ResponseOutputItemUnion) bool {
	if c.observer == nil || item.Type != "reasoning_deadline" {
		return false
	}
	switch item.Reason {
	case "activated", "turn_start", "updated":
	default:
		return false
	}
	if _, err := time.Parse(time.RFC3339, item.Deadline); err != nil {
		return false
	}
	c.observer.Observe(item.Deadline, item.Reason)
	return item.Reason == "updated"
}

func (c responseClock) message(result *responses.Response, persistent, streamed bool) (*schema.Message, error) {
	var confirmed bool
	var updateID string
	if c.observer != nil && result != nil {
		for _, item := range result.Output {
			if c.observe(item) {
				confirmed = true
			}
			if c.renewing && item.Type == "configuration_update" && item.AsConfigurationUpdate().Reasoning.Experimental.Persistent.Deadline == persistentDeadline {
				updateID = item.ID
			}
		}
	}
	msg, err := responseMessage(result, persistent)
	if err != nil || c.observer == nil {
		return msg, err
	}
	if c.renewing && confirmed {
		recordRenewal(msg, updateID)
	}
	// 兼容仅在 delta 里给出文字的响应；真正的空流仍属于同一请求的重试。
	if streamed || hasModelStreamOutput(msg) {
		c.observer.Complete(len(msg.ToolCalls) != 0)
	}
	return msg, nil
}

// store=false：把确认过的输入变更放在本次输出之前，随同工具元数据或尾段一起
// 存取。未获确认的请求不能在下次工具调用或下一轮中被悄悄再提交。
func recordRenewal(msg *schema.Message, id string) {
	prefix := []store.ResponseReasoningItem{{Type: "configuration_update", ID: id}}
	if len(msg.ToolCalls) == 0 {
		msg.Extra[responseTailKey] = append(prefix, ResponseTail(msg)...)
		return
	}
	call := &msg.ToolCalls[0]
	meta, _ := call.Extra[responseReplayKey].(store.ToolReplay)
	meta.Reasoning = append(prefix, meta.Reasoning...)
	if call.Extra == nil {
		call.Extra = make(map[string]any)
	}
	call.Extra[responseReplayKey] = meta
}
