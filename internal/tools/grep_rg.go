package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"lathe/internal/winproc"
)

// rgMaxLineBytes 是 rg --json 单条消息的上限。
//
// 每条消息是独立 JSON 对象，正常远小于这个值；但 match.lines.text 会
// 内联整行文件内容，超长压缩包式文本可能撑大它。
const rgMaxLineBytes = 8 * 1024 * 1024

// rgMatch 是 rg --json 里 type == "match" 的事件中我们用到的部分。
type rgMatch struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text string `json:"text"`
		} `json:"path"`
		Lines struct {
			Text string `json:"text"`
		} `json:"lines"`
		LineNumber int `json:"line_number"`
	} `json:"data"`
}

// looksLikeRipgrepError 判断 rg 是否根本不是可用的 ripgrep。
//
// 有些环境把 `rg` 软链到别的工具上，误判会得到一堆无法解释的输出。
func looksLikeRipgrepError(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "unrecognized flag") ||
		strings.Contains(lower, "unknown command")
}

// ripgrepHits 用系统 rg 采集逐文件命中。
//
// 第二个返回值表示候选被截断，第三个表示「这次确实走了 rg」：
// 为 false 时调用方转进程内搜索。没装 rg 是用户的自由，不是搜索失败。
//
// **单个文件不走 rg**：rg 对命令行上显式给出的文件会绕过自己的二进制
// 检测（实测 `rg needle bin.dat` 会照常输出带 \0 的命中行），
// 而进程内路径一律跳过二进制文件。工具契约不能取决于装了哪个二进制，
// 所以 path 是文件时统一用进程内搜索。
func ripgrepHits(
	ctx context.Context,
	req searchRequest,
	in grepArgs,
	include *globMatcher,
) ([]fileHits, bool, bool, error) {
	if req.singleFile {
		return nil, false, false, nil
	}
	program, err := exec.LookPath("rg")
	if err != nil {
		return nil, false, false, nil
	}
	cmd := exec.CommandContext(ctx, program, ripgrepArgs(req, in, include)...)
	// rg 的 --glob 与忽略规则都相对当前目录，锚在搜索根上才能让输出里的
	// 相对路径与进程内路径的 rel 完全一致。
	cmd.Dir = req.searchRoot
	winproc.Hide(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, false, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		// 存在但不可执行：走兜底，不把「装坏了 rg」变成搜索失败。
		return nil, false, false, nil
	}

	parsed, capped, readErr := readRipgrepEvents(cmd, stdout, req)
	waitErr := cmd.Wait()
	if readErr != nil {
		_ = cmd.Process.Kill()
		return nil, false, false, nil
	}
	// rg 用退出码 1 表示「没有匹配」，这不是错误。
	if waitErr != nil {
		var processErr *exec.ExitError
		if !errors.As(waitErr, &processErr) || processErr.ExitCode() != 1 {
			if looksLikeRipgrepError(stderr.String()) {
				return nil, false, false, nil
			}
			return nil, false, false, nil
		}
	}
	return orderRipgrepHits(req, parsed), capped, true, nil
}

// ripgrepArgs 拼出与进程内搜索语义一致的参数。
//
// 两个模式的区别只在这里：未指定 path 时按「未指定」的规则排除依赖/构建
// 目录；显式给 path 时用 --no-ignore-parent 只按该目录以下的 .gitignore
// 过滤，并且不再排除那些目录——显式 path 是显式请求。
func ripgrepArgs(req searchRequest, in grepArgs, include *globMatcher) []string {
	args := []string{
		"--json",
		// 不读用户的 rg 配置文件：结果必须只由参数决定。
		"--no-config",
		// 隐藏文件也搜：进程内路径不做隐藏过滤，两条路径必须一致。
		"--hidden",
		// rg 默认只在 git 仓库里应用 .gitignore，契约不应取决于目录碰巧
		// 是不是仓库；进程内路径也不做这个区分。
		"--no-require-git",
		// 不读全局 gitignore（~/.config/git/ignore）：进程内路径也不读。
		"--no-ignore-global",
		"--no-messages",
	}
	if req.scoped {
		args = append(args, "--no-ignore-parent")
	}
	// .git 恒跳过：里面只有对象库与钩子，搜出来没有任何意义。
	args = append(args, "--glob", "!.git")
	if !req.scoped {
		for _, dir := range searchSkipDirs {
			args = append(args, "--glob", "!"+dir)
		}
	}
	switch in.Mode {
	case grepModeFilesWithMatches:
		args = append(args, "--max-count", "1")
	case grepModeContent:
		// 多收一条才能区分「正好够」与「还有更多」。
		args = append(args, "--max-count", strconv.Itoa(in.HeadLimit+1))
	}
	if in.CaseInsensitive {
		args = append(args, "--ignore-case")
	}
	if include != nil {
		args = append(args, "--glob", include.pattern)
	}
	args = append(args, "-e", in.Pattern, "--", ".")
	return args
}

// readRipgrepEvents 读取 rg 的 JSON 事件流。
//
// capped 表示输出被预算截断，此时已解析的结果仍然可用。
func readRipgrepEvents(
	cmd *exec.Cmd,
	stdout interface{ Read([]byte) (int, error) },
	req searchRequest,
) (map[string]*fileHits, bool, error) {
	parsed := make(map[string]*fileHits)
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), rgMaxLineBytes)
	total := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		total += len(line)
		if total > maxSearchBytes*8 {
			_ = cmd.Process.Kill()
			return parsed, true, nil
		}
		var event rgMatch
		if err := json.Unmarshal(line, &event); err != nil {
			// 非 JSON 行（例如 rg 的版本差异或诊断输出）跳过，不中断搜索。
			continue
		}
		if event.Type != "match" {
			continue
		}
		abs := resolveRipgrepPath(req.searchRoot, event.Data.Path.Text)
		if abs == "" {
			continue
		}
		text, clipped := clipSearchLine(strings.TrimRight(event.Data.Lines.Text, "\r\n"))
		entry, ok := parsed[abs]
		if !ok {
			entry = &fileHits{abs: abs}
			parsed[abs] = entry
		}
		entry.count++
		if clipped {
			entry.clipped++
		}
		entry.lines = append(entry.lines, grepHit{
			abs:     abs,
			line:    event.Data.LineNumber,
			text:    text,
			clipped: clipped,
		})
	}
	return parsed, false, scanner.Err()
}

// resolveRipgrepPath 把 rg 输出的相对路径换算成绝对路径。
//
// rg 在 Windows 上输出 `.\sub\a.go`，必须先归一化再剥前缀：
// 顺序反了会留下一个 `./` 在路径开头，join 出来就是坏路径。
func resolveRipgrepPath(searchRoot, raw string) string {
	if raw == "" {
		return ""
	}
	normalized := strings.TrimPrefix(filepathToSlash(raw), "./")
	return filepath.Join(searchRoot, filepath.FromSlash(normalized))
}

// orderRipgrepHits 把按 mtime 倒序排好的逐文件命中整理成切片。
//
// rg 的扫描顺序是并行的，所以顺序必须在这里重排：结果顺序是工具契约的
// 一部分，不能取决于 rg 的线程调度。
func orderRipgrepHits(req searchRequest, parsed map[string]*fileHits) []fileHits {
	files := make([]fileHits, 0, len(parsed))
	for _, entry := range parsed {
		files = append(files, *entry)
	}
	sort.SliceStable(files, func(i, j int) bool {
		left, right := modTimeOf(files[i].abs), modTimeOf(files[j].abs)
		if left.Equal(right) {
			return files[i].abs < files[j].abs
		}
		return left.After(right)
	})
	return files
}

// modTimeOf 返回文件修改时间；取不到时用零值（排到最后）。
func modTimeOf(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// filepathToSlash 把 Windows 分隔符统一成正斜杠。
//
// rg 在 Windows 上输出 `\`，界面与模型都按 `a/b.go:12` 的形式读，
// 不统一会让同一条结果在不同平台长得不一样。
func filepathToSlash(path string) string {
	return strings.ReplaceAll(path, "\\", "/")
}
