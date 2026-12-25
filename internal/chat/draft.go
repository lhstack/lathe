package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/google/uuid"
	"lathe/internal/store"
)

type ComposerDraft struct {
	Text         string      `json:"text"`
	Revision     string      `json:"revision"`
	Files        []DraftFile `json:"files"`
	MissingFiles []string    `json:"missingFiles,omitempty"`
}
type DraftFile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	Bytes    int64  `json:"bytes"`
	DataURL  string `json:"dataUrl"`
}
type DraftChange struct {
	Revision     string       `json:"revision"`
	Text         string       `json:"text"`
	ReplaceFiles bool         `json:"replaceFiles"`
	Files        []Attachment `json:"files"`
}

func (s *Service) ComposerDraft(ctx context.Context, id string) (ComposerDraft, error) {
	unlock := s.lockDraft(id)
	defer unlock()
	d, err := s.store.Draft(ctx, id)
	if err != nil {
		return ComposerDraft{}, err
	}
	result := ComposerDraft{Text: d.Text, Revision: d.Revision, Files: make([]DraftFile, 0, len(d.Files))}
	for _, item := range d.Files {
		data, err := s.files.DataURL(item)
		if errors.Is(err, os.ErrNotExist) {
			// Preserve the stored revision and file list until the user resolves the loss.
			result.MissingFiles = append(result.MissingFiles, item.Name)
			continue
		}
		if err != nil {
			return ComposerDraft{}, fmt.Errorf("读取草稿附件「%s」失败：%w", item.Name, err)
		}
		result.Files = append(result.Files, DraftFile{ID: item.ID, Name: item.Name, MimeType: item.MimeType, Bytes: item.Bytes, DataURL: data})
	}
	return result, nil
}

// Only accept uploaded bytes, never a client-supplied path. A text edit does not
// upload attachments again. Draft files are never shared with sent messages.
func (s *Service) SaveComposerDraft(ctx context.Context, id string, in DraftChange) (string, error) {
	unlock := s.lockDraft(id)
	defer unlock()
	old, err := s.store.Draft(ctx, id)
	if err != nil {
		return "", err
	}
	if in.Revision != old.Revision {
		return "", errors.New("其他窗口已修改草稿。请先复制当前输入，再重新载入已保存的草稿")
	}
	next := store.Draft{Text: in.Text, Files: old.Files, Revision: uuid.NewString()}
	if in.ReplaceFiles {
		next.Files, err = s.saveAttachments(in.Files)
		if err != nil {
			return "", err
		}
	}
	if err = s.store.SetDraft(ctx, id, next); err != nil {
		if in.ReplaceFiles {
			err = errors.Join(err, s.removeDraftFiles(next.Files))
		}
		return "", err
	}
	if in.ReplaceFiles {
		if err := s.removeDraftFiles(old.Files); err != nil {
			s.emitError(id, err)
		}
	}
	return next.Revision, nil
}
func (s *Service) lockDraft(id string) func() {
	v, _ := s.draftLocks.LoadOrStore(id, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}
func (s *Service) removeDraftFiles(files []store.Attachment) error {
	var errs []error
	for _, file := range files {
		if err := s.files.Remove(file); err != nil {
			errs = append(errs, fmt.Errorf("清理草稿附件失败：%w", err))
		}
	}
	return errors.Join(errs...)
}
