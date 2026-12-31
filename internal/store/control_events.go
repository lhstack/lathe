package store

import (
	"context"
	"encoding/json"
	"time"
)

type ControlEvent struct {
	Ordinal int64           `json:"ordinal"`
	Seq     int64           `json:"turnSeq"`
	Name    string          `json:"event"`
	Data    json.RawMessage `json:"data"`
	Created int64           `json:"created"`
}

// 关联实际轮首 ID。已删除、已作废的来源不得借用其他会话的序号。
func (s *Store) AddControlEvent(ctx context.Context, session string, seq int64, origin, name string, payload []byte) error {
	where, arg := "seq=?", any(seq)
	if origin != "" {
		where, arg = "id=?", origin
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO control_events(session_id,head_id,name,payload,created)
 SELECT session_id,id,?,?,? FROM messages WHERE session_id=? AND `+where+` AND role IN ('user','task')`, name, string(payload), time.Now().UnixMilli(), session, arg)
	return err
}

func (s *Store) ControlEvents(ctx context.Context, session string, start, end int64) ([]ControlEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.ordinal,m.seq,e.name,e.payload,e.created FROM messages m
 JOIN control_events e ON e.session_id=m.session_id AND e.head_id=m.id
 WHERE m.session_id=? AND m.seq BETWEEN ? AND ? ORDER BY e.ordinal`, session, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ControlEvent
	for rows.Next() {
		var e ControlEvent
		var body string
		if err = rows.Scan(&e.Ordinal, &e.Seq, &e.Name, &body, &e.Created); err != nil {
			return nil, err
		}
		e.Data = json.RawMessage(body)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ExecutionPage(ctx context.Context, session string, before int64, limit int) (MessagePage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+messageColumns+` FROM messages WHERE session_id=? AND (?=0 OR seq<?)
 AND seq >= (SELECT min(seq) FROM (SELECT seq FROM messages WHERE session_id=? AND (?=0 OR seq<?) AND role IN ('user','task') ORDER BY seq DESC LIMIT ?))
 ORDER BY seq`, session, before, before, session, before, before, limit)
	if err != nil {
		return MessagePage{}, err
	}
	defer rows.Close()
	items, err := scanMessageRows(rows)
	if err != nil {
		return MessagePage{}, err
	}
	page := MessagePage{Messages: items}
	if len(items) > 0 {
		page.NextBeforeSeq = items[0].Seq
		err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM messages WHERE session_id=? AND seq<? AND role IN ('user','task'))", session, items[0].Seq).Scan(&page.HasMore)
	}
	return page, err
}
