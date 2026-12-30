package fileops

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// DownloadContent 供 Web 浏览器下载；桌面端直接写入用户选定的目录。
type DownloadContent struct {
	Name     string `json:"name"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type Download struct {
	name, mimeType string
	sources        []string
	// 只有原件可直接分段读取；ZIP 即使只有一个来源也必须先生成快照。
	directPath string
	fileLimit  int64
	write      func(io.Writer, os.FileInfo) error
}

func (d Download) Content() (DownloadContent, error) {
	var buf bytes.Buffer
	if err := d.write(&buf, nil); err != nil {
		return DownloadContent{}, err
	}
	return DownloadContent{d.name, d.mimeType, base64.StdEncoding.EncodeToString(buf.Bytes())}, nil
}

// SaveTo 先在目标目录生成完整文件，再发布；同名文件或目录绝不覆盖。
func (d Download) SaveTo(directory string) (string, error) {
	if !filepath.IsAbs(directory) {
		return "", errors.New("请选择绝对路径作为下载目录")
	}
	if !filepath.IsLocal(d.name) || filepath.Base(d.name) != d.name || d.name == "." || strings.ContainsAny(d.name, "\\/\x00") {
		return "", errors.New("下载文件名无效")
	}
	path := filepath.Join(directory, d.name)
	if info, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return "", err
		}
		return "", d.conflict(path, info)
	}
	if err := writeNewFrom(path, 0o600, func(w io.Writer) error { return d.write(w, nil) }); err != nil {
		if errors.Is(err, os.ErrExist) {
			if info, statErr := os.Lstat(path); statErr == nil {
				return "", d.conflict(path, info)
			}
		}
		return "", err
	}
	return path, nil
}

// TextDownload creates a download from already rendered UTF-8 text.
func TextDownload(name, mimeType, text string) Download {
	return StreamDownload(name, mimeType, func(out io.Writer) error {
		_, err := io.WriteString(out, text)
		return err
	})
}

// StreamDownload 供已有流式解码器直接写到暂存文件。
func StreamDownload(name, mimeType string, write func(io.Writer) error) Download {
	return Download{name: name, mimeType: mimeType, write: func(out io.Writer, _ os.FileInfo) error { return write(out) }}
}

// FileDownload 保存原始字节；limit 为 0 时不限制文件体积。
func FileDownload(path string, limit int64) Download {
	return NamedFileDownload(filepath.Base(path), path, limit)
}

// NamedFileDownload 保留附件原名，而不是使用存储目录中的内部 ID。
func NamedFileDownload(name, path string, limit int64) Download {
	return Download{name: name, mimeType: "application/octet-stream", sources: []string{path}, directPath: path, fileLimit: limit, write: func(out io.Writer, _ os.FileInfo) error {
		return copyDownloadFile(out, path, limit)
	}}
}

func checkDownloadFile(path string, limit int64) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("「%s」不是普通文件，无法下载", filepath.Base(path))
	}
	if limit > 0 && info.Size() > limit {
		return fmt.Errorf("文件超过 %d MiB 下载限制", limit>>20)
	}
	return nil
}

func copyDownloadFile(out io.Writer, path string, limit int64) error {
	if err := checkDownloadFile(path, limit); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var in io.Reader = file
	if limit > 0 {
		in = io.LimitReader(file, limit+1)
	}
	n, err := io.Copy(out, in)
	if err == nil && limit > 0 && n > limit {
		return fmt.Errorf("文件超过 %d MiB 下载限制", limit>>20)
	}
	return err
}

type archiveLimit struct {
	io.Writer
	remaining, limit int64
}

func (w *archiveLimit) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, fmt.Errorf("压缩包超过 %d MiB 限制", w.limit>>20)
	}
	n, err := w.Writer.Write(p)
	w.remaining -= int64(n)
	return n, err
}

// ZipDownload 打包已由调用者校验的源路径，不跟随归档中的符号链接。
// stripRoot 只用于单独归档一个文件夹且不在 ZIP 中重复放入其名称的场景。
func ZipDownload(name string, paths []string, stripRoot bool, limit int64, maxEntries int) Download {
	return Download{name: name, mimeType: "application/zip", sources: paths, write: func(out io.Writer, previous os.FileInfo) error {
		var outputInfo os.FileInfo
		if file, ok := out.(*os.File); ok {
			// 目标目录可以在待归档目录内，但不能把正在写入的暂存包加进自身。
			var err error
			outputInfo, err = file.Stat()
			if err != nil {
				return err
			}
		}
		if limit > 0 {
			out = &archiveLimit{out, limit, limit}
		}
		zw := zip.NewWriter(out)
		names := map[string]bool{}
		for _, source := range paths {
			base := filepath.Base(source)
			err := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if entry.Type()&os.ModeSymlink != 0 {
					if path == source {
						return fmt.Errorf("拒绝将符号链接打包下载：%s", base)
					}
					return nil
				}
				if stripRoot && path == source && entry.IsDir() {
					return nil
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				// 目标在源目录内时，暂存文件和已有的同名压缩包都不能归档。
				if !info.IsDir() && (outputInfo != nil && os.SameFile(outputInfo, info) || previous != nil && os.SameFile(previous, info)) {
					return nil
				}
				if !info.IsDir() && !info.Mode().IsRegular() {
					return fmt.Errorf("「%s」不是普通文件，无法打包", info.Name())
				}
				rel, err := filepath.Rel(source, path)
				if err != nil {
					return err
				}
				if !stripRoot {
					rel = filepath.Join(base, rel)
				}
				name := filepath.ToSlash(rel)
				if !filepath.IsLocal(rel) || strings.Contains(name, "\\") {
					return fmt.Errorf("压缩包内的路径无效：%s", name)
				}
				if info.IsDir() {
					name += "/"
				}
				if names[name] {
					return fmt.Errorf("压缩包内有重名项目：%s", name)
				}
				if maxEntries > 0 && len(names) >= maxEntries {
					return fmt.Errorf("压缩包项目数量超过 %d 项限制", maxEntries)
				}
				names[name] = true
				header, err := zip.FileInfoHeader(info)
				if err != nil {
					return err
				}
				header.Name = name
				if !info.IsDir() {
					header.Method = zip.Deflate
				}
				writer, err := zw.CreateHeader(header)
				if err != nil || info.IsDir() {
					return err
				}
				return copyDownloadFile(writer, path, 0)
			})
			if err != nil {
				_ = zw.Close()
				return fmt.Errorf("压缩下载失败：%w", err)
			}
		}
		return zw.Close()
	}}
}
