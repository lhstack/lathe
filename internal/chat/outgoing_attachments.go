package chat

import (
	"context"
	"errors"
	"fmt"

	"lathe/internal/attachments"
	"lathe/internal/store"
)

// outgoingAttachments 的生命周期对应一次消息提交（含整批引导）或一次临时调试。
// 草稿只保存原件，排队项直到真正出队才进入这里。
type outgoingAttachments struct {
	service   *Service
	sessionID string
	workDir   string
	groups    [][]store.Attachment
}

func (b *outgoingAttachments) save(ctx context.Context, files []Attachment) ([]store.Attachment, error) {
	if len(files) == 0 {
		return nil, nil
	}
	if b.workDir == "" {
		workDir, err := b.service.effectiveWorkDir(ctx, b.sessionID)
		if err != nil {
			return nil, fmt.Errorf("获取附件工作目录失败：%w", err)
		}
		if workDir == "" {
			return nil, errors.New("发送附件前请先设置会话工作目录")
		}
		b.workDir = workDir
	}
	items, err := b.service.saveAttachments(files)
	if err != nil {
		return nil, err
	}
	b.groups = append(b.groups, items)
	for i, item := range items {
		items[i].WorkspacePath, err = b.service.files.CopyToWorkspace(b.workDir, item)
		if err != nil {
			return nil, fmt.Errorf("保存附件「%s」到工作区 .lathe/attachments 失败：%w", item.Name, err)
		}
	}
	return items, nil
}

func (b *outgoingAttachments) remove() error {
	var errs []error
	for _, items := range b.groups {
		for _, item := range items {
			if item.WorkspacePath != "" {
				errs = append(errs, attachments.RemoveWorkspaceCopy(b.workDir, item.WorkspacePath))
			}
			errs = append(errs, b.service.files.Remove(item))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("清理未提交的附件失败：%w", err)
	}
	return nil
}
