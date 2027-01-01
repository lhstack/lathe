package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"lathe/internal/events"
	"slices"
	"time"
)

// 与项目消息、供应商、模型生命周期无关。epoch 只切换主控对话，不清除长期事实。
const controlSchema = `
CREATE TABLE IF NOT EXISTS control_state (
 id INTEGER PRIMARY KEY CHECK(id=1), epoch INTEGER NOT NULL DEFAULT 1
);
INSERT OR IGNORE INTO control_state(id) VALUES(1);
CREATE TABLE IF NOT EXISTS control_turns (
 seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, epoch INTEGER NOT NULL,
 question TEXT NOT NULL, answer TEXT NOT NULL DEFAULT '', status TEXT NOT NULL,
 schedule_sources TEXT NOT NULL DEFAULT '[]',
 created INTEGER NOT NULL, digest TEXT NOT NULL DEFAULT '', distilled INTEGER NOT NULL DEFAULT 0, hidden INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS control_recent ON control_turns(epoch,seq);
CREATE TABLE IF NOT EXISTS control_attachments (
 turn_id TEXT PRIMARY KEY REFERENCES control_turns(id), attachments TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS control_receipts (
 turn_id TEXT NOT NULL, call_id TEXT NOT NULL, name TEXT NOT NULL, target TEXT NOT NULL,
 status TEXT NOT NULL, summary TEXT NOT NULL, created INTEGER NOT NULL, tool_detail TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(turn_id,call_id)
);
CREATE TABLE IF NOT EXISTS control_memories (
 id TEXT PRIMARY KEY, kind TEXT NOT NULL, scope TEXT NOT NULL, topic TEXT NOT NULL,
 content TEXT NOT NULL, source INTEGER NOT NULL, pinned INTEGER NOT NULL, updated INTEGER NOT NULL,
 UNIQUE(scope,topic)
);
CREATE TABLE IF NOT EXISTS control_events (
 ordinal INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, head_id TEXT NOT NULL,
 name TEXT NOT NULL, payload TEXT NOT NULL, created INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS control_event_turn ON control_events(session_id,head_id,ordinal);
CREATE TRIGGER IF NOT EXISTS control_drop_events AFTER DELETE ON messages BEGIN
 DELETE FROM control_events WHERE session_id=OLD.session_id AND head_id=OLD.id;
END;
`

type ControlRecord struct {
	ScheduleSources []events.ScheduleSource `json:"scheduleSources,omitempty"`
	Seq             int64                   `json:"seq"`
	ID              string                  `json:"id"`
	Question        string                  `json:"question"`
	Answer          string                  `json:"answer"`
	Status          string                  `json:"status"`
	Created         int64                   `json:"created"`
	Digest          string                  `json:"digest,omitempty"`
	Receipts        []ControlReceipt        `json:"receipts,omitempty"`
	Attachments     []Attachment            `json:"attachments,omitempty"`
}

// ControlTool 与实时工具卡共用同一个展示结构。历史只接收脱敏副本。
type ControlTool struct {
	CallID     string `json:"callId"`
	Index      int    `json:"index"`
	Name       string `json:"name"`
	Arguments  string `json:"arguments"`
	Content    string `json:"content"`
	Status     string `json:"status"`
	DurationMs int64  `json:"durationMs"`
	Error      string `json:"error"`
}

type ControlReceipt struct {
	Tool    *ControlTool `json:"tool,omitempty"`
	TurnID  string       `json:"turnId"`
	CallID  string       `json:"callId"`
	Name    string       `json:"name"`
	Target  string       `json:"target"`
	Status  string       `json:"status"`
	Summary string       `json:"summary"`
	Created int64        `json:"created"`
}

type ControlMemory struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Scope   string `json:"scope"`
	Topic   string `json:"topic"`
	Content string `json:"content"`
	Source  int64  `json:"source"`
	Pinned  bool   `json:"pinned"`
	Updated int64  `json:"updated"`
}

func (s *Store) BeginControl(ctx context.Context, id, question string) (int64, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO control_turns(id,epoch,question,status,created)
 SELECT ?,epoch,?,'running',? FROM control_state WHERE id=1`, id, question, time.Now().UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: begin control: %w", err)
	}
	return r.LastInsertId()
}

func (s *Store) FinishControl(ctx context.Context, id, status, answer, digest string) error {
	return controlChanged(s.db.ExecContext(ctx, `UPDATE control_turns SET status=?,answer=?,digest=? WHERE id=? AND status='running'`, status, answer, digest, id))
}

func controlChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("store: control record changed or missing")
	}
	return nil
}

func (s *Store) NewControlThread(ctx context.Context) error {
	return controlChanged(s.db.ExecContext(ctx, "UPDATE control_state SET epoch=epoch+1 WHERE id=1"))
}

// SaveControlAttachments 只为当前对话的执行轮登记一次；沿用消息附件的相对路径元数据。
func (s *Store) SaveControlAttachments(ctx context.Context, id string, items []Attachment) error {
	if len(items) == 0 {
		return errors.New("store: empty control attachment batch")
	}
	raw, err := encodeAttachments(items)
	if err != nil {
		return err
	}
	return controlChanged(s.db.ExecContext(ctx, `INSERT INTO control_attachments(turn_id,attachments)
 SELECT id,? FROM control_turns WHERE id=? AND status='running' AND hidden=0
 AND epoch=(SELECT epoch FROM control_state WHERE id=1)`, raw, id))
}

// 调用前 INSERT 是一次性执行凭证，绝不以重试覆盖同一个调用。
func (s *Store) BeginControlAction(ctx context.Context, r ControlReceipt) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO control_receipts(turn_id,call_id,name,target,status,summary,created)
 VALUES(?,?,?,?,'running','',?)`, r.TurnID, r.CallID, r.Name, r.Target, time.Now().UnixMilli())
	return err
}

func (s *Store) EndControlAction(ctx context.Context, r ControlReceipt) error {
	var detail string
	if r.Tool != nil {
		raw, err := json.Marshal(r.Tool)
		if err != nil {
			return fmt.Errorf("store: encode control tool: %w", err)
		}
		detail = string(raw)
	}
	return controlChanged(s.db.ExecContext(ctx, `UPDATE control_receipts SET status=?,summary=?,tool_detail=? WHERE turn_id=? AND call_id=? AND status='running'`, r.Status, r.Summary, detail, r.TurnID, r.CallID))
}

func (r *ControlReceipt) decodeTool(raw string) error {
	if raw == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), &r.Tool); err != nil {
		return fmt.Errorf("store: decode control tool: %w", err)
	}
	return nil
}

func (s *Store) ControlReceipts(ctx context.Context, id string) ([]ControlReceipt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT turn_id,call_id,name,target,status,summary,created,tool_detail
 FROM control_receipts WHERE turn_id=? ORDER BY rowid`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var receipts []ControlReceipt
	for rows.Next() {
		var r ControlReceipt
		var detail string
		if err := rows.Scan(&r.TurnID, &r.CallID, &r.Name, &r.Target, &r.Status, &r.Summary, &r.Created, &detail); err != nil {
			return nil, err
		}
		if err := r.decodeTool(detail); err != nil {
			return nil, err
		}
		receipts = append(receipts, r)
	}
	return receipts, rows.Err()
}

// 只允许从现有记忆追溯用户原话，不提供任意历史编号直读入口。
func (s *Store) ControlMemorySource(ctx context.Context, id string) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT t.question FROM control_memories m JOIN control_turns t ON m.source=t.seq WHERE m.id=?`, id).Scan(&text)
	return text, err
}

func (s *Store) ControlRecords(ctx context.Context, before int64, limit int, recall bool) ([]ControlRecord, error) {
	rows, err := s.db.QueryContext(ctx, `WITH recent AS (
 SELECT seq,id,question,answer,status,created,digest,schedule_sources FROM control_turns
 WHERE epoch=(SELECT epoch FROM control_state WHERE id=1) AND (?=0 OR seq<?)
 AND (?=0 OR (status!='running' AND hidden=0))
 ORDER BY seq DESC LIMIT ?)
 SELECT t.*,coalesce(r.call_id,''),coalesce(r.name,''),coalesce(r.target,''),coalesce(r.status,''),coalesce(r.summary,''),coalesce(r.created,0),coalesce(a.attachments,''),
 CASE WHEN ? THEN '' ELSE coalesce(r.tool_detail,'') END
 FROM recent t LEFT JOIN control_receipts r ON r.turn_id=t.id
 LEFT JOIN control_attachments a ON a.turn_id=t.id ORDER BY t.seq,r.rowid`, before, before, recall, limit, recall)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ControlRecord{}
	for rows.Next() {
		var t ControlRecord
		var r ControlReceipt
		var uploads, detail, sources string
		if err = rows.Scan(&t.Seq, &t.ID, &t.Question, &t.Answer, &t.Status, &t.Created, &t.Digest, &sources, &r.CallID, &r.Name, &r.Target, &r.Status, &r.Summary, &r.Created, &uploads, &detail); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Seq != t.Seq {
			t.Attachments, err = decodeAttachments(uploads)
			if err != nil {
				return nil, fmt.Errorf("store: control turn %d: %w", t.Seq, err)
			}
			if !recall {
				if err := json.Unmarshal([]byte(sources), &t.ScheduleSources); err != nil {
					return nil, fmt.Errorf("store: control schedule sources: %w", err)
				}
				// 与对话共用原件预览。工作区副本位置只供服务端回放。
				for j := range t.Attachments {
					t.Attachments[j].WorkspacePath = ""
				}
			}
			out = append(out, t)
		}
		if r.CallID != "" {
			if err := r.decodeTool(detail); err != nil {
				return nil, err
			}
			r.TurnID = t.ID
			last := &out[len(out)-1]
			last.Receipts = append(last.Receipts, r)
		}
	}
	return out, rows.Err()
}

func (s *Store) ControlMemories(ctx context.Context) ([]ControlMemory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,kind,scope,topic,content,source,pinned,updated FROM control_memories ORDER BY pinned DESC,updated DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ControlMemory{}
	for rows.Next() {
		var m ControlMemory
		if err = rows.Scan(&m.ID, &m.Kind, &m.Scope, &m.Topic, &m.Content, &m.Source, &m.Pinned, &m.Updated); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// 纠正或忘记时同时撤回相关原文的自动回放和派生摘要，保留本机可见历史。
func (s *Store) ChangeControlMemory(ctx context.Context, m ControlMemory, forget bool) (ControlMemory, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return m, err
	}
	defer tx.Rollback()
	var old ControlMemory
	if m.ID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id,source,content,updated FROM control_memories WHERE id=?`, m.ID).Scan(&old.ID, &old.Source, &old.Content, &old.Updated)
		if err != nil {
			return m, err
		}
		if m.Updated != 0 && old.Updated != m.Updated {
			return m, errors.New("store: stale memory revision")
		}
	} else {
		err = tx.QueryRowContext(ctx, `SELECT id,source,content,updated FROM control_memories WHERE scope=? AND topic=?`, m.Scope, m.Topic).Scan(&old.ID, &old.Source, &old.Content, &old.Updated)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return m, err
		}
	}
	if m.Source > 0 {
		// 本轮已经显式保存/忘记，不能再由自动提炼写入另一份。
		_, err = tx.ExecContext(ctx, `UPDATE control_turns SET distilled=1,hidden=CASE WHEN ? THEN 1 ELSE hidden END WHERE seq=?`, forget, m.Source)
		if err != nil {
			return m, err
		}
	}
	if !forget && old.ID != "" && old.Content == m.Content && m.Source == 0 {
		m.Source = old.Source
	}
	if old.ID != "" && (forget || old.Content != m.Content) {
		_, err = tx.ExecContext(ctx, `UPDATE control_turns SET hidden=1,distilled=1,digest='' WHERE seq=? OR instr(question,?)>0 OR instr(answer,?)>0`, old.Source, old.Content, old.Content)
		if err != nil {
			return m, err
		}
	}
	if forget {
		err = controlChanged(tx.ExecContext(ctx, "DELETE FROM control_memories WHERE id=?", old.ID))
	} else {
		m.ID = old.ID
		if m.ID == "" {
			m.ID = uuid.NewString()
		}
		m.Updated = max(time.Now().UnixMilli(), old.Updated+1)
		_, err = tx.ExecContext(ctx, `INSERT INTO control_memories(id,kind,scope,topic,content,source,pinned,updated)
 VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET kind=excluded.kind,scope=excluded.scope,topic=excluded.topic,content=excluded.content,source=excluded.source,pinned=excluded.pinned,updated=excluded.updated`, m.ID, m.Kind, m.Scope, m.Topic, m.Content, m.Source, m.Pinned, m.Updated)
	}
	if err != nil {
		return m, err
	}
	return m, tx.Commit()
}

// 本地提炼仅接受已结束、未遗忘的用户原话。游标与结果原子提交，可安全重试。
func (s *Store) DistillControl(ctx context.Context, extract func(string) *ControlMemory) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT seq,question FROM control_turns WHERE distilled=0 AND hidden=0 AND status='ok' ORDER BY seq LIMIT 100`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var batch []ControlRecord
	for rows.Next() {
		var r ControlRecord
		if err = rows.Scan(&r.Seq, &r.Question); err != nil {
			return err
		}
		batch = append(batch, r)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, r := range slices.Backward(batch) {
		if m := extract(r.Question); m != nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO control_memories(id,kind,scope,topic,content,source,pinned,updated)
   SELECT ?,?,?,?,?,?,0,? WHERE NOT EXISTS (SELECT 1 FROM control_memories WHERE scope=? AND content=?)
   ON CONFLICT(scope,topic) DO NOTHING`, uuid.NewString(), m.Kind, m.Scope, m.Topic, m.Content, r.Seq, time.Now().UnixMilli(), m.Scope, m.Content)
			if err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "UPDATE control_turns SET distilled=1 WHERE seq=?", r.Seq); err != nil {
			return err
		}
	}
	return tx.Commit()
}
