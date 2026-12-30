package chat

import (
	"context"
	"time"

	"github.com/cloudwego/eino/schema"
	"lathe/internal/agent"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func (s *Service) ContextBreakdown(ctx context.Context, id string) (store.ContextBreakdown, error) {
	session, err := s.store.GetSession(ctx, id)
	if err != nil {
		return store.ContextBreakdown{}, err
	}
	b, err := s.store.ContextBreakdown(ctx, id)
	if err != nil {
		return b, err
	}
	if b.CapturedAt != 0 && session.ContextUsed > 0 {
		return b, nil
	}
	// A pre-upgrade session has no recorded tools or injected media. Never launch
	// MCP servers or fabricate those numbers just because a details panel opened.
	b = store.ContextBreakdown{}
	history, err := s.loadHistory(ctx, id)
	if err != nil {
		return b, err
	}
	for _, msg := range history {
		addMessageTokens(&b, msg)
	}
	return b, nil
}

// Observe the actual tool list and media after all middleware. Do not derive
// percentages from billing totals, re-read request logs, or store request bodies.
func (s *Service) trackBreakdown(ctx context.Context, id string, turn *turnModel, sections promptSections, instruction string, next provider.ObserveAttempt) provider.ObserveAttempt {
	return func(n int, msgs []*schema.Message, tools []*schema.ToolInfo) func(provider.AttemptUsage, error) {
		b := store.ContextBreakdown{Tools: agent.ToolTokens(tools), Source: "input"}
		for _, msg := range msgs {
			addMessageTokens(&b, msg)
		}
		b.PromptSnapshotID = s.promptSnapshots.remember(id, observedSystemPrompt(msgs, sections, instruction))
		turn.breakdown.Store(&b)
		s.saveBreakdown(ctx, id, b)
		if next != nil {
			return next(n, msgs, tools)
		}
		return nil
	}
}
func (s *Service) saveBreakdown(ctx context.Context, id string, b store.ContextBreakdown) {
	b.CapturedAt = time.Now().UnixMilli()
	if err := s.store.SetContextBreakdown(context.WithoutCancel(ctx), id, b); err != nil {
		s.emitError(id, err)
	}
}
func addMessageTokens(b *store.ContextBreakdown, m *schema.Message) {
	if m == nil {
		return
	}
	text := agent.PartTokens(schema.ChatMessagePartTypeText, m.Content)
	b.Reasoning += agent.PartTokens(schema.ChatMessagePartTypeText, m.ReasoningContent)
	for _, call := range m.ToolCalls {
		b.Calls += agent.PartTokens(schema.ChatMessagePartTypeText, call.Function.Name) + agent.PartTokens(schema.ChatMessagePartTypeText, call.Function.Arguments)
	}
	part := func(kind schema.ChatMessagePartType, body string) {
		n := agent.PartTokens(kind, body)
		switch kind {
		case schema.ChatMessagePartTypeText:
			text += n
		case schema.ChatMessagePartTypeImageURL:
			b.Images += n
		case schema.ChatMessagePartTypeAudioURL:
			b.Audio += n
		case schema.ChatMessagePartTypeVideoURL:
			b.Video += n
		default:
			b.Other += n
		}
	}
	for _, p := range m.UserInputMultiContent {
		part(p.Type, p.Text)
	}
	for _, p := range m.MultiContent {
		part(p.Type, p.Text)
	}
	for _, p := range m.AssistantGenMultiContent {
		if p.Reasoning != nil {
			b.Reasoning += agent.PartTokens(schema.ChatMessagePartTypeText, p.Reasoning.Text)
		} else {
			part(p.Type, p.Text)
		}
	}
	switch m.Role {
	case schema.System, provider.RoleDeveloper:
		b.System += text
	case schema.User:
		b.User += text
	case schema.Assistant:
		b.Assistant += text
	case schema.Tool:
		b.Results += text
	default:
		b.Other += text
	}
}
