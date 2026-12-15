package hashline

import (
	"fmt"
	"strconv"
	"strings"
)

// 操作载荷上限，与 PI 的 parse.rs 一致。
const (
	// MaxOpsBytes 是 ops 字段的字节上限。
	MaxOpsBytes = 256 * 1024
	// MaxOpsPerCall 是单次调用允许的 op 数量上限。
	MaxOpsPerCall = 200
	// MaxRegisterLines 是单个寄存器捕获的行数上限。
	MaxRegisterLines = 4096
	// MaxRegisterBytes 是单个寄存器捕获的字节上限。
	MaxRegisterBytes = 1024 * 1024
)

// opGuidance 是所有语法错误都会带上的修法提示。
//
// 模型只有这一条线索：错误文本必须直接说出正确的写法，
// 否则它会在同一处语法上反复试错。
const opGuidance = "替换用 `PUT N.=M:` 加 `+内容` 行，删除用 `CUT N.=M`，" +
	"插入用 `PUT <N:` 或 `PUT >N:`"

// LocatorKind 是定位符的种类。
type LocatorKind int

const (
	// LocatorRange 是闭区间 `N.=M`。
	LocatorRange LocatorKind = iota
	// LocatorBlock 是从第 N 行开始的语法块 `N*`。
	LocatorBlock
	// LocatorBefore 是第 N 行之前的缺口 `<N`。
	LocatorBefore
	// LocatorAfter 是第 N 行之后的缺口 `>N`。
	LocatorAfter
	// LocatorEnd 是文件末尾 `>$`。
	LocatorEnd
	// LocatorAfterBlock 是第 N 行块结束之后的缺口 `>N*`。
	LocatorAfterBlock
)

// Locator 是一次编辑指向的位置。
type Locator struct {
	Kind LocatorKind
	// Start 与 End 对区间有效；其余种类只用 Start（LocatorEnd 不用）。
	Start int
	End   int
}

// OpKind 是操作的种类。
type OpKind int

const (
	// OpPut 是写入（替换、插入或寄存器粘贴）。
	OpPut OpKind = iota
	// OpCut 是删除并捕获。
	OpCut
	// OpRem 是删除整个文件。
	OpRem
	// OpMv 是移动/重命名。
	OpMv
)

// Op 是一条解析后的操作。
type Op struct {
	Kind OpKind
	// Locator 只在 OpPut 与 OpCut 上有效。
	Locator Locator
	// Body 是 `+` 行去掉前缀后的最终内容。
	Body []string
	// Register 是命名寄存器名（不含 @）；空串表示没有。
	Register string
	// Dest 只在 OpMv 上有效。
	Dest string
}

// ParsedOps 是一次解析的结果。
type ParsedOps struct {
	// HeaderPath 与 HeaderTag 来自 ops 可选的 `[path#TAG]` 首行。
	HeaderPath string
	HeaderTag  string
	// Ops 是按出现顺序排列的操作。
	Ops []Op
}

// Error 是带错误码的工具错误。
//
// 错误码的作用是让调用方分类处理：可恢复的（换 tag 重试）与不可恢复的
// （语法错误）必须能被区分，否则界面只能把两者混成一条「失败了」。
type Error struct {
	Code    string
	Message string
	// Extra 是附加结构化信息，随工具结果一起回传。
	Extra map[string]any
}

// Error 实现 error 接口。
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// newError 构造一个错误。
func newError(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// withExtra 附加结构化信息。
func (e *Error) withExtra(extra map[string]any) *Error {
	e.Extra = extra
	return e
}

// 错误码常量。与 PI 的 §11 保持一致，便于模型学到固定的修法。
const (
	// CodeParseFailed 表示语法错误（表头缺失、body 行位置错误等）。
	CodeParseFailed = "EDIT_PARSE_FAILED"
	// CodeRangeInvalid 表示区间非法（反向、越界、重叠、锚点重复）。
	CodeRangeInvalid = "EDIT_RANGE_INVALID"
	// CodeTagRequired 表示 tag 缺失或不是 4 位十六进制。
	CodeTagRequired = "EDIT_TAG_REQUIRED"
	// CodeTagMismatch 表示 tag 哈希不上当前文件，且恢复未成立。
	CodeTagMismatch = "EDIT_TAG_MISMATCH"
	// CodeTagUnknown 表示 tag 格式正确但本会话没记录过这个内容。
	CodeTagUnknown = "EDIT_TAG_UNKNOWN"
	// CodeLinesUnseen 表示锚点落在从未展示过的行上。
	CodeLinesUnseen = "EDIT_LINES_UNSEEN"
	// CodeBlockUnresolved 表示 `N*` 无法解析。
	CodeBlockUnresolved = "EDIT_BLOCK_UNRESOLVED"
	// CodeRegisterEmpty 表示从空寄存器粘贴。
	CodeRegisterEmpty = "EDIT_REGISTER_EMPTY"
	// CodeRegisterAmbiguous 表示匿名粘贴时有多于一次待粘贴捕获。
	CodeRegisterAmbiguous = "EDIT_REGISTER_AMBIGUOUS"
	// CodeNoChange 表示应用后文本与原文一致。
	CodeNoChange = "EDIT_NO_CHANGE"
	// CodeLegacyMatchFailed 表示旧契约的 old_string 未命中或不唯一。
	CodeLegacyMatchFailed = "EDIT_LEGACY_MATCH_FAILED"
	// CodeAmplificationLimit 表示展开后的 IR 行数超限。
	CodeAmplificationLimit = "EDIT_AMPLIFICATION_LIMIT"
)

// ParseOps 解析 ops 载荷。
func ParseOps(source string) (*ParsedOps, *Error) {
	if len(source) > MaxOpsBytes {
		return nil, newError(CodeParseFailed, "ops 超过 %d 字节上限，请拆分后分批修改", MaxOpsBytes)
	}
	lines := SplitLines(source)
	parsed := &ParsedOps{}
	index := 0
	if len(lines) > 0 {
		if path, tag, ok := ParseSectionHeader(lines[0]); ok {
			parsed.HeaderPath = path
			parsed.HeaderTag = strings.ToUpper(tag)
			index = 1
		}
	}

	for index < len(lines) {
		raw := lines[index]
		if strings.TrimSpace(raw) == "" {
			index++
			continue
		}
		if strings.HasPrefix(raw, "+") || strings.HasPrefix(raw, "-") {
			return nil, newError(CodeParseFailed,
				"第 %d 行是没有表头的 body/上下文行「%s」：`+内容` 行必须跟在 `PUT N.=M:` 之后，单独一个 `+` 表示空行",
				index+1, raw)
		}
		op, colon, err := parseHeader(raw)
		if err != nil {
			return nil, err
		}
		index++

		if op.Kind != OpPut {
			if colon {
				return nil, newError(CodeParseFailed, "CUT/REM/MV 不接受 body 行，请去掉行尾的冒号")
			}
			parsed.Ops = append(parsed.Ops, op)
			continue
		}

		if colon {
			if op.Register != "" {
				return nil, newError(CodeParseFailed, "寄存器粘贴不接受 body 行，请去掉行尾的冒号")
			}
			body, next := readBody(lines, index)
			if len(body) == 0 {
				return nil, newError(CodeParseFailed,
					"带冒号的 PUT 至少需要一行 `+` 内容；要删除请用 CUT")
			}
			op.Body = body
			index = next
			parsed.Ops = append(parsed.Ops, op)
			continue
		}

		if op.Register == "" {
			if nextLineStartsWithPlus(lines, index) {
				return nil, newError(CodeParseFailed,
					"PUT 表头「%s」在 `+` 内容行之前缺少结尾冒号，应写成「%s:」", raw, raw)
			}
			return nil, newError(CodeParseFailed,
				"不带 body 的 PUT 只能用于寄存器粘贴（形如 `PUT <1 @name`）")
		}
		parsed.Ops = append(parsed.Ops, op)
	}

	if len(parsed.Ops) == 0 {
		return nil, newError(CodeParseFailed, "ops 为空：至少需要一条 PUT、CUT、REM 或 MV")
	}
	if len(parsed.Ops) > MaxOpsPerCall {
		return nil, newError(CodeParseFailed, "ops 超过 %d 条操作上限，请拆分后分批修改", MaxOpsPerCall)
	}
	return parsed, nil
}

// readBody 收集连续的 `+` 行。
func readBody(lines []string, index int) ([]string, int) {
	var body []string
	for index < len(lines) {
		rest, ok := strings.CutPrefix(lines[index], "+")
		if !ok {
			break
		}
		body = append(body, rest)
		index++
	}
	return body, index
}

// nextLineStartsWithPlus 判断后面第一个非空行是否以 + 开头。
func nextLineStartsWithPlus(lines []string, index int) bool {
	for _, line := range lines[index:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		return strings.HasPrefix(line, "+")
	}
	return false
}

// parseHeader 解析一行表头，返回操作与是否带结尾冒号。
func parseHeader(raw string) (Op, bool, *Error) {
	line := strings.TrimRight(raw, "\r")
	colon := strings.HasSuffix(line, ":")
	core := line
	if colon {
		core = strings.TrimRight(line[:len(line)-1], " ")
	} else {
		core = strings.TrimRight(line, " ")
	}

	fields := strings.Fields(core)
	if len(fields) == 0 {
		return Op{}, false, newError(CodeParseFailed, "操作表头为空")
	}

	switch fields[0] {
	case "PUT":
		return parsePutHeader(raw, fields, colon)
	case "CUT":
		return parseCutHeader(raw, fields, colon)
	case "REM":
		if colon {
			return Op{}, false, newError(CodeParseFailed, "REM 不接受 body 行，请去掉冒号")
		}
		if len(fields) > 1 {
			return Op{}, false, newError(CodeParseFailed, "REM 不接受参数")
		}
		return Op{Kind: OpRem}, false, nil
	case "MV":
		return parseMvHeader(core, colon)
	}

	if fields[0] == "@@" {
		return Op{}, false, newError(CodeParseFailed,
			"unified-diff 的 hunk 头不是合法的 Edit ops；%s", opGuidance)
	}
	return Op{}, false, newError(CodeParseFailed,
		"未知操作「%s」：只支持 PUT、CUT、REM、MV；%s", fields[0], opGuidance)
}

// parsePutHeader 解析 PUT 表头。
func parsePutHeader(raw string, fields []string, colon bool) (Op, bool, *Error) {
	if len(fields) < 2 {
		return Op{}, false, newError(CodeParseFailed, "PUT 缺少定位符；%s", opGuidance)
	}
	locator, err := parseLocator(fields[1])
	if err != nil {
		return Op{}, false, err
	}
	op := Op{Kind: OpPut, Locator: locator}
	if len(fields) > 2 {
		register, regErr := parseRegister(fields[2])
		if regErr != nil {
			return Op{}, false, regErr
		}
		op.Register = register
	}
	if len(fields) > 3 {
		return Op{}, false, newError(CodeParseFailed, "PUT 表头里有无法识别的多余内容：%s", raw)
	}
	return op, colon, nil
}

// parseCutHeader 解析 CUT 表头。
func parseCutHeader(raw string, fields []string, colon bool) (Op, bool, *Error) {
	if colon {
		return Op{}, false, newError(CodeParseFailed,
			"CUT 不接受 body；删除用 `CUT N.=M`，替换用 `PUT N.=M:` 加 `+内容` 行")
	}
	if len(fields) < 2 {
		return Op{}, false, newError(CodeParseFailed, "CUT 缺少定位符；%s", opGuidance)
	}
	locator, err := parseLocator(fields[1])
	if err != nil {
		return Op{}, false, err
	}
	op := Op{Kind: OpCut, Locator: locator}
	if len(fields) > 2 {
		register, regErr := parseRegister(fields[2])
		if regErr != nil {
			return Op{}, false, regErr
		}
		op.Register = register
	}
	if len(fields) > 3 {
		return Op{}, false, newError(CodeParseFailed, "CUT 表头里有无法识别的多余内容：%s", raw)
	}
	if locator.Kind != LocatorRange && locator.Kind != LocatorBlock {
		return Op{}, false, newError(CodeParseFailed,
			"CUT 需要区间（N.=M）或语法块（N*）定位符；%s", opGuidance)
	}
	return op, false, nil
}

// parseMvHeader 解析 MV 表头。
func parseMvHeader(core string, colon bool) (Op, bool, *Error) {
	if colon {
		return Op{}, false, newError(CodeParseFailed, "MV 不接受 body 行，请去掉冒号")
	}
	dest := strings.TrimSpace(strings.TrimPrefix(core, "MV"))
	if dest == "" {
		return Op{}, false, newError(CodeParseFailed, "MV 缺少目标路径")
	}
	return Op{Kind: OpMv, Dest: unquoteDest(dest)}, false, nil
}

// unquoteDest 去掉目标路径两侧的引号。
func unquoteDest(raw string) string {
	if len(raw) < 2 {
		return raw
	}
	first, last := raw[0], raw[len(raw)-1]
	if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
		return raw[1 : len(raw)-1]
	}
	return raw
}

// parseLocator 解析定位符。
func parseLocator(raw string) (Locator, *Error) {
	if raw == ">$" {
		return Locator{Kind: LocatorEnd}, nil
	}
	if rest, ok := strings.CutPrefix(raw, "<"); ok {
		line, err := parseLine(rest)
		if err != nil {
			return Locator{}, err
		}
		return Locator{Kind: LocatorBefore, Start: line}, nil
	}
	if rest, ok := strings.CutPrefix(raw, ">"); ok {
		if lineRaw, ok := strings.CutSuffix(rest, "*"); ok {
			line, err := parseLine(lineRaw)
			if err != nil {
				return Locator{}, err
			}
			return Locator{Kind: LocatorAfterBlock, Start: line}, nil
		}
		line, err := parseLine(rest)
		if err != nil {
			return Locator{}, err
		}
		return Locator{Kind: LocatorAfter, Start: line}, nil
	}
	if lineRaw, ok := strings.CutSuffix(raw, "*"); ok {
		line, err := parseLine(lineRaw)
		if err != nil {
			return Locator{}, err
		}
		return Locator{Kind: LocatorBlock, Start: line}, nil
	}
	if startRaw, endRaw, ok := strings.Cut(raw, ".="); ok {
		start, err := parseLine(startRaw)
		if err != nil {
			return Locator{}, err
		}
		end, err := parseLine(endRaw)
		if err != nil {
			return Locator{}, err
		}
		if start > end {
			return Locator{}, newError(CodeRangeInvalid, "区间反了：%d.=%d", start, end)
		}
		return Locator{Kind: LocatorRange, Start: start, End: end}, nil
	}
	return Locator{}, newError(CodeParseFailed,
		"定位符「%s」无效：应为 N.=M、N*、<N、>N、>$ 或 >N*；%s", raw, opGuidance)
}

// parseLine 解析行号：正整数且不能有前导零。
func parseLine(raw string) (int, *Error) {
	if raw == "" {
		return 0, newError(CodeParseFailed, "行号不能为空")
	}
	if strings.HasPrefix(raw, "0") || !isAllDigits(raw) {
		return 0, newError(CodeParseFailed, "行号必须是正整数，收到「%s」", raw)
	}
	line, err := strconv.Atoi(raw)
	if err != nil {
		return 0, newError(CodeParseFailed, "行号超出范围：%s", raw)
	}
	return line, nil
}

// isAllDigits 判断是否全是十进制数字。
func isAllDigits(raw string) bool {
	for _, item := range []byte(raw) {
		if item < '0' || item > '9' {
			return false
		}
	}
	return raw != ""
}

// isAllHex 判断是否全是十六进制字符。
func isAllHex(raw string) bool {
	if raw == "" {
		return false
	}
	for _, item := range []byte(raw) {
		if !isASCIIHex(item) {
			return false
		}
	}
	return true
}

// parseRegister 解析寄存器名（必须带 @ 前缀）。
func parseRegister(raw string) (string, *Error) {
	name, ok := strings.CutPrefix(raw, "@")
	if !ok {
		return "", newError(CodeParseFailed, "寄存器必须以 @ 开头，收到「%s」", raw)
	}
	if name == "" || len(name) > 32 || !isRegisterName(name) {
		return "", newError(CodeParseFailed, "寄存器名「%s」无效：只允许字母、数字、下划线与连字符，最长 32 字符", raw)
	}
	return name, nil
}

// isRegisterName 判断寄存器名是否合法。
func isRegisterName(name string) bool {
	for index := 0; index < len(name); index++ {
		item := name[index]
		switch {
		case item >= 'a' && item <= 'z', item >= 'A' && item <= 'Z', item >= '0' && item <= '9':
		case item == '_' || item == '-':
		default:
			return false
		}
	}
	return true
}
