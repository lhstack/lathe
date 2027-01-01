package chat

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"
	"lathe/internal/events"
	"lathe/internal/store"
)

type controlAppend struct {
	text     string
	delivery string
	done     chan error
}

// AppendControl requires the exact turn visible to the sender. A stale page
// cannot submit to a different turn or acquire the desktop's privileges.
func (s *Service) AppendControl(ctx context.Context, turnID, text string, desktop bool) error {
	text = controlSafe(strings.TrimSpace(text))
	if text == "" || utf8.RuneCountInString(text) > 8192 {
		return errors.New("追加文字必须在 1 至 8192 字之间")
	}
	s.mu.Lock()
	p := s.personalActive
	if p == nil || turnID != p.id || s.closed.Load() {
		s.mu.Unlock()
		return errControlEnded
	}
	if p.desktop && !desktop {
		s.mu.Unlock()
		return errors.New("请在桌面端追加到当前主控回合")
	}
	done := make(chan error, 1)
	err := p.offer(controlAppend{text: text, done: done})
	s.mu.Unlock()
	if err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *personalTurn) offer(item controlAppend) error {
	if p.sealed {
		return errControlEnded
	}
	if len(p.inbox) >= 32 || p.inputSize+len(item.text) > 256<<10 {
		return errors.New("本轮追加输入过多，请等待本轮结束")
	}
	p.inbox = append(p.inbox, item)
	p.inputSize += len(item.text)
	return nil
}

func (s *Service) prepareAutomaticControl(ctx context.Context, in *ControlRequest) error {
	m, err := s.store.GetModel(ctx, in.ModelID)
	if err != nil {
		return err
	}
	selected, err := s.scheduleModel(ctx, store.ScheduleDefinition{ProviderID: m.ProviderID, ModelID: m.ID})
	if err != nil {
		return err
	}
	if usesClientClock(selected.creds) {
		in.RunID = strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	return nil
}

// A control-only delivery produces no session queue events. Invalidate the
// monitor after the write, never broadcasting questions or answers.
func (s *Service) controlHistoryChanged() {
	s.mu.Lock()
	s.personalRevision++
	s.mu.Unlock()
	if !s.closed.Load() {
		s.emitter.Emit(events.NameControlHistoryChanged, struct{}{})
	}
}

func (s *Service) releasePersonal(p *personalTurn) {
	p.cancel()
	s.mu.Lock()
	p.sealed = true
	rest := p.inbox
	p.inbox = nil
	s.mu.Unlock()
	s.finishControlAppends(rest, errControlEnded)
	s.controlHistoryChanged()
	s.mu.Lock()
	s.personalActive = nil
	close(s.personalDone)
	s.personalDone = nil
	s.personalMu.Unlock()
	s.mu.Unlock()
}

// Take input only after the whole tool group or a natural assistant answer.
// Empty final check and sealing share the same lock as submission.
func (t *controlDispatch) takeControlAppends(ctx context.Context, final bool) ([]*schema.Message, error) {
	p := t.personal
	if p == nil {
		return nil, nil
	}
	s := t.service
	s.mu.Lock()
	items := p.inbox
	p.inbox = nil
	if final && len(items) == 0 {
		p.sealed = true
	}
	s.mu.Unlock()
	if len(items) == 0 {
		return nil, nil
	}
	var suffix strings.Builder
	var deliveries []string
	var messages []*schema.Message
	for _, item := range items {
		suffix.WriteString("\n\n［追加］")
		suffix.WriteString(item.text)
		messages = append(messages, schema.UserMessage(item.text))
		if item.delivery != "" {
			deliveries = append(deliveries, item.delivery)
		}
	}
	err := s.store.AppendControlInputs(ctx, p.id, suffix.String(), deliveries)
	s.finishControlAppends(items, err)
	if err != nil {
		return nil, err
	}
	p.question += suffix.String()
	for _, item := range items {
		if item.delivery == "" {
			p.manualTexts = append(p.manualTexts, item.text)
		} else {
			p.hasScheduledInput = true
		}
	}
	s.controlHistoryChanged()
	return messages, nil
}

func (s *Service) finishControlAppends(items []controlAppend, err error) {
	for _, item := range items {
		if item.done != nil {
			item.done <- err
		}
		if item.delivery != "" && err != nil {
			s.rejectDelivery(item.delivery, err.Error())
		}
	}
}
