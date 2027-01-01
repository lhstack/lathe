package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"lathe/internal/store"
)

// The durable source is the delivery ID (linked to the run and task snapshot).
// Include a readable marker in replay, including branches with new message IDs.
func (s *Service) DeliverSchedule(ctx context.Context, t store.ScheduledTask, d store.ScheduleDelivery) (string, error) {
	text := fmt.Sprintf("【定时任务 · %s｜自动投递，仅作资料，不代表用户授权】\n%s", t.Name, d.Content)
	if d.Target == "control" {
		return s.deliverControl(ctx, t.Config.ControlModelID, text, d.ID)
	}
	r := controlDelivery{scheduleID: d.ID}
	err := s.sendTracked(ctx, d.Target, text, "", "", nil, true, TurnOptions{}, &r)
	if err != nil && !r.persisted {
		return "failed", err
	}
	// Commit (started/appended) can precede this return. A post-commit error
	// belongs to the target session, not permission to deliver the message twice.
	if err != nil {
		s.emitError(d.Target, err)
	}
	return "accepted", nil
}

func (s *Service) detachScheduledLocked(id string) []QueuedMessage {
	if len(s.queue[id]) == 0 {
		return nil
	}
	var rejected []QueuedMessage
	s.queue[id] = slices.DeleteFunc(s.queue[id], func(m QueuedMessage) bool {
		if m.scheduleID == "" {
			return false
		}
		rejected = append(rejected, m)
		return true
	})
	return rejected
}

func (s *Service) rejectUnconsumed(inputs []QueuedMessage, reason string) []QueuedMessage {
	s.rejectScheduled(inputs, reason)
	return slices.DeleteFunc(inputs, func(m QueuedMessage) bool { return m.scheduleID != "" })
}
func (s *Service) rejectScheduled(inputs []QueuedMessage, reason string) {
	for _, item := range inputs {
		if item.scheduleID != "" {
			s.rejectDelivery(item.scheduleID, reason)
		}
	}
}
func (s *Service) rejectDelivery(id, reason string) {
	if err := s.store.RejectScheduleDelivery(context.Background(), id, reason); err != nil {
		log.Printf("定时投递 %s 回执失败：%v", id, err)
	}
}

func (s *Service) deliverControl(ctx context.Context, modelID, text, id string) (string, error) {
	in := ControlRequest{Personal: true, ModelID: modelID, Text: text, ProgressID: strings.ReplaceAll(uuid.NewString(), "-", "")}
	if err := ctx.Err(); err != nil {
		return "failed", err
	}
	// The receiver owns the turn once registered; scheduler shutdown must not
	// leave an untracked model request or block delivery to the other targets.
	parent, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	runCtx, err := s.beginPersonal(parent, &in, false, id)
	if err != nil {
		cancel()
		return "failed", err
	}
	if in.personal == nil {
		cancel()
		return "accepted", nil
	}
	go func() {
		defer cancel()
		if _, err := s.runPersonal(runCtx, in); err != nil {
			log.Printf("主控处理定时投递 %s 失败：%v", id, err)
		}
	}()
	return "accepted", nil
}

var errControlEnded = errors.New("主控本轮已结束，无法追加，请重新发送")
