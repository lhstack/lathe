package cli

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

// Total is a thread high-water mark, not a per-turn charge. Last measures
// the most recent request, including the smaller context after compaction.
type CodexUsage struct {
	Total  events.CodexTokens `json:"total"`
	Last   events.CodexTokens `json:"last"`
	Window int64              `json:"modelContextWindow"`
}

func (s *CodexSession) account(raw gjson.Result) error {
	var usage CodexUsage
	if s.Usage == nil || json.Unmarshal([]byte(raw.Raw), &usage) != nil || usage.Window < 0 {
		return errProtocol
	}
	for _, key := range []string{"total", "last"} {
		part := raw.Get(key)
		for _, field := range []string{"inputTokens", "outputTokens", "totalTokens", "cachedInputTokens", "reasoningOutputTokens", "cacheWriteInputTokens"} {
			v := part.Get(field)
			if !v.Exists() && field == "cacheWriteInputTokens" {
				continue
			} // optional in v2
			if v.Type != gjson.Number || v.Int() < 0 {
				return errProtocol
			}
		}
	}
	return s.Usage(usage)
}

// Stop accepting new work immediately. An already sent task can still receive
// its matching receipt while the server acknowledges cancellation.
func (t *turn) interruptCodex(p *process, thread, id string, early <-chan []byte, steer *codexSteerRequest) error {
	deadline := time.Now().Add(1500 * time.Millisecond)
	ctx, cancel := context.WithDeadline(context.WithoutCancel(t.ctx), deadline)
	defer cancel()
	if err := p.send(fields{"id": 10, "method": "turn/interrupt", "params": fields{"threadId": thread, "turnId": id}}); err != nil {
		return errors.Join(t.ctx.Err(), err)
	}
	completed := false
	for {
		var frame []byte
		if len(early) > 0 {
			frame = <-early
		} else {
			var err error
			frame, err = p.next(ctx, time.Until(deadline))
			if err != nil {
				return t.ctx.Err()
			}
		}
		m := gjson.ParseBytes(frame)
		if steer.matches(m) && steer.resolveTask != nil {
			if err := steer.resolve(m, id); err != nil {
				return err
			}
			steer = nil
			if completed {
				return t.ctx.Err()
			}
			continue
		}
		v := m.Get("params")
		if v.Get("threadId").String() != thread {
			continue
		}
		switch m.Get("method").String() {
		case "thread/tokenUsage/updated":
			if v.Get("turnId").String() == id {
				if err := t.native.account(v.Get("tokenUsage")); err != nil {
					return err
				}
			}
		case "turn/completed":
			if v.Get("turn.id").String() == id {
				if steer != nil && steer.resolveTask != nil {
					completed = true
					continue
				}
				return t.ctx.Err()
			}
		}
	}
}
