package provider

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"
)

func (m *responsesModel) Stream(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	req, err := m.request(messages, opts)
	if err != nil {
		return nil, err
	}
	return m.streamRequest(ctx, req)
}

func (m *responsesModel) streamRequest(ctx context.Context, req responses.ResponseNewParams) (*schema.StreamReader[*schema.Message], error) {
	stream, err := m.openEvents(ctx, req)
	if err != nil {
		return nil, err
	}
	reader, writer := schema.Pipe[*schema.Message](8)
	go func() {
		defer writer.Close()
		defer stream.close()
		state := responseStream{
			persistent: req.Reasoning.Experimental.Persistent.Deadline != "",
			clock:      m.requestClock(req),
			deepSeek:   m.deepSeek,
			webSearch:  m.webSearch || m.readURL,
			refs:       newResponseSources(ctx, m.deepSeek),
			items:      make(map[int64]responses.ResponseOutputItemUnion),
			arguments:  make(map[int64]*strings.Builder),
		}
		if m.deepSeek {
			state.reasoning.separator = "\n"
		}
		if m.compaction {
			state.reasoningDeltas = make(map[int64]string)
		}
		for {
			ev, err := stream.next()
			if err != nil {
				writer.Send(nil, fmt.Errorf("provider: Responses stream: %w", err))
				return
			}
			chunk, done, err := state.consume(ev)
			if err != nil && done {
				observeFailedResponse(ctx, &ev.Response)
			}
			if err != nil && done && (ev.Type == "response.failed" || ev.Type == "response.incomplete") {
				m.reportFailedToolUsage(ctx, &ev.Response)
				if state.deepSeek && state.webSearch {
					state.refs.snapshot(ev.Response.Output)
					state.refs.publish("running")
				}
			}
			if err == nil && done {
				m.comparison.remember(ev.Response.ID)
			}
			if chunk != nil || err != nil {
				if writer.Send(chunk, err) {
					return
				}
			}
			if done || err != nil {
				return
			}
		}
	}()
	return reader, nil
}

// 正文和摘要即时发送。工具参数按 output_index 拼接，完成后才交给 Agent，
// 避免断流时执行半截参数；同时保留 output_item.done 才有的加密推理内容。
type responseStream struct {
	items           map[int64]responses.ResponseOutputItemUnion
	arguments       map[int64]*strings.Builder
	reasoningDeltas map[int64]string
	text, reasoning responseText
	completedItems  map[int64]bool
	persistent      bool
	deepSeek        bool
	clock           responseClock
	webSearch       bool
	refs            webSources
	citationParts   map[[2]int64]*citationText // output_index, content_index
}

func (s *responseStream) consume(ev responses.ResponseStreamEventUnion) (*schema.Message, bool, error) {
	switch ev.Type {
	case "response.output_text.delta", "response.refusal.delta":
		if ev.Delta != "" {
			s.text.append(ev.OutputIndex, ev.ContentIndex, ev.Delta)
			if s.webSearch && ev.Type == "response.output_text.delta" {
				key := [2]int64{ev.OutputIndex, ev.ContentIndex}
				if s.citationParts == nil {
					s.citationParts = make(map[[2]int64]*citationText)
				}
				if s.citationParts[key] == nil {
					s.citationParts[key] = &citationText{}
				}
				s.citationParts[key].append(ev.Delta)
			}
			return schema.AssistantMessage(ev.Delta, nil), false, nil
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if ev.Delta != "" && s.acceptReasoningDelta(ev.OutputIndex, ev.Type) {
			return &schema.Message{Role: schema.Assistant, ReasoningContent: s.reasoning.append(ev.OutputIndex, ev.ContentIndex, ev.Delta)}, false, nil
		}
	case "response.output_text.done", "response.reasoning_text.done":
		if s.deepSeek {
			if ev.Type == "response.output_text.done" {
				if tail := s.text.complete(ev.OutputIndex, ev.ContentIndex, ev.Text); tail != "" {
					return schema.AssistantMessage(tail, nil), false, nil
				}
			} else if tail := s.reasoning.complete(ev.OutputIndex, ev.ContentIndex, ev.Text); tail != "" {
				return &schema.Message{Role: schema.Assistant, ReasoningContent: tail}, false, nil
			}
		}
	case "response.output_text.annotation.added":
		if s.webSearch {
			s.refs.annotation(ev.Annotation, s.citationParts[[2]int64{ev.OutputIndex, ev.ContentIndex}])
			s.refs.publish("running")
		}
	case "response.web_search_call.in_progress", "response.web_search_call.searching", "response.web_search_call.completed":
		// 首个进度事件先展示占位；后续进度不是新调用，由对应 output_item 建卡。
		if s.webSearch && len(s.refs.ordered) == 0 {
			s.refs.searched = true
			s.refs.publish("running")
		}
	case "response.output_item.added", "response.output_item.done":
		item := ev.Item
		if ev.Type == "response.output_item.added" && item.Type == "reasoning" {
			// 首个事件里的密文可能尚未完整，不能当作 done 的回放材料。
			item.EncryptedContent = ""
		}
		if item.Type == "function_call" && item.Arguments.OfString != "" {
			delete(s.arguments, ev.OutputIndex)
		}
		s.items[ev.OutputIndex] = item
		s.clock.observe(item)
		if s.webSearch && (ev.Type == "response.output_item.done" || item.Type == "web_search_call") {
			s.refs.responseItem(ev.OutputIndex, item)
			s.refs.publish("running")
		}
		if s.deepSeek && ev.Type == "response.output_item.done" {
			if s.completedItems == nil {
				s.completedItems = make(map[int64]bool)
			}
			s.completedItems[ev.OutputIndex] = true
			return s.completeDeepSeekItem(ev.OutputIndex, item), false, nil
		}
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		args := s.arguments[ev.OutputIndex]
		if args == nil {
			args = &strings.Builder{}
			s.arguments[ev.OutputIndex] = args
		}
		if ev.Type == "response.function_call_arguments.delta" {
			args.WriteString(ev.Delta)
		} else if ev.Arguments != "" {
			args.Reset()
			args.WriteString(ev.Arguments)
		}
	case "response.completed":
		msg, err := s.finish(ev.Response)
		return msg, true, err
	case "response.incomplete":
		for _, item := range ev.Response.Output {
			s.clock.observe(item)
		}
		return nil, true, responseIncomplete(ev.Response.IncompleteDetails.Reason)
	case "response.failed", "response.cancelled", "error":
		detail := strings.TrimSpace(fmt.Sprintf("%s %s %s %s %s", ev.Code, ev.Message,
			ev.Response.Error.Code, ev.Response.Error.Message, ev.Response.IncompleteDetails.Reason))
		cause := fmt.Errorf("provider: Responses %s: %s", ev.Type, detail)
		return nil, true, responseEventError(cause, ev.Type, ev.RawJSON())
	}
	return nil, false, nil
}

// 普通对话只展示供应商的推理摘要。压缩只向界面报告字数，同一输出项
// 可能同时返回两种推理事件，按首个非空增量选择一种，避免重复计数。
func (s *responseStream) acceptReasoningDelta(index int64, kind string) bool {
	if s.deepSeek {
		return kind == "response.reasoning_text.delta"
	}
	if s.reasoningDeltas == nil {
		return kind == "response.reasoning_summary_text.delta"
	}
	if selected, ok := s.reasoningDeltas[index]; ok {
		return selected == kind
	}
	s.reasoningDeltas[index] = kind
	return true
}

func (s *responseStream) finish(result responses.Response) (*schema.Message, error) {
	// 兼容只在 output_item.done 中返回完整输出的网关；最终快照不重复发 delta。
	hasSnapshot := len(result.Output) > 0
	if len(result.Output) == 0 {
		for _, index := range slices.Sorted(maps.Keys(s.items)) {
			item := s.items[index]
			if args := s.arguments[index]; args != nil {
				item.Arguments.OfString = args.String()
			}
			result.Output = append(result.Output, item)
		}
	} else if s.deepSeek {
		result.Output = s.restoreDeepSeekItems(result.Output)
	} else if s.persistent {
		// 有些网关只流式发出截止项，completed 省略它。按 output_index 补回，
		// 否则下一次无状态续调丢失截止点，还会错位后面的密文和消息阶段。
		for _, index := range slices.Sorted(maps.Keys(s.items)) {
			done := s.items[index]
			if done.Type != "reasoning_deadline" || done.Deadline == "" || index < 0 {
				continue
			}
			i := slices.IndexFunc(result.Output, func(item responses.ResponseOutputItemUnion) bool {
				return item.Type == done.Type && item.ID == done.ID
			})
			if i < 0 {
				result.Output = slices.Insert(result.Output, int(min(index, int64(len(result.Output)))), done)
			} else if result.Output[i].Deadline == "" {
				result.Output[i] = done
			}
		}
	}
	// 完整的密文以 output_item.done 为准，部分网关的 completed 快照会省略阶段。
	for i := range result.Output {
		item := &result.Output[i]
		if done, ok := s.items[int64(i)]; ok && done.ID == item.ID && done.Type == item.Type {
			if s.deepSeek && deepSeekPreferDone(*item, done) {
				*item = done
			}
			if item.Type == "reasoning" && done.EncryptedContent != "" {
				item.EncryptedContent = done.EncryptedContent
			}
			if item.Type == "message" && item.Phase == "" {
				item.Phase = done.Phase
			}
		}
	}
	var msg *schema.Message
	var err error
	if s.deepSeek {
		msg, err = deepSeekResponseMessage(&result)
	} else {
		msg, err = s.clock.message(&result, s.persistent, s.text.sent.Len() != 0 || s.reasoning.sent.Len() != 0)
	}
	if err != nil {
		return nil, err
	}
	msg.Content = s.text.remaining(msg.Content)
	msg.ReasoningContent = s.reasoning.remaining(msg.ReasoningContent)
	if u, ok := msg.Extra[responseUsageKey].(responseUsage); ok && u.nativeOutput != nil {
		u.nativeOutput.SupplementBytes = s.text.supplement
	}
	if s.webSearch {
		// 仅有流式项时已按原始索引建卡，不能再按压紧后的数组重建。
		if hasSnapshot || !s.deepSeek {
			s.refs.snapshot(result.Output)
		}
		s.refs.finish()
	}
	return msg, nil
}
