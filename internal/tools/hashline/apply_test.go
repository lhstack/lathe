package hashline

import (
	"strings"
	"testing"
)

// applyTest 用给定 bytes 与 ops 执行一次编辑（无会话快照）。
func applyTest(t *testing.T, bytes []byte, ops string) (string, *Error) {
	t.Helper()
	file := NormalizeFile(bytes)
	result, err := ApplyEdit("f.txt", "/ws/f.txt", TagOfText(file.Text), ops, bytes, "", nil)
	if err != nil {
		return "", err
	}
	return result.File.Text, nil
}

// TestApplyReplacesRangeAndAppends 守主路径。
func TestApplyReplacesRangeAndAppends(t *testing.T) {
	got, err := applyTest(t, []byte("one\ntwo\nthree\n"), "PUT 2.=2:\n+TWO\nPUT >$:\n+four\n")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got != "one\nTWO\nthree\nfour\n" {
		t.Fatalf("text = %q", got)
	}
}

// TestApplyInsertsBeforeAndAfter 守缺口定位符。
func TestApplyInsertsBeforeAndAfter(t *testing.T) {
	got, err := applyTest(t, []byte("b\nc\n"), "PUT <1:\n+a\nPUT >2:\n+d\n")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got != "a\nb\nc\nd\n" {
		t.Fatalf("text = %q", got)
	}
}

// TestApplyCutDeletesRange 守删除。
func TestApplyCutDeletesRange(t *testing.T) {
	got, err := applyTest(t, []byte("a\nb\nc\nd\n"), "CUT 2.=3\n")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got != "a\nd\n" {
		t.Fatalf("text = %q", got)
	}
}

// TestApplyNoOpIsError 守「应用后没变化不是成功」。
func TestApplyNoOpIsError(t *testing.T) {
	_, err := applyTest(t, []byte("same\n"), "PUT 1.=1:\n+same\n")
	if err == nil || err.Code != CodeNoChange {
		t.Fatalf("err = %v, want EDIT_NO_CHANGE", err)
	}
}

// TestApplyRejectsOverlappingRanges 守重叠加重叠即拒绝。
func TestApplyRejectsOverlappingRanges(t *testing.T) {
	_, err := applyTest(t, []byte("a\nb\nc\n"), "PUT 1.=2:\n+x\n+y\nCUT 2.=3\n")
	if err == nil || err.Code != CodeRangeInvalid {
		t.Fatalf("err = %v, want EDIT_RANGE_INVALID", err)
	}
}

// TestApplyRejectsStaleTagUnlessTail 守「过期 tag 只在头尾位置稳定时放行」。
func TestApplyRejectsStaleTagUnlessTail(t *testing.T) {
	bytes := []byte("a\nb\n")
	_, err := ApplyEdit("f.txt", "/ws/f.txt", "0000", "PUT 1.=1:\n+A\n", bytes, "", nil)
	if err == nil {
		t.Fatal("中间行的过期 tag 必须拒绝")
	}

	result, tailErr := ApplyEdit("f.txt", "/ws/f.txt", "0000", "PUT >$:\n+c\n", bytes, "", nil)
	if tailErr != nil {
		t.Fatalf("末尾追加应放行: %v", tailErr)
	}
	if result.File.Text != "a\nb\nc\n" {
		t.Fatalf("text = %q", result.File.Text)
	}
	if len(result.Warnings) == 0 {
		t.Fatal("应在结果里警告 tag 已过期")
	}
}

// TestApplyRejectsUnseenThenMerges 守出处校验与「完整回显后原样重试可成功」。
func TestApplyRejectsUnseenThenMerges(t *testing.T) {
	store := NewStore()
	bytes := []byte("a\nb\nc\nd\n")
	file := NormalizeFile(bytes)
	tag := TagOfText(file.Text)
	store.Record("s", "/ws/f.txt", file, tag, map[int]bool{1: true, 2: true})

	_, err := ApplyEdit("f.txt", "/ws/f.txt", tag, "PUT 3.=3:\n+C\n", bytes, "s", store)
	if err == nil || err.Code != CodeLinesUnseen {
		t.Fatalf("err = %v, want EDIT_LINES_UNSEEN", err)
	}
	if merged, _ := err.Extra["merged"].(bool); !merged {
		t.Fatal("完整回显应标记 merged")
	}

	// 同一个 tag 原样重试必须成功：回显的内容本身就是「已经看见了」的证明。
	result, retryErr := ApplyEdit("f.txt", "/ws/f.txt", tag, "PUT 3.=3:\n+C\n", bytes, "s", store)
	if retryErr != nil {
		t.Fatalf("重试应成功: %v", retryErr)
	}
	if result.File.Text != "a\nb\nC\nd\n" {
		t.Fatalf("text = %q", result.File.Text)
	}
}

// TestApplyTagUnknown vs mismatch 守两种过期 tag 的错误码不同。
func TestApplyDistinguishesUnknownTagFromMismatch(t *testing.T) {
	store := NewStore()
	file := NormalizeFile([]byte("a\nb\n"))
	tag := TagOfText(file.Text)
	store.Record("s", "/ws/f.txt", file, tag, map[int]bool{1: true, 2: true})

	_, mismatch := ApplyEdit("f.txt", "/ws/f.txt", tag, "PUT 1.=1:\n+A\n", []byte("a\nB\n"), "s", store)
	if mismatch == nil || mismatch.Code != CodeTagMismatch {
		t.Fatalf("err = %v, want EDIT_TAG_MISMATCH", mismatch)
	}

	_, unknown := ApplyEdit("f.txt", "/ws/f.txt", "0000", "PUT 1.=1:\n+A\n", []byte("a\nb\n"), "other", store)
	if unknown == nil || unknown.Code != CodeTagUnknown {
		t.Fatalf("err = %v, want EDIT_TAG_UNKNOWN", unknown)
	}
}

// TestApplyRejectsBlockLocator 守块定位符显式拒绝（不做近似猜测）。
func TestApplyRejectsBlockLocator(t *testing.T) {
	file := NormalizeFile([]byte("func a() {\n}\n"))
	_, err := ApplyEdit("f.txt", "/ws/f.txt", TagOfText(file.Text), "PUT 1*:\n+x\n", []byte("func a() {\n}\n"), "", nil)
	if err == nil || err.Code != CodeBlockUnresolved {
		t.Fatalf("err = %v, want EDIT_BLOCK_UNRESOLVED", err)
	}
}

// TestApplyPreservesTrailingNewline 守「不因改一行改掉终止换行」。
func TestApplyPreservesTrailingNewline(t *testing.T) {
	withoutNewline, err := applyTest(t, []byte("a\nb"), "PUT 2.=2:\n+B\n")
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if withoutNewline != "a\nB" {
		t.Fatalf("text = %q, want 无终止换行", withoutNewline)
	}
}

// TestApplyRegisterCutAndPaste 守命名寄存器的跨调用搬运。
func TestApplyRegisterCutAndPaste(t *testing.T) {
	store := NewStore()
	bytes := []byte("head\nfunc a() {\n}\ntail\n")
	file := NormalizeFile(bytes)
	tag := TagOfText(file.Text)
	store.Record("s", "/ws/f.txt", file, tag, map[int]bool{1: true, 2: true, 3: true, 4: true})

	// 先捕获第 2–3 行到 @fn。
	first, err := ApplyEdit("f.txt", "/ws/f.txt", tag, "CUT 2.=3 @fn\n", bytes, "s", store)
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	if first.File.Text != "head\ntail\n" {
		t.Fatalf("text = %q", first.File.Text)
	}

	// 再把寄存器粘到末尾。
	secondBytes := EncodeBytes(first.File)
	second, secondErr := ApplyEdit("f.txt", "/ws/f.txt", first.Tag, "PUT >$ @fn\n", secondBytes, "s", store)
	if secondErr != nil {
		t.Fatalf("paste: %v", secondErr)
	}
	if second.File.Text != "head\ntail\nfunc a() {\n}\n" {
		t.Fatalf("text = %q", second.File.Text)
	}
}

// TestLegacyReplaceOpsLowersToRange 守旧契约降级成行锚定 op。
func TestLegacyReplaceOpsLowersToRange(t *testing.T) {
	text := "keep\ntarget\nkeep\n"
	ops := LegacyReplaceOps(text, strings.Index(text, "target"), "target", "done")
	if !strings.HasPrefix(ops, "PUT 2.=2:") {
		t.Fatalf("ops = %q, want PUT 2.=2:", ops)
	}
	if !strings.Contains(ops, "+done") {
		t.Fatalf("ops = %q, want +done 行", ops)
	}
}

// TestLegacyReplaceOpsHandlesMidLineMatch 守「匹配落在行中间」。
func TestLegacyReplaceOpsHandlesMidLineMatch(t *testing.T) {
	text := "value := 1\n"
	ops := LegacyReplaceOps(text, strings.Index(text, "1"), "1", "2")
	if !strings.Contains(ops, "+value := 2") {
		t.Fatalf("ops = %q, want 整行替换", ops)
	}
}

// TestLegacyReplaceOpsReturnsEmptyWhenUnchanged 守「没变化就没有 op」。
func TestLegacyReplaceOpsReturnsEmptyWhenUnchanged(t *testing.T) {
	if got := LegacyReplaceOps("same\n", 0, "same", "same"); got != "" {
		t.Fatalf("ops = %q, want 空串", got)
	}
}

// TestRecordPostWriteMarksAllLinesSeen 守「写过的内容紧接着能改」。
func TestRecordPostWriteMarksAllLinesSeen(t *testing.T) {
	store := NewStore()
	file := NormalizeFile([]byte("a\nb\nc\n"))
	tag := TagOfText(file.Text)
	RecordPostWrite(store, "s", "/ws/f.txt", file, tag)

	snap, found := store.LatestMatchingText("s", "/ws/f.txt", file.Text)
	if !found {
		t.Fatal("应能查到快照")
	}
	for line := 1; line <= 3; line++ {
		if !snap.SeenLines[line] {
			t.Fatalf("seen = %v, 缺少第 %d 行", snap.SeenLines, line)
		}
	}
}
