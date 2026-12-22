package fileops

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/google/uuid"
)

// SaveResult 只有不带冲突标识时才表示已发布。确认时不接受前端另传路径或内容。
type SaveResult struct {
	Path          string `json:"path"`
	ConflictToken string `json:"conflictToken,omitempty"`
}

type downloadConflict struct {
	path     string
	previous os.FileInfo
}

func (c *downloadConflict) Error() string {
	return fmt.Sprintf("「%s」已存在", filepath.Base(c.path))
}

func (d Download) conflict(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("「%s」已存在且不是普通文件，不能覆盖，请选择其他目录", d.name)
	}
	// Windows 下文件标识可能延迟获取。以打开的文件取快照，不能等用户确认后才取。
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	previous, err := f.Stat()
	if err != nil {
		return err
	}
	if !previous.Mode().IsRegular() || !os.SameFile(info, previous) {
		return errDownloadChanged
	}
	for _, source := range d.sources {
		item, err := os.Stat(source)
		if err != nil {
			return err
		}
		if os.SameFile(previous, item) {
			return errors.New("目标文件就是所选源文件，请选择其他目录")
		}
	}
	return &downloadConflict{path, previous}
}

var errDownloadChanged = errors.New("目标文件已变更，请重新选择保存并确认")

func (c *downloadConflict) verify() error {
	info, err := os.Lstat(c.path)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(c.previous, info) ||
		info.Size() != c.previous.Size() || !info.ModTime().Equal(c.previous.ModTime()) || info.Mode() != c.previous.Mode() {
		return errDownloadChanged
	}
	return nil
}

// DownloadSaver 与桌面端唯一的下载目录选择框对应。新保存、取消和确认都会作废旧确认，
// 不在等待确认时持有文件句柄或生成临时文件。
type DownloadSaver struct {
	mu       sync.Mutex
	token    string
	pending  *downloadConflict
	download Download
}

func (s *DownloadSaver) Save(d Download, directory string) (SaveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token, s.pending, s.download = "", nil, Download{}
	path, err := d.SaveTo(directory)
	var conflict *downloadConflict
	if errors.As(err, &conflict) {
		s.token, s.pending, s.download = uuid.NewString(), conflict, d
		return SaveResult{Path: conflict.path, ConflictToken: s.token}, nil
	}
	return SaveResult{Path: path}, err
}

func (s *DownloadSaver) Resolve(token string, overwrite bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil || token != s.token {
		return errors.New("覆盖确认已失效，请重新保存")
	}
	conflict, d := s.pending, s.download
	s.token, s.pending, s.download = "", nil, Download{}
	if !overwrite {
		return nil
	}
	if err := conflict.verify(); err != nil {
		return err
	}
	// 生成压缩包可能需要较长时间，在替换前再次校验同一普通文件及版本。
	return publish(conflict.path, 0o600, func(tmp, path string) error {
		if err := conflict.verify(); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}, func(out io.Writer) error { return d.write(out, conflict.previous) })
}
