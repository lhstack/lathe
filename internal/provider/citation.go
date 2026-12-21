package provider

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

var citationID = regexp.MustCompile(`^turn[0-9]+[a-z]+[0-9]+$`)

// 部分网关给引用或候选页附带原始 ID。不能用数组下标、标题或 URL 猜测 ID。
func explicitRef(obj gjson.Result) string {
	for _, field := range []string{"ref_id", "source_id", "id"} {
		id := obj.Get(field).String()
		if len(id) <= 64 && citationID.MatchString(id) {
			return id
		}
	}
	return ""
}

// start_index/end_index 相对于单个文本块。流式只留半枚标记和合法 ID 的位置，
// 不为查找引用额外缓存整段回复；越界或无法确认的标注只保留来源卡片。
type citationText struct {
	offset  int64
	pending []rune
	spans   map[[2]int64]string // [start, end)（Unicode 字符）→ 引用 ID
}

func (t *citationText) append(delta string) {
	if len(t.pending) == 0 && !strings.ContainsRune(delta, '\ue200') {
		t.offset += int64(utf8.RuneCountInString(delta))
		return
	}
	for _, ch := range delta {
		t.offset++
		switch {
		case ch == '\ue200':
			t.pending = append(t.pending[:0], ch)
		case len(t.pending) == 0:
			continue
		case ch == '\ue201':
			t.indexMarker()
			t.pending = t.pending[:0]
		case ch == '\n' || ch == '\r' || len(t.pending) >= 4096:
			t.pending = t.pending[:0]
		default:
			t.pending = append(t.pending, ch)
		}
	}
}

func (t *citationText) indexMarker() {
	const prefix = "\ue200cite\ue202"
	ids, ok := strings.CutPrefix(string(t.pending), prefix)
	if !ok || len(t.spans) >= 1024 {
		return
	}
	start := t.offset - int64(len(t.pending)) - 1
	pos := start + int64(utf8.RuneCountInString(prefix))
	for id := range strings.SplitSeq(ids, "\ue202") {
		end := pos + int64(utf8.RuneCountInString(id))
		if len(id) <= 64 && citationID.MatchString(id) {
			if t.spans == nil {
				t.spans = make(map[[2]int64]string)
			}
			t.spans[[2]int64{pos, end}] = id
			// 整枚标记对应多个 ID 时，不能把同一个 URL 分配给它们。
			if ids == id {
				t.spans[[2]int64{start, t.offset}] = id
			}
		}
		pos = end + 1
	}
}

func (t *citationText) ref(annotation gjson.Result) string {
	if id := explicitRef(annotation); id != "" {
		return id
	}
	start, end := annotation.Get("start_index"), annotation.Get("end_index")
	if t == nil || start.Type != gjson.Number || end.Type != gjson.Number {
		return ""
	}
	// 兼容末位下标和右开区间两种 end_index。
	i, j := start.Int(), end.Int()
	if id := t.spans[[2]int64{i, j}]; id != "" {
		return id
	}
	return t.spans[[2]int64{i, j + 1}]
}
