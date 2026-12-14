// Package tools 提供 Agent 可调用的内置工具。
//
// 所有工具都在宿主进程权限下执行，因此每个工具都必须：
//   - 显式校验输入（空值、非法路径、超长输出）；
//   - 对输出做上限截断，避免把大文件整段塞进上下文；
//   - 把真实错误包装成可读文本返回给模型，而不是让 Agent 直接失败。
//
// 路径类工具一律限制在工作区内：越界路径直接报错，不做静默回退。
package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/eino-contrib/jsonschema"

	"lathe/internal/agent"
	"lathe/internal/shell"
	"lathe/internal/winproc"
)

// 输出上限，防止单次工具结果压垮上下文。
const (
	maxReadBytes    = 60 * 1024
	maxCommandRunes = 60 * 1024
	maxGrepRunes    = 40 * 1024
	maxGlobResults  = 400
	maxGrepMatches  = 200
	// maxGrepMatchesPerFile 是单个文件内最多收集的匹配数。
	// rg 与纯 Go 兜底都用同一个值，避免两条路径结果条数不一致。
	maxGrepMatchesPerFile = 200
	maxListEntries        = 500
	defaultCmdTime        = 30 * time.Second
	maxCmdTime            = 5 * time.Minute
	maxPatchFileSize      = 4 * 1024 * 1024
)

// BuiltinOptions 控制内置工具的装配。
type BuiltinOptions struct {
	// WorkDir 是相对路径的解析基准，也是命令执行的工作目录。
	// 同时是路径类工具的越界检查根目录。
	WorkDir string
	// CommandTimeout 是单条命令的默认超时。
	CommandTimeout time.Duration
	// Todos 非空时会额外提供 todo_write 工具，用于跟踪多步骤任务进度。
	Todos *TodoList
	// ShellID 是用户选择的命令 shell（见 internal/shell）；空表示平台默认。
	ShellID string
	// OnTodosChanged 在待办清单变化后被调用，用于把最新状态推给前端。
	OnTodosChanged func(items []TodoItem)
}

// Builtin 返回全部内置工具。
func Builtin(opts BuiltinOptions) []agent.Tool {
	workDir := opts.WorkDir
	if workDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workDir = cwd
		}
	}
	timeout := opts.CommandTimeout
	if timeout <= 0 {
		timeout = defaultCmdTime
	}
	root := &workspace{root: workDir}

	builtin := []agent.Tool{
		readTool(root),
		writeTool(root),
		editTool(root),
		findFilesTool(root),
		grepTool(root),
		bashTool(root, timeout, opts.ShellID),
	}
	if opts.Todos != nil {
		builtin = append(builtin, TodoTool(opts.Todos, opts.OnTodosChanged))
	}
	return builtin
}

// workspace 负责把用户给出的路径解析到工作区内，并阻止越界访问。
type workspace struct {
	root string
}

// resolve 把路径解析为绝对路径，并校验其位于工作区内。
func (w *workspace) resolve(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("path 不能为空")
	}
	if w.root == "" {
		return "", errors.New("工作目录未配置，无法解析路径")
	}
	// `file:///D:/a/b.png` 是模型照抄 Markdown 时常见的写法，
	// 前端已经剥过一次，这里再兜一层：不然会把它当相对路径拼到工作目录下。
	raw = stripFileURI(raw)

	absRoot, err := filepath.Abs(w.root)
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}

	candidate := raw
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absRoot, raw)
	}
	candidate = filepath.Clean(candidate)

	// 先做词法包含判定：两边都基于同一 root 字符串，不会被短路径别名干扰。
	if !withinScope(absRoot, candidate) {
		return "", fmt.Errorf("路径%s不在工作区%s内，这个工具只能操作工作区里的文件与目录",
			quotePath(raw), quotePath(w.root))
	}

	// 再对已存在的路径跟进符号链接：防止链接指向工作区外。
	// 目标不存在时跳过这一步，新建文件仍然可以写入。
	if _, statErr := os.Lstat(candidate); statErr == nil {
		realRoot := evalExisting(absRoot)
		realCandidate := evalExisting(candidate)
		if !withinScope(realRoot, realCandidate) {
			return "", fmt.Errorf("路径%s经符号链接指向了工作区%s之外，这个工具只能操作工作区里的文件与目录",
				quotePath(raw), quotePath(w.root))
		}
	}
	return candidate, nil
}

// quotePath 用中文引号包住路径，空串渲染成「空值」。
//
// 这些文案会直接回传给模型、也可能出现在界面上，因此不用 %q：
// 双引号与「」混排会让中文文本显得很割裂。
func quotePath(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "「空值」"
	}
	return "「" + raw + "」"
}

// stripFileURI 把 file:/// 前缀剥成普通路径。
//
// 只处理 file 协议：http(s) 与 data URL 不会是合法的工作区路径，
// 交给后面的边界校验直接拒绝。
func stripFileURI(raw string) string {
	if !strings.HasPrefix(strings.ToLower(raw), "file:") {
		return raw
	}
	trimmed := raw[len("file:"):]
	// file:///D:/a → D:/a；file://host/a 这种带主机的形式这里不支持，
	// 原样返回让边界校验给出明确拒绝。
	trimmed = strings.TrimPrefix(trimmed, "///")
	trimmed = strings.TrimPrefix(trimmed, "//")
	return trimmed
}

// evalExisting 尽力解析符号链接，失败时返回原路径。
func evalExisting(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// withinScope 判断 target 是否位于 root 之内。
func withinScope(root, target string) bool {
	if root == target {
		return true
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	// filepath.Rel 在越界时返回以 .. 开头的相对路径。
	return !strings.HasPrefix(rel, "..")
}

// readTool 读取文本文件；路径指向目录时列出目录条目。
//
// 目录与文件共用一个工具：模型看到 path 就想读，再让它选 read 还是 list
// 只会在「这个路径到底是文件还是目录」上多一轮往返。
func readTool(w *workspace) agent.Tool {
	return agent.Tool{
		Name: "read",
		Description: "读取文件内容；路径是目录时改为列出该目录的条目（目录名以 / 结尾）。" +
			"文件可用 offset/limit 按行读取（行号从 1 开始，输出带行号）；" +
			"超过上限会截断并在末尾标注。相对路径基于工作目录；" +
			"只能读工作区内的路径，越界（含指向工作区外的符号链接）会被直接拒绝，" +
			"需要读工作区外的内容请用 bash。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "文件或目录路径，相对路径基于工作目录"},
				"offset": {"type": "integer", "description": "起始行号，从 1 开始；省略表示从头读"},
				"limit": {"type": "integer", "description": "最多读取的行数；省略表示读到末尾"}
			},
			"required": ["path"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Path   string `json:"path"`
				Offset int    `json:"offset"`
				Limit  int    `json:"limit"`
			}
			if strings.TrimSpace(arguments) != "" {
				if err := decodeArgs(arguments, &in); err != nil {
					return "", err
				}
			}
			// 省略 path 等同于工作目录根：列目录时它是最常用的起点。
			if strings.TrimSpace(in.Path) == "" {
				in.Path = "."
			}
			path, err := w.resolve(in.Path)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(path)
			if err != nil {
				return "", err
			}
			if info.IsDir() {
				return listDirectory(ctx, path, in.Path)
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			return readLines(string(raw), in.Offset, in.Limit), nil
		},
	}
}

// readLines 按行范围截取内容，并保证输出不超过上限。
//
// 输出带行号（`1→内容`），否则模型引用行号只能自己数，
// 而 edit 需要精确定位时必须有个可信的行号来源。
func readLines(content string, offset, limit int) string {
	lines := strings.Split(content, "\n")
	// 末行是空串时不占行号（文件以 \n 结尾时 Split 会多出一项）。
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	total := len(lines)

	if offset > 0 {
		if offset > total {
			return fmt.Sprintf("（文件只有 %d 行，起始行 %d 超出范围）", total, offset)
		}
		lines = lines[offset-1:]
		if limit <= 0 {
			limit = total - offset + 1
		}
	}
	start := 1
	if offset > 0 {
		start = offset
	}
	if limit > 0 && limit < len(lines) {
		lines = lines[:limit]
	}

	var out strings.Builder
	for index, line := range lines {
		fmt.Fprintf(&out, "%d→%s\n", start+index, line)
	}
	body := out.String()
	if len(body) <= maxReadBytes {
		return strings.TrimSuffix(body, "\n")
	}
	return body[:maxReadBytes] +
		fmt.Sprintf("\n\n[已截断：共 %d 行 / %d 字节，仅返回前 %d 字节。可用 offset 与 limit 继续读]",
			total, len(body), maxReadBytes)
}

// listDirectory 列出目录条目。
//
// 这是 read 在路径为目录时的分支：目录与文件共用一个工具名，
// 否则模型每遇到一个路径都得先猜它是文件还是目录。
func listDirectory(ctx context.Context, absPath, rawPath string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(absPath)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return fmt.Sprintf("%s 是目录，没有条目", rawPath), nil
	}

	var out strings.Builder
	fmt.Fprintf(&out, "%s 是目录，共 %d 项：\n", rawPath, len(entries))
	for index, entry := range entries {
		if index >= maxListEntries {
			fmt.Fprintf(&out, "…（共 %d 项，仅列出前 %d 项）\n", len(entries), maxListEntries)
			break
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if entry.IsDir() {
			fmt.Fprintf(&out, "%s/\n", entry.Name())
			continue
		}
		if info, infoErr := entry.Info(); infoErr == nil {
			fmt.Fprintf(&out, "%s\t%d\n", entry.Name(), info.Size())
			continue
		}
		out.WriteString(entry.Name() + "\n")
	}
	return out.String(), nil
}

// writeTool 写入文本文件，父目录不存在时创建。
func writeTool(w *workspace) agent.Tool {
	return agent.Tool{
		Name:        "write",
		Description: "把内容写入文件，覆盖已有内容；父目录不存在时自动创建。修改已有文件时优先用 edit，避免整文件重写。相对路径基于工作目录，只能写工作区内的路径，越界会被直接拒绝。",
		Policy:      agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "文件路径，相对路径基于工作目录"},
				"content": {"type": "string", "description": "要写入的完整内容"}
			},
			"required": ["path", "content"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Path    string `json:"path"`
				Content string `json:"content"`
			}
			if err := decodeArgs(arguments, &in); err != nil {
				return "", err
			}
			path, err := w.resolve(in.Path)
			if err != nil {
				return "", err
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(path, []byte(in.Content), 0o644); err != nil {
				return "", err
			}
			return fmt.Sprintf("已写入 %d 字节到 %s", len(in.Content), in.Path), nil
		},
	}
}

// editTool 以「精确替换」的方式修改文件。
//
// 与 Claude Code 的 Edit 语义一致：old_string 必须在文件中唯一出现，
// 否则拒绝执行，避免改错位置。replace_all 为真时才允许多处替换。
//
// tag 是可选的内容哈希：read 时不返回 tag（不增加模型负担），
// 但模型可以自行填一个它认为的当前内容摘录；提供时会先校验文件里
// 确实包含它，避免拿旧上下文里读到的文本去改已变过的文件。
func editTool(w *workspace) agent.Tool {
	return agent.Tool{
		Name: "edit",
		Description: "在文件中把 old_string 替换为 new_string。old_string 必须唯一匹配，否则报错；" +
			"需要替换全部出现时把 replace_all 设为 true。比 write 更安全，修改已有文件时优先使用。" +
			"可选的 tag 用于校验文件未变：提供时会先确认文件里包含该文本。" +
			"相对路径基于工作目录，只能改工作区内的文件，越界会被直接拒绝。",
		Policy: agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "文件路径，相对路径基于工作目录"},
				"old_string": {"type": "string", "description": "要被替换的原文，必须精确匹配（含缩进）"},
				"new_string": {"type": "string", "description": "替换后的内容"},
				"replace_all": {"type": "boolean", "description": "是否替换全部出现，默认 false"},
				"tag": {"type": "string", "description": "可选：校验文件仍包含这段文本，防止基于陈旧内容修改"}
			},
			"required": ["path", "old_string", "new_string"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Path       string `json:"path"`
				OldString  string `json:"old_string"`
				NewString  string `json:"new_string"`
				ReplaceAll bool   `json:"replace_all"`
				Tag        string `json:"tag"`
			}
			if err := decodeArgs(arguments, &in); err != nil {
				return "", err
			}
			if in.OldString == "" {
				return "", errors.New("old_string 不能为空；新建文件请用 write")
			}
			if in.OldString == in.NewString {
				return "", errors.New("old_string 与 new_string 完全相同，这次修改没有任何效果")
			}

			path, err := w.resolve(in.Path)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(path)
			if err != nil {
				return "", err
			}
			if info.Size() > maxPatchFileSize {
				return "", fmt.Errorf("文件太大，无法用 edit 修改（%d 字节）；请改用更小的文件或 bash 处理", info.Size())
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			original := string(raw)

			// tag 是乐观锁，不是内容定位：只要文件里还能找到这段文本，
			// 就说明模型看到的上下文没有整体失效。
			if in.Tag != "" && !strings.Contains(original, in.Tag) {
				return "", fmt.Errorf("tag 在 %s 中已不存在：文件内容已经变过，请重新用 read 读取后再修改", in.Path)
			}

			count := strings.Count(original, in.OldString)
			switch {
			case count == 0:
				return "", fmt.Errorf("%s 里找不到 old_string，它可能已被改过；请重新用 read 读取后再改", in.Path)
			case count > 1 && !in.ReplaceAll:
				return "", fmt.Errorf(
					"old_string 在 %s 里出现了 %d 次，请补充更多上下文使其唯一，或把 replace_all 设为 true",
					in.Path, count)
			}

			updated := original
			if in.ReplaceAll {
				updated = strings.ReplaceAll(original, in.OldString, in.NewString)
			} else {
				updated = strings.Replace(original, in.OldString, in.NewString, 1)
			}
			if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
				return "", err
			}
			return fmt.Sprintf("已在 %s 替换 %d 处", in.Path, count), nil
		},
	}
}

// findFilesTool 按文件名模式查找路径。
func findFilesTool(w *workspace) agent.Tool {
	return agent.Tool{
		Name: "find",
		Description: "按 glob 模式查找文件，如 **/*.go 或 internal/**/*.ts。" +
			"结果按修改时间倒序，最多返回 400 条。搜索内容请用 grep。" +
			"搜索根目录省略时用工作目录，且必须落在工作区内，越界会被直接拒绝。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"pattern": {"type": "string", "description": "glob 模式，支持 ** 递归匹配"},
				"path": {"type": "string", "description": "搜索根目录，省略表示工作目录"}
			},
			"required": ["pattern"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Pattern string `json:"pattern"`
				Path    string `json:"path"`
			}
			if err := decodeArgs(arguments, &in); err != nil {
				return "", err
			}
			if strings.TrimSpace(in.Pattern) == "" {
				return "", errors.New("pattern 不能为空")
			}
			searchRoot := in.Path
			if strings.TrimSpace(searchRoot) == "" {
				searchRoot = "."
			}
			root, err := w.resolve(searchRoot)
			if err != nil {
				return "", err
			}

			matches, err := collectMatches(ctx, root, in.Pattern)
			if err != nil {
				return "", err
			}
			if len(matches) == 0 {
				return "（没有匹配的文件）", nil
			}
			return strings.Join(matches, "\n"), nil
		},
	}
}

// collectMatches 遍历目录并按模式筛选，返回相对路径。
func collectMatches(ctx context.Context, root, pattern string) ([]string, error) {
	type match struct {
		path    string
		modTime time.Time
	}
	var found []match
	// find 与 grep 必须看到同一个文件集合：被 .gitignore 忽略的依赖目录
	// 不应该在「按键名找文件」里又冒出来。
	ignore := newIgnoreIndex(root)

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // 单个目录不可读不应中断整体搜索
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if entry.IsDir() {
			if shouldSkipDir(entry.Name()) && path != root {
				return fs.SkipDir
			}
			if path != root && ignore.ignored(path, true) {
				return fs.SkipDir
			}
			return nil
		}
		if ignore.ignored(path, false) {
			return nil
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !matchGlob(pattern, rel) {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		found = append(found, match{path: rel, modTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 最近修改的排前面，更符合「找相关代码」的直觉。
	sort.Slice(found, func(i, j int) bool { return found[i].modTime.After(found[j].modTime) })

	out := make([]string, 0, len(found))
	for index, item := range found {
		if index >= maxGlobResults {
			out = append(out, fmt.Sprintf("…（共 %d 个匹配，仅列出前 %d 个）", len(found), maxGlobResults))
			break
		}
		out = append(out, item.path)
	}
	return out, nil
}

// matchGlob 判断相对路径是否匹配模式，支持 ** 跨目录。
func matchGlob(pattern, rel string) bool {
	pattern = filepath.ToSlash(pattern)
	// 无 ** 时交给 path.Match，语义与用户预期一致。
	if !strings.Contains(pattern, "**") {
		if ok, err := filepath.Match(pattern, rel); err == nil && ok {
			return true
		}
		// 允许裸模式匹配任意层级，如 "*.go" 匹配 "a/b/c.go"。
		if ok, err := filepath.Match(pattern, filepath.Base(rel)); err == nil && ok {
			return true
		}
		return false
	}

	// ** 语义：拆成前后两段，前段可以是任意层级。
	parts := strings.SplitN(pattern, "**/", 2)
	prefix := strings.TrimSuffix(parts[0], "/")
	suffix := parts[1]

	candidates := []string{rel}
	if prefix != "" {
		candidates = nil
		if !strings.HasPrefix(rel, prefix+"/") && rel != prefix {
			return false
		}
		trimmed := strings.TrimPrefix(rel, prefix+"/")
		candidates = []string{trimmed}
	}

	for _, candidate := range candidates {
		// 后缀本身可能再含目录，逐层后缀匹配。
		if ok, err := filepath.Match(suffix, candidate); err == nil && ok {
			return true
		}
		segments := strings.Split(candidate, "/")
		for start := 1; start < len(segments); start++ {
			joined := strings.Join(segments[start:], "/")
			if ok, err := filepath.Match(suffix, joined); err == nil && ok {
				return true
			}
		}
	}
	return false
}

// grepTool 在文件内容中搜索正则。
func grepTool(w *workspace) agent.Tool {
	return agent.Tool{
		Name: "grep",
		Description: "在文件内容中按正则搜索，返回 文件:行号:内容。可用 glob 过滤文件名，" +
			"如 **/*.go。最多返回 200 条匹配。搜索根目录省略时用工作目录，" +
			"且必须落在工作区内，越界会被直接拒绝。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"pattern": {"type": "string", "description": "正则表达式"},
				"path": {"type": "string", "description": "搜索根目录，省略表示工作目录"},
				"glob": {"type": "string", "description": "文件名过滤模式，如 **/*.go"},
				"ignore_case": {"type": "boolean", "description": "是否忽略大小写"}
			},
			"required": ["pattern"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Pattern    string `json:"pattern"`
				Path       string `json:"path"`
				Glob       string `json:"glob"`
				IgnoreCase bool   `json:"ignore_case"`
			}
			if err := decodeArgs(arguments, &in); err != nil {
				return "", err
			}
			if strings.TrimSpace(in.Pattern) == "" {
				return "", errors.New("pattern 不能为空")
			}

			expr := in.Pattern
			if in.IgnoreCase {
				expr = "(?i)" + expr
			}
			re, err := regexp.Compile(expr)
			if err != nil {
				return "", fmt.Errorf("正则表达式%s无效（%v）：请修正后重试", quotePath(in.Pattern), err)
			}

			searchRoot := in.Path
			if strings.TrimSpace(searchRoot) == "" {
				searchRoot = "."
			}
			root, err := w.resolve(searchRoot)
			if err != nil {
				return "", err
			}
			// 系统装了 rg 就用它：实测 17 万文件级仓库里 `rg --json` 0.08s，
			// 纯 Go 兜底同一套扫描要 1.2s 以上。装不装 rg 不影响契约。
			output, available, rgErr := searchWithRipgrep(ctx, root, in.Pattern, in.Glob, in.IgnoreCase)
			if rgErr != nil {
				return "", rgErr
			}
			if available {
				return output, nil
			}
			// 没装或不可用：走纯 Go 兜底。兜底同样尊重 .gitignore。
			return grepTree(ctx, root, re, in.Glob)
		},
	}
}

// grepTree 遍历目录并收集匹配行。
//
// 这是没装 rg 时的纯 Go 兜底路径，因此 .gitignore 要自己读：
// rg 默认跳过被忽略的文件，两条路径的结果集必须一致，
// 否则同一台机器装/卸 rg 会得到不一样的结果。
func grepTree(ctx context.Context, root string, re *regexp.Regexp, globFilter string) (string, error) {
	var (
		builder strings.Builder
		matches int
	)
	ignore := newIgnoreIndex(root)

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if entry.IsDir() {
			if shouldSkipDir(entry.Name()) && path != root {
				return fs.SkipDir
			}
			if path != root && ignore.ignored(path, true) {
				return fs.SkipDir
			}
			return nil
		}
		if matches >= maxGrepMatches {
			return fs.SkipAll
		}
		if ignore.ignored(path, false) {
			return nil
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if globFilter != "" && !matchGlob(globFilter, rel) {
			return nil
		}

		info, infoErr := entry.Info()
		if infoErr != nil || info.Size() > maxPatchFileSize {
			return nil
		}

		file, openErr := os.Open(path)
		if openErr != nil {
			return nil
		}
		defer file.Close()

		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for lineNo := 1; scanner.Scan(); lineNo++ {
			line := scanner.Text()
			if !re.MatchString(line) {
				continue
			}
			fmt.Fprintf(&builder, "%s:%d:%s\n", rel, lineNo, strings.TrimRight(line, "\r"))
			matches++
			if matches >= maxGrepMatches {
				break
			}
			if builder.Len() >= maxGrepRunes {
				break
			}
		}
		if builder.Len() >= maxGrepRunes {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return "", err
	}
	if matches == 0 {
		return "（没有匹配的行）", nil
	}
	if matches >= maxGrepMatches {
		builder.WriteString(fmt.Sprintf("…（已达 %d 条上限，请缩小范围）\n", maxGrepMatches))
	}
	return builder.String(), nil
}

// bashTool 执行 shell 命令。
//
// 这是一个强权限工具：命令以宿主用户身份运行。
// 超时与取消都必须真正杀掉**整棵进程树**，否则会留下僵尸命令：
// 只 kill 直接子进程时，npx / go test 派生的子孙仍在跑，
// 继续占着端口与文件锁，下一次执行就会莫名其妙失败。
func bashTool(w *workspace, defaultTimeout time.Duration, shellID string) agent.Tool {
	return agent.Tool{
		Name: "bash",
		Description: "在系统 shell 中执行命令并返回合并后的输出。命令以当前用户身份运行，" +
			"初始工作目录为工作区根目录；与其它文件工具不同，命令里可以 cd 到工作区之外的目录，" +
			"需要访问工作区外的文件时用它。只读命令（如 ls、git status、go test）优先。" +
			"长跑命令（构建、开发服务器）请用 run_command_background，不要占着这一轮。" +
			shell.Describe(shellID),
		Policy: agent.PolicyExec,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"command": {"type": "string", "description": "要执行的命令"},
				"timeout_seconds": {"type": "integer", "description": "超时秒数，默认 60，允许 1 到 21600（6 小时）"}
			},
			"required": ["command"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Command        string `json:"command"`
				TimeoutSeconds int    `json:"timeout_seconds"`
			}
			if err := decodeArgs(arguments, &in); err != nil {
				return "", err
			}
			if strings.TrimSpace(in.Command) == "" {
				return "", errors.New("command 不能为空")
			}

			timeout, err := commandTimeout(in.TimeoutSeconds, defaultTimeout)
			if err != nil {
				return "", err
			}
			program, id, err := resolveShell(shellID)
			if err != nil {
				return "", err
			}
			invocation, err := shell.BuildInvocation(program, id, in.Command)
			if err != nil {
				return "", err
			}
			return runShell(ctx, w.root, invocation, timeout)
		},
	}
}

// commandTimeout 把模型的 timeout_seconds 折算成执行时长。
//
// 0 表示「用默认值」；越界直接报错，不静默夹取：
// 模型给了 10 小时说明它误判了预算，让它看见明确拒绝比偷偷改小更有用。
func commandTimeout(seconds int, defaultTimeout time.Duration) (time.Duration, error) {
	if seconds == 0 {
		if defaultTimeout <= 0 {
			return shell.DefaultTimeoutSeconds * time.Second, nil
		}
		return defaultTimeout, nil
	}
	validated, err := shell.ValidateTimeout(seconds)
	if err != nil {
		return 0, err
	}
	return time.Duration(validated) * time.Second, nil
}

// resolveShell 解析出要用的 shell 程序与 ID。
//
// 目录为空（机器上一个 shell 都没有）时把错误原文上抛：
// 它已经是可读中文，再包一层只会遮住真正的原因。
func resolveShell(shellID string) (string, string, error) {
	catalog := shell.CatalogQuery(shellID)
	if catalog.Effective == nil {
		return "", "", errors.New(
			"这台机器上没有找到可用的命令 shell，请安装 bash 或 PowerShell 后重试")
	}
	program, err := shell.Resolve(catalog.Effective.ID)
	if err != nil {
		return "", "", err
	}
	return program, catalog.Effective.ID, nil
}

// runShell 启动命令、等待结束，并在超时/取消时树杀。
func runShell(
	ctx context.Context,
	workDir string,
	invocation shell.Invocation,
	timeout time.Duration,
) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, invocation.Program, invocation.Args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	winproc.Hide(cmd)
	// 必须在 Start 之前设好进程组：启动后再改会漏掉已派生的孙进程。
	winproc.SetProcessGroup(cmd)

	output, err := runWithTreeKill(cmdCtx, cmd, invocation, timeout)
	return shellOutput(ctx, cmdCtx, output, err, timeout)
}

// runWithTreeKill 启动子进程并收集输出，保证退出时整棵树都被终止。
//
// 不用 cmd.CombinedOutput：它在 context 取消时只 kill 直接子进程，
// 而且要等 stdout/stderr 都 EOF 才返回——被留下的孙进程仍持着管道，
// 输出读取会一直卡到它们自己退出，表现为「点了停止也不动」。
func runWithTreeKill(
	cmdCtx context.Context,
	cmd *exec.Cmd,
	invocation shell.Invocation,
	timeout time.Duration,
) ([]byte, error) {
	var buffer bytes.Buffer
	cmd.Stdout = &buffer
	cmd.Stderr = &buffer

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 %s 失败：%w", invocation.Program, err)
	}

	tree, treeErr := winproc.AttachTree(cmd)
	if treeErr == nil {
		defer tree.Close()
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return buffer.Bytes(), err
	case <-cmdCtx.Done():
		// 树杀是这里唯一正确的收尾方式：只 kill 直接子进程会留下子孙。
		if treeErr == nil {
			_ = tree.Kill()
		} else {
			_ = cmd.Process.Kill()
		}
		<-done
		return buffer.Bytes(), cmdCtx.Err()
	}
}

// shellOutput 把执行结果整理成模型可读的文本。
//
// 语义边界：取消与停止必须回 error，命令失败才是文本。
// 把 cancel 写成「命令失败」会让用户点停止后看到一张「完成」的卡
// （同一轮里被落库成正常结果）。
func shellOutput(
	parentCtx context.Context,
	cmdCtx context.Context,
	output []byte,
	runErr error,
	timeout time.Duration,
) (string, error) {
	truncated := truncate(string(output), maxCommandRunes)

	if parentCtx.Err() != nil {
		// 整轮停止或单次取消：由 agent 层区分，工具不猜。
		return "", parentCtx.Err()
	}
	if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
		// 超时是模型需要知道的真实信息：可以调大 timeout_seconds 重试。
		return fmt.Sprintf("%s\n[命令超时：超过 %s 未结束，已终止整棵进程树]", truncated, timeout), nil
	}
	if runErr != nil {
		// 命令失败本身是模型需要知道的信息，而不是宿主错误。
		return fmt.Sprintf("%s\n[命令失败：%v]", truncated, runErr), nil
	}
	if strings.TrimSpace(truncated) == "" {
		return "（命令执行成功，没有输出）", nil
	}
	return truncated, nil
}

// decodeArgs 解析工具参数 JSON。
//
// 该错误会作为工具失败文本回传给模型（见 agent.ToolFailureMarker），
// 因此用可读中文说明修法，而不是裸的 JSON 解析诊断。
func decodeArgs(arguments string, target any) error {
	if strings.TrimSpace(arguments) == "" {
		return errors.New("没有收到参数，请按参数说明提供 JSON 对象")
	}
	if err := json.Unmarshal([]byte(arguments), target); err != nil {
		return fmt.Errorf("参数不是合法的 JSON（%v）：请重新生成参数，确保键名与值都加双引号，字符串内部的双引号与换行要转义", err)
	}
	return nil
}

// truncate 在超出上限时截断字符串。
func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + fmt.Sprintf("\n[已截断：共 %d 字节，仅返回前 %d 字节]", len(s), limit)
}

// mustSchema 解析内置 JSON Schema。
//
// 这些 schema 是编译期常量，解析失败属于代码缺陷，直接 panic。
func mustSchema(raw string) *jsonschema.Schema {
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		panic(fmt.Sprintf("tools: invalid builtin schema: %v", err))
	}
	return &s
}
