//go:build web

package fileops

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// WebFile 固定一次下载的来源版本，但不在两次 Range 请求之间占用文件句柄。
// 只有生成内容才需要临时文件。原件的访问边界由各来源的 PlanDownload 校验。
type WebFile struct {
	Name      string
	path      string
	info      os.FileInfo
	temporary bool
}

func (d Download) PrepareWeb(ctx context.Context) (*WebFile, error) {
	if !filepath.IsLocal(d.name) || filepath.Base(d.name) != d.name || d.name == "." || strings.ContainsAny(d.name, "\\/") || strings.IndexFunc(d.name, unicode.IsControl) >= 0 {
		return nil, errors.New("下载文件名无效")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file := &WebFile{Name: d.name, path: d.directPath}
	if d.directPath != "" {
		if err := checkDownloadFile(d.directPath, d.fileLimit); err != nil {
			return nil, err
		}
		// Windows 的路径 Stat 可能延迟解析文件 ID，签发前通过句柄固定身份。
		source, err := os.Open(d.directPath)
		if err != nil {
			return nil, err
		}
		file.info, err = source.Stat()
		if err = errors.Join(err, source.Close()); err != nil {
			return nil, err
		}
	} else if err := file.snapshot(ctx, d); err != nil {
		return nil, err
	}
	info, err := os.Lstat(file.path)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(file.info, info) || (d.fileLimit > 0 && file.info.Size() > d.fileLimit) {
		return nil, errors.Join(errors.New("文件不可用或已超过下载限制"), file.Cleanup())
	}
	return file, nil
}

func (f *WebFile) snapshot(ctx context.Context, d Download) error {
	out, err := os.CreateTemp("", "lathe-web-download-*")
	if err != nil {
		return err
	}
	f.path, f.temporary = out.Name(), true
	// 将暂存文件身份传给归档器，防止所选目录包含系统临时目录时把压缩包写入自身。
	info, err := out.Stat()
	f.info = info
	if err == nil {
		err = d.write(downloadWriter{ctx, out}, info)
	}
	if err == nil {
		f.info, err = out.Stat()
	}
	if err = errors.Join(err, out.Close(), ctx.Err()); err != nil {
		return errors.Join(err, f.Cleanup())
	}
	return nil
}

type downloadWriter struct {
	ctx context.Context
	out io.Writer
}

func (w downloadWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.out.Write(b)
}

// Open 每次重新检查路径和实际打开的文件，不能将替换后的文件拼进旧下载。
func (f *WebFile) Open() (*os.File, os.FileInfo, error) {
	changed := errors.New("下载文件已变更或不可用，请重新下载")
	info, err := os.Lstat(f.path)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(f.info, info) {
		return nil, nil, changed
	}
	file, err := os.Open(f.path)
	if err != nil {
		return nil, nil, changed
	}
	info, err = file.Stat()
	if err != nil || !os.SameFile(f.info, info) || info.Size() != f.info.Size() || !info.ModTime().Equal(f.info.ModTime()) {
		file.Close()
		return nil, nil, changed
	}
	return file, info, nil
}

func (f *WebFile) Cleanup() error {
	if !f.temporary {
		return nil
	}
	if f.info != nil {
		info, err := os.Lstat(f.path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !os.SameFile(f.info, info) {
			return errors.New("下载快照已被替换，拒绝删除")
		}
	}
	if err := os.Remove(f.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
