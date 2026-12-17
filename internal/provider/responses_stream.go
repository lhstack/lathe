package provider

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v3/responses"
)

func (m *responsesModel) Stream(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	req, err := m.request(messages, opts)
	if err != nil {
		return nil, err
	}
	stream := m.api.NewStreaming(ctx, req)
	if err := stream.Err(); err != nil {
		stream.Close()
		return nil, fmt.Errorf("provider: Responses stream: %w", err)
	}
	reader, writer := schema.Pipe[*schema.Message](8)
	go func() {
		defer writer.Close()
		defer stream.Close()
		state := responseStream{
			items:     make(map[int64]responses.ResponseOutputItemUnion),
			arguments: make(map[int64]*strings.Builder),
		}
		for stream.Next() {
			chunk, done, err := state.consume(stream.Current())
			if chunk != nil || err != nil {
				if writer.Send(chunk, err) {
					return
				}
			}
			if done || err != nil {
				return
			}
		}
		err := stream.Err()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		writer.Send(nil, fmt.Errorf("provider: Responses stream: %w", err))
	}()
	return reader, nil
}

// 正文和摘要即时发送。工具参数按 output_index 拼接，完成后才交给 Agent，
// 避免断流时执行半截参数；同时保留 output_item.done 才有的加密推理内容。
type responseStream struct {
	items                 map[int64]responses.ResponseOutputItemUnion
	arguments             map[int64]*strings.Builder
	textSent, summarySent bool
}

func (s *responseStream) consume(ev responses.ResponseStreamEventUnion) (*schema.Message, bool, error) {
	switch ev.Type {
	case "response.output_text.delta", "response.refusal.delta":
		if ev.Delta != "" {
			s.textSent = true
			return schema.AssistantMessage(ev.Delta, nil), false, nil
		}
	case "response.reasoning_summary_text.delta":
		if ev.Delta != "" {
			s.summarySent = true
			return &schema.Message{Role: schema.Assistant, ReasoningContent: ev.Delta}, false, nil
		}
	case "response.output_item.added", "response.output_item.done":
		item := ev.Item
		if item.Type == "function_call" && item.Arguments.OfString != "" {
			delete(s.arguments, ev.OutputIndex)
		}
		s.items[ev.OutputIndex] = item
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
	case "response.failed", "response.incomplete", "response.cancelled", "error":
		detail := strings.TrimSpace(fmt.Sprintf("%s %s %s %s %s", ev.Code, ev.Message,
			ev.Response.Error.Code, ev.Response.Error.Message, ev.Response.IncompleteDetails.Reason))
		return nil, true, fmt.Errorf("provider: Responses %s: %s", ev.Type, detail)
	}
	return nil, false, nil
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
	}
	// 部分网关的 completed 快照省略已在 done 事件发送过的密文。
	for i := range result.Output {
		item := &result.Output[i]
		if item.Type == "reasoning" && item.EncryptedContent == "" {
			if done := s.items[int64(i)]; done.ID == item.ID {
				item.EncryptedContent = done.EncryptedContent
			}
		}
	}
	msg, err := responseMessage(&result)
	if err != nil {
		return nil, err
	}
	if s.textSent {
		msg.Content = ""
	}
	if s.summarySent {
		msg.ReasoningContent = ""
	}
	return msg, nil
}
