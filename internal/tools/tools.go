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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/compose"
	"github.com/eino-contrib/jsonschema"
	"github.com/google/uuid"

	"lathe/internal/agent"
	"lathe/internal/fileops"
	"lathe/internal/shell"
	"lathe/internal/tools/hashline"
	"lathe/internal/winproc"
)

// 输出上限，防止单次工具结果压垮上下文。
const (
	maxReadBytes     = 60 * 1024
	maxCommandBytes  = 60 * 1024
	maxListEntries   = 500
	defaultCmdTime   = shell.DefaultTimeoutSeconds * time.Second
	maxPatchFileSize = 4 * 1024 * 1024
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
	// Snapshots 是会话级文件快照存储，read/write/edit 靠它发 tag 并校出处。
	//
	// nil 时只做版本校验、跳过出处校验（没有会话上下文就无法回答
	// 「这行展示给谁看过」）；会话语境下必须传真实实例。
	Snapshots *hashline.Store
	// SessionID 是快照的作用域键：tag 与已见行按会话隔离。
	SessionID string
	// OnTodosChanged 在待办清单变化后被调用，用于把最新状态推给前端。
	OnTodosChanged func(items []TodoItem)
	// TurnSeq 是发起本轮的用户消息序号，用于诊断关联。
	TurnSeq int64
	// OnCommandDiagnostic 接收不含命令正文和输出的执行阶段记录。
	OnCommandDiagnostic func(context.Context, CommandDiagnostic)
}

// CommandDiagnostic 是 bash 执行阶段的安全诊断快照。
//
// ErrorCode 只允许短的内部分类；不要在这里放命令、输出、参数或附件。
type CommandDiagnostic struct {
	RequestID    string
	SessionID    string
	TurnSeq      int64
	ToolCallID   string
	Phase        string
	Outcome      string
	Duration     time.Duration
	ExitCode     int
	Timeout      time.Duration
	TreeAttached bool
	ErrorCode    string
	Background   bool
}

func Builtin(opts BuiltinOptions) []agent.Tool {
	workDir := opts.WorkDir
	if workDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workDir = cwd
		}
	}
	opts.WorkDir = workDir
	root := &workspace{root: workDir}

	builtin := []agent.Tool{
		readTool(root, opts.Snapshots, opts.SessionID),
		writeTool(root, opts.Snapshots, opts.SessionID),
		editTool(root, opts.Snapshots, opts.SessionID),
		globTool(root),
		grepTool(root, opts.Snapshots, opts.SessionID),
		Bash(opts),
	}
	if opts.Todos != nil {
		builtin = append(builtin, TodoTool(opts.Todos, opts.OnTodosChanged))
	}
	return builtin
}

// Bash 单独装配前台命令工具，不授予调用方其他工作区工具。
func Bash(opts BuiltinOptions) agent.Tool {
	timeout := opts.CommandTimeout
	if timeout <= 0 {
		timeout = defaultCmdTime
	}
	return bashToolWithDiagnostics(&workspace{root: opts.WorkDir}, timeout, opts.ShellID, opts.SessionID, opts.TurnSeq, opts.OnCommandDiagnostic)
}

// workspace 负责把用户给出的路径解析到工作区内，并阻止越界访问。
type workspace struct {
	root string
}

// resolve 把路径解析为绝对路径，并校验其位于工作区内。
func (w *workspace) resolve(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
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
//
// 输出是 `[path#TAG]` 头 + `N:内容` 行，tag 是整文件指纹。
// 没有它，edit 就只能让模型复述原文（old_string），而一次缩进偏差
// 就会让整次调用报废。
func readTool(w *workspace, snapshots *hashline.Store, sessionID string) agent.Tool {
	description := "读取文件内容；路径是目录时改为列出该目录的条目（目录名以 / 结尾）。" +
		"文件输出是 `[path#TAG]` 头加逐行 `N:内容`，TAG 是整文件指纹，改文件时必须用它。" +
		"可用 offset/limit 按行读取（行号从 1 开始，是文件里的绝对行号，offset 不会让行号重新编号）；" +
		"超过上限会截断并在末尾标注。相对路径基于工作目录；" +
		"只能读工作区内的路径，越界（含指向工作区外的符号链接）会被直接拒绝，" +
		"需要读工作区外的内容请用 bash。"
	return newReadTool(description, "文件或目录路径，相对路径基于工作目录", func(ctx context.Context, in readArgs) (string, error) {
		// 省略 path 等同于工作目录根。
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
		if hashline.LooksBinary(raw) {
			return "", fmt.Errorf("%s看起来是二进制内容，没有可读的文本", quotePath(in.Path))
		}
		return readWindow(in.Path, path, hashline.NormalizeFile(raw), in.Offset, in.Limit, snapshots, sessionID), nil
	})
}

// ReadFiles 是只读文件集上的 read，不解析宿主路径，也不登记可编辑快照。
func ReadFiles(files map[string][]byte) agent.Tool {
	return newReadTool("按清单中的 path 读取本轮文本文件，返回 [path#TAG] 和带绝对行号的内容。可用 offset、limit 分页。", "清单中的文本文件路径", func(ctx context.Context, in readArgs) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		raw, ok := files[in.Path]
		if !ok {
			return "", errors.New("只能读取本轮清单中的文本文件，请核对 path")
		}
		return readWindow(in.Path, in.Path, hashline.NormalizeFile(raw), in.Offset, in.Limit, nil, ""), nil
	})
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func newReadTool(description, pathDesc string, read func(context.Context, readArgs) (string, error)) agent.Tool {
	return agent.Tool{
		Name:        "read",
		Description: description,
		Policy:      agent.PolicyRead,
		Params: mustSchema(fmt.Sprintf(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": %q},
				"offset": {"type": "integer", "description": "起始行号，从 1 开始；省略表示从头读"},
				"limit": {"type": "integer", "description": "最多读取的行数；省略表示读到上限"}
			},
			"required": ["path"]
		}`, pathDesc)),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in readArgs
			if strings.TrimSpace(arguments) != "" {
				if err := decodeArgs(arguments, &in); err != nil {
					return "", err
				}
			}
			return read(ctx, in)
		},
	}
}

// readWindow 按行范围渲染读取窗口，并把「完整展示过的行」登记到快照。
//
// 被裁到 MaxLineChars 上限的行不算展示过：它的尾巴正是盲目修改会
// 伤到的地方。这也是 seen_lines 存在的意义——出处校验靠它兜住
// 「模型在没看全的行上动手」。
func readWindow(
	displayPath, resolvedPath string,
	file hashline.NormalizedFile,
	offset, limit int,
	snapshots *hashline.Store,
	sessionID string,
) string {
	lines := hashline.SplitLines(file.Text)
	total := len(lines)
	tag := hashline.TagOfText(file.Text)
	header := hashline.SectionHeader(displayPath, tag)

	start := 0
	if offset > 0 {
		if offset > total {
			// 越界也要登记快照：模型虽然没看到内容，但 tag 仍需要用 token，
			// 否则它会落在「有 tag 才能改」与「越界读不给 tag」的死结里。
			snapshots.Record(sessionID, hashline.CanonicalKey(resolvedPath), file, tag, map[int]bool{})
			return fmt.Sprintf("%s\n\n[文件只有 %d 行，起始行 %d 超出范围]", header, total, offset)
		}
		start = offset - 1
	}
	if limit <= 0 {
		limit = total - start
	}

	var (
		builder  strings.Builder
		seen     = make(map[int]bool, min(limit, total-start, maxReadBytes))
		clipped  int
		usedBody int
		stopped  bool
	)
	builder.WriteString(header)
	builder.WriteByte('\n')

	count := 0
	for index := start; index < total && count < limit; index++ {
		lineNo := index + 1
		text := clipLine(lines[index])
		if text != lines[index] {
			clipped++
		} else {
			seen[lineNo] = true
		}
		rendered := fmt.Sprintf("%d:%s", lineNo, text)
		if usedBody+len(rendered)+1 > maxReadBytes {
			stopped = true
			break
		}
		usedBody += len(rendered) + 1
		builder.WriteString(rendered)
		builder.WriteByte('\n')
		count++
	}

	// 快照的键必须是解析后的绝对路径：read 用相对路径、edit 用解析结果，
	// 两边键不一致就查不到同一份快照，tag 会变成永远对不上。
	snapshots.Record(sessionID, hashline.CanonicalKey(resolvedPath), file, tag, seen)

	read := start + count
	notes := make([]string, 0, 3)
	if stopped {
		notes = append(notes, fmt.Sprintf("已按 %d 字节上限停止", maxReadBytes))
	}
	if read < total {
		notes = append(notes, fmt.Sprintf("共 %d 行，下一个 offset 是 %d", total, read+1))
	} else {
		notes = append(notes, fmt.Sprintf("已到文件末尾（共 %d 行）", total))
	}
	if clipped > 0 {
		notes = append(notes, fmt.Sprintf("%d 行超过 %d 字符被裁掉，这些行未计入已读", clipped, hashline.MaxLineChars))
	}

	return strings.TrimSuffix(builder.String(), "\n") + "\n\n[" + strings.Join(notes, "；") + "]"
}

// clipLine 把单行裁到展示上限。
func clipLine(text string) string {
	runes := []rune(text)
	if len(runes) <= hashline.MaxLineChars {
		return text
	}
	return string(runes[:hashline.MaxLineChars])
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
//
// 它会到盘上回读写入后的真实字节来算 tag，而不是用「我打算写的内容」：
// 格式化器或写穿透可能在保存时改掉内容，拿意图算 tag 会发布一个
// 根本不存在的版本，下一次 edit 就会对着已经离开的基准解析。
// 同时它会剥掉粘贴进来的 read 窗口标记（`[path#TAG]` 头与 `N:` 行号）。
func writeTool(w *workspace, snapshots *hashline.Store, sessionID string) agent.Tool {
	return agent.Tool{
		Name: "write",
		Description: "把内容写入文件，覆盖已有内容；父目录不存在时自动创建。写入后会返回新文件的 `tag`，" +
			"紧接着用 edit 改它就不需要再 read。会剥离粘贴进来的 `[path#TAG]` 头与 `N:` 行号。" +
			"修改已有文件优先用 edit，避免整文件重写。相对路径基于工作目录，只能写工作区内的路径，越界会被直接拒绝。",
		Policy: agent.PolicyWrite,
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
			content := hashline.StripWriteMarkup(in.Content)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				return "", err
			}

			landed, err := os.ReadFile(path)
			if err != nil {
				return "", fmt.Errorf("写入后回读%s失败：%w", quotePath(in.Path), err)
			}
			file := hashline.NormalizeFile(landed)
			tag := hashline.TagOfText(file.Text)
			hashline.RecordPostWrite(snapshots, sessionID, hashline.CanonicalKey(path), file, tag)

			return fmt.Sprintf("已写入 %d 字节到 %s\n%s",
				len(content), in.Path, hashline.SectionHeader(in.Path, tag)), nil
		},
	}
}

// editTool 按行锚定修改文件（PI 的 ADR 0087 契约）。
//
// 它只命名**位置**并给出新内容，从不要求模型复述已有字节。
// 正确的两件事由宿主证明，而不是由模型的断言：
//
//   - tag 证明改的是刚看过的那一版（不必重现原文就能确认版本）；
//   - seen_lines 证明锚定的行确实展示过（挡住「没看全就动手」）。
//
// 旧契约的 old_string/new_string 在 schema 里已删除，但运行时仍接受并
// 降级成一条行锚定 op（见 hashline.LegacyReplaceOps）：本项目 edit 是
// 唯一写路径，历史会话里的工具调用回放不得失真。
func editTool(w *workspace, snapshots *hashline.Store, sessionID string) agent.Tool {
	return agent.Tool{
		Name: "edit",
		Description: "修改已有文件中的行：只给出位置与新内容，不要复述原文。" +
			"必填参数：path、tag（最近一次 read/grep/write/edit 返回的 4 位十六进制）、ops。" +
			"ops 语法：`PUT N.=M:` 替换第 N–M 行（必须跟 `+内容` 行）；`PUT <N:` 在第 N 行前插入；" +
			"`PUT >N:` 在第 N 行后插入；`PUT >$:` 追加到末尾；`CUT N.=M` 删除；" +
			"`REM` 删除整个文件；`MV 目标路径` 在其它操作后重命名。" +
			"删除用 CUT，不要用空的 PUT。body 行是一个 `+` 加该行的最终内容，单独一个 `+` 是空行；" +
			"带 body 的 PUT 必须带行尾冒号（如 `PUT 48.=48:` 后跟 `+新内容`），不要 `-旧内容` 行、也不要上下文行。" +
			"区间只圈住真正要改的行，纯插入用缺口定位符，不要用放宽的 PUT 重述幸存行。" +
			"所有行号都基于 tag 那一版快照，1 起且不会被同一批里的其它操作撑动。" +
			"相对路径基于工作目录，只能改工作区内的文件，越界会被直接拒绝。",
		Policy: agent.PolicyWrite,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "文件路径，相对路径基于工作目录"},
				"tag": {"type": "string", "description": "最近一次 read/grep/write/edit 为这个路径返回的 4 位十六进制"},
				"ops": {"type": "string", "description": "一条或多条操作表头及其 + 内容行，换行分隔"}
			},
			"required": ["path", "tag", "ops"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			var in struct {
				Path string `json:"path"`
				Tag  string `json:"tag"`
				Ops  string `json:"ops"`
				// 旧契约字段：只为历史回放与旧习惯兼容，不写进 schema。
				OldString  string `json:"old_string"`
				NewString  string `json:"new_string"`
				ReplaceAll bool   `json:"replace_all"`
			}
			if err := decodeArgs(arguments, &in); err != nil {
				return "", err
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
				return "", fmt.Errorf("%s是目录；edit 只能改文件，列目录请用 read", quotePath(in.Path))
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
			tag, ops, err := resolveEditArguments(in.Path, in.Tag, in.Ops, in.OldString, in.NewString, in.ReplaceAll, raw)
			if err != nil {
				return "", err
			}

			canonical := hashline.CanonicalKey(path)
			result, editErr := hashline.ApplyEdit(in.Path, canonical, tag, ops, raw, sessionID, snapshots)
			if editErr != nil {
				return "", formatEditError(editErr)
			}

			if result.DeleteFile {
				if err := os.Remove(path); err != nil {
					return "", fmt.Errorf("删除%s失败：%w", quotePath(in.Path), err)
				}
				snapshots.InvalidatePath(sessionID, canonical)
				return formatEditSuccess(in.Path, result, true), nil
			}

			bytes := hashline.EncodeBytes(result.File)
			if result.MovedTo != "" {
				return moveEditedFile(w, snapshots, sessionID, in.Path, path, canonical, result, bytes)
			}

			if err := os.WriteFile(path, bytes, 0o644); err != nil {
				return "", fmt.Errorf("写入%s失败：%w", quotePath(in.Path), err)
			}
			hashline.RecordPostWrite(snapshots, sessionID, canonical, result.File, result.Tag)
			return formatEditSuccess(in.Path, result, false), nil
		},
	}
}

// moveEditedFile 先写目标再删源，并把目标登记为新版本。
func moveEditedFile(
	w *workspace,
	snapshots *hashline.Store,
	sessionID, displayPath, sourcePath, canonical string,
	result hashline.EditResult,
	content []byte,
) (string, error) {
	destPath, err := w.resolve(result.MovedTo)
	if err != nil {
		return "", err
	}
	// 同一文件可有多个路径（大小写不敏感卷、硬链接等）。不要先覆盖再删除。
	src, err := os.Stat(sourcePath)
	if err != nil {
		return "", err
	}
	if dst, err := os.Stat(destPath); err == nil && os.SameFile(src, dst) {
		return "", fmt.Errorf("MV 的目标%q解析到了源文件本身，请换一个目标路径", result.MovedTo)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return "", err
	}
	if err := fileops.WriteNew(destPath, content, src.Mode().Perm()); err != nil {
		return "", fmt.Errorf("写入目标%q失败：%w", result.MovedTo, err)
	}
	if err := os.Remove(sourcePath); err != nil {
		return "", fmt.Errorf("删除源文件%s失败：%w", quotePath(displayPath), err)
	}
	snapshots.InvalidatePath(sessionID, canonical)

	destFile := hashline.NormalizeFile(content)
	hashline.RecordPostWrite(snapshots, sessionID, hashline.CanonicalKey(destPath), destFile, result.Tag)

	var builder strings.Builder
	fmt.Fprintf(&builder, "已把 %s 改完并移动到 %s\n", displayPath, result.MovedTo)
	builder.WriteString(hashline.SectionHeader(result.MovedTo, result.Tag))
	writeOpsAndWarnings(&builder, result)
	return builder.String(), nil
}

// resolveEditArguments 把新契约与旧字段归一成 tag + ops。
//
// 新契约优先；只有 tag 与 ops 都缺失时才走旧字段，并把它降级成一条
// 行锚定 op。这样两种调用形态共用同一套应用与校验逻辑，不会出现
// 两条写入路径各有各的 bug。
func resolveEditArguments(
	displayPath, tag, ops, oldString, newString string,
	replaceAll bool,
	live []byte,
) (string, string, error) {
	if tag != "" && ops != "" {
		return tag, ops, nil
	}
	if oldString == "" {
		if tag == "" {
			return "", "", errors.New("tag 不能为空；没有 tag 就无法证明改的是刚看到的那一版，请先 read 该文件")
		}
		return "", "", errors.New("ops 不能为空：修改文件至少需要一条 PUT、CUT、REM 或 MV 操作")
	}
	if oldString == newString {
		return "", "", errors.New("old_string 与 new_string 完全相同，这次修改没有任何效果")
	}

	file := hashline.NormalizeFile(live)
	liveTag := hashline.TagOfText(file.Text)
	matches := matchOffsets(file.Text, oldString)
	switch {
	case len(matches) == 0:
		return "", "", fmt.Errorf("%s里找不到 old_string，它可能已被改过；请重新用 read 读取后再改", quotePath(displayPath))
	case len(matches) > 1 && !replaceAll:
		return "", "", fmt.Errorf("old_string 在%s里出现了 %d 次；新契约请改用 tag + 行区间 ops，只锚定要改的那几行",
			quotePath(displayPath), len(matches))
	}

	var builder strings.Builder
	for _, start := range matches {
		op := hashline.LegacyReplaceOps(file.Text, start, oldString, newString)
		if op == "" {
			continue
		}
		builder.WriteString(op)
		if !strings.HasSuffix(op, "\n") {
			builder.WriteString("\n")
		}
	}
	if builder.Len() == 0 {
		return "", "", errors.New("new_string 与 old_string 相同，这次修改没有任何效果")
	}
	// 多处替换生成的区间都基于同一版快照，所以行号不会互相撑动。
	// 唯一的例外是全部命中同一行的场景，那种情况交由 apply 的重叠检查拒绝。
	return liveTag, builder.String(), nil
}

// matchOffsets 找出子串的全部起始字节位置。
func matchOffsets(text, sub string) []int {
	if sub == "" {
		return nil
	}
	var offsets []int
	for index := 0; index+len(sub) <= len(text); {
		found := strings.Index(text[index:], sub)
		if found < 0 {
			break
		}
		abs := index + found
		offsets = append(offsets, abs)
		index = abs + len(sub)
	}
	return offsets
}

// formatEditError 把 hashline 的错误码翻成模型可行动的文案。
//
// 错误码保留在文本里：它是模型学到固定修法的唯一锚点，
// 而哪些错误该重新 read、哪些该直接改语法必须能区分。
func formatEditError(err *hashline.Error) error {
	return fmt.Errorf("%s（%s）", err.Message, err.Code)
}

// formatEditSuccess 渲染编辑成功的结果，附上新文件的 `[path#TAG]` 头。
func formatEditSuccess(displayPath string, result hashline.EditResult, deleted bool) string {
	var builder strings.Builder
	if deleted {
		fmt.Fprintf(&builder, "已删除 %s\n", displayPath)
	} else {
		fmt.Fprintf(&builder, "已修改 %s\n", displayPath)
		builder.WriteString(hashline.SectionHeader(displayPath, result.Tag))
		builder.WriteByte('\n')
	}
	writeOpsAndWarnings(&builder, result)
	return builder.String()
}

// writeOpsAndWarnings 输出生效的 op 回显与非致命警告。
func writeOpsAndWarnings(builder *strings.Builder, result hashline.EditResult) {
	if len(result.OpsEcho) > 0 {
		builder.WriteString("生效的操作：" + strings.Join(result.OpsEcho, " / ") + "\n")
	}
	for _, warning := range result.Warnings {
		builder.WriteString("[警告] " + warning + "\n")
	}
}

// bashTool 执行 shell 命令。
//
// 这是一个强权限工具：命令以宿主用户身份运行。
// 超时与取消都必须真正杀掉**整棵进程树**，否则会留下僵尸命令：
// 只 kill 直接子进程时，npx / go test 派生的子孙仍在跑，
// 继续占着端口与文件锁，下一次执行就会莫名其妙失败。
func bashTool(w *workspace, defaultTimeout time.Duration, shellID string) agent.Tool {
	return bashToolWithDiagnostics(w, defaultTimeout, shellID, "", 0, nil)
}

func bashToolWithDiagnostics(w *workspace, defaultTimeout time.Duration, shellID, sessionID string, turnSeq int64, onDiagnostic func(context.Context, CommandDiagnostic)) agent.Tool {
	return agent.Tool{
		Name: "bash",
		Description: "在系统 shell 中执行命令并返回合并后的输出。命令以当前用户身份运行，" +
			"初始工作目录为工作区根目录；与其它文件工具不同，命令里可以 cd 到工作区之外的目录，" +
			"需要访问工作区外的文件时用它。只读命令（如 ls、git status、go test）优先。" +
			"长跑命令（构建、开发服务器）请用 run_command_background，不要占着这一轮。" +
			shell.Describe(shellID),
		Policy: agent.PolicyExec,
		Params: mustSchema(fmt.Sprintf(`{
			"type": "object",
			"properties": {
				"command": {"type": "string", "description": "要执行的命令"},
				"timeout_seconds": {"type": "integer", "description": "超时秒数，默认 %g，允许 %d 到 %d（6 小时）"}
			},
			"required": ["command"]
		}`, defaultTimeout.Seconds(), shell.MinTimeoutSeconds, shell.MaxTimeoutSeconds)),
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
			return runShell(ctx, w.root, invocation, timeout, sessionID, turnSeq, onDiagnostic)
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
	sessionID string,
	turnSeq int64,
	onDiagnostic func(context.Context, CommandDiagnostic),
) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command(invocation.Program, invocation.Args...)
	if workDir != "" {
		cmd.Dir = workDir
	}

	base := CommandDiagnostic{
		RequestID:  uuid.NewString(),
		SessionID:  sessionID,
		TurnSeq:    turnSeq,
		ToolCallID: compose.GetToolCallID(ctx),
		Timeout:    timeout,
	}
	notify := func(event CommandDiagnostic) {
		if onDiagnostic != nil {
			onDiagnostic(ctx, event)
		}
	}
	output, truncated, err := runWithTreeKill(cmdCtx, cmd, base, notify)
	return shellOutput(ctx, output, truncated, err, timeout)
}

// runWithTreeKill 启动子进程并收集输出，保证退出时整棵树都被终止。
//
// stdout/stderr 使用显式管道而不是让 os/exec 管理复制协程：Wait 只等待
// 进程本身，取消时可以先树杀，再对继承管道的孙进程进行有限排空，避免
// PowerShell、Gradle 等子进程持有写端导致前台工具无限卡在 Wait。
func runWithTreeKill(
	cmdCtx context.Context,
	cmd *exec.Cmd,
	base CommandDiagnostic,
	notify func(CommandDiagnostic),
) ([]byte, bool, error) {
	started := time.Now()
	emit := func(phase, outcome, code string, exit int, attached bool) {
		event := base
		event.Phase, event.Outcome, event.ErrorCode = phase, outcome, code
		event.ExitCode, event.TreeAttached = exit, attached
		event.Duration = time.Since(started)
		notify(event)
	}
	emit("start", "starting", "", 0, false)
	if err := cmdCtx.Err(); err != nil {
		emit("exit", "cancelled", commandErrorCode(err), -1, false)
		return nil, false, err
	}

	output := &limitedCommandOutput{}
	command, err := winproc.StartCommand(cmd, output)
	if err != nil {
		code := "process_start_failed"
		if errors.Is(err, winproc.ErrTreeBind) {
			code = "process_tree_bind_failed"
			emit("tree_bind", "failed", code, -1, false)
		}
		emit("exit", "failed", code, -1, false)
		return nil, false, err
	}
	emit("tree_bind", "ok", "", 0, true)
	emit("wait", "waiting", "", 0, true)
	var exit winproc.Exit
	var cause, cleanup error
	select {
	case exit = <-command.Done():
		// 即使组长成功退出也不能留下仍持有输出管道的子孙进程。
		cleanup = command.Kill()
	case <-cmdCtx.Done():
		cause = cmdCtx.Err()
		emit("cancel", "requested", commandErrorCode(cause), 0, true)
		cleanup = command.Kill()
		exit = command.WaitKilled()
		if errors.Is(exit.Err, winproc.ErrWaitTimeout) {
			cleanup = errors.Join(cleanup, exit.Err)
		}
	}
	cleanup = errors.Join(cleanup, command.Close())
	data, truncated := output.snapshot()
	if cleanup != nil {
		code := "process_cleanup_failed"
		if errors.Is(cleanup, winproc.ErrWaitTimeout) {
			code = "wait_timeout"
		}
		emit("tree_cleanup", "failed", code, exit.Code, true)
		emit("exit", "failed", code, exit.Code, true)
		return data, truncated, errors.Join(cause, fmt.Errorf("命令清理失败：%w", cleanup))
	}
	emit("tree_cleanup", "ok", "", exit.Code, true)
	if cause != nil {
		outcome := "cancelled"
		if errors.Is(cause, context.DeadlineExceeded) {
			outcome = "timeout"
		}
		emit("exit", outcome, commandErrorCode(cause), exit.Code, true)
		return data, truncated, cause
	}
	if exit.Err != nil {
		emit("exit", "failed", commandErrorCode(exit.Err), exit.Code, true)
		return data, truncated, exit.Err
	}
	emit("exit", "success", "", exit.Code, true)
	return data, truncated, nil
}

// limitedCommandOutput 在执行过程中限制内存，而不是等命令结束后才截断。
// 强制关闭管道超时时，复制协程可能尚未退出，快照与写入必须互斥。
type limitedCommandOutput struct {
	mu        sync.Mutex
	data      []byte
	truncated bool
}

func (o *limitedCommandOutput) Write(chunk []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	remaining := maxCommandBytes - len(o.data)
	if remaining > 0 {
		keep := min(remaining, len(chunk))
		o.data = append(o.data, chunk[:keep]...)
		if keep < len(chunk) {
			o.truncated = true
		}
	} else if len(chunk) > 0 {
		o.truncated = true
	}
	return len(chunk), nil
}

func (o *limitedCommandOutput) snapshot() ([]byte, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	data := o.data
	if o.truncated && len(data) > 0 {
		last := len(data) - 1
		for last > 0 && !utf8.RuneStart(data[last]) {
			last--
		}
		if !utf8.FullRune(data[last:]) {
			data = data[:last]
		}
	}
	return append([]byte(nil), data...), o.truncated
}

func commandErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return "exit_status"
	}
	return "process_error"
}

// shellOutput 把执行结果整理成模型可读的文本。
//
// 语义边界：取消与停止必须回 error，命令失败才是文本。
// 把 cancel 写成「命令失败」会让用户点停止后看到一张「完成」的卡
// （同一轮里被落库成正常结果）。
func shellOutput(
	parentCtx context.Context,
	output []byte,
	outputTruncated bool,
	runErr error,
	timeout time.Duration,
) (string, error) {
	rendered := string(output)
	if outputTruncated {
		rendered += fmt.Sprintf("\n[已截断：超过 %d 字节，仅返回前 %d 字节]", maxCommandBytes, len(output))
	}

	if parentCtx.Err() != nil {
		// 整轮停止或单次取消：由 agent 层区分，工具不猜。
		if runErr != nil {
			return "", runErr
		}
		return "", parentCtx.Err()
	}
	if runErr == context.DeadlineExceeded {
		// 超时是模型需要知道的真实信息：可以调大 timeout_seconds 重试。
		return fmt.Sprintf("%s\n[命令超时：超过 %s 未结束，已终止整棵进程树]", rendered, timeout), nil
	}
	if runErr != nil {
		var exit *exec.ExitError
		if !errors.As(runErr, &exit) {
			return "", runErr
		}
		// 命令失败本身是模型需要知道的信息，而不是宿主错误。
		return fmt.Sprintf("%s\n[命令失败：%v]", rendered, runErr), nil
	}
	if strings.TrimSpace(rendered) == "" {
		return "（命令执行成功，没有输出）", nil
	}
	return rendered, nil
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
