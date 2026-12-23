package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"lathe/internal/fileops"
	"lathe/internal/store"
)

const (
	PromptFileMaxBytes = 8 << 20
	promptBatchLimit   = 1000
)

func (s *Service) ListPrompts(ctx context.Context, keyword string, page, size int) (store.PromptPage, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 50 {
		return store.PromptPage{}, errors.New("请输入有效页码，每页 1 至 50 条")
	}
	return s.store.ListPrompts(ctx, strings.TrimSpace(keyword), page, size)
}

func (s *Service) PromptOptions(ctx context.Context) ([]store.PromptOption, error) {
	return s.store.PromptOptions(ctx)
}

func (s *Service) SavePrompt(ctx context.Context, p store.Prompt) (store.Prompt, error) {
	if err := normalizePrompt(&p); err != nil {
		return store.Prompt{}, err
	}
	saved, err := s.store.SavePrompt(ctx, p)
	return saved, promptError(err)
}

func (s *Service) DeletePrompts(ctx context.Context, ids []string) error {
	if err := validatePromptIDs(ids); err != nil {
		return err
	}
	return promptError(s.store.DeletePrompts(ctx, ids))
}

func (s *Service) SetSessionPrompt(ctx context.Context, sessionID, promptID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return errors.New("请先选择会话")
	}
	return promptError(s.store.SetSessionPrompt(ctx, sessionID, strings.TrimSpace(promptID)))
}

// ImportPrompts 允许手写 name/content 数组，也可直接导入导出的 JSON。
// 导入只新建，文件内的 ID 和时间不作为写入依据。同名或格式错误时整批回滚。
func (s *Service) ImportPrompts(ctx context.Context, text string) (int, error) {
	if len(text) > PromptFileMaxBytes {
		return 0, errors.New("提示词文件不能超过 8 MiB")
	}
	if !utf8.ValidString(text) {
		return 0, errors.New("请使用 UTF-8 编码的 JSON 文件")
	}
	var items []store.Prompt
	if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "\ufeff")), &items); err != nil {
		return 0, fmt.Errorf("请提供包含 name 和 content 的 JSON 数组：%w", err)
	}
	if len(items) == 0 || len(items) > promptBatchLimit {
		return 0, errors.New("每次可导入 1 至 1000 条提示词")
	}
	for i := range items {
		if err := normalizePrompt(&items[i]); err != nil {
			return 0, fmt.Errorf("第 %d 条：%w", i+1, err)
		}
	}
	if err := s.store.ImportPrompts(ctx, items); err != nil {
		return 0, promptError(err)
	}
	return len(items), nil
}

func (s *Service) ImportPromptFile(ctx context.Context, path string) (int, error) {
	text, err := readImportFile(path, "JSON", PromptFileMaxBytes)
	if err != nil {
		return 0, err
	}
	return s.ImportPrompts(ctx, text)
}

func (s *Service) PlanPromptDownload(ctx context.Context, ids []string) (fileops.Download, error) {
	if err := validatePromptIDs(ids); err != nil {
		return fileops.Download{}, err
	}
	items, err := s.store.ExportPrompts(ctx, ids, PromptFileMaxBytes)
	if err != nil {
		return fileops.Download{}, promptError(err)
	}
	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return fileops.Download{}, fmt.Errorf("生成提示词文件失败：%w", err)
	}
	if len(data) > PromptFileMaxBytes {
		return fileops.Download{}, promptError(store.ErrPromptExportSize)
	}
	return fileops.TextDownload("prompts.json", "application/json;charset=utf-8", string(data)), nil
}

func normalizePrompt(p *store.Prompt) error {
	p.ID = strings.TrimSpace(p.ID)
	p.Name = strings.TrimSpace(p.Name)
	p.Content = strings.TrimSpace(p.Content)
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 100 || strings.ContainsAny(p.Name, "\r\n\x00") {
		return errors.New("提示词名称须为 1 至 100 个字符，不能换行")
	}
	if p.Content == "" || len(p.Content) > 256<<10 || strings.ContainsRune(p.Content, 0) {
		return errors.New("提示词正文不能为空、含空字符或超过 256 KiB")
	}
	return nil
}

func validatePromptIDs(ids []string) error {
	if len(ids) < 1 || len(ids) > promptBatchLimit {
		return errors.New("每次请选择 1 至 1000 条提示词")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			return errors.New("所选提示词无效或重复，请重新选择")
		}
		seen[id] = true
	}
	return nil
}

func promptError(err error) error {
	switch {
	case errors.Is(err, store.ErrPromptNameTaken):
		return errors.New("提示词名称重复，请更名后重试，未写入任何更改")
	case errors.Is(err, store.ErrNotFound):
		return errors.New("会话或提示词已不存在，请刷新后重试")
	case errors.Is(err, store.ErrPromptExportSize):
		return errors.New("提示词文件超过 8 MiB，请分批导出")
	default:
		return err
	}
}
