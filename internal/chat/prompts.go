package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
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

// PromptPreview 刻意不含 content，不能把列表里的片段误当成可保存的正文。
type PromptPreview struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Excerpt   string `json:"excerpt"`
	CharCount int    `json:"charCount"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

type PromptPreviewPage struct {
	Items []PromptPreview `json:"items"`
	Total int             `json:"total"`
}

// ListPromptPreviews 保留原有全文检索、分页与排序，但不通过 RPC 传输整页正文。
func (s *Service) ListPromptPreviews(ctx context.Context, keyword string, page, size int) (PromptPreviewPage, error) {
	full, err := s.ListPrompts(ctx, keyword, page, size)
	if err != nil {
		return PromptPreviewPage{}, err
	}
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	result := PromptPreviewPage{Items: make([]PromptPreview, 0, len(full.Items)), Total: full.Total}
	for _, p := range full.Items {
		count := utf8.RuneCountInString(p.Content)
		result.Items = append(result.Items, PromptPreview{
			ID: p.ID, Name: p.Name, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
			Excerpt: promptExcerpt(p.Content, keyword, count), CharCount: count,
		})
	}
	return result, nil
}

func (s *Service) GetPrompt(ctx context.Context, id string) (store.Prompt, error) {
	if strings.TrimSpace(id) == "" {
		return store.Prompt{}, errors.New("请先选择提示词")
	}
	p, err := s.store.GetPrompt(ctx, id)
	return p, promptError(err)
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

// 搜索长正文时保留命中位置前的少量上下文。大小写转换可能改变字节数，
// 因此按字符而非字节定位；空白折叠和截断只作用于列表片段。
func promptExcerpt(text, keyword string, count int) string {
	const limit = 120
	start := 0
	if keyword != "" && count > limit {
		lower := strings.ToLower(text)
		if i := strings.Index(lower, keyword); i >= 0 {
			start = max(0, utf8.RuneCountInString(lower[:i])-8)
		}
	}
	part := make([]rune, 0, limit)
	if start > 0 {
		part = append(part, '…')
	}
	for _, r := range text {
		if start > 0 {
			start--
			continue
		}
		if unicode.IsSpace(r) {
			if len(part) == 0 || part[len(part)-1] == ' ' {
				continue
			}
			r = ' '
		}
		if len(part) == limit {
			part[limit-1] = '…'
			break
		}
		part = append(part, r)
	}
	return string(part)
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
