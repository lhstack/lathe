package hashline

import (
	"os"
)

// RecordGrepFile 为一次 grep 命中的文件铸造 tag，并按命中行登记出处。
//
// 语义对齐 PI 的 record_grep_file / attach_tags：
//   - 先真实读一遍盘上的文件再算 tag，不用「搜索结果里的行」拼内容；
//   - 看起来是二进制内容的文件返回 false，不铸造（拿二进制算出的 tag
//     对不上任何一次 read，模型也会被引到一个不可能编辑的文件上）；
//   - seenLines 为 nil 表示「没有出处记录」（跳过出处校验），
//     非 nil 空集合表示「一行都没看过」（任何锚点都会被拒绝）。
//
// 后者是 filesWithMatches / count 两种输出模式的正常形态：tag 能用来说明
// 「你看到的是哪一版」，但没用正文，改之前必须真去 read。
func RecordGrepFile(store *Store, sessionID, canonicalPath string, seenLines map[int]bool) (string, bool) {
	raw, err := os.ReadFile(canonicalPath)
	if err != nil {
		return "", false
	}
	if LooksBinary(raw) {
		return "", false
	}
	file := NormalizeFile(raw)
	tag := TagOfText(file.Text)
	if store != nil && sessionID != "" {
		store.Record(sessionID, canonicalPath, file, tag, seenLines)
	}
	return tag, true
}
