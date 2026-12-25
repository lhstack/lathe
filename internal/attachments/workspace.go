package attachments

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/google/uuid"
	"lathe/internal/store"
)

const workspaceDir = ".lathe/attachments"

var safeExtension = regexp.MustCompile(`^\.[a-zA-Z0-9]{1,16}$`)

// CopyToWorkspace 复制已保存的附件。工具可以编辑副本，不能改变历史原件。
func (s *Store) CopyToWorkspace(workDir string, item store.Attachment) (string, error) {
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	// 用受限根目录执行创建和打开，不能只在创建前校验一次尚不存在的路径。
	for _, dir := range []string{".lathe", workspaceDir} {
		if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err := root.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s 必须是工作区内的真实目录，不能是符号链接", dir)
		}
	}
	path, err := s.absPath(item.Path)
	if err != nil {
		return "", err
	}
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()
	// 后续轮次按扩展名识别媒体，粘贴的文件可能没有后缀，或同为 webm 但模态不同。
	ext := extensionOf(item.MimeType)
	if ext == "" {
		ext = filepath.Ext(item.Name)
	}
	if !safeExtension.MatchString(ext) {
		ext = ".bin"
	}
	rel := workspaceDir + "/" + uuid.NewString() + ext
	dst, err := root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, copyErr := io.CopyN(dst, src, item.Bytes)
	if err := errors.Join(copyErr, dst.Close()); err != nil {
		return "", errors.Join(err, root.Remove(rel))
	}
	return rel, nil
}

// RemoveWorkspaceCopy 只用于回滚本次发送和清理临时调试文件，不清理历史消息。
func RemoveWorkspaceCopy(workDir, rel string) error {
	if filepath.ToSlash(filepath.Dir(rel)) != workspaceDir {
		return fmt.Errorf("attachments: invalid workspace copy path %q", rel)
	}
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
