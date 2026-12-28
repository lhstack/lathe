package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"lathe/internal/config"
)

// SessionAsk 仅描述当前尚未交付给模型的一组提问。部分回答随本组一起清除。
type SessionAsk struct {
	RequestID   string             `json:"requestId"`
	CallID      string             `json:"callId"`
	InputID     string             `json:"inputId"`
	ModelID     string             `json:"modelId"`
	Reasoning   string             `json:"reasoning,omitempty"`
	NativeTools config.NativeTools `json:"nativeTools,omitempty"`
	Question    string             `json:"question"`
	Options     []string           `json:"options,omitempty"`
	Multiple    bool               `json:"multiple,omitempty"`
	Answer      string             `json:"answer,omitempty"`
}

// 进度不是会话设置，既不随分支复制也不在列表接口中返回。
func (s *Store) LoadTodos(ctx context.Context, id string, dest any) error {
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT todo_json FROM sessions WHERE id=?`, id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("store: read session todos: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), dest); err != nil {
		return fmt.Errorf("store: decode session todos: %w", err)
	}
	return nil
}

func (s *Store) SaveTodos(ctx context.Context, id string, items any) error {
	return s.saveProgress(ctx, `UPDATE sessions SET todo_json=? WHERE id=?`, id, items)
}

func (s *Store) SessionAsks(ctx context.Context, id string) ([]SessionAsk, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT pending_asks FROM sessions WHERE id=?`, id).Scan(&raw); err != nil {
		return nil, fmt.Errorf("store: read pending asks: %w", err)
	}
	var asks []SessionAsk
	if err := json.Unmarshal([]byte(raw), &asks); err != nil {
		return nil, fmt.Errorf("store: decode pending asks: %w", err)
	}
	return asks, nil
}

func (s *Store) SessionForAsk(ctx context.Context, requestID string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM sessions WHERE pending_asks != '[]' AND EXISTS (
        SELECT 1 FROM json_each(pending_asks) WHERE json_extract(value,'$.requestId') = ? AND json_extract(value,'$.answer') IS NULL
    )`, requestID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: locate pending ask: %w", err)
	}
	return id, nil
}

func (s *Store) SaveSessionAsks(ctx context.Context, id string, asks []SessionAsk) error {
	if len(asks) == 0 {
		asks = []SessionAsk{}
	}
	return s.saveProgress(ctx, `UPDATE sessions SET pending_asks=? WHERE id=?`, id, asks)
}

func (s *Store) saveProgress(ctx context.Context, query, id string, items any) error {
	raw, err := json.Marshal(items)
	if err != nil {
		return fmt.Errorf("store: encode session progress: %w", err)
	}
	res, err := s.db.ExecContext(ctx, query, string(raw), id)
	if err != nil {
		return fmt.Errorf("store: save session progress: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: check session progress: %w", err)
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

func discardPendingAsks(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET pending_asks='[]' WHERE id=? AND pending_asks!='[]'`, id); err != nil {
		return fmt.Errorf("store: discard pending asks: %w", err)
	}
	return nil
}

// CancelSessionAsks 与提交回答串行，未挂起的会话不做写入。
func (s *Store) CancelSessionAsks(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET pending_asks='[]' WHERE id=? AND pending_asks!='[]'`, id)
	if err != nil {
		return false, fmt.Errorf("store: cancel pending asks: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: check cancelled asks: %w", err)
	}
	return n > 0, nil
}

// AnswerSessionAsk 防止迟到的部分回答覆盖新一轮、清空或停止后的状态。
func (s *Store) AnswerSessionAsk(ctx context.Context, id string, previous, next []SessionAsk) error {
	before, err := json.Marshal(previous)
	if err != nil {
		return fmt.Errorf("store: encode previous asks: %w", err)
	}
	after, err := json.Marshal(next)
	if err != nil {
		return fmt.Errorf("store: encode updated asks: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET pending_asks=? WHERE id=? AND pending_asks=?`, string(after), id, string(before))
	if err != nil {
		return fmt.Errorf("store: answer pending ask: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: check pending ask: %w", err)
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

// ResumeAsks 只修复指定助手消息之后的中断占位；缺失结果由调用方补齐。
// 清空问答与提交结果原子完成，避免下次启动重复接续同一组问题。
func (s *Store) ResumeAsks(ctx context.Context, assistant Message, previous []SessionAsk, results []Message, interrupted string) error {
	raw, err := json.Marshal(previous)
	if err != nil {
		return fmt.Errorf("store: encode pending asks: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin resume asks: %w", err)
	}
	defer tx.Rollback()
	if err := updateOne(ctx, tx, `UPDATE sessions SET pending_asks='[]' WHERE id=? AND pending_asks=?`, assistant.SessionID, string(raw)); err != nil {
		return fmt.Errorf("store: consume pending asks: %w", err)
	}
	if err := updateOne(ctx, tx, `UPDATE messages SET stopped=0 WHERE session_id=? AND id=? AND role='assistant' AND seq=?`, assistant.SessionID, assistant.ID, assistant.Seq); err != nil {
		return fmt.Errorf("store: resume assistant: %w", err)
	}
	for _, result := range results {
		if result.SessionID != assistant.SessionID || result.Role != "tool" {
			return errors.New("store: mismatched tool result")
		}
		if result.Seq == 0 {
			if _, err := s.appendMessageTx(ctx, tx, result); err != nil {
				return fmt.Errorf("store: append recovered tool: %w", err)
			}
			continue
		}
		if err := updateOne(ctx, tx, `UPDATE messages SET content=? WHERE session_id=? AND id=? AND seq>? AND role='tool' AND tool_call_id=? AND content=?`, result.Content, assistant.SessionID, result.ID, assistant.Seq, result.ToolCallID, interrupted); err != nil {
			return fmt.Errorf("store: replace interrupted answer: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit recovered answers: %w", err)
	}
	return nil
}

func updateOne(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}
