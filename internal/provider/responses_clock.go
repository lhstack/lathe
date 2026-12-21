package provider

import (
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/store"
)

// PersistentClock 属于一次主回合，而不是供应商或某个连接。Begin 仅在本次
// 请求确实需要提交手动续期时返回 true。Observe 也可以在长流尚未结束时触发。
type PersistentClock interface {
	Begin(toolResults bool) bool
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

// 工具结果后可能还有本轮引导或后台通知。不能把历史轮次中的结果当作本次续调。
func followsToolResults(messages []*schema.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		switch messages[i].Role {
		case schema.Tool:
			return true
		case schema.Assistant:
			return false
		}
	}
	return false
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
