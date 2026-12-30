package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// CodexAccount contains only metadata. Profile is a server-generated directory
// key, never a path from RPC. Owner is a digest used to verify reauthorization.
type CodexAccount struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Plan      string `json:"plan"`
	Workspace string `json:"workspace"`
	Profile   string `json:"-"`
	Owner     string `json:"-"`
}

func (s *Store) CodexAccounts(ctx context.Context) ([]CodexAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,masked_email,plan,workspace FROM codex_accounts ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("store: list Codex accounts: %w", err)
	}
	defer rows.Close()
	out := []CodexAccount{}
	for rows.Next() {
		var a CodexAccount
		if err := rows.Scan(&a.ID, &a.Email, &a.Plan, &a.Workspace); err != nil {
			return nil, fmt.Errorf("store: scan Codex accounts: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) CodexAccount(ctx context.Context, id string) (CodexAccount, error) {
	var a CodexAccount
	if !canonicalID(id) {
		return a, ErrNotFound
	}
	err := s.db.QueryRowContext(ctx, `SELECT id,profile,owner,masked_email,plan,workspace FROM codex_accounts WHERE id=?`, id).Scan(&a.ID, &a.Profile, &a.Owner, &a.Email, &a.Plan, &a.Workspace)
	if errors.Is(err, sql.ErrNoRows) {
		return CodexAccount{}, ErrNotFound
	}
	if err != nil {
		return CodexAccount{}, fmt.Errorf("store: get Codex account: %w", err)
	}
	if !canonicalID(a.Profile) || a.Owner == "" {
		return CodexAccount{}, errors.New("Codex 授权记录不完整，请新增授权")
	}
	return a, nil
}

// A single compare-and-swap publishes a newly verified profile without
// overwriting an in-flight task's profile or another process's newer grant.
func (s *Store) SaveCodexAccount(ctx context.Context, a CodexAccount, previousProfile string) error {
	if !canonicalID(a.ID) || !canonicalID(a.Profile) || a.Owner == "" {
		return errors.New("Codex 授权记录无效")
	}
	if previousProfile == "" {
		_, err := s.db.ExecContext(ctx, `INSERT INTO codex_accounts(id,profile,owner,masked_email,plan,workspace,created_at) VALUES(?,?,?,?,?,?,?)`, a.ID, a.Profile, a.Owner, a.Email, a.Plan, a.Workspace, time.Now().UnixMilli())
		if err != nil {
			return fmt.Errorf("store: add Codex account: %w", err)
		}
		return nil
	}
	res, err := s.db.ExecContext(ctx, `UPDATE codex_accounts SET profile=?,masked_email=?,plan=?,workspace=? WHERE id=? AND profile=? AND owner=?`, a.Profile, a.Email, a.Plan, a.Workspace, a.ID, previousProfile, a.Owner)
	if err != nil {
		return fmt.Errorf("store: renew Codex account: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: verify Codex renewal: %w", err)
	}
	if n != 1 {
		return errors.New("原授权已改变，请刷新后重试")
	}
	return nil
}

func canonicalID(id string) bool {
	v, err := uuid.Parse(id)
	return err == nil && v != uuid.Nil && v.String() == id
}

func (s *Store) validateCodexAccount(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	_, err := s.CodexAccount(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return errors.New("未找到选中的 Codex 授权，请刷新后重新选择")
	}
	return err
}
