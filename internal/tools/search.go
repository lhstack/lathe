package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"lathe/internal/tools/hashline"
)

// find / grep 共用的预算与上限，取值对齐 PI-Desktop 的 BUDGET_SEARCH。
const (
	// maxSearchBytes 是单次搜索结果正文的字节预算。
	maxSearchBytes = 128 * 1024
	// maxSearchLines 是 headLimit 的上限（结果行数预算）。
	maxSearchLines = 4000
	// globDefaultLimit 是 find 未指定 limit 时的返回条数。
	globDefaultLimit = 400
	// globMaxLimit 是 find 的 limit 硬上限。
	globMaxLimit = 1000
	// globMaxCandidates 是 find 最多纳入排序的候选文件数。
	globMaxCandidates = globMaxLimit * 8
	// grepDefaultHeadLimit 是 grep 默认的命中行数（content）或文件数（其它模式）。
	grepDefaultHeadLimit = 200
	// grepMaxCandidateFiles 是 grep 最多扫描的文件数。
	grepMaxCandidateFiles = 20000
	// maxDecodedSearchFile 是需要整体解码（UTF-16）时允许读取的文件上限。
	//
	// UTF-16 混在源码树里的文件都是小的；超过这个体量还整体解码只是在赌内存。
	maxDecodedSearchFile = 32 * 1024 * 1024
)

// searchSkipDirs 是未指定 path 时始终跳过的目录。
//
// .git 是两条路径都恒跳的（里面只有对象库与钩子，没有可搜的内容）；
// 其余是依赖与构建产物目录，遍历它们只会把真正的结果挤出预算。
// 显式给 path 表示「就是要搜那里」，此时一个都不跳。
var searchSkipDirs = []string{
	".git", "node_modules", "dist", "build", "vendor", "__pycache__", ".venv", "target",
}

// searchRequest 描述一次搜索的位置与忽略策略。
//
// scoped 为真表示调用方**显式**给了 path：显式路径是显式请求，
// 因此只按该路径以下的 .gitignore 过滤，也不再跳依赖/构建目录
// （否则「搜一下 node_modules 里那个包」会被自己的 .gitignore 过滤成零结果）。
type searchRequest struct {
	workspaceRoot string
	searchRoot    string
	scoped        bool
	singleFile    bool
}

// searchRequest 把 path 参数解析成搜索位置。
//
// allowFile 决定单文件是否合法：find 只搜目录，grep 两者皆可。
func (w *workspace) searchRequest(raw string, allowFile bool) (searchRequest, error) {
	absRoot, err := filepath.Abs(w.root)
	if err != nil {
		return searchRequest{}, fmt.Errorf("resolve workspace root: %w", err)
	}
	req := searchRequest{workspaceRoot: absRoot, searchRoot: absRoot}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return req, nil
	}

	resolved, err := w.resolve(trimmed)
	if err != nil {
		return searchRequest{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return searchRequest{}, err
	}
	switch {
	case info.IsDir():
	case allowFile && info.Mode().IsRegular():
		req.singleFile = true
	default:
		if allowFile {
			return searchRequest{}, fmt.Errorf("path%s既不是文件也不是目录；grep 需要一个文件或目录", quotePath(trimmed))
		}
		return searchRequest{}, fmt.Errorf("path%s不是目录；find 只能搜索目录", quotePath(trimmed))
	}
	req.searchRoot = resolved
	req.scoped = true
	return req, nil
}

// display 把绝对路径转成模型可读的展示路径。
//
// 工作区内用相对路径（正斜杠）：它既是模型能直接回填给 read / edit 的形式，
// 也让同一批结果在不同机器上长得一样。
func (r searchRequest) display(abs string) string {
	rel, err := filepath.Rel(r.workspaceRoot, abs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(rel)
}

// displayAll 批量换算展示路径。
func (r searchRequest) displayAll(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		out = append(out, r.display(path))
	}
	return out
}

// globMatcher 是 find / grep 共用的 glob 匹配器。
//
// 用 doublestar 而不是 filepath.Match：后者不支持 `{a,b}` 大括号展开，
// 也无法正确表达 `**`（只按单段 `*` 处理），而模型写 `*.{ts,tsx}`
// 时等的是前者的语义。
type globMatcher struct {
	pattern string
}

// compileGlob 校验并构造匹配器。
func compileGlob(pattern string) (globMatcher, error) {
	if !doublestar.ValidatePattern(pattern) {
		return globMatcher{}, fmt.Errorf("glob 模式%s无效：请检查大括号、方括号与转义字符是否配平",
			quotePath(pattern))
	}
	return globMatcher{pattern: pattern}, nil
}

// matches 让模式同时匹配相对路径与裸文件名。
//
// 两种写法都要覆盖：`src/**/*.ts` 描述位置，`*.ts` 描述文件名。
// 只认前者会让写 `*.ts` 的模型拿到零结果，然后退回到 shell 的 find。
func (m globMatcher) matches(rel string) bool {
	if ok, err := doublestar.Match(m.pattern, rel); err == nil && ok {
		return true
	}
	index := strings.LastIndex(rel, "/")
	if index < 0 {
		return false
	}
	ok, err := doublestar.Match(m.pattern, rel[index+1:])
	return err == nil && ok
}

// searchCandidate 是一个通过过滤的候选文件。
type searchCandidate struct {
	abs     string
	rel     string
	modTime time.Time
}

// collectSearchCandidates 遍历搜索根并收集候选文件，按修改时间倒序。
//
// 排序基准必须是文件 mtime：刚被编辑过的文件远比字母序靠前的更可能是
// 问题所在，于是被上限截断时留下的正好是有用的那一半。
func collectSearchCandidates(
	ctx context.Context,
	req searchRequest,
	include *globMatcher,
	maxFiles int,
) ([]searchCandidate, bool, error) {
	if req.singleFile {
		return singleFileCandidate(req, include)
	}

	// 只有未指定 path 的搜索才读 .gitignore：显式 path 是显式请求。
	var ignore *ignoreIndex
	if !req.scoped {
		ignore = newIgnoreIndex(req.workspaceRoot)
	}

	var (
		candidates []searchCandidate
		capped     bool
	)
	walkErr := filepath.WalkDir(req.searchRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			// 单个目录不可读不应中断整体搜索。
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if entry.IsDir() {
			if path != req.searchRoot && skipSearchDir(entry.Name(), req.scoped) {
				return fs.SkipDir
			}
			if ignore != nil && path != req.searchRoot && ignore.ignored(path, true) {
				return fs.SkipDir
			}
			return nil
		}
		if ignore != nil && ignore.ignored(path, false) {
			return nil
		}
		rel, relErr := filepath.Rel(req.searchRoot, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if include != nil && !include.matches(rel) {
			return nil
		}
		if len(candidates) >= maxFiles {
			capped = true
			return fs.SkipAll
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		candidates = append(candidates, searchCandidate{abs: path, rel: rel, modTime: info.ModTime()})
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) {
		return nil, false, walkErr
	}
	sortCandidates(candidates)
	return candidates, capped, nil
}

// singleFileCandidate 处理 path 直接指向一个文件的情形。
func singleFileCandidate(req searchRequest, include *globMatcher) ([]searchCandidate, bool, error) {
	if include != nil && !include.matches(filepath.Base(req.searchRoot)) {
		return nil, false, nil
	}
	info, err := os.Stat(req.searchRoot)
	if err != nil {
		return nil, false, err
	}
	return []searchCandidate{{
		abs:     req.searchRoot,
		rel:     filepath.ToSlash(filepath.Base(req.searchRoot)),
		modTime: info.ModTime(),
	}}, false, nil
}

// sortCandidates 按修改时间倒序排，同一时刻按路径升序稳定次序。
func sortCandidates(candidates []searchCandidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].abs < candidates[j].abs
		}
		return candidates[i].modTime.After(candidates[j].modTime)
	})
}

// skipSearchDir 判断目录是否不参与遍历。
func skipSearchDir(name string, scoped bool) bool {
	if name == ".git" {
		return true
	}
	for _, skipped := range searchSkipDirs {
		if skipped == ".git" {
			continue
		}
		if skipped == name {
			return !scoped
		}
	}
	return false
}

// clipSearchLine 把一行裁到展示上限，返回值表示是否被裁。
func clipSearchLine(text string) (string, bool) {
	runes := []rune(text)
	if len(runes) <= hashline.MaxLineChars {
		return text, false
	}
	return string(runes[:hashline.MaxLineChars]), true
}

// lineScanner 逐行读取文本，并把超出上限的行裁短而不是报错。
//
// 不能用 bufio.Scanner：它遇到超长行直接返回错误并停止，于是「压缩过的
// bundle 里有命中」会表现为整个文件被静默跳过。这里只保留行首的
// maxChars 个字符，其余部分读掉丢弃。
type lineScanner struct {
	reader   *bufio.Reader
	maxChars int
}

// newLineScanner 构造逐行读取器。
func newLineScanner(reader *bufio.Reader) *lineScanner {
	return &lineScanner{reader: reader, maxChars: hashline.MaxLineChars}
}

// next 返回下一行；ok 为 false 表示输入读完。
func (s *lineScanner) next() (text string, clipped bool, ok bool, err error) {
	// 按 UTF-8 最宽编码留足字节，这样裁字符时不会切断多字节序列。
	maxBytes := s.maxChars * 4
	var buf []byte
	sawInput := false
	for {
		chunk, readErr := s.reader.ReadSlice('\n')
		newline := readErr == nil && len(chunk) > 0 && chunk[len(chunk)-1] == '\n'
		body := chunk
		if newline {
			body = chunk[:len(chunk)-1]
		}
		if len(body) > 0 {
			sawInput = true
			room := maxBytes - len(buf)
			switch {
			case room <= 0:
				clipped = true
			case len(body) > room:
				buf = append(buf, body[:room]...)
				clipped = true
			default:
				buf = append(buf, body...)
			}
		}
		switch {
		case newline:
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		case errors.Is(readErr, io.EOF):
			if !sawInput {
				return "", false, false, nil
			}
		case readErr != nil:
			return "", false, false, readErr
		}
		break
	}

	line := strings.TrimSuffix(string(buf), "\r")
	if runes := []rune(line); len(runes) > s.maxChars {
		line = string(runes[:s.maxChars])
		clipped = true
	}
	return line, clipped, true, nil
}

// searchFileReader 打开一个待搜索的文件，并报告它是不是二进制。
func searchFileReader(path string) (*bufio.Reader, bool, *os.File, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false, nil, err
	}
	reader := bufio.NewReaderSize(file, 64*1024)
	head, peekErr := reader.Peek(4096)
	if peekErr != nil && !errors.Is(peekErr, io.EOF) && !errors.Is(peekErr, bufio.ErrBufferFull) {
		_ = file.Close()
		return nil, false, nil, peekErr
	}
	// UTF-16 的零字节是正常编码产物，必须先整体解码再判二进制，
	// 否则 PowerShell 日志这类文件会被误杀成二进制内容。
	if decoded, ok := decodeUTF16SearchFile(head, path); ok {
		_ = file.Close()
		return bufio.NewReaderSize(strings.NewReader(decoded), 64*1024), false, nil, nil
	}
	if hashline.LooksBinary(head) {
		_ = file.Close()
		return nil, true, nil, nil
	}
	return reader, false, file, nil
}

// decodeUTF16SearchFile 在检测到 UTF-16 BOM 时整体解码文件。
//
// 返回 ok 为 false 表示不是 UTF-16，调用方继续走流式读取。
func decodeUTF16SearchFile(head []byte, path string) (string, bool) {
	if len(head) < 2 {
		return "", false
	}
	little := head[0] == 0xFF && head[1] == 0xFE
	big := head[0] == 0xFE && head[1] == 0xFF
	if !little && !big {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxDecodedSearchFile {
		return "", false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return hashline.NormalizeFile(raw).Text, true
}

// marshalSearchOutput 把结构化结果序列化成回给模型的 JSON。
//
// find / grep 的输出是结构化 JSON 而不是文本行：目的是把「一共几条、
// 有没有被截断、为什么截断、每个文件的 tag」放进同一份契约里，
// 模型不用再从文本尾巴里猜。
func marshalSearchOutput(payload map[string]any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("序列化搜索结果失败：%w", err)
	}
	return string(raw), nil
}

// searchNotice 把多条提示拼成一句 notice。
func searchNotice(notes []string) string {
	kept := make([]string, 0, len(notes))
	for _, note := range notes {
		if note != "" {
			kept = append(kept, note)
		}
	}
	return strings.Join(kept, "；")
}
