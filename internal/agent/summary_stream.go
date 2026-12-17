package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

const summaryTimeout = 5 * time.Minute

type summaryRequestError struct{ cause error }

func (e *summaryRequestError) Error() string { return e.cause.Error() }
func (e *summaryRequestError) Unwrap() error { return e.cause }

// SummaryModel 让只调用 Generate 的摘要中间件按会话选择同步或流式端点。
// 仅在真正压缩时解析模型，避免失效的摘要配置阻止正常对话。
type SummaryModel struct {
	Resolve    func(context.Context) (cm model.BaseChatModel, synchronous bool, err error)
	OnProgress func(runes int)
}

func (m *SummaryModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	cm, synchronous, err := m.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	input = summaryTextInput(input)
	if !synchronous {
		return cm.Stream(ctx, input, opts...)
	}
	// 同步正文作为单块复用相同的完成标记、空白校验和进度逻辑。
	msg, err := cm.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func (m *SummaryModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	// 每次生成摘要共享一个时限，包含解析、建连、重试等待和读流；不修改主对话的上下文。
	summaryCtx, cancel := context.WithTimeout(ctx, summaryTimeout)
	defer cancel()
	msg, err := m.generate(summaryCtx, input, opts...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if summaryCtx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("压缩摘要超时（5 分钟），已保留原始历史：%w", context.DeadlineExceeded)
	}
	if err != nil {
		return nil, &summaryRequestError{cause: err}
	}
	return msg, err
}

func (m *SummaryModel) generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	stream, err := m.Stream(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	if stream == nil {
		return nil, errors.New("摘要模型没有返回流")
	}
	defer stream.Close()

	// 中间件只使用正文。按块汇总，不保留思考内容，也不把摘要混进对话 delta。
	var text strings.Builder
	var finish string
	var last time.Time
	count, reported := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunk, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取摘要流失败：%w", err)
		}
		if chunk == nil {
			continue
		}
		if meta := chunk.ResponseMeta; meta != nil && meta.FinishReason != "" {
			finish = meta.FinishReason
		}
		start := text.Len()
		for _, part := range chunk.AssistantGenMultiContent {
			if part.Type == schema.ChatMessagePartTypeText {
				text.WriteString(part.Text)
			}
		}
		if text.Len() == start {
			text.WriteString(chunk.Content)
		}
		count += utf8.RuneCountInString(text.String()[start:])
		if m.OnProgress != nil && count > reported && time.Since(last) >= 200*time.Millisecond {
			m.OnProgress(count)
			last, reported = time.Now(), count
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 部分 SDK 将网关提前断开也表示成 EOF。不能将残缺正文当成有效摘要。
	switch strings.ToLower(finish) {
	case "stop", "end_turn", "stop_sequence":
	case "":
		return nil, fmt.Errorf("摘要缺少完成标记：%w", io.ErrUnexpectedEOF)
	default:
		return nil, fmt.Errorf("摘要生成未正常完成：%s", finish)
	}
	if strings.TrimSpace(text.String()) == "" {
		return nil, errors.New("摘要模型没有返回正文")
	}
	if m.OnProgress != nil && count > reported {
		m.OnProgress(count)
	}
	return schema.AssistantMessage(text.String(), nil), nil
}
