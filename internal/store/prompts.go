package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Prompt struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

type PromptPage struct {
	Items []Prompt `json:"items"`
	Total int      `json:"total"`
}

type PromptOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var ErrPromptNameTaken = errors.New("store: prompt name already in use")

//go:embed programming_prompt.md
var programmingPromptMarkdown string

// ListPrompts 的计数与分页来自同一份快照。搜索按字面值匹配名称和正文。
func (s *Store) ListPrompts(ctx context.Context, keyword string, page, size int) (PromptPage, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 50 {
		return PromptPage{}, errors.New("store: invalid prompt pagination")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PromptPage{}, fmt.Errorf("store: begin prompt query: %w", err)
	}
	defer tx.Rollback()
	result := PromptPage{Items: []Prompt{}}
	filter := ""
	var args []any
	if keyword != "" {
		filter = ` WHERE name LIKE ? ESCAPE '\' OR content LIKE ? ESCAPE '\'`
		pattern := "%" + escapeLike(keyword) + "%"
		args = []any{pattern, pattern}
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM prompts`+filter, args...).Scan(&result.Total); err != nil {
		return PromptPage{}, fmt.Errorf("store: count prompts: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,content,created_at,updated_at FROM prompts`+filter+` ORDER BY updated_at DESC,id DESC LIMIT ? OFFSET ?`, append(args, size, (page-1)*size)...)
	if err != nil {
		return PromptPage{}, fmt.Errorf("store: query prompts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p Prompt
		if err := rows.Scan(&p.ID, &p.Name, &p.Content, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return PromptPage{}, fmt.Errorf("store: scan prompt: %w", err)
		}
		result.Items = append(result.Items, p)
	}
	if err := rows.Err(); err != nil {
		return PromptPage{}, fmt.Errorf("store: iterate prompts: %w", err)
	}
	return result, nil
}

// PromptOptions 不把整个提示词库的正文送入会话侧栏。
func (s *Store) PromptOptions(ctx context.Context) ([]PromptOption, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name FROM prompts ORDER BY name COLLATE NOCASE,id`)
	if err != nil {
		return nil, fmt.Errorf("store: list prompt names: %w", err)
	}
	defer rows.Close()
	out := []PromptOption{}
	for rows.Next() {
		var p PromptOption
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, fmt.Errorf("store: scan prompt name: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate prompt names: %w", err)
	}
	return out, nil
}

func (s *Store) GetPrompt(ctx context.Context, id string) (Prompt, error) {
	return readPrompt(ctx, s.db, id)
}

func (s *Store) SavePrompt(ctx context.Context, p Prompt) (Prompt, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Prompt{}, fmt.Errorf("store: begin save prompt: %w", err)
	}
	defer tx.Rollback()
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM prompts WHERE name=? AND id<>?)`, p.Name, p.ID).Scan(&taken); err != nil {
		return Prompt{}, fmt.Errorf("store: check prompt name: %w", err)
	}
	if taken {
		return Prompt{}, ErrPromptNameTaken
	}
	if p.ID == "" {
		p, err = insertPrompt(ctx, tx, p)
	} else {
		p.UpdatedAt = time.Now().UnixMilli()
		err = tx.QueryRowContext(ctx, `UPDATE prompts SET name=?,content=?,updated_at=? WHERE id=? RETURNING created_at`, p.Name, p.Content, p.UpdatedAt, p.ID).Scan(&p.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return Prompt{}, ErrNotFound
		}
	}
	if err != nil {
		return Prompt{}, fmt.Errorf("store: save prompt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Prompt{}, fmt.Errorf("store: commit prompt: %w", err)
	}
	return p, nil
}

// ImportPrompts 始终新建，不接受外部 ID 覆盖现有会话正在引用的提示词。
func (s *Store) ImportPrompts(ctx context.Context, items []Prompt) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin prompt import: %w", err)
	}
	defer tx.Rollback()
	for i, p := range items {
		if _, err := insertPrompt(ctx, tx, p); err != nil {
			return fmt.Errorf("store: import prompt %d: %w", i+1, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit prompt import: %w", err)
	}
	return nil
}

// 初始化记录独立于提示词，用户改名或删除后不再补回。已有同名内容也视为已初始化。
func seedProgrammingPrompt(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin programming prompt seed: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO prompt_seeds(seed_key) VALUES ('programming') ON CONFLICT(seed_key) DO NOTHING`)
	if err != nil {
		return fmt.Errorf("store: record programming prompt seed: %w", err)
	}
	added, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: check programming prompt seed: %w", err)
	}
	if added == 0 {
		return nil
	}
	p := Prompt{Name: "编程", Content: strings.TrimSpace(programmingPromptMarkdown)}
	if _, err := insertPrompt(ctx, tx, p); err != nil && !errors.Is(err, ErrPromptNameTaken) {
		return fmt.Errorf("store: insert programming prompt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit programming prompt seed: %w", err)
	}
	return nil
}

func insertPrompt(ctx context.Context, tx *sql.Tx, p Prompt) (Prompt, error) {
	p.ID = uuid.NewString()
	p.CreatedAt = time.Now().UnixMilli()
	p.UpdatedAt = p.CreatedAt
	err := tx.QueryRowContext(ctx, `INSERT INTO prompts(id,name,content,created_at,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(name) DO NOTHING RETURNING id`, p.ID, p.Name, p.Content, p.CreatedAt, p.UpdatedAt).Scan(&p.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return Prompt{}, ErrPromptNameTaken
	}
	return p, err
}

// ExportPrompts 保留用户的选择顺序，任何一条不存在都不返回残缺的文件。
func (s *Store) ExportPrompts(ctx context.Context, ids []string, maxBytes int) ([]Prompt, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin prompt export: %w", err)
	}
	defer tx.Rollback()
	out := make([]Prompt, 0, len(ids))
	for _, id := range ids {
		p, err := readPrompt(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		maxBytes -= len(p.Name) + len(p.Content)
		if maxBytes < 0 {
			return nil, ErrPromptExportSize
		}
		out = append(out, p)
	}
	return out, nil
}

func readPrompt(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (Prompt, error) {
	var p Prompt
	err := db.QueryRowContext(ctx, `SELECT id,name,content,created_at,updated_at FROM prompts WHERE id=?`, id).Scan(&p.ID, &p.Name, &p.Content, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Prompt{}, ErrNotFound
	}
	if err != nil {
		return Prompt{}, fmt.Errorf("store: read prompt: %w", err)
	}
	return p, nil
}

var ErrPromptExportSize = errors.New("store: prompt export too large")

func (s *Store) DeletePrompts(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin delete prompts: %w", err)
	}
	defer tx.Rollback()
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM prompts WHERE id IN (`+marks+`)`, args...)
	if err != nil {
		return fmt.Errorf("store: delete prompts: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: count deleted prompts: %w", err)
	}
	if n != int64(len(ids)) {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET prompt_id='' WHERE prompt_id IN (`+marks+`)`, args...); err != nil {
		return fmt.Errorf("store: detach prompts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete prompts: %w", err)
	}
	return nil
}

func (s *Store) SetSessionPrompt(ctx context.Context, sessionID, promptID string) error {
	var id string
	err := s.db.QueryRowContext(ctx, `UPDATE sessions SET prompt_id=?,updated_at=? WHERE id=? AND (?='' OR EXISTS(SELECT 1 FROM prompts WHERE id=?)) RETURNING id`, promptID, time.Now().UnixMilli(), sessionID, promptID, promptID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: set session prompt: %w", err)
	}
	return nil
}

// SessionPrompt 每轮读取最新正文，悬空引用与未选择的行为相同。
func (s *Store) SessionPrompt(ctx context.Context, sessionID string) (string, error) {
	p, err := s.SelectedPrompt(ctx, sessionID)
	return p.Content, err
}

// SelectedPrompt 同一条查询读取标题和正文，避免预览与本次注入的提示词串版。
func (s *Store) SelectedPrompt(ctx context.Context, sessionID string) (Prompt, error) {
	var p Prompt
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(p.name,''), COALESCE(p.content,'') FROM sessions s LEFT JOIN prompts p ON p.id=s.prompt_id WHERE s.id=?`, sessionID).Scan(&p.Name, &p.Content)
	if errors.Is(err, sql.ErrNoRows) {
		return Prompt{}, ErrNotFound
	}
	if err != nil {
		return Prompt{}, fmt.Errorf("store: read session prompt: %w", err)
	}
	return p, nil
}
