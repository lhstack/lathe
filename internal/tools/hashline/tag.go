// Package hashline 实现行锚定的编辑契约（移植自 PI-Desktop 的 ADR 0087）。
//
// 核心主张只有一句：Edit 只命名**位置**并给出新内容，绝不要求模型复述
// 已有字节。旧契约里 old_string 必须逐字重现原文，一次缩进或空格的偏差就
// 让整次调用报废；而模型流式输出大段 old_string 时 JSON 本身也更容易损坏。
//
// 三个不变量按顺序校验，全部通过才允许写盘：
//
//  1. 版本：模型给出的 tag 必须哈希当前盘上的文件；
//  2. 出处：编辑锚定的每一行都必须曾经展示给这个会话；
//  3. 确定性：一次 op 必须解析到唯一的跨度，歧义一律拒绝，绝不「择优」。
package hashline

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode/utf16"
)

const (
	// MaxLineChars 是单行展示上限：超出部分裁掉，也不计入「已见行」。
	//
	// 被裁剪的行没有完整展示过，而它的尾巴正是盲目修改会伤到的地方，
	// 所以裁掉就必须同时把它从 seen_lines 里排除。
	MaxLineChars = 16384
	// MaxSingleFileBytes 是快照保留正文的上限。超过它仍然计算 tag，
	// 只是不保留文本：此时无法做漂移恢复，但版本校验照常成立。
	MaxSingleFileBytes = 2 * 1024 * 1024
)

// LineEnding 是写回时要还原的行尾风格。
type LineEnding int

const (
	// LineEndingLF 表示 \n。
	LineEndingLF LineEnding = iota
	// LineEndingCRLF 表示 \r\n。
	LineEndingCRLF
)

var (
	utf8BOM   = []byte{0xEF, 0xBB, 0xBF}
	utf16LEBO = []byte{0xFF, 0xFE}
	utf16BEBO = []byte{0xFE, 0xFF}
)

// NormalizedFile 是规范化后的文件：正文统一成 LF、去掉 BOM，
// 同时保留还原所需的原始编码信息。Edit 写回时必须还原字节序、BOM 与行尾，
// 否则「改一行」会顺带把整个文件的换行风格翻掉。
type NormalizedFile struct {
	// Text 是 LF 规范化、已去 BOM 的正文；原始行尾空白原样保留。
	Text string
	// Ending 是原始行尾风格。
	Ending LineEnding
	// BOM 表示原文带 UTF-8 BOM。
	BOM bool
	// UTF16 非 nil 表示原文是带 BOM 的 UTF-16：true 为小端，false 为大端。
	//
	// 用指针是因为三态：普通 UTF-8（nil）、LE、BE。
	UTF16 *bool
}

// NormalizeFile 把原始字节规范化为 NormalizedFile。
func NormalizeFile(raw []byte) NormalizedFile {
	bom, decoded, endian := decodeBytes(raw)
	ending := detectEnding(decoded)
	return NormalizedFile{
		Text:   ToLF(decoded),
		Ending: ending,
		BOM:    bom,
		UTF16:  endian,
	}
}

// decodeBytes 处理 BOM 与 UTF-16 解码。
//
// UTF-16 必须在检查二进制特征**之前**解码：PowerShell 日志里的零字节是
// 正常编码产物，按普通文本判会被误杀成「二进制文件」。
func decodeBytes(raw []byte) (bom bool, text string, endian *bool) {
	if bytes.HasPrefix(raw, utf16LEBO) {
		little := true
		return false, decodeUTF16(raw[2:], little), &little
	}
	if bytes.HasPrefix(raw, utf16BEBO) {
		little := false
		return false, decodeUTF16(raw[2:], little), &little
	}
	hasBOM := bytes.HasPrefix(raw, utf8BOM)
	body := raw
	if hasBOM {
		body = raw[len(utf8BOM):]
	}
	// 非法 UTF-8 用替换符收敛：tag 必须对同一份字节稳定，
	// 而保留原始非法字节会让后续的字符串操作产生不同结果。
	return hasBOM, strings.ToValidUTF8(string(body), "\uFFFD"), nil
}

// decodeUTF16 按指定的字节序解码。
func decodeUTF16(body []byte, little bool) string {
	units := make([]uint16, 0, len(body)/2)
	for index := 0; index+1 < len(body); index += 2 {
		if little {
			units = append(units, uint16(body[index])|uint16(body[index+1])<<8)
			continue
		}
		units = append(units, uint16(body[index])<<8|uint16(body[index+1]))
	}
	return strings.ToValidUTF8(string(utf16.Decode(units)), "\uFFFD")
}

// detectEnding 判断主导行尾风格。
func detectEnding(text string) LineEnding {
	crlf := strings.Count(text, "\r\n")
	lfOnly := strings.Count(text, "\n") - crlf
	if crlf > lfOnly {
		return LineEndingCRLF
	}
	return LineEndingLF
}

// ToLF 把任意行尾统一成 LF。
func ToLF(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

// SplitLines 按 LF 切行。
//
// 终止换行只用来结束前一行，本身不是可寻址内容，因此末尾的空元素要丢掉。
func SplitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// JoinLines 按 LF 拼回文本，trailingNewline 决定是否补终止换行。
func JoinLines(lines []string, trailingNewline bool) string {
	if len(lines) == 0 {
		if trailingNewline {
			return "\n"
		}
		return ""
	}
	out := strings.Join(lines, "\n")
	if trailingNewline {
		out += "\n"
	}
	return out
}

// hashInput 生成哈希输入：每行去掉行尾的 [ \t\r]，再按 LF 连接。
//
// 这一步只作用于**哈希输入**，不改文件内容。它让 CRLF 文件与「展示时
// 抹掉了行尾空白」的视图算出同一个 tag，否则盘上的字节与屏幕上的内容
// 会永远对不上。
func hashInput(lfText string) string {
	if lfText == "" {
		return ""
	}
	lines := strings.Split(lfText, "\n")
	for index, line := range lines {
		lines[index] = strings.TrimRight(line, " \t\r")
	}
	return strings.Join(lines, "\n")
}

// TagOfText 计算整文件指纹：4 位大写十六进制。
//
//	tag(text) = uppercase_hex_4( low_16_bits( sha256( hashInput(text) ) ) )
//
// 65536 个取值必然会碰撞，所以 tag 只是**索引，不是身份**：任何可能导致
// 写坏文件的判断（出处校验、漂移恢复、路径恢复）都必须再比对全文或
// 周边上下文，光凭 tag 相等从不授权写盘。把两份不同文本合成一个 tag，
// 会把一份文本展示过的行挂到另一份内容上——那是 16 位 tag 唯一能造成
// 真实损失的方式。
func TagOfText(lfText string) string {
	sum := sha256.Sum256([]byte(hashInput(lfText)))
	low := uint16(sum[30])<<8 | uint16(sum[31])
	return fmt.Sprintf("%04X", low)
}

// EncodeBytes 按规范化文件记录的原始编码还原字节。
func EncodeBytes(file NormalizedFile) []byte {
	body := file.Text
	if file.Ending == LineEndingCRLF {
		body = strings.ReplaceAll(body, "\n", "\r\n")
	}
	if file.UTF16 != nil {
		return encodeUTF16(body, *file.UTF16)
	}
	if !file.BOM {
		return []byte(body)
	}
	out := make([]byte, 0, len(utf8BOM)+len(body))
	out = append(out, utf8BOM...)
	return append(out, body...)
}

// encodeUTF16 按字节序编码并补 BOM。
func encodeUTF16(body string, little bool) []byte {
	units := utf16.Encode([]rune(body))
	out := make([]byte, 0, 2+len(units)*2)
	if little {
		out = append(out, utf16LEBO...)
	} else {
		out = append(out, utf16BEBO...)
	}
	for _, unit := range units {
		if little {
			out = append(out, byte(unit), byte(unit>>8))
			continue
		}
		out = append(out, byte(unit>>8), byte(unit))
	}
	return out
}

// LooksBinary 判断字节看起来是不是二进制内容。
func LooksBinary(raw []byte) bool {
	if bytes.HasPrefix(raw, utf16LEBO) {
		return looksInvalidUTF16(raw[2:], true)
	}
	if bytes.HasPrefix(raw, utf16BEBO) {
		return looksInvalidUTF16(raw[2:], false)
	}
	sample := raw
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	nonPrintable := 0
	for _, item := range sample {
		if item < 9 || (item > 13 && item < 32) {
			nonPrintable++
		}
	}
	return nonPrintable*10 > len(sample)*3
}

// looksInvalidUTF16 判断 UTF-16 载荷里有没有解码失败或零字符。
func looksInvalidUTF16(body []byte, little bool) bool {
	if len(body)%2 != 0 {
		return true
	}
	units := make([]uint16, 0, len(body)/2)
	for index := 0; index+1 < len(body); index += 2 {
		if little {
			units = append(units, uint16(body[index])|uint16(body[index+1])<<8)
			continue
		}
		units = append(units, uint16(body[index])<<8|uint16(body[index+1]))
	}
	for _, char := range utf16.Decode(units) {
		if char == 0 || char == '\uFFFD' {
			return true
		}
	}
	return false
}

// SectionHeader 渲染内容头 `[path#TAG]`。
func SectionHeader(path, tag string) string {
	return "[" + path + "#" + tag + "]"
}

// ParseSectionHeader 解析 `[path#TAG]`，tag 必须恰好 4 位十六进制。
func ParseSectionHeader(line string) (path, tag string, ok bool) {
	line = strings.TrimRight(line, "\r\n")
	inner, found := strings.CutPrefix(line, "[")
	if !found {
		return "", "", false
	}
	inner, found = strings.CutSuffix(inner, "]")
	if !found {
		return "", "", false
	}
	path, tag, found = strings.Cut(inner, "#")
	if !found || len(tag) != 4 {
		return "", "", false
	}
	for _, item := range []byte(tag) {
		if !isASCIIHex(item) {
			return "", "", false
		}
	}
	return path, tag, true
}

// isASCIIHex 判断是否为十六进制字符。
func isASCIIHex(item byte) bool {
	switch {
	case item >= '0' && item <= '9':
		return true
	case item >= 'a' && item <= 'f':
		return true
	case item >= 'A' && item <= 'F':
		return true
	}
	return false
}

// stripLinePrefix 剥掉 read 输出的 `N:` 行号前缀。
func stripLinePrefix(line string) (string, bool) {
	prefix, rest, found := strings.Cut(line, ":")
	if !found || prefix == "" {
		return "", false
	}
	for _, item := range []byte(prefix) {
		if item < '0' || item > '9' {
			return "", false
		}
	}
	return rest, true
}

// StripWriteMarkup 剥掉粘贴进来的 read 窗口标记（`[path#TAG]` 头 + `N:` 行号）。
//
// read 的输出现在带行号，所以这不再是「顺手帮个忙」，而是 write 的必需品：
// 模型直接复制一段 read 结果当 content 是最常见的用法。
func StripWriteMarkup(content string) string {
	trailingNewline := strings.HasSuffix(content, "\n")
	lines := strings.Split(content, "\n")
	if trailingNewline {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return content
	}
	start := 0
	if _, _, ok := ParseSectionHeader(lines[0]); ok {
		start = 1
	}
	if start == 0 {
		return content
	}
	stripped := make([]string, 0, len(lines)-start)
	for _, line := range lines[start:] {
		if rest, ok := stripLinePrefix(line); ok {
			stripped = append(stripped, rest)
			continue
		}
		stripped = append(stripped, line)
	}
	return JoinLines(stripped, trailingNewline)
}
