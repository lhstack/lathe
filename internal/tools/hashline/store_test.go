package hashline

import "testing"

// TestStoreUnionsSeenLinesOnSameText 守「同一版本被读两次要合并已见行」。
func TestStoreUnionsSeenLinesOnSameText(t *testing.T) {
	store := NewStore()
	file := NormalizeFile([]byte("a\nb\nc\n"))
	tag := TagOfText(file.Text)
	store.Record("s", "/ws/f.txt", file, tag, map[int]bool{1: true, 2: true})
	store.Record("s", "/ws/f.txt", file, tag, map[int]bool{2: true, 3: true})

	snap, found := store.LatestMatchingText("s", "/ws/f.txt", file.Text)
	if !found {
		t.Fatal("应能查到快照")
	}
	for _, line := range []int{1, 2, 3} {
		if !snap.SeenLines[line] {
			t.Fatalf("seen = %v, 缺少第 %d 行", snap.SeenLines, line)
		}
	}
}

// TestStoreDoesNotFuseDistinctTextUnderOneTag 守「tag 只是索引，不是身份」。
//
// 两份不同文本碰巧同 tag 必须是两份快照：合成一份会把 A 展示过的行
// 挂到 B 的内容上，那是 16 位 tag 唯一能造成真实损失的路径。
func TestStoreDoesNotFuseDistinctTextUnderOneTag(t *testing.T) {
	store := NewStore()
	first := NormalizeFile([]byte("first\n"))
	second := NormalizeFile([]byte("second\n"))
	store.Record("s", "/ws/f.txt", first, "ABCD", map[int]bool{1: true})
	store.Record("s", "/ws/f.txt", second, "ABCD", map[int]bool{1: true})

	firstSnap, ok := store.LatestMatchingText("s", "/ws/f.txt", first.Text)
	if !ok || firstSnap.Text != first.Text {
		t.Fatal("同 tag 不同文本必须各自保留一份")
	}
}

// TestDropSessionForgetsSnapshots 守会话隔离。
func TestDropSessionForgetsSnapshots(t *testing.T) {
	store := NewStore()
	file := NormalizeFile([]byte("x\n"))
	tag := TagOfText(file.Text)
	store.Record("s", "/ws/f.txt", file, tag, map[int]bool{1: true})
	store.DropSession("s")
	if _, found := store.LookupTag("s", "/ws/f.txt", tag); found {
		t.Fatal("会话被删除后不应还能查到快照")
	}
}

// TestRecordKeepsNilAndEmptySeenLinesApart 守 nil（未知）与空集合（没看过）不可合并。
func TestRecordKeepsNilAndEmptySeenLinesApart(t *testing.T) {
	store := NewStore()
	file := NormalizeFile([]byte("a\n"))
	tag := TagOfText(file.Text)
	store.Record("s", "/ws/f.txt", file, tag, nil)

	snap, found := store.LatestMatchingText("s", "/ws/f.txt", file.Text)
	if !found {
		t.Fatal("应能查到快照")
	}
	if snap.SeenLines != nil {
		t.Fatalf("seen = %v, want nil（无出处记录）", snap.SeenLines)
	}

	store.Record("s", "/ws/g.txt", file, tag, map[int]bool{})
	empty, found := store.LatestMatchingText("s", "/ws/g.txt", file.Text)
	if !found {
		t.Fatal("应能查到快照")
	}
	if empty.SeenLines == nil || len(empty.SeenLines) != 0 {
		t.Fatalf("seen = %v, want 空集合（一行都没看过）", empty.SeenLines)
	}
}

// TestNamedRegisterRoundTrips 守命名寄存器。
func TestNamedRegisterRoundTrips(t *testing.T) {
	store := NewStore()
	store.PutRegister("s", "fn", []string{"func a() {", "}"})
	register, found := store.GetRegister("s", "fn")
	if !found {
		t.Fatal("应能取到寄存器")
	}
	if len(register.Lines) != 2 || register.Lines[0] != "func a() {" {
		t.Fatalf("lines = %q", register.Lines)
	}
	if _, found := store.GetRegister("other", "fn"); found {
		t.Fatal("寄存器必须按会话隔离")
	}
}
