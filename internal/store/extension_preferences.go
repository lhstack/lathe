package store

import (
	"context"
	"fmt"
)

// ExtensionKey 使用服务器返回的原始工具名，而非可能被截短的模型侧名称。
// WorkDir 决定偏好写到哪里，Source 决定资源来自哪里，二者不能混用。
type ExtensionKey struct {
	WorkDir, Source, Kind, Server, Name string
}

// ExtensionPreferences 用一次查询取得全局默认与当前目录覆盖的一致快照。
func (s *Store) ExtensionPreferences(ctx context.Context, dir string) (map[ExtensionKey]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT work_dir, source, kind, server, name, enabled
		FROM extension_preferences WHERE work_dir IN ('', ?)`, dir)
	if err != nil {
		return nil, fmt.Errorf("store: read extension preferences: %w", err)
	}
	defer rows.Close()
	values := make(map[ExtensionKey]bool)
	for rows.Next() {
		var k ExtensionKey
		var enabled bool
		if err := rows.Scan(&k.WorkDir, &k.Source, &k.Kind, &k.Server, &k.Name, &enabled); err != nil {
			return nil, fmt.Errorf("store: scan extension preference: %w", err)
		}
		values[k] = enabled
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate extension preferences: %w", err)
	}
	return values, nil
}

// SetExtensionPreferences 原子批量修改；nil 表示删除覆盖、恢复继承。
func (s *Store) SetExtensionPreferences(ctx context.Context, keys []ExtensionKey, enabled *bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin extension preferences: %w", err)
	}
	defer tx.Rollback()
	for _, k := range keys {
		if enabled == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM extension_preferences
				WHERE work_dir=? AND source=? AND kind=? AND server=? AND name=?`, k.WorkDir, k.Source, k.Kind, k.Server, k.Name)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO extension_preferences (work_dir, source, kind, server, name, enabled)
				VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(work_dir, source, kind, server, name) DO UPDATE SET enabled=excluded.enabled`,
				k.WorkDir, k.Source, k.Kind, k.Server, k.Name, *enabled)
		}
		if err != nil {
			return fmt.Errorf("store: write extension preference: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit extension preferences: %w", err)
	}
	return nil
}

// ResetProjectOverrides 不碰项目自有资源，也不修改全局默认。
func (s *Store) ResetProjectOverrides(ctx context.Context, dir string, skills bool) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM extension_preferences WHERE work_dir=? AND work_dir<>''
		AND source='global' AND (kind='skill')=?`, dir, skills); err != nil {
		return fmt.Errorf("store: reset project extension preferences: %w", err)
	}
	return nil
}
