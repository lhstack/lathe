package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"lathe/internal/generation"
)

func (s *Store) RestoreGenerationPresets(ctx context.Context) error {
	return initializeGenerationPresets(ctx, s.db, true)
}

// Keep the seed marker after deletion. Upgrades add only previously unseen defaults,
// never resurrect a deleted preset or replace a same-name custom one on startup.
func initializeGenerationPresets(ctx context.Context, db *sql.DB, restore bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range generation.Presets() {
		res, err := tx.ExecContext(ctx, `INSERT INTO generation_preset_seeds(id) VALUES(?) ON CONFLICT(id) DO NOTHING`, m.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 && !restore {
			continue
		}
		raw, err := json.Marshal(m.Caps)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO generation_models(id,provider_id,name,label,protocol,kind,caps,aliases)
			VALUES(?,'',?,?,?,?,?,?) ON CONFLICT(provider_id,protocol,name) DO UPDATE SET
			id=excluded.id,name=excluded.name,label=excluded.label,kind=excluded.kind,caps=excluded.caps,aliases=excluded.aliases WHERE ?`,
			m.ID, m.Name, m.Label, m.Protocol, m.Kind, string(raw), m.Aliases, restore)
		if err != nil {
			return fmt.Errorf("store: seed generation preset %s: %w", m.ID, err)
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteGenerationPresets(ctx context.Context, ids []string) error {
	if len(ids) == 0 || len(ids) > 1000 {
		return errors.New("每次请选择 1 至 1000 条生成预设")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		res, err := tx.ExecContext(ctx, `DELETE FROM generation_models WHERE provider_id='' AND id=?`, id)
		if err != nil {
			return err
		}
		if err := checkGenerationChange(res); err != nil {
			return fmt.Errorf("预设已变化，请刷新后重试：%w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) GenerationPresets(ctx context.Context) ([]generation.Model, error) {
	return listGenerationPresets(ctx, s.db)
}

// The client submits IDs, never capabilities. Resolve the selection again in the
// same write transaction so a changed endpoint or deleted preset cannot be used.
func (s *Store) ImportGenerationModels(ctx context.Context, providerID, baseURL, api string, picks []generation.Pick) error {
	if len(picks) == 0 || len(picks) > 256 {
		return errors.New("每次请选择 1 至 256 个生成模型")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var p generation.Provider
	if err := tx.QueryRowContext(ctx, `SELECT id,name,base_url FROM generation_providers WHERE id=? AND base_url=?`, providerID, baseURL).Scan(&p.ID, &p.Name, &p.BaseURL); err != nil {
		return fmt.Errorf("生成供应商已变化，请重新获取：%w", err)
	}
	presets, err := listGenerationPresets(ctx, tx)
	if err != nil {
		return err
	}
	matcher, err := p.Matcher(api, presets)
	if err != nil {
		return err
	}
	for _, pick := range picks {
		m, ok := matcher.Match(pick.Name)
		if !ok || m.ID != pick.PresetID || strings.TrimSpace(pick.Name) != pick.Name {
			return errors.New("远端模型与预设不再匹配，请重新获取")
		}
		raw, err := json.Marshal(m.Caps)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO generation_models(id,provider_id,name,label,protocol,kind,caps) VALUES(?,?,?,?,?,?,?)`,
			uuid.NewString(), p.ID, pick.Name, m.Label, m.Protocol, m.Kind, string(raw))
		if err != nil {
			return fmt.Errorf("导入生成模型失败，请检查模型是否已存在：%w", err)
		}
	}
	return tx.Commit()
}
