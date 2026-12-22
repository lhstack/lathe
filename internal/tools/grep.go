package tools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"lathe/internal/agent"
	"lathe/internal/tools/hashline"
)

// grep 的三种输出模式。
const (
	grepModeContent          = "content"
	grepModeFilesWithMatches = "filesWithMatches"
	grepModeCount            = "count"
)

// grepTool 在文件内容中按正则搜索。
//
// 契约对齐 PI-Desktop 的 Grep：path 可以是单个文件、输出模式三档、
// headLimit 显式上限、按文件修改时间倒序、结果里带每个文件的 tag。
//
// 系统装了 rg 就走 rg 快路径，没装就用进程内搜索。两条路径不是各写一遍
// 「差不多」的逻辑：它们只负责产出「按 mtime 排好序的逐文件命中」，
// 上限、预算、截断判定与输出形状全部由同一个收集器完成。差异因此
// 只可能出现在「扫了哪些文件、每个文件采到哪几条」这一层，而那一层
// 由同一套 include / ignore / 二进制规则约束。
func grepTool(w *workspace, snapshots *hashline.Store, sessionID string) agent.Tool {
	return agent.Tool{
		Name: "grep",
		Description: "按正则搜索文件内容，结果按文件修改时间倒序（最新在前）。" +
			"装了 rg 就用 rg，否则用内置搜索器，两种情况的输出形状一致。" +
			"path 可以是一个文件或一个目录；省略时搜索工作目录。" +
			"include 按 glob 过滤文件名，支持大括号展开，如 *.{ts,tsx}。" +
			"content 模式默认最多返回 headLimit 条命中（默认 200，上限 4000），超过 16384 字符的行会被裁短。" +
			"只需要文件列表或计数时用 outputMode: filesWithMatches / count。" +
			"省略 path 时尊重 .gitignore 并跳过依赖与构建目录；显式给 path 表示就是要搜那里，可以指进被忽略的位置。" +
			"结果是 JSON，其中的 tags 给出每个命中文件当前的 tag，可直接用于 edit 的版本校验；" +
			"但 filesWithMatches 与 count 模式一行都没展示过，改文件前必须先 read。" +
			"不要用 bash 里的 find / grep / rg 过滤，用本工具的参数缩小范围。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"pattern": {"type": "string", "description": "逐行匹配的正则表达式"},
				"path": {"type": "string", "description": "要搜索的文件或目录，省略表示工作目录；显式指定可搜索被 .gitignore 忽略的位置"},
				"include": {"type": "string", "description": "文件名或路径的 glob 过滤，如 *.go 或 *.{ts,tsx}"},
				"outputMode": {"type": "string", "enum": ["content", "filesWithMatches", "count"], "description": "content（默认）：返回命中行；filesWithMatches：返回命中的文件路径；count：返回每个文件的命中数"},
				"headLimit": {"type": "integer", "description": "命中行数（content）或文件数（其它模式）上限，默认 200", "minimum": 1},
				"caseInsensitive": {"type": "boolean", "description": "是否忽略大小写"}
			},
			"required": ["pattern"]
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			in, err := decodeGrepArgs(arguments)
			if err != nil {
				return "", err
			}
			// 先在宿主侧校验正则：这样「正则写错」与「装没装 rg」无关，
			// 两条路径也给出同一句可操作的文案。
			if _, err := regexp.Compile(in.expr); err != nil {
				return "", grepInvalidRegexError(in.Pattern, err)
			}
			req, err := w.searchRequest(in.Path, true)
			if err != nil {
				return "", err
			}
			include, err := compileGrepInclude(in.Include)
			if err != nil {
				return "", err
			}

			files, capped, err := grepCandidateHits(ctx, req, in, include)
			if err != nil {
				return "", err
			}
			scan := collectGrepScan(files, in, capped)
			payload := renderGrepResult(req, in.Mode, scan)
			attachGrepTags(req, payload, in.Mode, scan, snapshots, sessionID)
			return marshalSearchOutput(payload)
		},
	}
}

// grepArgs 是 grep 的解析结果。
type grepArgs struct {
	Pattern         string
	Path            string
	Include         string
	Mode            string
	HeadLimit       int
	CaseInsensitive bool
	// expr 是交给进程内 regexp 的表达式（已按需加 (?i)）。
	expr string
}

// decodeGrepArgs 解析参数并做归一化。
func decodeGrepArgs(arguments string) (grepArgs, error) {
	var raw struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Include string `json:"include"`
		// Glob 是 include 的旧名，只为历史回放保留。
		Glob            string `json:"glob"`
		OutputMode      string `json:"outputMode"`
		HeadLimit       int    `json:"headLimit"`
		CaseInsensitive bool   `json:"caseInsensitive"`
		// IgnoreCase 是 caseInsensitive 的旧名，同样只为历史回放保留。
		IgnoreCase bool `json:"ignore_case"`
	}
	if err := decodeArgs(arguments, &raw); err != nil {
		return grepArgs{}, err
	}
	if strings.TrimSpace(raw.Pattern) == "" {
		return grepArgs{}, errors.New("pattern 不能为空")
	}

	mode, err := normalizeOutputMode(raw.OutputMode)
	if err != nil {
		return grepArgs{}, err
	}
	include := raw.Include
	if strings.TrimSpace(include) == "" {
		include = raw.Glob
	}
	ignoreCase := raw.CaseInsensitive || raw.IgnoreCase
	in := grepArgs{
		Pattern:         raw.Pattern,
		Path:            raw.Path,
		Include:         include,
		Mode:            mode,
		HeadLimit:       clampHeadLimit(raw.HeadLimit),
		CaseInsensitive: ignoreCase,
	}
	in.expr = raw.Pattern
	if in.CaseInsensitive {
		in.expr = "(?i)" + raw.Pattern
	}
	return in, nil
}

// compileGrepInclude 编译可选的 include 过滤。
func compileGrepInclude(raw string) (*globMatcher, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	matcher, err := compileGlob(trimmed)
	if err != nil {
		return nil, err
	}
	return &matcher, nil
}

// normalizeOutputMode 把 outputMode 归一成三种取值。
//
// 兼容 `files_with_matches` / `files-with-matches` 两种拼写：
// 供应商常把驼峰枚举改写成 shell 风格，这两种别名是无害的同义词，
// 但 schema 里仍然只声明规范名，未知取值直接拒绝而不是猜一个默认。
func normalizeOutputMode(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case "":
		return grepModeContent, nil
	case grepModeContent:
		return grepModeContent, nil
	case grepModeFilesWithMatches, "files_with_matches", "files-with-matches":
		return grepModeFilesWithMatches, nil
	case grepModeCount:
		return grepModeCount, nil
	default:
		return "", fmt.Errorf("outputMode%s无法识别：只支持 content、filesWithMatches、count",
			quotePath(raw))
	}
}

// clampHeadLimit 把 headLimit 收敛到 [1, maxSearchLines]。
func clampHeadLimit(limit int) int {
	if limit <= 0 {
		return grepDefaultHeadLimit
	}
	if limit > maxSearchLines {
		return maxSearchLines
	}
	return limit
}

// grepHit 是一条命中行。
type grepHit struct {
	abs  string
	line int
	text string
	// clipped 表示这一行超过展示上限、被裁短了。
	clipped bool
}

// grepCount 是 count 模式下单个文件的命中数。
type grepCount struct {
	abs   string
	count int
}

// fileHits 是单个文件采到的命中。
//
// lines 只在 content 模式下有意义（且已按每文件上限截断）；
// count 是该文件命中的行数（filesWithMatches 模式下固定为 1，
// 因为采集在看到第一条命中时就停了）；clipped 是被裁短的行数。
type fileHits struct {
	abs     string
	lines   []grepHit
	count   int
	clipped int
}

// grepScan 是一次搜索的完整结果。
//
// 内部一律使用绝对路径，展示路径在渲染阶段用 searchRequest.display 换算：
// 两条采集路径因此不可能各自算出一份不同的展示路径。
type grepScan struct {
	files        []string
	hits         []grepHit
	counts       []grepCount
	totalMatches int
	clippedLines int
	truncated    bool
}

// collectGrepScan 把逐文件命中收敛成最终结果。
//
// 这是两条路径共用的唯一上限实现：条数、字节预算与 truncated 判定都在这里，
// 因此「装不装 rg 结果一不一样」不取决于两边各自把循环写对。
//
// truncated 只在「真的丢了东西」时为真：结果数恰好等于 headLimit 不算截断，
// 所以不能用「已经收满」当信号提前 break——那会把「正好够」也算成截断，
// 模型会去无意义地提高 headLimit。判定依据是「还有没放进去的东西」：
// content 靠每文件多采的那一条，其它模式靠多出的那个文件。
func collectGrepScan(files []fileHits, in grepArgs, capped bool) grepScan {
	scan := grepScan{truncated: capped}
	bytes := 0
	for _, file := range files {
		scan.clippedLines += file.clipped
		if in.Mode == grepModeContent {
			more, withinBudget := scan.absorbContent(file, in.HeadLimit, &bytes)
			if more {
				scan.truncated = true
			}
			if !withinBudget {
				scan.truncated = true
				break
			}
			continue
		}
		scan.absorbFile(file, in.Mode)
	}
	if in.Mode != grepModeContent && len(scan.files) > in.HeadLimit {
		scan.truncated = true
		scan.trimFiles(in.Mode, in.HeadLimit)
	}
	return scan
}

// trimFiles 把 filesWithMatches / count 的结果裁到 headLimit。
func (s *grepScan) trimFiles(mode string, headLimit int) {
	keep := make(map[string]bool, headLimit)
	for _, file := range s.files[:headLimit] {
		keep[file] = true
	}
	s.files = s.files[:headLimit]
	if mode != grepModeCount {
		return
	}
	kept := make([]grepCount, 0, len(s.counts))
	for _, row := range s.counts {
		if keep[row.abs] {
			kept = append(kept, row)
		}
	}
	s.counts = kept
}

// absorbContent 把单个文件的命中行并入 content 结果。
//
// 返回 more 表示这个文件还有没放进去的命中（即「还有更多」的证据）；
// 返回 withinBudget 为 false 表示字节预算已用完，调用方应停止收集。
func (s *grepScan) absorbContent(file fileHits, headLimit int, bytes *int) (more bool, withinBudget bool) {
	before := len(s.hits)
	for _, hit := range file.lines {
		if len(s.hits) >= headLimit {
			more = true
			break
		}
		*bytes += len(hit.text) + 48
		if *bytes > maxSearchBytes {
			more = true
			break
		}
		s.hits = append(s.hits, hit)
	}
	if len(s.hits) > before {
		s.files = append(s.files, file.abs)
	}
	s.totalMatches = len(s.hits)
	return more, *bytes <= maxSearchBytes
}

// absorbFile 把单个文件并入 filesWithMatches / count 结果。
func (s *grepScan) absorbFile(file fileHits, mode string) {
	s.files = append(s.files, file.abs)
	s.totalMatches += file.count
	if mode == grepModeCount {
		s.counts = append(s.counts, grepCount{abs: file.abs, count: file.count})
	}
}

// renderGrepResult 按模式拼出结构化输出。
//
// three 种形状与 PI 一致：content 的 count 是本次返回的命中行数，
// filesWithMatches 的 count 是命中的文件数，count 模式的 count 是命中行总数。
func renderGrepResult(req searchRequest, mode string, scan grepScan) map[string]any {
	payload := map[string]any{"truncated": scan.truncated}
	switch mode {
	case grepModeFilesWithMatches:
		payload["files"] = req.displayAll(scan.files)
		payload["count"] = len(scan.files)
	case grepModeCount:
		rows := make([]map[string]any, 0, len(scan.counts))
		for _, row := range scan.counts {
			rows = append(rows, map[string]any{"path": req.display(row.abs), "count": row.count})
		}
		payload["counts"] = rows
		payload["count"] = scan.totalMatches
	default:
		rows := make([]map[string]any, 0, len(scan.hits))
		for _, hit := range scan.hits {
			rows = append(rows, map[string]any{
				"path": req.display(hit.abs),
				"line": hit.line,
				"text": hit.text,
			})
		}
		payload["matches"] = rows
		payload["count"] = len(rows)
		payload["files"] = len(scan.files)
	}
	if note := searchNotice(grepNotes(scan.truncated, scan.clippedLines)); note != "" {
		payload["notice"] = note
	}
	return payload
}

// grepNotes 拼出 notice 里的两条提示。
func grepNotes(truncated bool, clipped int) []string {
	var notes []string
	if truncated {
		notes = append(notes, fmt.Sprintf(
			"结果已截断（按修改时间倒序，最新在前）；缩小 path / include 或提高 headLimit（最大 %d）", maxSearchLines))
	}
	if clipped > 0 {
		notes = append(notes, fmt.Sprintf("%d 行命中超过 %d 字符被裁短", clipped, hashline.MaxLineChars))
	}
	return notes
}

// attachGrepTags 为结果里的每个文件铸造 tag。
//
// 这正是 grep 与 edit 之间的桥：模型可以拿着 grep 返回的 tag 直接改，
// 不必先 read 一遍。三种模式的出处语义不同：
//
//   - content：完整展示过的命中行算已经看过，可以直接锚定；被裁短的行
//     不算（它的尾巴正是盲目修改会伤到的地方）；
//   - filesWithMatches / count：一行都没展示过，因此 seen_lines 是
//     **空集而不是 nil**——tag 能用于版本校验，但任何锚点都会被拒绝，
//     模型必须真去 read 一次。
//
// 二进制文件由 RecordGrepFile 内部跳过，不铸造 tag。
func attachGrepTags(
	req searchRequest,
	payload map[string]any,
	mode string,
	scan grepScan,
	snapshots *hashline.Store,
	sessionID string,
) {
	if snapshots == nil || sessionID == "" {
		return
	}
	tags := make(map[string]any, len(scan.files))
	for _, abs := range scan.files {
		seen := map[int]bool{}
		if mode == grepModeContent {
			seen = seenLinesOf(scan.hits, abs)
		}
		tag, minted := hashline.RecordGrepFile(snapshots, sessionID, hashline.CanonicalKey(abs), seen)
		if minted {
			tags[req.display(abs)] = tag
		}
	}
	if len(tags) > 0 {
		payload["tags"] = tags
	}
}

// seenLinesOf 返回某个文件里被完整展示过的行号集合。
//
// 返回空集合（而不是 nil）是刻意的：该文件没有任何一行完整展示过，
// 于是任何锚点都应当被拒绝，而不是跳过出处校验。
func seenLinesOf(hits []grepHit, abs string) map[int]bool {
	seen := map[int]bool{}
	for _, hit := range hits {
		if hit.abs != abs || hit.clipped {
			continue
		}
		seen[hit.line] = true
	}
	return seen
}

// grepInvalidRegexError 构造正则错误文案。
func grepInvalidRegexError(pattern string, err error) error {
	return fmt.Errorf("正则表达式%s无效（%v）：请修正后重试", quotePath(pattern), err)
}

// grepCandidateHits 采集逐文件命中，已按修改时间倒序。
//
// 先试 rg，不可用或启动失败则走进程内搜索。
func grepCandidateHits(
	ctx context.Context,
	req searchRequest,
	in grepArgs,
	include *globMatcher,
) ([]fileHits, bool, error) {
	files, capped, available, err := ripgrepHits(ctx, req, in, include)
	if err != nil {
		return nil, false, err
	}
	if available {
		return files, capped, nil
	}
	return inProcessHits(ctx, req, in, include)
}

// inProcessHits 是没装 rg 时的兜底采集。
func inProcessHits(
	ctx context.Context,
	req searchRequest,
	in grepArgs,
	include *globMatcher,
) ([]fileHits, bool, error) {
	re, err := regexp.Compile(in.expr)
	if err != nil {
		return nil, false, grepInvalidRegexError(in.Pattern, err)
	}
	candidates, capped, err := collectSearchCandidates(ctx, req, include, grepMaxCandidateFiles)
	if err != nil {
		return nil, false, err
	}
	files := make([]fileHits, 0, len(candidates))
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		hits, ok, scanErr := scanFileHits(candidate.abs, re, in)
		if scanErr != nil {
			// 单个文件读不了不是整次搜索失败：跳过它继续。
			continue
		}
		if !ok {
			continue
		}
		files = append(files, hits)
	}
	return files, capped, nil
}

// scanFileHits 扫描单个文件。
//
// 每文件上限与 rg 的 --max-count 一致（content 模式 headLimit+1），
// 这样两条路径在同一个文件上采到的行集合相同。
func scanFileHits(abs string, re *regexp.Regexp, in grepArgs) (fileHits, bool, error) {
	reader, binary, file, err := searchFileReader(abs)
	if err != nil {
		return fileHits{}, false, err
	}
	if file != nil {
		defer file.Close()
	}
	// 二进制文件跳过而不是有损解码：正则匹配到一堆乱码的结果模型没法用。
	if binary {
		return fileHits{}, false, nil
	}

	result := fileHits{abs: abs}
	limit := in.HeadLimit + 1
	scanner := newLineScanner(reader)
	for lineNo := 1; ; lineNo++ {
		line, clipped, ok, readErr := scanner.next()
		if readErr != nil {
			// 中途读错误按文件尾处理：能读到的部分仍然有价值。
			break
		}
		if !ok {
			break
		}
		if !re.MatchString(line) {
			continue
		}
		if result.count == 0 && in.Mode == grepModeFilesWithMatches {
			result.count = 1
			return result, true, nil
		}
		result.count++
		if clipped {
			result.clipped++
		}
		if in.Mode == grepModeContent {
			result.lines = append(result.lines, grepHit{abs: abs, line: lineNo, text: line, clipped: clipped})
			if len(result.lines) >= limit {
				return result, true, nil
			}
		}
	}
	return result, result.count > 0, nil
}
