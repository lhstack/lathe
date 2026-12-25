package chat

import (
	"strings"

	"lathe/internal/events"
)

// liveReply 只随本轮执行槽存活。和 RunSnapshot 共用 service.mu，先记录再发事件，
// 因而快照可能已包含尚在桥接队列中的片段，前端按 revision 跳过这些片段。
type liveReply struct {
	content, reasoning strings.Builder
	revision           uint64
}

func (s *Service) publishDelta(d events.Delta) {
	s.mu.Lock()
	if run := s.sessions[d.SessionID]; run != nil && !run.ended && run.activeUserSeq == d.UserSeq && d.UserSeq > 0 {
		p := &run.preview
		if d.Replace {
			p.content.Reset()
			p.reasoning.Reset()
		}
		p.content.WriteString(d.Content)
		p.reasoning.WriteString(d.Reasoning)
		p.revision++
		d.Revision = p.revision
	}
	s.mu.Unlock()
	s.emitter.Emit(events.NameAgentDelta, d)
}

func (p *liveReply) snapshot(id string, seq int64) *events.Delta {
	if p.revision == 0 {
		return nil
	}
	return &events.Delta{SessionID: id, UserSeq: seq, Revision: p.revision, Replace: true,
		Content: p.content.String(), Reasoning: p.reasoning.String()}
}
