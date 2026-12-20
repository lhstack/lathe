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

const summaryTimeout = 20 * time.Minute

var ErrSummaryOutputLimit = errors.New("摘要达到输出上限（max_tokens），已丢弃不完整的摘要。请调高摘要模型的最大输出或降低推理级别")

// SummaryModel 让只调用 Generate 的摘要中间件按会话选择同步或流式端点。
// 仅在真正压缩时解析模型，避免失效的摘要配置阻止正常对话。
type SummaryModel struct {
	Resolve    func(context.Context) (cm model.BaseChatModel, synchronous bool, err error)
	OnProgress func(runes, reasoningRunes int)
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
		return nil, fmt.Errorf("压缩摘要超时（%d 分钟），已保留原始历史：%w", summaryTimeout/time.Minute, context.DeadlineExceeded)
	}
	return msg, err
}

// SummaryProgress 在探读和最终消费时各自从零计数。思考只计可见字符，不进入摘要。
type SummaryProgress struct {
	Runes, ReasoningRunes int
	last                  time.Time
	finish                string
	hasBody               bool
}

// Add 返回本块正文以及是否需要推送进度。首个正文块不受上一条思考进度节流影响。
func (p *SummaryProgress) Add(chunk *schema.Message) (string, bool) {
	var parts strings.Builder
	for _, part := range chunk.AssistantGenMultiContent {
		if part.Type == schema.ChatMessagePartTypeText {
			parts.WriteString(part.Text)
		}
	}
	if parts.Len() == 0 {
		for _, part := range chunk.MultiContent {
			if part.Type == schema.ChatMessagePartTypeText {
				parts.WriteString(part.Text)
			}
		}
	}
	body := chunk.Content
	if parts.Len() > 0 {
		body = parts.String()
	}
	if meta := chunk.ResponseMeta; meta != nil && meta.FinishReason != "" {
		p.finish = meta.FinishReason
	}
	p.hasBody = p.hasBody || strings.TrimSpace(body) != ""
	firstBody := p.Runes == 0 && body != ""
	p.Runes += utf8.RuneCountInString(body)
	p.ReasoningRunes += utf8.RuneCountInString(chunk.ReasoningContent)
	if firstBody || (body != "" || chunk.ReasoningContent != "") && time.Since(p.last) >= 200*time.Millisecond {
		p.last = time.Now()
		return body, true
	}
	return body, false
}

// CheckOutputLimit 只识别供应商报告的截断。无正文的完成标记仍由最终消费处理。
func (p *SummaryProgress) CheckOutputLimit(chunk *schema.Message) error {
	if p.Runes > 0 && chunk.ResponseMeta != nil {
		switch strings.ToLower(chunk.ResponseMeta.FinishReason) {
		case "max_tokens", "length":
			return ErrSummaryOutputLimit
		}
	}
	return nil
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
	var progress SummaryProgress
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
		body, report := progress.Add(chunk)
		if err := progress.CheckOutputLimit(chunk); err != nil {
			return nil, err
		}
		text.WriteString(body)
		if report && m.OnProgress != nil {
			m.OnProgress(progress.Runes, progress.ReasoningRunes)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := progress.Validate(); err != nil {
		return nil, err
	}
	if m.OnProgress != nil {
		m.OnProgress(progress.Runes, progress.ReasoningRunes)
	}
	return schema.AssistantMessage(text.String(), nil), nil
}

func (p *SummaryProgress) Validate() error {
	// 部分 SDK 将网关提前断开也表示成 EOF。不能将残缺正文当成有效摘要。
	switch strings.ToLower(p.finish) {
	case "stop", "end_turn", "stop_sequence":
	case "max_tokens", "length":
		return ErrSummaryOutputLimit
	case "":
		return fmt.Errorf("摘要缺少完成标记：%w", io.ErrUnexpectedEOF)
	default:
		return fmt.Errorf("摘要生成未正常完成：%s", p.finish)
	}
	if !p.hasBody {
		return errors.New("摘要模型没有返回正文")
	}
	return nil
}
