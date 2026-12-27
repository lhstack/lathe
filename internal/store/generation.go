package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"lathe/internal/generation"
)

// A missing session row inherits; a row with an empty model ID is explicitly off.
// Deleted model IDs remain dangling by design: never start spending on a different model.
const generationSchema = `
CREATE TABLE IF NOT EXISTS generation_providers (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, base_url TEXT NOT NULL, api_key TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS generation_models (
 id TEXT PRIMARY KEY, provider_id TEXT NOT NULL, name TEXT NOT NULL COLLATE NOCASE,
 label TEXT NOT NULL, protocol TEXT NOT NULL, kind TEXT NOT NULL, caps TEXT NOT NULL,
 aliases TEXT NOT NULL DEFAULT '',
 UNIQUE(provider_id,protocol,name)
);
CREATE TABLE IF NOT EXISTS generation_preset_seeds (id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS generation_selection (
 session_id TEXT NOT NULL, kind TEXT NOT NULL, model_id TEXT NOT NULL,
 PRIMARY KEY(session_id,kind)
);
`

type GenerationState struct {
	Providers []generation.Provider
	Models    []generation.Model
	Global    map[string]string
	Local     map[string]string
}

// Fetch only selected instances and their providers when assembling a turn.
func (s *Store) GenerationState(ctx context.Context, session string, catalog bool) (GenerationState, error) {
	state := GenerationState{Global: map[string]string{}, Local: map[string]string{}}
	rows, err := s.db.QueryContext(ctx, `SELECT session_id,kind,model_id FROM generation_selection WHERE session_id IN ('',?)`, session)
	if err != nil {
		return state, err
	}
	defer rows.Close()
	for rows.Next() {
		var scope, kind, id string
		if err = rows.Scan(&scope, &kind, &id); err != nil {
			return state, err
		}
		if scope == "" {
			state.Global[kind] = id
		} else {
			state.Local[kind] = id
		}
	}
	if err = rows.Err(); err != nil {
		return state, err
	}
	if err = rows.Close(); err != nil {
		return state, err
	}
	if !catalog && len(state.Local) == 0 && len(state.Global) == 0 {
		return state, nil
	}
	if err = state.loadModels(ctx, s.db, catalog); err != nil {
		return state, fmt.Errorf("store: generation models: %w", err)
	}
	return state, nil
}

func (s *GenerationState) loadModels(ctx context.Context, db *sql.DB, catalog bool) error {
	q := `SELECT p.id,p.name,p.base_url,p.api_key,COALESCE(m.id,''),COALESCE(m.name,''),COALESCE(m.label,''),COALESCE(m.protocol,''),COALESCE(m.kind,''),COALESCE(m.caps,'{}') FROM generation_providers p LEFT JOIN generation_models m ON m.provider_id=p.id`
	var args []any
	if !catalog {
		q += ` WHERE m.id IN (?,?,?)`
		for _, kind := range generation.Kinds {
			id, ok := s.Local[kind]
			if !ok {
				id = s.Global[kind]
			}
			args = append(args, id)
		}
	}
	rows, err := db.QueryContext(ctx, q+` ORDER BY p.name,p.id,m.name`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p generation.Provider
		var m generation.Model
		var raw string
		if err = rows.Scan(&p.ID, &p.Name, &p.BaseURL, &p.Key, &m.ID, &m.Name, &m.Label, &m.Protocol, &m.Kind, &raw); err != nil {
			return err
		}
		if len(s.Providers) == 0 || s.Providers[len(s.Providers)-1].ID != p.ID {
			s.Providers = append(s.Providers, p)
		}
		if m.ID == "" {
			continue
		}
		m.ProviderID = p.ID
		if err = json.Unmarshal([]byte(raw), &m.Caps); err != nil {
			return fmt.Errorf("decode %s: %w", m.ID, err)
		}
		s.Models = append(s.Models, m)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !catalog {
		return nil
	}
	presets, err := listGenerationPresets(ctx, db)
	s.Models = append(s.Models, presets...)
	return err
}

func listGenerationPresets(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]generation.Model, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,name,label,protocol,kind,caps,aliases FROM generation_models WHERE provider_id='' ORDER BY kind='image' DESC,kind,name,protocol`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var presets []generation.Model
	for rows.Next() {
		var m generation.Model
		var raw string
		if err = rows.Scan(&m.ID, &m.Name, &m.Label, &m.Protocol, &m.Kind, &raw, &m.Aliases); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &m.Caps); err != nil {
			return nil, err
		}
		presets = append(presets, m)
	}
	return presets, rows.Err()
}

func (s *Store) GenerationProvider(ctx context.Context, id string) (generation.Provider, error) {
	var p generation.Provider
	err := s.db.QueryRowContext(ctx, `SELECT id,name,base_url,api_key FROM generation_providers WHERE id=?`, id).Scan(&p.ID, &p.Name, &p.BaseURL, &p.Key)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func (s *Store) SaveGenerationProvider(ctx context.Context, p generation.Provider, clear bool) error {
	if p.ID == "" {
		_, err := s.db.ExecContext(ctx, `INSERT INTO generation_providers(id,name,base_url,api_key) VALUES(?,?,?,?)`, uuid.NewString(), p.Name, p.BaseURL, p.Key)
		return err
	}
	// Never silently forward a retained key to a new endpoint.
	res, err := s.db.ExecContext(ctx, `UPDATE generation_providers SET name=?,base_url=?,api_key=CASE WHEN ? THEN '' ELSE COALESCE(NULLIF(?,''),api_key) END WHERE id=? AND (base_url=? OR api_key='' OR ? OR ?<>'')`, p.Name, p.BaseURL, clear, p.Key, p.ID, p.BaseURL, clear, p.Key)
	if err != nil {
		return err
	}
	if err = checkGenerationChange(res); errors.Is(err, ErrNotFound) {
		return errors.New("供应商已不存在，或更改地址时需要重新填写或清除 API Key")
	}
	return err
}

func (s *Store) SaveGenerationModel(ctx context.Context, m generation.Model) error {
	raw, err := json.Marshal(m.Caps)
	if err != nil {
		return err
	}
	var res sql.Result
	if m.ID == "" {
		res, err = s.db.ExecContext(ctx, `INSERT INTO generation_models(id,provider_id,name,label,protocol,kind,caps,aliases) SELECT ?,?,?,?,?,?,?,? WHERE ?='' OR EXISTS(SELECT 1 FROM generation_providers WHERE id=?)`, uuid.NewString(), m.ProviderID, m.Name, m.Label, m.Protocol, m.Kind, string(raw), m.Aliases, m.ProviderID, m.ProviderID)
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE generation_models SET name=?,label=?,caps=?,aliases=? WHERE id=? AND provider_id=? AND protocol=? AND kind=? AND ((provider_id='' AND id NOT LIKE 'builtin:%') OR name=? COLLATE BINARY)`, m.Name, m.Label, string(raw), m.Aliases, m.ID, m.ProviderID, m.Protocol, m.Kind, m.Name)
	}
	if err != nil {
		return fmt.Errorf("store: save generation model: %w", err)
	}
	return checkGenerationChange(res)
}

func (s *Store) DeleteGenerationEntry(ctx context.Context, id string, provider bool) error {
	if id == "" {
		return ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	query := `DELETE FROM generation_models WHERE id=?`
	if provider {
		if _, err = tx.ExecContext(ctx, `DELETE FROM generation_models WHERE provider_id=?`, id); err != nil {
			return err
		}
		query = `DELETE FROM generation_providers WHERE id=?`
	}
	res, err := tx.ExecContext(ctx, query, id)
	if err != nil {
		return err
	}
	if err = checkGenerationChange(res); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SaveGenerationSelection(ctx context.Context, session string, selected map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if session != "" {
		var n int
		if err = tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id=?`, session).Scan(&n); err != nil {
			return fmt.Errorf("store: session: %w", err)
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM generation_selection WHERE session_id=?`, session); err != nil {
		return err
	}
	for kind, id := range selected {
		res, err := tx.ExecContext(ctx, `INSERT INTO generation_selection(session_id,kind,model_id)
			SELECT ?,?,? WHERE ?='' OR EXISTS(SELECT 1 FROM generation_models m JOIN generation_providers p ON p.id=m.provider_id
			WHERE m.id=? AND m.kind=? AND (p.api_key<>'' OR p.base_url LIKE 'http://%'))`, session, kind, id, id, id, kind)
		if err != nil {
			return err
		}
		if err = checkGenerationChange(res); err != nil {
			return fmt.Errorf("%s 模型已失效、缺少密钥或类型不匹配，请重新选择：%w", kind, err)
		}
	}
	return tx.Commit()
}

func checkGenerationChange(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}
