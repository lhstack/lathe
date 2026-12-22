package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// hasRipgrep 报告本机是否装了 rg。
func hasRipgrep() bool {
	_, err := exec.LookPath("rg")
	return err == nil
}

// grepArgsJSON 构造 grep 的参数 JSON。
func grepArgsJSON(t *testing.T, payload map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

// runGrep 执行 grep 并把结果解析成 map。
func runGrep(t *testing.T, dir string, payload map[string]any) map[string]any {
	t.Helper()
	out, err := runTool(t, dir, "grep", grepArgsJSON(t, payload))
	if err != nil {
		t.Fatalf("grep(%v): %v", payload, err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("grep 输出不是合法 JSON：%v\n%s", err, out)
	}
	return parsed
}

// runGlob 执行 glob 并把结果解析成 map。
func runGlob(t *testing.T, dir string, payload map[string]any) map[string]any {
	t.Helper()
	out, err := runTool(t, dir, "glob", grepArgsJSON(t, payload))
	if err != nil {
		t.Fatalf("glob(%v): %v", payload, err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("glob 输出不是合法 JSON：%v\n%s", err, out)
	}
	return parsed
}

// grepMatchPaths 取出 content 模式里命中的「路径:行号」集合。
func grepMatchPaths(payload map[string]any) []string {
	rows, _ := payload["matches"].([]any)
	out := make([]string, 0, len(rows))
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		path, _ := row["path"].(string)
		line, _ := row["line"].(float64)
		out = append(out, fmt.Sprintf("%s:%d", path, int(line)))
	}
	sort.Strings(out)
	return out
}

// globMatches 取出 glob 的匹配路径集合。
func globMatches(payload map[string]any) []string {
	rows, _ := payload["matches"].([]any)
	out := make([]string, 0, len(rows))
	for _, raw := range rows {
		if path, ok := raw.(string); ok {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// TestGrepFallbackMatchesRipgrep 验证 rg 与进程内搜索给出同一批结果。
//
// 两条路径并存就必须钉住「结果集一致」：否则用户装不装 rg
// 会得到不同的搜索结果，而这种差异极难自己发现。这里比较的是
// 「路径:行号」集合而不是顺序——顺序另有用例按 mtime 钉。
func TestGrepFallbackMatchesRipgrep(t *testing.T) {
	if !hasRipgrep() {
		t.Skip("本机没有 rg，跳过等价性对比")
	}

	dir := t.TempDir()
	seedFile(t, dir, ".gitignore", "secret.txt\nlogs/\n*.tmp\n")
	seedFile(t, dir, "keep.go", "package a\n// needle one\n")
	seedFile(t, dir, "sub/deep.go", "// needle two\npackage b\n")
	seedFile(t, dir, "secret.txt", "needle hidden\n")
	seedFile(t, dir, "logs/app.log", "needle in log\n")
	seedFile(t, dir, "scratch.tmp", "needle tmp\n")

	payload := map[string]any{"pattern": "needle"}
	viaTool := grepMatchPaths(runGrep(t, dir, payload))
	if len(viaTool) == 0 {
		t.Fatal("应当有命中")
	}
	if strings.Contains(strings.Join(viaTool, " "), "secret.txt") {
		t.Fatalf(".gitignore 命中的文件不应出现：%v", viaTool)
	}

	// 直接调两条采集路径，确认它们产出同一个集合。
	req, err := (&workspace{root: dir}).searchRequest("", true)
	if err != nil {
		t.Fatalf("searchRequest: %v", err)
	}
	in, err := decodeGrepArgs(grepArgsJSON(t, payload))
	if err != nil {
		t.Fatalf("decodeGrepArgs: %v", err)
	}
	rgFiles, _, available, err := ripgrepHits(context.Background(), req, in, nil)
	if err != nil {
		t.Fatalf("ripgrepHits: %v", err)
	}
	if !available {
		t.Fatal("rg 应当可用")
	}
	fallbackFiles, _, err := inProcessHits(context.Background(), req, in, nil)
	if err != nil {
		t.Fatalf("inProcessHits: %v", err)
	}

	viaRG := fmt.Sprintf("%v", grepMatchPaths(renderGrepResult(req, in.Mode, collectGrepScan(rgFiles, in, false))))
	viaFallback := fmt.Sprintf("%v", grepMatchPaths(renderGrepResult(req, in.Mode, collectGrepScan(fallbackFiles, in, false))))
	if viaRG != viaFallback {
		t.Fatalf("两条路径结果不一致\nrg: %s\nfallback: %s", viaRG, viaFallback)
	}
}

// TestGrepBothPathsAgreeOnModes 验证三种输出模式在两条路径下形状一致。
func TestGrepBothPathsAgreeOnModes(t *testing.T) {
	if !hasRipgrep() {
		t.Skip("本机没有 rg，跳过等价性对比")
	}
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "needle one\nneedle two\n")
	seedFile(t, dir, "sub/b.go", "needle three\n")

	for _, mode := range []string{grepModeContent, grepModeFilesWithMatches, grepModeCount} {
		payload := map[string]any{"pattern": "needle", "outputMode": mode}
		in, err := decodeGrepArgs(grepArgsJSON(t, payload))
		if err != nil {
			t.Fatalf("decodeGrepArgs: %v", err)
		}
		req, err := (&workspace{root: dir}).searchRequest("", true)
		if err != nil {
			t.Fatalf("searchRequest: %v", err)
		}
		rgFiles, rgCapped, available, err := ripgrepHits(context.Background(), req, in, nil)
		if err != nil || !available {
			t.Fatalf("ripgrepHits: available=%v err=%v", available, err)
		}
		fallbackFiles, fallbackCapped, err := inProcessHits(context.Background(), req, in, nil)
		if err != nil {
			t.Fatalf("inProcessHits: %v", err)
		}
		viaRG := renderGrepResult(req, in.Mode, collectGrepScan(rgFiles, in, rgCapped))
		viaFallback := renderGrepResult(req, in.Mode, collectGrepScan(fallbackFiles, in, fallbackCapped))
		if !reflect.DeepEqual(viaRG, viaFallback) {
			t.Fatalf("mode %s 两条路径结果不一致\nrg: %v\nfallback: %v", mode, viaRG, viaFallback)
		}
	}
}

// TestGrepOrdersByModificationTime 验证结果按文件 mtime 倒序。
//
// 刚被编辑过的文件远比字母序靠前的更可能是问题所在，
// 因此被 headLimit 截断时留下的必须是最新的那批。
func TestGrepOrdersByModificationTime(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "oldest.go", "needle oldest\n")
	seedFile(t, dir, "middle.go", "needle middle\n")
	seedFile(t, dir, "newest.go", "needle newest\n")

	base := time.Now().Add(-3 * time.Hour)
	setModTime(t, filepath.Join(dir, "oldest.go"), base)
	setModTime(t, filepath.Join(dir, "middle.go"), base.Add(time.Hour))
	setModTime(t, filepath.Join(dir, "newest.go"), base.Add(2*time.Hour))

	payload := runGrep(t, dir, map[string]any{"pattern": "needle"})
	paths := grepMatchPaths(payload)
	if len(paths) != 3 {
		t.Fatalf("want 3 matches, got %v", paths)
	}
	want := []string{"middle.go:1", "newest.go:1", "oldest.go:1"}
	// grepMatchPaths 已排序，单独核对未排序的顺序。
	rows, _ := payload["matches"].([]any)
	var ordered []string
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		path, _ := row["path"].(string)
		ordered = append(ordered, path)
	}
	if !reflect.DeepEqual(ordered, []string{"newest.go", "middle.go", "oldest.go"}) {
		t.Fatalf("order = %v, want newest first (sorted set was %v)", ordered, want)
	}
}

// setModTime 修改文件的 mtime。
func setModTime(t *testing.T, path string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
}

// TestGlobOrdersByModificationTimeAndLimit 验证 glob 的排序与 limit。
func TestGlobOrdersByModificationTimeAndLimit(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-3 * time.Hour)
	for index, name := range []string{"a.go", "b.go", "c.go"} {
		seedFile(t, dir, name, "package x\n")
		setModTime(t, filepath.Join(dir, name), base.Add(time.Duration(index)*time.Hour))
	}

	payload := runGlob(t, dir, map[string]any{"pattern": "*.go", "limit": 2})
	got := globMatches(payload)
	if !reflect.DeepEqual(got, []string{"b.go", "c.go"}) {
		t.Fatalf("matches = %v, want 最新的两条", got)
	}
	if payload["truncated"] != true {
		t.Fatalf("truncated = %v, want true", payload["truncated"])
	}
	if _, ok := payload["notice"]; !ok {
		t.Fatal("截断时必须给出修法提示")
	}
	if payload["count"] != float64(2) {
		t.Fatalf("count = %v, want 2", payload["count"])
	}
}

// TestGlobPatternOptional 验证省略 pattern 等价于 **/*。
func TestGlobPatternOptional(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "x\n")
	seedFile(t, dir, "sub/b.ts", "x\n")

	payload := runGlob(t, dir, map[string]any{})
	got := globMatches(payload)
	if !reflect.DeepEqual(got, []string{"a.go", "sub/b.ts"}) {
		t.Fatalf("matches = %v, want 全部文件", got)
	}
}

// TestGlobMatchesBareFileName 验证裸文件名模式匹配任意层级。
func TestGlobMatchesBareFileName(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "x\n")
	seedFile(t, dir, "sub/deep/b.go", "x\n")

	payload := runGlob(t, dir, map[string]any{"pattern": "*.go"})
	if len(globMatches(payload)) != 2 {
		t.Fatalf("matches = %v, want 两条", globMatches(payload))
	}
}

// TestIncludeSupportsBraceExpansion 验证 include 支持大括号展开。
//
// filepath.Match 不支持 `{ts,tsx}`，而模型很常写这种形式；
// 不支持会让它拿到零结果然后退回 shell 的 grep。
func TestIncludeSupportsBraceExpansion(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.ts", "needle ts\n")
	seedFile(t, dir, "b.tsx", "needle tsx\n")
	seedFile(t, dir, "c.md", "needle md\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle", "include": "*.{ts,tsx}"})
	paths := grepMatchPaths(payload)
	if !reflect.DeepEqual(paths, []string{"a.ts:1", "b.tsx:1"}) {
		t.Fatalf("paths = %v, want 只含 ts/tsx", paths)
	}
}

// TestGrepSingleFilePath 验证 path 指向单个文件时只搜它。
func TestGrepSingleFilePath(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "here.txt", "needle here\n")
	seedFile(t, dir, "sibling.txt", "needle sibling\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle", "path": "here.txt"})
	if got := grepMatchPaths(payload); !reflect.DeepEqual(got, []string{"here.txt:1"}) {
		t.Fatalf("paths = %v, want 只命中 here.txt", got)
	}
}

// TestGrepOutputModes 验证三种输出模式的形状。
func TestGrepOutputModes(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "needle one\nneedle two\n")
	seedFile(t, dir, "b.go", "needle three\n")

	files := runGrep(t, dir, map[string]any{"pattern": "needle", "outputMode": "filesWithMatches"})
	if files["count"] != float64(2) {
		t.Fatalf("filesWithMatches count = %v, want 2（文件数）", files["count"])
	}
	if _, ok := files["files"]; !ok {
		t.Fatal("filesWithMatches 必须给出 files")
	}

	counts := runGrep(t, dir, map[string]any{"pattern": "needle", "outputMode": "count"})
	if counts["count"] != float64(3) {
		t.Fatalf("count = %v, want 3（命中行总数）", counts["count"])
	}
	rows, _ := counts["counts"].([]any)
	if len(rows) != 2 {
		t.Fatalf("counts 行数 = %d, want 2", len(rows))
	}

	content := runGrep(t, dir, map[string]any{"pattern": "needle"})
	if content["count"] != float64(3) {
		t.Fatalf("content count = %v, want 3", content["count"])
	}
	if content["files"] != float64(2) {
		t.Fatalf("content files = %v, want 2", content["files"])
	}
}

// TestGrepOutputModeAliases 验证 snake/kebab 别名被接受。
func TestGrepOutputModeAliases(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "needle\n")

	for _, alias := range []string{"filesWithMatches", "files_with_matches", "files-with-matches"} {
		payload := runGrep(t, dir, map[string]any{"pattern": "needle", "outputMode": alias})
		if _, ok := payload["files"]; !ok {
			t.Fatalf("别名 %q 应当工作，得到 %v", alias, payload)
		}
	}
}

// TestGrepRejectsUnknownOutputMode 验证未知模式被拒绝而不是猜默认。
func TestGrepRejectsUnknownOutputMode(t *testing.T) {
	dir := t.TempDir()
	_, err := runTool(t, dir, "grep", `{"pattern":"x","outputMode":"summary"}`)
	if err == nil || !strings.Contains(err.Error(), "无法识别") {
		t.Fatalf("err = %v, want 无法识别", err)
	}
}

// TestGrepHeadLimitTruncates 验证 headLimit 生效并置 truncated。
func TestGrepHeadLimitTruncates(t *testing.T) {
	dir := t.TempDir()
	var builder strings.Builder
	for index := 0; index < 10; index++ {
		fmt.Fprintf(&builder, "needle %d\n", index)
	}
	seedFile(t, dir, "a.go", builder.String())

	payload := runGrep(t, dir, map[string]any{"pattern": "needle", "headLimit": 3})
	if got := len(grepMatchPaths(payload)); got != 3 {
		t.Fatalf("matches = %d, want 3", got)
	}
	if payload["truncated"] != true {
		t.Fatalf("truncated = %v, want true", payload["truncated"])
	}
	if notice, _ := payload["notice"].(string); !strings.Contains(notice, "headLimit") {
		t.Fatalf("notice = %q, want 提到 headLimit", notice)
	}
}

// TestGrepResultAtLimitIsNotTruncated 验证「结果数恰好等于 headLimit」不算截断。
//
// truncated 只在真的丢了东西时为真。把「已经收满」当截断会让模型
// 去无意义地提高 headLimit（它看到的是假信号），也因此把
// 「正好够」与「还有更多」混为一谈。
func TestGrepResultAtLimitIsNotTruncated(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "needle 1\nneedle 2\nneedle 3\n")

	exact := runGrep(t, dir, map[string]any{"pattern": "needle", "headLimit": 3})
	if exact["truncated"] != false {
		t.Fatalf("恰好 3 条 / headLimit=3 时 truncated = %v, want false", exact["truncated"])
	}
	if _, ok := exact["notice"]; ok {
		t.Fatalf("未截断时不应有 notice：%v", exact["notice"])
	}

	fewer := runGrep(t, dir, map[string]any{"pattern": "needle", "headLimit": 2})
	if fewer["truncated"] != true {
		t.Fatalf("3 条 / headLimit=2 时 truncated = %v, want true", fewer["truncated"])
	}
}

// TestGrepSteeringScopedPathBypassesIgnore 验证显式 path 能搜进被忽略的目录。
//
// 这是有意的行为变更（对齐 PI）：显式 path 是显式请求，
// 未指定 path 的搜索才套 .gitignore 与依赖目录跳过规则。
func TestGrepScopedPathBypassesIgnore(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, ".gitignore", "vendor/\n")
	seedFile(t, dir, "vendor/lib.go", "needle vendored\n")

	unscoped := runGrep(t, dir, map[string]any{"pattern": "needle"})
	if len(grepMatchPaths(unscoped)) != 0 {
		t.Fatalf(".gitignore 的 vendor/ 应当被跳过，得到 %v", grepMatchPaths(unscoped))
	}

	scoped := runGrep(t, dir, map[string]any{"pattern": "needle", "path": "vendor"})
	if got := grepMatchPaths(scoped); !reflect.DeepEqual(got, []string{"vendor/lib.go:1"}) {
		t.Fatalf("显式 path 应当搜进 vendor，得到 %v", got)
	}
}

// TestGlobScopedPathBypassesHeavyDirSkip 验证 glob 同样遵守 scoped 语义。
func TestGlobScopedPathBypassesHeavyDirSkip(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "node_modules/dep/index.js", "x\n")

	unscoped := globMatches(runGlob(t, dir, map[string]any{"pattern": "**/*.js"}))
	if len(unscoped) != 0 {
		t.Fatalf("未指定 path 时应跳过 node_modules，得到 %v", unscoped)
	}

	scoped := globMatches(runGlob(t, dir, map[string]any{"pattern": "**/*.js", "path": "node_modules"}))
	if !reflect.DeepEqual(scoped, []string{"node_modules/dep/index.js"}) {
		t.Fatalf("显式 path 应当搜进 node_modules，得到 %v", scoped)
	}
}

// TestGrepSkipsBinaryFiles 验证二进制文件被跳过而不是有损解码。
func TestGrepSkipsBinaryFiles(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "blob.dat")
	if err := os.WriteFile(binary, []byte("needle\x00\x01\x02"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedFile(t, dir, "text.txt", "needle text\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle"})
	if got := grepMatchPaths(payload); !reflect.DeepEqual(got, []string{"text.txt:1"}) {
		t.Fatalf("paths = %v, want 只命中文本文件", got)
	}
}

// TestGrepSingleBinaryFileIsSkipped 验证单文件目标里的二进制同样被跳过。
//
// rg 对命令行显式给出的文件会绕过自己的二进制检测，而进程内路径一律跳过；
// 工具契约不能取决于装了哪个二进制，所以单文件一律走进程内搜索。
func TestGrepSingleBinaryFileIsSkipped(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "blob.dat"), []byte("needle\x00\x01"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	payload := runGrep(t, dir, map[string]any{"pattern": "needle", "path": "blob.dat"})
	if got := grepMatchPaths(payload); len(got) != 0 {
		t.Fatalf("binar 文件应当被跳过，得到 %v", got)
	}
}

// TestGrepClipsLongLines 验证超长命中行被裁短并记进 notice。
func TestGrepClipsLongLines(t *testing.T) {
	dir := t.TempDir()
	long := "needle" + strings.Repeat("!", 20000)
	seedFile(t, dir, "bundle.js", long+"\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle"})
	rows, _ := payload["matches"].([]any)
	if len(rows) != 1 {
		t.Fatalf("matches = %d, want 1", len(rows))
	}
	row, _ := rows[0].(map[string]any)
	text, _ := row["text"].(string)
	if len([]rune(text)) != 16384 {
		t.Fatalf("text 长度 = %d, want 16384", len([]rune(text)))
	}
	if notice, _ := payload["notice"].(string); !strings.Contains(notice, "裁短") {
		t.Fatalf("notice = %q, want 提到裁短", notice)
	}
}

// TestGrepMintsTagsForContentHits 验证 content 模式铸造 tag 且命中行可锚定。
func TestGrepMintsTagsForContentHits(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "one\nneedle\nthree\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle"})
	tags, ok := payload["tags"].(map[string]any)
	if !ok || len(tags) != 1 {
		t.Fatalf("tags = %v, want 一个文件的 tag", payload["tags"])
	}
	tag, _ := tags["a.go"].(string)
	if len(tag) != 4 {
		t.Fatalf("tag = %q, want 4 位十六进制", tag)
	}

	// 命中的第 2 行算已经展示过，可以直接锚定。
	out, err := runTool(t, dir, "edit", editArgs("a.go", tag, "PUT 2.=2:\n+changed\n"))
	if err != nil {
		t.Fatalf("edit with grep tag: %v", err)
	}
	if !strings.Contains(out, "[a.go#") {
		t.Fatalf("out = %q, want 新 tag 回传", out)
	}
}

// TestGrepFilesWithMatchesTagRejectsAnchors 验证 filesWithMatches 的 tag
// 只能做版本校验，任何锚点都会被拒（一行都没展示过）。
func TestGrepFilesWithMatchesTagRejectsAnchors(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "one\nneedle\nthree\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle", "outputMode": "filesWithMatches"})
	tags, _ := payload["tags"].(map[string]any)
	tag, _ := tags["a.go"].(string)
	if len(tag) != 4 {
		t.Fatalf("tags = %v, want a.go 的 tag", payload["tags"])
	}

	_, err := runTool(t, dir, "edit", editArgs("a.go", tag, "PUT 2.=2:\n+changed\n"))
	if err == nil || !strings.Contains(err.Error(), "EDIT_LINES_UNSEEN") {
		t.Fatalf("err = %v, want EDIT_LINES_UNSEEN（空集不等于无出处记录）", err)
	}
}

// TestGrepContentTagRejectsUnseenAnchor 验证 content 模式只放行命中行，
// 同一文件里没命中的行仍然是「没看过」。
func TestGrepContentTagRejectsUnseenAnchor(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.go", "one\nneedle\nthree\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "needle"})
	tags, _ := payload["tags"].(map[string]any)
	tag, _ := tags["a.go"].(string)

	_, err := runTool(t, dir, "edit", editArgs("a.go", tag, "PUT 3.=3:\n+changed\n"))
	if err == nil || !strings.Contains(err.Error(), "EDIT_LINES_UNSEEN") {
		t.Fatalf("err = %v, want EDIT_LINES_UNSEEN（第 3 行从未展示过）", err)
	}
}

// TestGrepNoMatch 验证无命中时给出空集合而不是错误。
func TestGrepNoMatch(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.txt", "abc\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "zzz"})
	if got := grepMatchPaths(payload); len(got) != 0 {
		t.Fatalf("matches = %v, want 空", got)
	}
	if payload["count"] != float64(0) {
		t.Fatalf("count = %v, want 0", payload["count"])
	}
}

// TestGrepRejectsInvalidRegex 验证非法正则报出可操作文案。
func TestGrepRejectsInvalidRegexPattern(t *testing.T) {
	dir := t.TempDir()
	_, err := runTool(t, dir, "grep", `{"pattern":"[unclosed"}`)
	if err == nil || !strings.Contains(err.Error(), "正则表达式") {
		t.Fatalf("err = %v, want 正则错误文案", err)
	}
}

// TestGrepIgnoreCase 验证大小写开关。
func TestGrepCaseInsensitiveFlag(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.txt", "HELLO\nworld\n")

	payload := runGrep(t, dir, map[string]any{"pattern": "hello", "caseInsensitive": true})
	if got := grepMatchPaths(payload); !reflect.DeepEqual(got, []string{"a.txt:1"}) {
		t.Fatalf("paths = %v, want 忽略大小写命中", got)
	}
}

// TestGrepRejectsUnreadablePathKind 验证 glob 拒绝文件、grep 接受文件。
func TestSearchPathKindValidation(t *testing.T) {
	dir := t.TempDir()
	seedFile(t, dir, "a.txt", "x\n")

	if _, err := runTool(t, dir, "glob", `{"pattern":"*","path":"a.txt"}`); err == nil {
		t.Fatal("glob 不应接受文件路径")
	}
	if _, err := runTool(t, dir, "grep", `{"pattern":"x","path":"a.txt"}`); err != nil {
		t.Fatalf("grep 应当接受文件路径：%v", err)
	}
}

// TestSearchRejectsEscape 验证两条工具都不能越出工作区。
func TestSearchRejectsEscape(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(filepath.Dir(dir), "outside-search.txt")
	if err := os.WriteFile(outside, []byte("needle\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	defer os.Remove(outside)

	if _, err := runTool(t, dir, "grep", `{"pattern":"needle","path":"../outside-search.txt"}`); err == nil {
		t.Fatal("grep 不应越过工作区")
	}
	if _, err := runTool(t, dir, "glob", `{"pattern":"*","path":".."}`); err == nil {
		t.Fatal("glob 不应越过工作区")
	}
}
