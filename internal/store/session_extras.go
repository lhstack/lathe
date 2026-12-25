package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// SessionExtras are independent of the message timeline. Reading a draft must not
// load it on every list-sessions call or advance the conversation timestamp.
type SessionPreferences struct {
	PolishModelID  string            `json:"polishModelId"`
	Rules          []InstructionFile `json:"rules"`
	SkillsOnDemand bool              `json:"skillsOnDemand"`
	DisabledTools  []string          `json:"disabledTools"`
}

type InstructionFile struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
}

type Draft struct {
	Text     string       `json:"text"`
	Files    []Attachment `json:"files"`
	Revision string       `json:"revision"`
}

type ContextBreakdown struct {
	System     int   `json:"system"`
	Tools      int   `json:"tools"`
	Calls      int   `json:"calls"`
	Results    int   `json:"results"`
	User       int   `json:"user"`
	Assistant  int   `json:"assistant"`
	Reasoning  int   `json:"reasoning"`
	Images     int   `json:"images"`
	Audio      int   `json:"audio"`
	Video      int   `json:"video"`
	Other      int   `json:"other"`
	CapturedAt int64 `json:"capturedAt"`
	// 与分项一并保存，同一快照内比较；请求输入和旧快照没有配对的水位。
	SnapshotUsed int64  `json:"snapshotUsed,omitempty"`
	Source       string `json:"source,omitempty"`
	// 仅关联本进程中的提示词快照，不能由此还原正文。
	PromptSnapshotID string `json:"promptSnapshotId,omitempty"`
}

func (s *Store) SessionPreferences(ctx context.Context, id string) (SessionPreferences, error) {
	var p SessionPreferences
	err := s.readExtra(ctx, id, "preferences", &p)
	return p, err
}
func (s *Store) SetSessionPreferences(ctx context.Context, id string, p SessionPreferences) error {
	return s.writeExtra(ctx, id, "preferences", p)
}
func (s *Store) Draft(ctx context.Context, id string) (Draft, error) {
	var d Draft
	err := s.readExtra(ctx, id, "draft", &d)
	return d, err
}
func (s *Store) SetDraft(ctx context.Context, id string, d Draft) error {
	return s.writeExtra(ctx, id, "draft", d)
}
func (s *Store) ContextBreakdown(ctx context.Context, id string) (ContextBreakdown, error) {
	var b ContextBreakdown
	err := s.readExtra(ctx, id, "breakdown", &b)
	return b, err
}
func (s *Store) SetContextBreakdown(ctx context.Context, id string, b ContextBreakdown) error {
	return s.writeExtra(ctx, id, "breakdown", b)
}

func (s *Store) readExtra(ctx context.Context, id, kind string, dest any) error {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM session_extras WHERE session_id=? AND kind=?`, id, kind).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: load %s: %w", kind, err)
	}
	if err = json.Unmarshal([]byte(raw), dest); err != nil {
		return fmt.Errorf("store: decode %s: %w", kind, err)
	}
	return nil
}
func (s *Store) writeExtra(ctx context.Context, id, kind string, value any) error {
	return writeSessionExtra(ctx, s.db, id, kind, value)
}

func writeSessionExtra(ctx context.Context, db execer, id, kind string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `INSERT INTO session_extras(session_id,kind,payload) SELECT id,?,? FROM sessions WHERE id=? ON CONFLICT(session_id,kind) DO UPDATE SET payload=excluded.payload`, kind, string(raw), id)
	if err != nil {
		return fmt.Errorf("store: save %s: %w", kind, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DefaultPolishModel(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='polish_model_id'`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
func (s *Store) SetDefaultPolishModel(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES('polish_model_id',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, id)
	return err
}
