package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"lathe/internal/generation"
)

// ReadGenerationInput is stricter than read-only previews: even a concurrent
// symlink replacement must not allow a provider to receive an outside file.
func (b *Browser) ReadGenerationInput(path string) ([]byte, error) {
	if !filepath.IsLocal(path) {
		return nil, errors.New("参考文件必须使用工作区相对路径")
	}
	if _, err := b.workspace.resolve(path); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(b.workspace.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 32<<20 {
		return nil, errors.New("仅可引用不超过 32 MiB 的普通媒体文件")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (32<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 32<<20 {
		return nil, errors.New("参考文件超过 32 MiB")
	}
	return data, nil
}

var generationDirs = map[string]string{
	"image": ".lathe/generated/images",
	"audio": ".lathe/generated/audio",
	"video": ".lathe/generated/videos",
}

// Check before paying for a generation. The actual write opens the sandbox
// again, since either the root or its contents could change during a long job.
func (b *Browser) CheckGenerationOutput(kind string) error {
	dir, ok := generationDirs[kind]
	if !ok {
		return errors.New("未知生成文件类型")
	}
	out, err := b.openGenerationDir(dir)
	if err != nil {
		return err
	}
	defer out.Close()
	name := ".write-check-" + uuid.NewString()
	f, err := out.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), out.Remove(name))
}

func (b *Browser) openGenerationDir(dir string) (*os.Root, error) {
	if _, err := b.workspace.resolve(dir); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(b.workspace.root)
	if err != nil {
		return nil, err
	}
	// Pin each parent before creating its child; reject links even within the workspace.
	for _, part := range strings.Split(dir, "/") {
		next, err := openGenerationChild(root, part)
		root.Close()
		if err != nil {
			return nil, fmt.Errorf("打开工作区目录 %s 失败：%w", dir, err)
		}
		root = next
	}
	return root, nil
}

func openGenerationChild(parent *os.Root, name string) (*os.Root, error) {
	if err := parent.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s 必须是真实目录，不能是文件或符号链接", name)
	}
	return parent.OpenRoot(name)
}

// Generated files are always new. Roll back only entries created by this call.
func (b *Browser) SaveGenerated(ctx context.Context, files []generation.File) (paths []string, err error) {
	dirs := make(map[string]*os.Root)
	type entry struct {
		dir  *os.Root
		name string
	}
	var created []entry
	defer func() {
		if err != nil {
			for _, file := range created {
				if e := file.dir.Remove(file.name); e != nil {
					err = errors.Join(err, e)
				}
			}
		}
		for _, dir := range dirs {
			dir.Close()
		}
	}()
	batch := uuid.NewString()
	for i, file := range files {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		dir, e := generatedFileDir(file)
		if e != nil {
			return nil, e
		}
		out := dirs[dir]
		if out == nil {
			out, err = b.openGenerationDir(dir)
			if err != nil {
				return nil, err
			}
			dirs[dir] = out
		}
		name := fmt.Sprintf("%s-%02d.%s", batch, i+1, file.Ext)
		f, e := out.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, e
		}
		created = append(created, entry{out, name})
		_, writeErr := f.Write(file.Data)
		if e = errors.Join(writeErr, f.Close()); e != nil {
			return nil, e
		}
		paths = append(paths, dir+"/"+name)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return paths, nil
}

func generatedFileDir(file generation.File) (string, error) {
	if len(file.Data) == 0 {
		return "", errors.New("生成文件为空")
	}
	switch file.Ext {
	case "svg":
		if err := generation.ValidateSVG(file.Data); err != nil {
			return "", err
		}
		fallthrough
	case "png", "jpeg", "webp":
		return generationDirs["image"], nil
	case "mp3", "wav":
		return generationDirs["audio"], nil
	case "mp4":
		return generationDirs["video"], nil
	default:
		return "", errors.New("无效的生成文件类型")
	}
}
