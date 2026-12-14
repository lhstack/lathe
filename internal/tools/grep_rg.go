package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"lathe/internal/winproc"
)

// rgMaxLineBytes 是单行 JSON 的上限。
//
// rg --json 的每条匹配行是独立 JSON 对象，正常远小于这个值；
// 但 match.text 会内联整行文件内容，超长压缩包式文本可能撑大它。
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
		LineNumber     int `json:"line_number"`
		AbsoluteOffset int `json:"absolute_offset"`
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

// searchWithRipgrep 优先用系统 rg 搜索。
//
// 返回 (结果, 是否可用)。第二个返回值为 false 时调用方转纯 Go 兜底，
// 而不是把「没装 rg」当成搜索失败——装不装 rg 是用户的自由。
func searchWithRipgrep(
	ctx context.Context,
	root string,
	pattern string,
	globFilter string,
	ignoreCase bool,
) (string, bool, error) {
	program, err := exec.LookPath("rg")
	if err != nil {
		return "", false, nil
	}

	args := []string{
		"--json", "--no-heading", "--line-number",
		// 尊重 .gitignore / .ignore / 隐藏文件规则，与 rg 的默认一致。
		"--no-messages",
		// rg 默认只在 git 仓库里应用 .gitignore；工具契约是「跳过被忽略的文件」，
		// 不应取决于这个目录碰巧是不是仓库，而且纯 Go 兜底路径也不做这个区分。
		"--no-require-git",
		"--max-count", fmt.Sprint(maxGrepMatchesPerFile),
	}
	if ignoreCase {
		args = append(args, "--ignore-case")
	}
	if globFilter != "" {
		args = append(args, "--glob", globFilter)
	}
	args = append(args, "--", pattern, ".")

	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = root
	winproc.Hide(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		// 启动失败说明 rg 存在但不可执行，走兜底路径。
		return "", false, nil
	}

	var (
		builder strings.Builder
		matches int
	)
	stopped := false

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), rgMaxLineBytes)
	for scanner.Scan() {
		if matches >= maxGrepMatches || builder.Len() >= maxGrepRunes {
			// 已经拿到足够结果，不必等 rg 扫完整个仓库。
			stopped = true
			break
		}
		line := scanner.Bytes()
		var event rgMatch
		if err := json.Unmarshal(line, &event); err != nil {
			// 非 JSON 行（例如 rg 版本差异）跳过，不让它中断搜索。
			continue
		}
		if event.Type != "match" {
			continue
		}
		rel := strings.TrimPrefix(filepathToSlash(event.Data.Path.Text), "./")
		fmt.Fprintf(&builder, "%s:%d:%s\n",
			rel, event.Data.LineNumber,
			strings.TrimRight(event.Data.Lines.Text, "\n"))
		matches++
	}
	scanErr := scanner.Err()

	if stopped {
		// 主动停读：子进程会因为管道关闭而收到 SIGPIPE 退出，等它收尾。
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	} else if err := cmd.Wait(); err != nil {
		// rg 用退出码 1 表示「没有匹配」，这不是错误。
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			if looksLikeRipgrepError(stderr.String()) {
				return "", false, nil
			}
			if scanErr != nil {
				return "", false, scanErr
			}
			return "", false, nil
		}
	}
	if matches == 0 {
		return "（没有匹配的行）", true, nil
	}
	if matches >= maxGrepMatches {
		builder.WriteString(fmt.Sprintf("…（已达 %d 条上限，请缩小范围）\n", maxGrepMatches))
	}
	return builder.String(), true, nil
}

// filepathToSlash 把 Windows 分隔符统一成正斜杠。
//
// rg 在 Windows 上输出 `\`，界面与模型都按 `a/b.go:12:foo` 的形式读，
// 不统一会让同一条结果在不同平台长得不一样。
// 必须先归一化再去掉 `./` 前缀：Windows 的前缀是 `.\`，
// 顺序反了会留下一个 `./` 在结果行首。
func filepathToSlash(path string) string {
	return strings.ReplaceAll(path, "\\", "/")
}
