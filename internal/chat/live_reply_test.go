package chat

import (
	"testing"

	"lathe/internal/events"
	"lathe/internal/store"
)

func TestRunSnapshotTracksUnflushedReplyAndRetry(t *testing.T) {
	ctx := t.Context()
	s, db, _, m := newTestService(t)
	id := newSession(t, db, m).ID
	if _, err := s.claimRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	s.setActiveInput(store.Message{SessionID: id, Seq: 7})
	s.publishDelta(events.Delta{SessionID: id, UserSeq: 7, Content: "草稿", Reasoning: "推理"})
	first, _, _, _ := s.RunSnapshot(id)
	s.publishDelta(events.Delta{SessionID: id, UserSeq: 7, Replace: true, Content: "保留"})
	s.publishDelta(events.Delta{SessionID: id, UserSeq: 7, Content: "结果", Reasoning: "思考"})
	q, _, _, _ := s.RunSnapshot(id)
	if first.Preview == nil || first.Preview.Content != "草稿" || first.Preview.Revision != 1 || first.Preview.Reasoning != "推理" || q.Preview == nil || q.Preview.Content != "保留结果" || q.Preview.Reasoning != "思考" || q.Preview.Revision != 3 || q.Preview.UserSeq != q.ActiveUserSeq {
		t.Fatalf("first=%+v last=%+v", first.Preview, q.Preview)
	}
	s.finishRun(id, ctx)
	if q, _, _, _ := s.RunSnapshot(id); q.Preview != nil {
		t.Fatal("preview after completion")
	}
	if rows, err := db.ListMessages(ctx, id); err != nil || len(rows) != 0 {
		t.Fatalf("persisted preview: %v %v", rows, err)
	}
}
