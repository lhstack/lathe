package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"lathe/internal/config"
)

//go:embed model_capability_catalog.sql
var modelCapabilityDefaultsSQL string

// 启动和手动同步共用同一份内置数据和写入规则。只有手动同步才恢复删除项、覆盖编辑项。
// 还原后重新跟随内置版本；用户后续的编辑仍然受启动保护。
var modelCapabilityCatalogSQL = modelCapabilityDefaultsSQL + `
INSERT INTO model_capability_catalog (model_id, label, aliases, capabilities, reasoning_levels, native_tools, web_search_protocol)
SELECT presets.*, COALESCE((
    SELECT tools.key FROM json_each(presets.native_tools) AS tools
    WHERE (SELECT count(*) FROM json_each(presets.native_tools)) = 1
      AND 'web_search' IN (SELECT value FROM json_each(tools.value))
), '')
FROM presets WHERE true
ON CONFLICT (model_id) DO UPDATE SET
    label = excluded.label, aliases = excluded.aliases,
    context_window = excluded.context_window, max_output_tokens = excluded.max_output_tokens,
    capabilities = excluded.capabilities, reasoning_levels = excluded.reasoning_levels,
    web_search_protocol = excluded.web_search_protocol, native_tools = excluded.native_tools,
    edited = 0, deleted = 0
WHERE ?1 OR (edited = 0 AND deleted = 0
  AND (label, aliases, context_window, max_output_tokens, capabilities, reasoning_levels, web_search_protocol, native_tools)
   IS NOT (excluded.label, excluded.aliases, excluded.context_window, excluded.max_output_tokens, excluded.capabilities,
           excluded.reasoning_levels, excluded.web_search_protocol, excluded.native_tools))`

// ErrModelCapabilityPresetExists 表示已有可见预设占用该模型 ID。
var ErrModelCapabilityPresetExists = errors.New("store: model capability preset already exists")

type ModelCapabilityImportResult struct {
	Added   int `json:"added"`
	Updated int `json:"updated"`
}

// SyncModelCapabilityPresets 按 ID 覆盖当前版本内置的全部预设。与 CSV 导入一样，恢复项计为新增。
func (s *Store) SyncModelCapabilityPresets(ctx context.Context) (ModelCapabilityImportResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ModelCapabilityImportResult{}, err
	}
	defer tx.Rollback()
	var result ModelCapabilityImportResult
	err = tx.QueryRowContext(ctx, modelCapabilityDefaultsSQL+`
		SELECT COUNT(*) - COUNT(c.model_id), COUNT(c.model_id)
		FROM presets p LEFT JOIN model_capability_catalog c ON c.model_id = p.model_id AND c.deleted = 0`).Scan(&result.Added, &result.Updated)
	if err != nil {
		return ModelCapabilityImportResult{}, fmt.Errorf("统计内置预设失败：%w", err)
	}
	if _, err := tx.ExecContext(ctx, modelCapabilityCatalogSQL, true); err != nil {
		return ModelCapabilityImportResult{}, fmt.Errorf("写入内置预设失败：%w", err)
	}
	if err := tx.Commit(); err != nil {
		return ModelCapabilityImportResult{}, err
	}
	return result, nil
}

// ModelCapabilityPreset 是随应用分发的导入预设，不是用户已配置的模型。
// Aliases、Capabilities、ReasoningLevels 均为逗号分隔。
type ModelCapabilityPreset struct {
	ModelID           string               `json:"modelId"`
	Label             string               `json:"label"`
	Aliases           string               `json:"aliases"`
	ContextWindow     int                  `json:"contextWindow"`
	MaxOutputTokens   int                  `json:"maxOutputTokens"`
	Capabilities      string               `json:"capabilities"`
	ReasoningLevels   string               `json:"reasoningLevels"`
	WebSearchProtocol string               `json:"webSearchProtocol"`
	NativeTools       config.NativeToolMap `json:"nativeTools,omitempty"`
}

func (s *Store) ListModelCapabilityPresets(ctx context.Context) ([]ModelCapabilityPreset, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT model_id, label, aliases, context_window, max_output_tokens,
		capabilities, reasoning_levels, web_search_protocol, native_tools FROM model_capability_catalog
		WHERE deleted = 0 ORDER BY model_id`)
	if err != nil {
		return nil, fmt.Errorf("store: list model capability presets: %w", err)
	}
	defer rows.Close()

	var presets []ModelCapabilityPreset
	for rows.Next() {
		var p ModelCapabilityPreset
		if err := rows.Scan(&p.ModelID, &p.Label, &p.Aliases, &p.ContextWindow, &p.MaxOutputTokens,
			&p.Capabilities, &p.ReasoningLevels, &p.WebSearchProtocol, &p.NativeTools); err != nil {
			return nil, fmt.Errorf("store: scan model capability preset: %w", err)
		}
		presets = append(presets, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate model capability presets: %w", err)
	}
	return presets, nil
}

type presetExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// 插入新预设；已删除的预设恢复为用户预设，已有可见预设不覆盖。
func insertModelCapabilityPreset(ctx context.Context, db presetExecer, p ModelCapabilityPreset) (bool, error) {
	res, err := db.ExecContext(ctx, `INSERT INTO model_capability_catalog
		(model_id, label, aliases, context_window, max_output_tokens, capabilities, reasoning_levels, web_search_protocol, native_tools, edited)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
		ON CONFLICT(model_id) DO UPDATE SET label = excluded.label, aliases = excluded.aliases,
		context_window = excluded.context_window, max_output_tokens = excluded.max_output_tokens,
		capabilities = excluded.capabilities, reasoning_levels = excluded.reasoning_levels,
		web_search_protocol = excluded.web_search_protocol, native_tools = excluded.native_tools, edited = 1, deleted = 0
		WHERE deleted = 1`, p.ModelID, p.Label, p.Aliases, p.ContextWindow, p.MaxOutputTokens,
		p.Capabilities, p.ReasoningLevels, p.WebSearchProtocol, p.NativeTools)
	if err != nil {
		return false, fmt.Errorf("store: insert model capability preset: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: count inserted model capability presets: %w", err)
	}
	return n != 0, nil
}

func (s *Store) CreateModelCapabilityPreset(ctx context.Context, p ModelCapabilityPreset) error {
	if added, err := insertModelCapabilityPreset(ctx, s.db, p); err != nil {
		return err
	} else if !added {
		return ErrModelCapabilityPresetExists
	}
	return nil
}

// ImportModelCapabilityPresets 按模型 ID 在同一事务内新增或更新，不写入供应商模型表。
func (s *Store) ImportModelCapabilityPresets(ctx context.Context, presets []ModelCapabilityPreset) (ModelCapabilityImportResult, error) {
	var result ModelCapabilityImportResult
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, fmt.Errorf("store: begin model capability import: %w", err)
	}
	defer tx.Rollback()
	for _, p := range presets {
		added, err := insertModelCapabilityPreset(ctx, tx, p)
		if err != nil {
			return ModelCapabilityImportResult{}, err
		}
		if added {
			result.Added++
			continue
		}
		if err := updateModelCapabilityPreset(ctx, tx, p); err != nil {
			return ModelCapabilityImportResult{}, err
		}
		result.Updated++
	}
	if err := tx.Commit(); err != nil {
		return ModelCapabilityImportResult{}, fmt.Errorf("store: commit model capability import: %w", err)
	}
	return result, nil
}

func (s *Store) UpdateModelCapabilityPreset(ctx context.Context, p ModelCapabilityPreset) error {
	return updateModelCapabilityPreset(ctx, s.db, p)
}

func updateModelCapabilityPreset(ctx context.Context, db presetExecer, p ModelCapabilityPreset) error {
	res, err := db.ExecContext(ctx, `UPDATE model_capability_catalog SET label = ?, aliases = ?,
		context_window = ?, max_output_tokens = ?, capabilities = ?, reasoning_levels = ?,
		web_search_protocol = ?, native_tools = ?, edited = 1 WHERE model_id = ? AND deleted = 0`, p.Label, p.Aliases, p.ContextWindow,
		p.MaxOutputTokens, p.Capabilities, p.ReasoningLevels, p.WebSearchProtocol, p.NativeTools, p.ModelID)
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
