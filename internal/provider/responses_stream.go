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
			webSearch:  m.webSearch,
			refs:       newWebSources(ctx),
			items:      make(map[int64]responses.ResponseOutputItemUnion),
			arguments:  make(map[int64]*strings.Builder),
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
	items                   map[int64]responses.ResponseOutputItemUnion
	arguments               map[int64]*strings.Builder
	reasoningDeltas         map[int64]string
	textSent, reasoningSent bool
	persistent              bool
	clock                   responseClock
	webSearch               bool
	refs                    webSources
	citationParts           map[[2]int64]*citationText // output_index, content_index
}

func (s *responseStream) consume(ev responses.ResponseStreamEventUnion) (*schema.Message, bool, error) {
	switch ev.Type {
	case "response.output_text.delta", "response.refusal.delta":
		if ev.Delta != "" {
			s.textSent = true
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
			s.reasoningSent = true
			return &schema.Message{Role: schema.Assistant, ReasoningContent: ev.Delta}, false, nil
		}
	case "response.output_text.annotation.added":
		if s.webSearch {
			s.refs.annotation(ev.Annotation, s.citationParts[[2]int64{ev.OutputIndex, ev.ContentIndex}])
			s.refs.publish("running")
		}
	case "response.web_search_call.in_progress", "response.web_search_call.searching", "response.web_search_call.completed":
		if s.webSearch {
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
			s.refs.responses([]responses.ResponseOutputItemUnion{item})
			s.refs.publish("running")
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
	if len(result.Output) == 0 {
		for _, index := range slices.Sorted(maps.Keys(s.items)) {
			item := s.items[index]
			if args := s.arguments[index]; args != nil {
				item.Arguments.OfString = args.String()
			}
			result.Output = append(result.Output, item)
		}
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
			if item.Type == "reasoning" && done.EncryptedContent != "" {
				item.EncryptedContent = done.EncryptedContent
			}
			if item.Type == "message" && item.Phase == "" {
				item.Phase = done.Phase
			}
		}
	}
	msg, err := s.clock.message(&result, s.persistent, s.textSent || s.reasoningSent)
	if err != nil {
		return nil, err
	}
	if s.textSent {
		msg.Content = ""
	}
	if s.webSearch {
		s.refs.responses(result.Output)
		s.refs.finish()
	}
	if s.reasoningSent {
		msg.ReasoningContent = ""
	}
	return msg, nil
}
