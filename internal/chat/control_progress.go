package chat

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/events"
	"lathe/internal/store"
)

// 只向发起窗口交付展示字段，不转发供应商对象、会话事件或媒体数据。
type ControlProgress struct {
	Revision      int                   `json:"revision"`
	Reasoning     string                `json:"reasoning,omitempty"`
	Text          string                `json:"text,omitempty"`
	Searches      []events.SearchRecord `json:"searches,omitempty"`
	Tools         []ControlTool         `json:"tools,omitempty"`
	Ask           *events.Ask           `json:"ask,omitempty"`
	ProviderInput *ControlProviderInput `json:"providerInput,omitempty"`
	Limited       bool                  `json:"limited,omitempty"`
}

type ControlTool = store.ControlTool

// controlProgress 与主控请求同寿命。轮询只复制变动的快照，不排队保存 token。
type controlProgress struct {
	mu                            sync.Mutex
	closed, live                  bool
	personal                      bool
	view                          ControlProgress
	lastCallID                    string
	text, reasoning               strings.Builder
	previewText, previewReasoning int
	mediaPrefixes                 []string
	asker                         *asker
	stop                          context.CancelCauseFunc
	providerKey                   chan string
}

// ControlProgress 没有列举入口；尚未注册、结束和无变动均返回空。
func (s *Service) ControlProgress(id string, after int) *ControlProgress {
	s.mu.Lock()
	p := s.controlProgress[id]
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || after >= p.view.Revision {
		return nil
	}
	return p.snapshot()
}

func (s *Service) startControlProgress(in ControlRequest, files *controlFiles) (*controlProgress, error) {
	if in.ProgressID == "" {
		return nil, nil
	}
	if len(in.ProgressID) != 32 || in.ProgressID == in.RunID {
		return nil, errors.New("主控进度需要独立的本轮标识")
	}
	if _, err := hex.DecodeString(in.ProgressID); err != nil {
		return nil, errors.New("主控进度标识无效")
	}
	p := newControlProgress(in, files)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() || s.controlProgress[in.ProgressID] != nil {
		return nil, errors.New("主控正在退出或本轮已在执行")
	}
	if s.controlProgress == nil {
		s.controlProgress = make(map[string]*controlProgress)
	}
	s.controlProgress[in.ProgressID] = p
	return p, nil
}

func newControlProgress(in ControlRequest, files *controlFiles) *controlProgress {
	p := &controlProgress{live: in.ProgressID != "", personal: in.Personal}
	if p.live {
		p.asker = newAsker(p)
	}
	if files == nil && in.Audio != nil {
		p.protectMedia(in.Audio.Base64Data)
	}
	if files != nil {
		files.progress = p
		for _, data := range files.media {
			p.protectMedia(data)
		}
	}
	return p
}

func (s *Service) finishControlProgress(id string, p *controlProgress, reply *ControlReply, err error) {
	s.mu.Lock()
	delete(s.controlProgress, id)
	s.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.view.Ask = nil
	status := "ok"
	if err != nil {
		status = "error"
	}
	if reply.Stopped || errors.Is(err, context.Canceled) {
		status = "interrupted"
	}
	p.finishSearches(status)
	// 成功时正文由 reply.Text 唯一交付；失败/停止时保留最后一次的部分输出。
	if status == "ok" {
		p.text.Reset()
	}
	p.view.Revision++
	reply.Progress = p.snapshot()
}

// 调用方持锁。Builder 只追加或 Reset，已返回的字符串不会被后续更新修改。
func (p *controlProgress) snapshot() *ControlProgress {
	v := p.view
	v.Text = p.safePreview(p.text.String())
	if current := p.safePreview(p.reasoning.String()); current != "" {
		if v.Reasoning != "" {
			v.Reasoning += "\n\n"
		}
		v.Reasoning += current
	}
	v.Tools = slices.Clone(v.Tools)
	if v.Ask != nil {
		ask := *v.Ask
		ask.Options = slices.Clone(ask.Options)
		v.Ask = &ask
	}
	v.Searches = slices.Clone(v.Searches)
	return &v
}

// 只记短前缀。供应商可能把原始媒体拆在任意两个 token 之间；发布时暂扣
// 与前缀重合的尾部，确认不是媒体后自然补齐。整条回复仍由 dispatchControl 校验。
func (p *controlProgress) protectMedia(data string) {
	if data != "" {
		p.mediaPrefixes = append(p.mediaPrefixes, strings.Clone(data[:min(len(data), 32)]))
	}
}

func (p *controlProgress) safePreview(text string) string {
	for _, prefix := range p.mediaPrefixes {
		if at := strings.Index(text, prefix); at >= 0 {
			text = text[:at]
		}
		for n := min(len(text), len(prefix)-1); n > 0; n-- {
			if strings.HasSuffix(text, prefix[:n]) {
				text = text[:len(text)-n]
				break
			}
		}
	}
	return text
}

func (p *controlProgress) observeSearch(r events.SearchRecord) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	// 供应商会继续补写同一 URL 的引用标识。保留本次更新的独立副本。
	r.Steps = slices.Clone(r.Steps)
	for _, links := range []*[]events.SearchLink{&r.Pages, &r.Citations} {
		*links = slices.Clone(*links)
		for i, link := range *links {
			if p.hasMedia(link.Title) || p.hasMedia(link.URL) {
				(*links)[i] = events.SearchLink{Title: "已拦截原始媒体数据"}
				continue
			}
			(*links)[i].RefIDs = slices.Clone(link.RefIDs)
		}
	}
	if len(p.mediaPrefixes) > 0 {
		for _, step := range r.Steps {
			if p.hasMedia(step.Query) || p.hasMedia(step.URL) {
				r = events.SearchRecord{ID: r.ID, Revision: r.Revision, Status: "error", Error: "已拦截原始媒体数据"}
				break
			}
		}
	}
	i := slices.IndexFunc(p.view.Searches, func(old events.SearchRecord) bool { return old.ID == r.ID })
	if i < 0 {
		if len(p.view.Searches) >= 64 {
			p.view.Limited = true
			return
		}
		p.view.Searches = append(p.view.Searches, r)
	} else {
		old := p.view.Searches[i]
		if old.Status != "running" || r.Revision <= old.Revision {
			return
		}
		p.view.Searches[i] = r
	}
	p.view.Revision++
}

func (p *controlProgress) hasMedia(text string) bool {
	return slices.ContainsFunc(p.mediaPrefixes, func(prefix string) bool { return strings.Contains(text, prefix) })
}

func (p *controlProgress) finishSearches(status string) {
	for i := range p.view.Searches {
		r := &p.view.Searches[i]
		if r.Status == "running" {
			r.Status = status
			r.Revision++
		}
	}
}

func (p *controlProgress) retry(_, _ int, _ error, _ time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetStep()
	p.finishSearches("retried")
}

func (p *controlProgress) resetStep() {
	p.text.Reset()
	p.reasoning.Reset()
	p.previewText, p.previewReasoning = 0, 0
	p.view.Revision++
}

// 重试层先预览再回放合并批次。分别扣除两个字段已预览的字节，不按 chunk 数猜测。
func (p *controlProgress) preview(_ context.Context, m *schema.Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if m == nil {
		p.resetStep()
		return
	}
	p.previewText += len(m.Content)
	p.previewReasoning += len(m.ReasoningContent)
	p.appendText(m.Content, m.ReasoningContent)
}

func (p *controlProgress) consume(m *schema.Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, r := min(len(m.Content), p.previewText), min(len(m.ReasoningContent), p.previewReasoning)
	p.previewText -= t
	p.previewReasoning -= r
	p.appendText(m.Content[t:], m.ReasoningContent[r:])
}

func (p *controlProgress) appendText(text, reasoning string) {
	if text == "" && reasoning == "" {
		return
	}
	p.appendBounded(&p.text, text, 0)
	p.appendBounded(&p.reasoning, reasoning, len(p.view.Reasoning))
	p.view.Revision++
}

func (p *controlProgress) appendBounded(b *strings.Builder, part string, committed int) {
	left := max(0, (1<<20)-b.Len()-committed)
	if len(part) > left {
		p.view.Limited = true
		for left > 0 && !utf8.RuneStart(part[left]) {
			left--
		}
		part = part[:left]
	}
	b.WriteString(part)
}

func (p *controlProgress) commitStep(out *schema.Message) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetStep()
	if out.ReasoningContent != "" {
		if p.view.Reasoning != "" {
			p.view.Reasoning += "\n\n"
		}
		p.appendBounded(&p.reasoning, out.ReasoningContent, len(p.view.Reasoning))
		p.view.Reasoning += p.reasoning.String()
		p.reasoning.Reset()
	}
	p.finishSearches("ok")
}

func (t *controlDispatch) requestControl(ctx context.Context, cm model.ToolCallingChatModel, input []*schema.Message, tools []*schema.ToolInfo) (*schema.Message, error) {
	// 未订阅过程的同步调用保留原契约；绝不在流式失败后重发请求。
	if (t.bash != nil || t.personal != nil) && !t.timed {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
	}
	if t.progress == nil || !t.progress.live {
		return cm.Generate(ctx, input, model.WithTools(tools))
	}
	stream, err := cm.Stream(ctx, input, model.WithTools(tools))
	if err != nil {
		return nil, err
	}
	if stream == nil {
		return nil, errors.New("主控响应流为空")
	}
	defer stream.Close()
	var chunks []*schema.Message
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if chunk == nil {
			continue
		}
		t.progress.consume(chunk)
		chunks = append(chunks, chunk)
	}
	if len(chunks) == 0 {
		return nil, errors.New("主控模型未返回内容")
	}
	return schema.ConcatMessages(chunks)
}

// 菜单和时钟也保留实际参数；供应商的调用 ID 仅用于内部配对和媒体注入。
func (t *controlDispatch) trackControlTool(ctx context.Context, raw schema.ToolCall, invoke func() ([]*schema.Message, error)) ([]*schema.Message, error) {
	if t.progress == nil {
		return invoke()
	}
	tool := t.progress.startTool(raw.ID, raw.Function.Name, raw.Function.Arguments)
	started := time.Now()
	results, err := invoke()
	var content string
	if len(results) > 0 {
		content = results[0].Content
	} else if err == nil {
		content = "已生成提议，等待用户确认，尚未执行"
	}
	t.progress.endTool(tool, content, time.Since(started), err, err != nil && ctx.Err() != nil)
	return results, err
}

func (p *controlProgress) startTool(callID, name, arguments string) ControlTool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastCallID = callID
	i := len(p.view.Tools)
	if p.hasMedia(arguments) {
		arguments = "已拦截原始媒体数据"
	}
	tool := ControlTool{CallID: fmt.Sprintf("control-%d", i+1), Index: i, Name: name, Arguments: arguments, Status: "running"}
	p.view.Tools = append(p.view.Tools, tool)
	p.view.Revision++
	return tool
}

func (p *controlProgress) endTool(tool ControlTool, content string, duration time.Duration, err error, stopped bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	tool.DurationMs = duration.Milliseconds()
	if p.hasMedia(content) {
		content = "已拦截原始媒体数据"
	}
	tool.Content = content
	switch {
	case stopped:
		tool.Status, tool.Error = "interrupted", "调用已中断"
	case err != nil:
		tool.Status, tool.Error = "error", "调用未完成"
	case tool.Status == "running":
		tool.Status = "ok"
	}
	p.view.Tools[tool.Index] = tool
	if tool.Name == "ask_user" {
		p.view.Ask = nil
	}
	p.view.Revision++
}

// 每次只向 ToolsNode 提交一次调用。核对真实调用 ID，界面仍使用本轮的展示 ID。
func (p *controlProgress) completedTool(id string) (ControlTool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastCallID != id || len(p.view.Tools) == 0 {
		return ControlTool{}, false
	}
	tool := p.view.Tools[len(p.view.Tools)-1]
	return tool, tool.Status != "running"
}
