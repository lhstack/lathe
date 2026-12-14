package tools

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	gitignore "github.com/sabhiram/go-gitignore"
)

// ignoreSource 是一份 .gitignore 及其所在目录。
//
// 目录必须记下来：.gitignore 的匹配规则相对「它自己所在的目录」，
// 把子目录的规则拿根目录路径去匹配，会把 `build/` 判错。
type ignoreSource struct {
	dir      string
	compiled *gitignore.GitIgnore
}

// ignoreIndex 按目录缓存已编译的 .gitignore。
//
// 一次 grep 可能遍历上万个文件，逐个读 .gitignore 会把 IO 变成瓶颈；
// 但缓存只活在一次工具调用内（每次新建），所以改完 .gitignore
// 下一次调用立即生效，不存在「改了不生效」的陈旧状态。
type ignoreIndex struct {
	root  string
	mu    sync.Mutex
	byDir map[string]ignoreSource
}

// newIgnoreIndex 以 root 为根创建索引。
func newIgnoreIndex(root string) *ignoreIndex {
	return &ignoreIndex{root: root, byDir: make(map[string]ignoreSource)}
}

// ignored 判断某个绝对路径是否被忽略。
//
// 判定顺序与 git 一致：从根到该文件逐层检查各级目录的 .gitignore，
// 任一层命中即忽略；`!` 反选由 go-gitignore 在单份文件内部处理。
func (idx *ignoreIndex) ignored(absPath string, isDir bool) bool {
	if idx == nil {
		return false
	}
	rel, err := filepath.Rel(idx.root, absPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	rel = filepath.ToSlash(rel)

	// 从根往下逐层判定，子目录规则只看它自己及以上的目录。
	segments := strings.Split(rel, "/")
	for depth := 1; depth <= len(segments); depth++ {
		dirRel := strings.Join(segments[:depth-1], "/")
		dirAbs := idx.root
		if dirRel != "" {
			dirAbs = filepath.Join(idx.root, filepath.FromSlash(dirRel))
		}
		source, ok := idx.sourceFor(dirAbs)
		if !ok {
			continue
		}
		// 每层只拿「相对该层目录」的路径去匹配。
		candidate := strings.Join(segments[depth-1:], "/")
		if isDir && depth == len(segments) {
			// 目录要带上尾斜杠，否则 `build/` 这类规则匹配不到。
			if source.compiled.MatchesPath(candidate+"/") ||
				source.compiled.MatchesPath(candidate) {
				return true
			}
			continue
		}
		if depth < len(segments) {
			// 中间层级一定是目录。
			if source.compiled.MatchesPath(candidate+"/") ||
				source.compiled.MatchesPath(candidate) {
				return true
			}
			continue
		}
		if source.compiled.MatchesPath(candidate) {
			return true
		}
	}
	return false
}

// sourceFor 读取并编译某目录的 .gitignore（含 .git/info/exclude）。
func (idx *ignoreIndex) sourceFor(dir string) (ignoreSource, bool) {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if cached, ok := idx.byDir[dir]; ok {
		return cached, cached.compiled != nil
	}

	lines := readIgnoreLines(filepath.Join(dir, ".gitignore"))
	// .git/info/exclude 只在仓库根出现（它不在工作区子目录里）。
	if dir == idx.root {
		lines = append(lines, readIgnoreLines(filepath.Join(dir, ".git", "info", "exclude"))...)
	}
	if len(lines) == 0 {
		idx.byDir[dir] = ignoreSource{dir: dir}
		return ignoreSource{dir: dir}, false
	}
	source := ignoreSource{dir: dir, compiled: gitignore.CompileIgnoreLines(lines...)}
	idx.byDir[dir] = source
	return source, true
}

// readIgnoreLines 读取 ignore 文件的有效行。
//
// 读不到不是错误：没有 .gitignore 是最常见的情形，
// 把它当失败会让「在非 git 目录里搜索」变成一堆噪音。
func readIgnoreLines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		lines = append(lines, trimmed)
	}
	return lines
}

// shouldSkipDir 判断是否跳过常见的大型无关目录。
//
// 这些目录即便没写进 .gitignore 也要跳：依赖目录与构建产物
// 是搜索结果噪音的主要来源，遍历它们只会拖慢速度。
func shouldSkipDir(name string) bool {
	switch name {
	case ".git", "node_modules", "dist", "build", "vendor", "__pycache__", ".venv", "target":
		return true
	default:
		return false
	}
}
