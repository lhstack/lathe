package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"time"
)

//go:embed model_capability_catalog.sql
var modelCapabilityCatalogSQL string

// ModelCapabilityPreset 是随应用分发的导入预设，不是用户已配置的模型。
// Aliases、Capabilities、ReasoningLevels 均为逗号分隔。
type ModelCapabilityPreset struct {
	ModelID           string `json:"modelId"`
	Label             string `json:"label"`
	Aliases           string `json:"aliases"`
	ContextWindow     int    `json:"contextWindow"`
	MaxOutputTokens   int    `json:"maxOutputTokens"`
	Capabilities      string `json:"capabilities"`
	ReasoningLevels   string `json:"reasoningLevels"`
	WebSearchProtocol string `json:"webSearchProtocol"`
}

func (s *Store) ListModelCapabilityPresets(ctx context.Context) ([]ModelCapabilityPreset, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT model_id, label, aliases, context_window, max_output_tokens,
		capabilities, reasoning_levels, web_search_protocol FROM model_capability_catalog
		WHERE deleted = 0 ORDER BY model_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list model capability presets: %w", err)
	}
	defer rows.Close()

	var presets []ModelCapabilityPreset
	for rows.Next() {
		var p ModelCapabilityPreset
		if err := rows.Scan(&p.ModelID, &p.Label, &p.Aliases, &p.ContextWindow, &p.MaxOutputTokens,
			&p.Capabilities, &p.ReasoningLevels, &p.WebSearchProtocol); err != nil {
			return nil, fmt.Errorf("store: scan model capability preset: %w", err)
		}
		presets = append(presets, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate model capability presets: %w", err)
	}
	return presets, nil
}

// UpdateModelCapabilityPreset edits a preset without touching imported models.
func (s *Store) UpdateModelCapabilityPreset(ctx context.Context, p ModelCapabilityPreset) error {
	res, err := s.db.ExecContext(ctx, `UPDATE model_capability_catalog SET label = ?, aliases = ?,
		context_window = ?, max_output_tokens = ?, capabilities = ?, reasoning_levels = ?,
		web_search_protocol = ?, edited = 1 WHERE model_id = ? AND deleted = 0`, p.Label, p.Aliases, p.ContextWindow,
		p.MaxOutputTokens, p.Capabilities, p.ReasoningLevels, p.WebSearchProtocol, p.ModelID)
	if err != nil {
		return fmt.Errorf("store: update model capability preset: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("store: count updated model capability presets: %w", err)
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteModelCapabilityPresets 保留内置预设的主键和用户修改标记，避免下次启动重新补入。
// 列表和模型导入共用未删除的预设；不修改已经导入的 models 或会话引用。
func (s *Store) DeleteModelCapabilityPresets(ctx context.Context, modelIDs []string) error {
	ids, err := json.Marshal(modelIDs)
	if err != nil {
		return fmt.Errorf("store: encode preset IDs: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete model presets: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `UPDATE model_capability_catalog SET deleted = 1, edited = 1
		WHERE deleted = 0 AND model_id IN (SELECT value FROM json_each(?))`, string(ids))
	if err != nil {
		return fmt.Errorf("store: delete model presets: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: count deleted model presets: %w", err)
	}
	if n != int64(len(modelIDs)) {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete model presets: %w", err)
	}
	return nil
}

// AddMissingModels inserts a selection atomically, leaving existing rows unchanged.
func (s *Store) AddMissingModels(ctx context.Context, providerID string, models []Model) error {
	if len(models) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin model import: %w", err)
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM providers WHERE id = ?`, providerID).Scan(&exists); err == sql.ErrNoRows {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("store: check model import provider: %w", err)
	}
	for _, m := range models {
		if _, err := tx.ExecContext(ctx, `INSERT INTO models
			(id, provider_id, model_name, label, context_window, max_output_tokens, reasoning, capabilities, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (provider_id, model_name) DO NOTHING`,
			m.ID, providerID, m.Name, m.Label, m.ContextWindow, m.MaxOutputTokens, m.Reasoning, m.Capabilities,
			time.Now().UnixMilli()); err != nil {
			return fmt.Errorf("store: import model %q: %w", m.Name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit model import: %w", err)
	}
	return nil
}
