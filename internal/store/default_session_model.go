package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const settingDefaultSessionModel = "default_session_model"

// DefaultSessionModel 保存普通新会话的全局模型偏好。空 ModelID 表示自动选择；
// 空 Reasoning 表示跟随模型设置。供应商由模型归属确定，不重复存储。
type DefaultSessionModel struct {
	ModelID   string `json:"modelId"`
	Reasoning string `json:"reasoning"`
}

func (s *Store) LoadDefaultSessionModel(ctx context.Context) (DefaultSessionModel, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, settingDefaultSessionModel).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSessionModel{}, nil
	}
	if err != nil {
		return DefaultSessionModel{}, fmt.Errorf("store: read default session model: %w", err)
	}
	var out DefaultSessionModel
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return DefaultSessionModel{}, fmt.Errorf("store: decode default session model: %w", err)
	}
	return out, nil
}

// SaveDefaultSessionModel 只写此偏好，不覆盖同时编辑的审批档位等其他设置。
func (s *Store) SaveDefaultSessionModel(ctx context.Context, in DefaultSessionModel) error {
	if in.ModelID == "" {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, settingDefaultSessionModel); err != nil {
			return fmt.Errorf("store: clear default session model: %w", err)
		}
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("store: encode default session model: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, settingDefaultSessionModel, string(raw)); err != nil {
		return fmt.Errorf("store: save default session model: %w", err)
	}
	return nil
}
