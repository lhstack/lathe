package skills

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"lathe/internal/textfile"
)

const (
	packageTreeLimit  = 2000
	packageTempPrefix = ".lathe-skill-edit-"
)

// PackageFiles locates a package in one skill scope. Directory is the on-disk
// folder, not the logical name from the entry's frontmatter.
type PackageFiles struct {
	DataDir, WorkDir, Scope, Directory string
}

type PackageEntry struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // directory, text, file (read-only), or unsupported
}

type PackageText struct {
	Content  string `json:"content"`
	Revision string `json:"revision"`
}

// Create installs a raw entry file in a new directory without overwriting a package.
func (p PackageFiles) Create(content string) error {
	name, err := validateName(p.Directory)
	if err != nil {
		return err
	}
	if err := validatePackagePath(name); err != nil {
		return err
	}
	if err := validatePackageText(FileName, content); err != nil {
		return err
	}
	root, err := p.openScope(true)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Mkdir(name, 0o755); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("技能目录「%s」已存在，请打开编辑或换一个目录名", name)
	} else if err != nil {
		return fmt.Errorf("创建技能目录失败：%w", err)
	}
	entry := filepath.Join(name, FileName)
	if err := writePackageNew(root, entry, content, 0o600); err != nil {
		return errors.Join(fmt.Errorf("创建 SKILL.md 失败：%w", err), root.Remove(name))
	}
	return nil
}

func (p PackageFiles) List() ([]PackageEntry, error) {
	root, err := p.open()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries := []PackageEntry{}
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		if reservedPackagePart(entry.Name()) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if len(entries) >= packageTreeLimit {
			return fmt.Errorf("技能目录超过 %d 个条目，请在文件管理器中整理后重试", packageTreeLimit)
		}
		kind := "unsupported"
		switch {
		case validatePackagePath(path) != nil:
			entries = append(entries, PackageEntry{Path: path, Kind: kind})
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		case entry.IsDir():
			kind = "directory"
		case entry.Type().IsRegular():
			info, err := entry.Info()
			if err != nil {
				return err
			}
			kind = "file"
			if info.Size() <= textfile.MaxBytes {
				kind = "text" // UTF-8 is checked when opening, not while walking the tree.
			}
		}
		entries = append(entries, PackageEntry{Path: path, Kind: kind})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("读取技能文件树失败：%w", err)
	}
	return entries, nil
}

func (p PackageFiles) Read(path string) (PackageText, error) {
	root, name, err := p.openParent(path)
	if err != nil {
		return PackageText{}, err
	}
	defer root.Close()
	_, content, err := readPackageText(root, name)
	if err != nil {
		return PackageText{}, err
	}
	return PackageText{Content: string(content), Revision: textfile.Revision(content)}, nil
}

func (p PackageFiles) Save(path, content, revision string) (string, error) {
	if err := validatePackageText(path, content); err != nil {
		return "", err
	}
	root, name, err := p.openParent(path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := replacePackageText(root, name, content, revision); err != nil {
		return "", fmt.Errorf("保存技能文件失败：%w", err)
	}
	return textfile.Revision([]byte(content)), nil
}

func (p PackageFiles) CreateEntry(path string, directory bool) error {
	if path == FileName {
		return errors.New("SKILL.md 已存在，请直接编辑")
	}
	root, name, err := p.openParent(path)
	if err != nil {
		return err
	}
	defer root.Close()
	if directory {
		err = root.Mkdir(name, 0o755)
	} else {
		err = writePackageNew(root, name, "", 0o644)
	}
	if err != nil {
		return fmt.Errorf("创建「%s」失败（请检查是否重名）：%w", path, err)
	}
	return nil
}

func (p PackageFiles) RemoveEntry(path string) error {
	if path == FileName {
		return errors.New("不能删除技能入口 SKILL.md；要移除技能请在技能列表操作")
	}
	root, name, err := p.openParent(path)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return fmt.Errorf("检查「%s」失败：%w", path, err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return errors.New("不能删除符号链接或特殊文件")
	}
	if err := root.Remove(name); err != nil {
		return fmt.Errorf("删除「%s」失败（文件夹必须为空）：%w", path, err)
	}
	return nil
}

func (p PackageFiles) openScope(create bool) (*os.Root, error) {
	var base string
	var parts []string
	switch p.Scope {
	case ScopeGlobal:
		base, parts = p.DataDir, []string{"skills"}
	case ScopeProject:
		base, parts = p.WorkDir, []string{".lathe", "skills"}
	default:
		return nil, fmt.Errorf("未知的技能作用域「%s」", p.Scope)
	}
	if strings.TrimSpace(base) == "" {
		return nil, errors.New("技能作用域没有有效的根目录")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, fmt.Errorf("打开技能作用域失败：%w", err)
	}
	return descendPackageDirs(root, parts, create)
}

func (p PackageFiles) open() (*os.Root, error) {
	if strings.Contains(p.Directory, "/") || validatePackagePath(p.Directory) != nil {
		return nil, errors.New("技能目录名无效")
	}
	root, err := p.openScope(false)
	if err != nil {
		return nil, err
	}
	root, err = descendPackageDirs(root, []string{p.Directory}, false)
	if err != nil {
		return nil, err
	}
	entry, err := root.Lstat(FileName)
	if err != nil {
		root.Close()
		return nil, fmt.Errorf("不是技能目录，无法访问 SKILL.md：%w", err)
	}
	if !entry.Mode().IsRegular() {
		root.Close()
		return nil, errors.New("SKILL.md 必须是普通文件，不能是符号链接")
	}
	return root, nil
}

func (p PackageFiles) openParent(path string) (*os.Root, string, error) {
	if err := validatePackagePath(path); err != nil {
		return nil, "", err
	}
	root, err := p.open()
	if err != nil {
		return nil, "", err
	}
	parts := strings.Split(path, "/")
	parent, err := descendPackageDirs(root, parts[:len(parts)-1], false)
	return parent, parts[len(parts)-1], err
}

// descendPackageDirs takes ownership of root. Each step remains rooted even
// if a directory is replaced while resolving it.
func descendPackageDirs(root *os.Root, parts []string, create bool) (*os.Root, error) {
	for _, part := range parts {
		next, err := openPackageDir(root, part, create)
		root.Close()
		if err != nil {
			return nil, fmt.Errorf("打开技能目录「%s」失败：%w", part, err)
		}
		root = next
	}
	return root, nil
}

func openPackageDir(root *os.Root, part string, create bool) (*os.Root, error) {
	if create {
		if err := root.Mkdir(part, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	info, err := root.Lstat(part)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("只接受普通目录，不跟随符号链接")
	}
	return root.OpenRoot(part)
}

func validatePackagePath(path string) error {
	if !fs.ValidPath(path) || path == "." {
		return errors.New("请输入技能目录内的相对路径，不能使用 . 或 ..")
	}
	for _, part := range strings.Split(path, "/") {
		if strings.ContainsAny(part, `\:*?"<>|`) || strings.ContainsFunc(part, unicode.IsControl) ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || !filepath.IsLocal(part) || reservedPackagePart(part) {
			return fmt.Errorf("路径包含无效或保留的名称「%s」", part)
		}
	}
	if path != FileName && strings.EqualFold(path, FileName) {
		return errors.New("请用准确的入口文件名 SKILL.md")
	}
	return nil
}

func reservedPackagePart(name string) bool {
	return strings.EqualFold(name, disabledMarker) || strings.HasPrefix(strings.ToLower(name), packageTempPrefix)
}

func validatePackageText(path, content string) error {
	if len(content) > textfile.MaxBytes || !utf8.ValidString(content) || strings.ContainsRune(content, '\x00') {
		return errors.New("仅支持不超过 200 KiB 的 UTF-8 文本")
	}
	if path == FileName {
		name, _, body := splitFrontMatter(content)
		if strings.TrimSpace(body) == "" {
			return errors.New("SKILL.md 正文不能为空")
		}
		if strings.TrimSpace(name) != "" {
			if _, err := validateName(name); err != nil {
				return fmt.Errorf("SKILL.md 的 name 无效：%w", err)
			}
		}
	}
	return nil
}

func readPackageText(root *os.Root, name string) (fs.FileInfo, []byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, fmt.Errorf("访问技能文件失败：%w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > textfile.MaxBytes {
		return nil, nil, errors.New("仅支持读取不超过 200 KiB 的普通文本文件，不跟随符号链接")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, nil, fmt.Errorf("打开技能文件失败：%w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("检查已打开的技能文件失败：%w", err)
	}
	if !os.SameFile(info, opened) {
		return nil, nil, errors.New("文件已被外部修改，请重新载入后再编辑")
	}
	content, err := io.ReadAll(io.LimitReader(file, textfile.MaxBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("读取技能文件失败：%w", err)
	}
	if len(content) > textfile.MaxBytes || !utf8.Valid(content) || strings.ContainsRune(string(content), '\x00') {
		return nil, nil, errors.New("此文件不是可编辑的 UTF-8 文本，或已超过 200 KiB")
	}
	return info, content, nil
}

func replacePackageText(root *os.Root, name, content, revision string) error {
	info, original, err := readPackageText(root, name)
	if err != nil {
		return err
	}
	conflict := errors.New("文件已被外部修改，请重新载入后再编辑")
	if textfile.Revision(original) != revision {
		return conflict
	}
	if string(original) == content {
		return nil
	}
	temporary := packageTempPrefix + uuid.NewString()
	if err := writePackageNew(root, temporary, content, info.Mode().Perm()); err != nil {
		return err
	}
	defer root.Remove(temporary)
	currentInfo, current, err := readPackageText(root, name)
	if err != nil {
		return err
	}
	if !os.SameFile(info, currentInfo) || textfile.Revision(current) != revision {
		return conflict
	}
	return root.Rename(temporary, name)
}

func writePackageNew(root *os.Root, name, content string, mode fs.FileMode) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err = file.Chmod(mode); err == nil {
		_, err = file.WriteString(content)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, root.Remove(name))
	}
	return nil
}
