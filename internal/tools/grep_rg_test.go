package tools

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// hasRipgrep 报告本机是否装了 rg。
func hasRipgrep() bool {
	_, err := exec.LookPath("rg")
	return err == nil
}

// TestFallbackMatchesRipgrep 验证 rg 与纯 Go 兜底给出同一批结果。
//
// 两条路径并存，就必须钉住「结果集一致」：否则用户装不装 rg
// 会得到不同的搜索结果，而这种差异极难自己发现。
func TestFallbackMatchesRipgrep(t *testing.T) {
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

	ctx := context.Background()
	re := regexp.MustCompile("needle")

	fallback, err := grepTree(ctx, dir, re, "")
	if err != nil {
		t.Fatalf("grepTree: %v", err)
	}
	viaRG, available, err := searchWithRipgrep(ctx, dir, "needle", "", false)
	if err != nil {
		t.Fatalf("rg: %v", err)
	}
	if !available {
		t.Fatal("rg 应当可用")
	}

	if normalizeHits(fallback) != normalizeHits(viaRG) {
		t.Fatalf("两条路径结果不一致\nrg:\n%s\nfallback:\n%s", viaRG, fallback)
	}
}

// normalizeHits 把结果行排序去空白，便于比较集合而非顺序。
//
// 两条路径的遍历顺序不同（rg 并行扫描），但内容必须一致。
func normalizeHits(out string) string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lines = append(lines, trimmed)
	}
	// 简单插入排序即可，结果集很小。
	for i := 1; i < len(lines); i++ {
		for j := i; j > 0 && lines[j] < lines[j-1]; j-- {
			lines[j], lines[j-1] = lines[j-1], lines[j]
		}
	}
	return strings.Join(lines, "\n")
}

// TestSearchWithRipgrepReportsUnavailable 验证没装 rg 时明确报告不可用。
//
// 返回 (…, false, nil) 而不是 error：装不装 rg 是用户的自由，
// 调用方应当无提示地走兜底，而不是报错。
func TestSearchWithRipgrepReportsUnavailable(t *testing.T) {
	if hasRipgrep() {
		t.Skip("本机装了 rg，无法验证「不可用」分支")
	}
	dir := t.TempDir()
	_, available, err := searchWithRipgrep(context.Background(), dir, "x", "", false)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if available {
		t.Fatal("没装 rg 时应报告不可用")
	}
}
