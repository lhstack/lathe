package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// maxDirectoryEntries 限制单次列出的子目录数，避免超大目录把弹窗撑爆。
const maxDirectoryEntries = 500

// DirNode 是目录选择器里的一条子目录。
type DirNode struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// DirTree 是一次目录导航的结果。
//
// 只含子目录、不含文件：这是「选一个目录」的浏览器，
// 与只读的 Workspace 浏览（含文件与内容）职责不同，不能互相替代。
type DirTree struct {
	// Path 是当前目录的绝对路径。
	Path string `json:"path"`
	// Parent 是上级目录；已是文件系统根时为空。
	Parent string    `json:"parent"`
	Dirs   []DirNode `json:"dirs"`
	// Truncated 表示子目录数超过上限，只返回了前 maxDirectoryEntries 条。
	Truncated bool `json:"truncated"`
}

// DirectoryFiles 供桌面文件选择器使用。目录和匹配文件独立限制条数。
type DirectoryFiles struct {
	DirTree
	Files          []DirNode `json:"files"`
	FilesTruncated bool      `json:"filesTruncated"`
}

// BrowseDirectories 列出指定路径下的子目录。
//
// 与工具的工作区沙箱不同，这里刻意允许任意绝对路径：
// 用户要选的就是一个尚未成为工作区的目录，限制在某处就选不出来了。
// 因此它只返回目录名与路径，绝不读取文件内容。
func BrowseDirectories(rawPath string) (DirTree, error) {
	result, err := browseDirectory(rawPath, "")
	return result.DirTree, err
}

// BrowseDirectoryFiles 只列出指定扩展名的普通文件，不打开或读取文件内容。
func BrowseDirectoryFiles(rawPath, extension string) (DirectoryFiles, error) {
	return browseDirectory(rawPath, extension)
}

func browseDirectory(rawPath, extension string) (DirectoryFiles, error) {
	path := strings.TrimSpace(rawPath)
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return DirectoryFiles{}, fmt.Errorf("tools: resolve home dir: %w", err)
		}
		path = home
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return DirectoryFiles{}, fmt.Errorf("tools: resolve %q: %w", path, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return DirectoryFiles{}, err
	}
	if !info.IsDir() {
		return DirectoryFiles{}, fmt.Errorf("%s is not a directory", abs)
	}

	entries, err := os.ReadDir(abs)
	if err != nil {
		return DirectoryFiles{}, err
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
	})

	tree := DirectoryFiles{DirTree: DirTree{Path: abs, Parent: parentDirOf(abs), Dirs: make([]DirNode, 0, min(len(entries), maxDirectoryEntries))}}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			if len(tree.Dirs) == maxDirectoryEntries {
				tree.Truncated = true
				if extension == "" {
					break
				}
				continue
			}
			tree.Dirs = append(tree.Dirs, DirNode{Name: name, Path: filepath.Join(abs, name)})
		} else if extension != "" && entry.Type().IsRegular() && (extension == "*" || strings.EqualFold(filepath.Ext(name), extension)) {
			if len(tree.Files) == maxDirectoryEntries {
				tree.FilesTruncated = true
				continue
			}
			tree.Files = append(tree.Files, DirNode{Name: name, Path: filepath.Join(abs, name)})
		}
	}
	return tree, nil
}

// parentDirOf 返回上级目录；已是文件系统根时返回空串。
//
// Windows 下 filepath.Dir(`C:\`) 仍是 `C:\`，必须靠「结果等于自身」判断根，
// 否则「上一级」按钮会在根目录上无限自循环。
func parentDirOf(abs string) string {
	parent := filepath.Dir(abs)
	if parent == abs {
		return ""
	}
	return parent
}
