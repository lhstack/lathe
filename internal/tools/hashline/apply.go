package hashline

import (
	"bytes"
	"sort"
	"strings"
)

// 应用阶段的上限与阈值。
const (
	// MaxIRLines 是展开后中间表示的行数上限，挡住放大攻击。
	MaxIRLines = 100000
	// unseenRevealLines 是一次拒绝里最多回显的未见行数。
	unseenRevealLines = 40
	// unseenRevealChars 是回显时单行的字符上限。
	unseenRevealChars = 512
)

// headAnchor 与 eofAnchor 是文件头尾的虚拟锚点，不参与出处校验。
const (
	headAnchor = 0
	eofAnchor  = -1
)

// Plan 是把 ops 下推到原始行号之后得到的扁平计划。
//
// 所有位置都基于**原始快照**计算一次，因此没有任何 op 会观察到另一个
// op 的效果。多行替换会分解成「每条 body 一次 insert」+「每个被消费行
// 一次 delete」，而不是就地按顺序改文本。
type Plan struct {
	// Inserts 的键是 0 起的「插入到第几行之前」下标，len 表示追加到末尾。
	Inserts map[int][]string
	// Deletes 是 1 起的待删除原始行号。
	Deletes map[int]bool
	// Anchors 是出处校验要看的锚点集合。
	Anchors map[int]bool
	// Rem 表示删除整个文件。
	Rem bool
	// Mv 是移动目标路径，空串表示不移动。
	Mv string
}

// EditResult 是一次成功编辑的结果。
type EditResult struct {
	// File 是应用后的规范化文件，写回时按它还原编码。
	File NormalizedFile
	// Tag 是应用后的整文件指纹。
	Tag string
	// Warnings 是需要回传给模型的非致命提示。
	Warnings []string
	// OpsEcho 是实际生效的 op 回显，让写错定位符的锚点可见。
	OpsEcho []string
	// DeleteFile 表示这次调用要删除文件。
	DeleteFile bool
	// MovedTo 是移动后的目标路径（已解析前的原始值）。
	MovedTo string
}

// ApplyEdit 执行一次行锚定编辑。
//
// sessionID 与 store 可以为空：没有会话快照时只做版本校验，
// 出处校验整条跳过（与 PI 的 seen_lines == nil 语义一致）。
func ApplyEdit(
	displayPath, canonicalPath, tag, opsSource string,
	liveBytes []byte,
	sessionID string,
	store *Store,
) (EditResult, *Error) {
	if len(tag) != 4 || !isAllHex(tag) {
		return EditResult{}, newError(CodeTagRequired,
			"tag 必须是最近一次 read、grep、write 或 edit 结果里的 4 位十六进制；没有 tag 就无法证明改的是刚看到的那一版")
	}
	expected := strings.ToUpper(tag)

	parsed, parseErr := ParseOps(opsSource)
	if parseErr != nil {
		return EditResult{}, parseErr
	}
	if parsed.HeaderPath != "" && parsed.HeaderTag != "" {
		if parsed.HeaderPath != displayPath || parsed.HeaderTag != expected {
			return EditResult{}, newError("INVALID_ARGUMENT",
				"ops 首行表头 [%s#%s] 与参数 path=%s tag=%s 不一致：两处写法不同说明已经弄不清在改哪个文件了",
				parsed.HeaderPath, parsed.HeaderTag, displayPath, expected)
		}
	}

	live := NormalizeFile(liveBytes)
	// 展示时允许替换非法字节，编辑前必须验证编码和行尾可以无损往返。
	if !bytes.Equal(EncodeBytes(live), liveBytes) {
		return EditResult{}, newError("INVALID_ARGUMENT", "不能无损写回文件，请先确认编码并转换为统一换行的 UTF-8 或带 BOM 的 UTF-16")
	}
	liveTag := TagOfText(live.Text)
	liveLines := SplitLines(live.Text)
	trailingNewline := strings.HasSuffix(live.Text, "\n")

	if err := expandRegisters(parsed, liveLines, sessionID, store); err != nil {
		return EditResult{}, err
	}
	plan, lowerErr := lower(parsed, len(liveLines))
	if lowerErr != nil {
		return EditResult{}, lowerErr
	}

	var warnings []string
	if liveTag != expected {
		if positionStable(parsed) {
			warnings = append(warnings, "tag "+expected+" 已过期，但改动只落在文件头或末尾，已按当前内容应用；当前 tag 是 "+liveTag)
		} else {
			return EditResult{}, staleTagError(canonicalPath, displayPath, expected, liveTag, plan, sessionID, store)
		}
	} else if err := checkLiveProvenance(liveLines, live, liveTag, plan, canonicalPath, sessionID, store); err != nil {
		return EditResult{}, err
	}

	if plan.Rem {
		return EditResult{
			File:       live,
			Tag:        expected,
			Warnings:   warnings,
			OpsEcho:    echoOps(parsed),
			DeleteFile: true,
		}, nil
	}

	nextLines := applyPlan(liveLines, plan)
	nextText := buildNextText(liveLines, nextLines, trailingNewline)
	if nextText == live.Text && plan.Mv == "" {
		return EditResult{}, newError(CodeNoChange,
			"应用后文本与原文件完全相同：区间的起止应该只圈住真正要改的行，纯插入请用缺口定位符（PUT <N: / PUT >N: / PUT >$:）")
	}

	nextFile := NormalizedFile{
		Text:   nextText,
		Ending: live.Ending,
		BOM:    live.BOM,
		UTF16:  live.UTF16,
	}
	return EditResult{
		File:     nextFile,
		Tag:      TagOfText(nextText),
		Warnings: warnings,
		OpsEcho:  echoOps(parsed),
		MovedTo:  plan.Mv,
	}, nil
}

// buildNextText 把应用后的行拼回文本。
//
// 空文件被插入内容时补一个终止换行（否则新内容连行都没有）；
// 其余情况沿用原文件的终止换行约定。
func buildNextText(liveLines, nextLines []string, trailingNewline bool) string {
	if len(liveLines) == 0 {
		return JoinLines(nextLines, len(nextLines) > 0)
	}
	return JoinLines(nextLines, trailingNewline)
}

// staleTagError 构造 tag 不匹配的错误。
//
// 分两档：本会话根本没记录过这个 tag 是 EDIT_TAG_UNKNOWN（模型拿了个
// 别处的 tag），记录过但盘上已经不同是 EDIT_TAG_MISMATCH（文件被改过）。
// 两者的修法不同，混成一条会让模型不知道该重新读还是该换 tag。
func staleTagError(
	canonicalPath, displayPath, expected, liveTag string,
	plan *Plan,
	sessionID string,
	store *Store,
) *Error {
	extra := map[string]any{"liveTag": liveTag, "expectedTag": expected}
	if _, found := store.LookupTag(sessionID, canonicalPath, expected); !found {
		return newError(CodeTagUnknown,
			"tag %s 格式正确，但本会话没有为 %s 记录过这份内容；请 read 该文件后用当前 tag %s 重试",
			expected, displayPath, liveTag).withExtra(extra)
	}
	extra["anchors"] = provenanceAnchors(plan)
	return newError(CodeTagMismatch,
		"tag %s 与盘上文件不符（当前 tag 是 %s）：文件已被改动，请 read %s 后用当前 tag 重试",
		expected, liveTag, displayPath).withExtra(extra)
}

// checkLiveProvenance 校验出处：锚定的行必须都曾完整展示给这个会话。
func checkLiveProvenance(
	liveLines []string,
	live NormalizedFile,
	liveTag string,
	plan *Plan,
	canonicalPath, sessionID string,
	store *Store,
) *Error {
	if store == nil || sessionID == "" {
		return nil
	}
	snapshot, found := store.LatestMatchingText(sessionID, canonicalPath, live.Text)
	if !found {
		// 没有可用的出处记录：整条跳过，退化成只做版本校验。
		return nil
	}
	unseen, merged, err := checkProvenance(liveLines, plan, snapshot.SeenLines)
	if err != nil && merged {
		// 回显覆盖了**全部**未见锚点且都是全宽时，把那些行并入 seen_lines：
		// 错误信息里的内容本身就是「模型已经看见这些行」的证明，
		// 因此原样重试同一个 tag 应当成功。
		revealed := make(map[int]bool, len(unseen))
		for _, line := range unseen {
			revealed[line] = true
		}
		store.MergeSeenLines(sessionID, canonicalPath, live.Text, revealed)
	}
	return err
}

// expandRegisters 把命名寄存器粘贴展开成 body 行。
//
// 匿名寄存器在 PI 的当前实现里只有 CUT 捕获、没有粘贴路径
// （colonless PUT 必须带 @name），因此这里只处理命名寄存器。
func expandRegisters(parsed *ParsedOps, lines []string, sessionID string, store *Store) *Error {
	for index := range parsed.Ops {
		op := &parsed.Ops[index]
		if op.Kind == OpCut && op.Register != "" {
			captured, err := captureRange(lines, op.Locator)
			if err != nil {
				return err
			}
			if err := validateCapture(captured); err != nil {
				return err
			}
			if store == nil || sessionID == "" {
				return newError(CodeRegisterEmpty,
					"命名寄存器 @%s 需要会话快照存储，当前会话没有可用的存储", op.Register)
			}
			store.PutRegister(sessionID, op.Register, captured)
			continue
		}
		if op.Kind != OpPut || op.Register == "" {
			continue
		}
		if store == nil || sessionID == "" {
			return newError(CodeRegisterEmpty, "寄存器 @%s 是空的：请先用 CUT 捕获到它", op.Register)
		}
		register, found := store.GetRegister(sessionID, op.Register)
		if !found {
			return newError(CodeRegisterEmpty, "寄存器 @%s 是空的：请先用 CUT 捕获到它", op.Register)
		}
		op.Body = append([]string(nil), register.Lines...)
		op.Register = ""
	}
	return nil
}

// captureRange 取出区间内的原始行用于寄存器捕获。
func captureRange(lines []string, locator Locator) ([]string, *Error) {
	if locator.Kind != LocatorRange {
		return nil, nil
	}
	if locator.Start > len(lines) || locator.End > len(lines) {
		return nil, nil
	}
	return append([]string(nil), lines[locator.Start-1:locator.End]...), nil
}

// validateCapture 校验寄存器捕获的体积上限。
func validateCapture(lines []string) *Error {
	if len(lines) > MaxRegisterLines {
		return newError(CodeRangeInvalid, "CUT 捕获超过 %d 行上限", MaxRegisterLines)
	}
	total := 0
	for _, line := range lines {
		total += len(line) + 1
	}
	if total > MaxRegisterBytes {
		return newError(CodeRangeInvalid, "CUT 捕获超过 %d 字节上限", MaxRegisterBytes)
	}
	return nil
}

// lower 把解析结果下推成扁平计划。
func lower(parsed *ParsedOps, lineCount int) (*Plan, *Error) {
	plan := &Plan{
		Inserts: make(map[int][]string),
		Deletes: make(map[int]bool),
		Anchors: make(map[int]bool),
	}
	occupiedDeletes := make(map[int]bool)
	occupiedInserts := make(map[int]bool)
	irLines := 0

	for _, op := range parsed.Ops {
		switch op.Kind {
		case OpRem:
			if plan.Rem {
				return nil, newError(CodeRangeInvalid, "同一次调用里出现了重复的 REM")
			}
			plan.Rem = true
		case OpMv:
			if plan.Mv != "" {
				return nil, newError(CodeRangeInvalid, "同一次调用里出现了重复的 MV")
			}
			plan.Mv = op.Dest
		case OpPut:
			if isBlockLocator(op.Locator) {
				return nil, blockUnresolved(op.Locator)
			}
			if op.Register != "" && len(op.Body) > 0 {
				return nil, newError(CodeParseFailed, "寄存器粘贴不接受 body 行")
			}
			var err *Error
			irLines, err = bumpIR(irLines, len(op.Body))
			if err != nil {
				return nil, err
			}
			if err := claimPut(plan, op, lineCount, occupiedDeletes, occupiedInserts); err != nil {
				return nil, err
			}
		case OpCut:
			if isBlockLocator(op.Locator) {
				return nil, blockUnresolved(op.Locator)
			}
			if op.Locator.Kind != LocatorRange {
				return nil, newError(CodeParseFailed, "CUT 需要区间（N.=M）或语法块（N*）")
			}
			if err := claimRange(occupiedDeletes, op.Locator.Start, op.Locator.End, lineCount); err != nil {
				return nil, err
			}
			var err *Error
			irLines, err = bumpIR(irLines, op.Locator.End-op.Locator.Start+1)
			if err != nil {
				return nil, err
			}
			for line := op.Locator.Start; line <= op.Locator.End; line++ {
				plan.Deletes[line] = true
				plan.Anchors[line] = true
			}
		}
	}

	if plan.Rem && plan.Mv != "" {
		return nil, newError(CodeRangeInvalid, "REM 与 MV 不能放在同一次 Edit 调用里")
	}
	if plan.Rem && (len(plan.Inserts) > 0 || len(plan.Deletes) > 0) {
		return nil, newError(CodeRangeInvalid, "REM 不能与 PUT 或 CUT 同时使用")
	}
	return plan, nil
}

// claimPut 把一条 PUT 落到 inserts/deletes 上。
func claimPut(
	plan *Plan,
	op Op,
	lineCount int,
	occupiedDeletes, occupiedInserts map[int]bool,
) *Error {
	switch op.Locator.Kind {
	case LocatorRange:
		if err := claimRange(occupiedDeletes, op.Locator.Start, op.Locator.End, lineCount); err != nil {
			return err
		}
		for line := op.Locator.Start; line <= op.Locator.End; line++ {
			plan.Deletes[line] = true
			plan.Anchors[line] = true
		}
		at := op.Locator.Start - 1
		if err := claimInsert(occupiedInserts, at); err != nil {
			return err
		}
		plan.Inserts[at] = append(plan.Inserts[at], op.Body...)
	case LocatorBefore:
		if err := validateLine(op.Locator.Start, lineCount); err != nil {
			return err
		}
		if op.Locator.Start == 1 {
			plan.Anchors[headAnchor] = true
		} else {
			plan.Anchors[op.Locator.Start] = true
		}
		at := op.Locator.Start - 1
		if err := claimInsert(occupiedInserts, at); err != nil {
			return err
		}
		plan.Inserts[at] = append(plan.Inserts[at], op.Body...)
	case LocatorAfter:
		if err := validateLine(op.Locator.Start, lineCount); err != nil {
			return err
		}
		plan.Anchors[op.Locator.Start] = true
		at := op.Locator.Start
		if err := claimInsert(occupiedInserts, at); err != nil {
			return err
		}
		plan.Inserts[at] = append(plan.Inserts[at], op.Body...)
	case LocatorEnd:
		plan.Anchors[eofAnchor] = true
		if err := claimInsert(occupiedInserts, lineCount); err != nil {
			return err
		}
		plan.Inserts[lineCount] = append(plan.Inserts[lineCount], op.Body...)
	}
	return nil
}

// bumpIR 累加中间表示行数并检查上限。
func bumpIR(current, add int) (int, *Error) {
	next := current + add
	if next > MaxIRLines {
		return 0, newError(CodeAmplificationLimit, "展开后超过 %d 行中间表示上限", MaxIRLines)
	}
	return next, nil
}

// blockUnresolved 构造「语法块无法解析」的错误。
//
// 本项目不做 tree-sitter 块解析，与 PI 的当前实现一致：直接拒绝并
// 点明可用的替代写法，绝不近似猜测块的范围。
func blockUnresolved(locator Locator) *Error {
	return newError(CodeBlockUnresolved,
		"语法块定位符「%d*」在当前实现里不可解析：请改用具体区间 `PUT %d.=%d:` 或缺口定位符",
		locator.Start, locator.Start, locator.Start)
}

// isBlockLocator 判断是否为块定位符。
func isBlockLocator(locator Locator) bool {
	return locator.Kind == LocatorBlock || locator.Kind == LocatorAfterBlock
}

// validateLine 校验行号在文件范围内。
func validateLine(line, lineCount int) *Error {
	if lineCount == 0 {
		if line == 1 {
			return nil
		}
		return newError(CodeRangeInvalid, "文件是空的，第 %d 行越界", line)
	}
	if line < 1 || line > lineCount {
		return newError(CodeRangeInvalid, "第 %d 行越界（文件共 %d 行）", line, lineCount)
	}
	return nil
}

// claimRange 占用一个区间，重叠或重复锚点直接拒绝。
func claimRange(occupied map[int]bool, start, end, lineCount int) *Error {
	if err := validateLine(start, lineCount); err != nil {
		return err
	}
	if err := validateLine(end, lineCount); err != nil {
		return err
	}
	for line := start; line <= end; line++ {
		if occupied[line] {
			return newError(CodeRangeInvalid, "第 %d 行被多个操作同时锚定（区间重叠或重复）", line)
		}
		occupied[line] = true
	}
	return nil
}

// claimInsert 占用一个插入缺口。
func claimInsert(occupied map[int]bool, at int) *Error {
	if occupied[at] {
		return newError(CodeRangeInvalid, "有两个操作指向同一个插入位置（下标 %d）", at)
	}
	occupied[at] = true
	return nil
}

// applyPlan 按计划重建行列表。
func applyPlan(lines []string, plan *Plan) []string {
	out := make([]string, 0, len(lines)+len(plan.Inserts))
	for index, line := range lines {
		if inserted, ok := plan.Inserts[index]; ok {
			out = append(out, inserted...)
		}
		if !plan.Deletes[index+1] {
			out = append(out, line)
		}
	}
	if inserted, ok := plan.Inserts[len(lines)]; ok {
		out = append(out, inserted...)
	}
	return out
}

// positionStable 判断所有 op 是否只落在文件头或末尾。
//
// 这类改动不会被内容漂移挪走位置，因此旧 tag 不致命：
// 直接把内容 append 到末尾或插到第一行之前，语义与 tag 无关。
func positionStable(parsed *ParsedOps) bool {
	for _, op := range parsed.Ops {
		switch op.Kind {
		case OpPut:
			if op.Locator.Kind == LocatorEnd {
				continue
			}
			if op.Locator.Kind == LocatorBefore && op.Locator.Start == 1 {
				continue
			}
			return false
		default: // REM、MV 和未来新操作均不可豁免版本检查。
			return false
		}
	}
	return true
}

// provenanceAnchors 返回要校验的真实行号（去掉头尾虚拟锚点）。
func provenanceAnchors(plan *Plan) []int {
	anchors := make([]int, 0, len(plan.Anchors))
	for anchor := range plan.Anchors {
		if anchor == headAnchor || anchor == eofAnchor {
			continue
		}
		anchors = append(anchors, anchor)
	}
	sort.Ints(anchors)
	return anchors
}

// checkProvenance 校验锚定的行都曾完整展示过。
//
// 返回未见行列表与「回显是否完整」标记：后者为真时调用方要把这些行
// 并入 seen_lines，让原样重试成功。
func checkProvenance(liveLines []string, plan *Plan, seen map[int]bool) ([]int, bool, *Error) {
	if seen == nil {
		// nil 表示「没有出处记录」，跳过校验而不是失败关闭。
		return nil, false, nil
	}
	var unseen []int
	for _, anchor := range provenanceAnchors(plan) {
		if !seen[anchor] {
			unseen = append(unseen, anchor)
		}
	}
	if len(unseen) == 0 {
		return nil, false, nil
	}

	truncatedCount := len(unseen) > unseenRevealLines
	reveal := unseen
	if truncatedCount {
		reveal = unseen[:unseenRevealLines]
	}
	widthTruncated := false
	rows := make([]map[string]any, 0, len(reveal))
	for _, line := range reveal {
		text := ""
		if line-1 < len(liveLines) {
			text = liveLines[line-1]
		}
		shown, clipped := clipReveal(text)
		if clipped {
			widthTruncated = true
		}
		rows = append(rows, map[string]any{"line": line, "text": shown, "clipped": clipped})
	}

	complete := !truncatedCount && !widthTruncated
	extra := map[string]any{
		"unseenLines":     rows,
		"unseenCount":     len(unseen),
		"revealTruncated": !complete,
	}
	if complete {
		extra["merged"] = true
		return unseen, true, newError(CodeLinesUnseen,
			"锚点指向从未展示过的行（%s）。当前内容已内联在 unseenLines 里，"+
				"确认无误后原样重试同一个 tag 即可", joinInts(unseen)).withExtra(extra)
	}
	return unseen, false, newError(CodeLinesUnseen,
		"锚点指向 %d 行从未展示过的内容，回显已按上限截断：请 read 该区间后再改", len(unseen)).withExtra(extra)
}

// clipReveal 把回显行裁到上限。
func clipReveal(text string) (string, bool) {
	runes := []rune(text)
	if len(runes) <= unseenRevealChars {
		return text, false
	}
	return string(runes[:unseenRevealChars]), true
}

// joinInts 把行号列表拼成「1, 2, 3」。
func joinInts(values []int) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, itoa(value))
	}
	return strings.Join(parts, ", ")
}

// itoa 转换正整数为字符串。
func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	position := len(digits)
	for value > 0 {
		position--
		digits[position] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[position:])
}

// echoOps 回显实际解析出的操作，让错锚点可见而非静默应用。
func echoOps(parsed *ParsedOps) []string {
	out := make([]string, 0, len(parsed.Ops))
	for _, op := range parsed.Ops {
		switch op.Kind {
		case OpPut:
			out = append(out, "PUT "+locatorEcho(op.Locator))
		case OpCut:
			out = append(out, "CUT "+locatorEcho(op.Locator))
		case OpRem:
			out = append(out, "REM")
		case OpMv:
			out = append(out, "MV "+op.Dest)
		}
	}
	return out
}

// locatorEcho 把定位符渲染回文本形式。
func locatorEcho(locator Locator) string {
	switch locator.Kind {
	case LocatorRange:
		return itoa(locator.Start) + ".=" + itoa(locator.End) + ":"
	case LocatorBlock:
		return itoa(locator.Start) + "*:"
	case LocatorBefore:
		return "<" + itoa(locator.Start) + ":"
	case LocatorAfter:
		return ">" + itoa(locator.Start) + ":"
	case LocatorEnd:
		return ">$:"
	case LocatorAfterBlock:
		return ">" + itoa(locator.Start) + "*:"
	}
	return ""
}

// RecordPostWrite 把写入后的内容记录为「全部行已见」。
//
// 内容是本次会话自己写下去的，因此每一行都算展示过：
// 紧接着的一次 Edit 不需要先 read 一遍。
func RecordPostWrite(store *Store, sessionID, canonicalPath string, file NormalizedFile, tag string) {
	if store == nil || sessionID == "" {
		return
	}
	count := len(SplitLines(file.Text))
	seen := make(map[int]bool, count)
	for line := 1; line <= count; line++ {
		seen[line] = true
	}
	store.Record(sessionID, canonicalPath, file, tag, seen)
}

// CanonicalKey 把路径规范成快照存储的键。
//
// 统一用正斜杠：Windows 上同一个文件可能以 `D:\a\b` 与 `D:/a/b` 两种
// 拼写出现，键不一致会让快照分成两份，tag 就查不到了。
func CanonicalKey(path string) string {
	return strings.ReplaceAll(path, `\`, "/")
}

// LegacyReplaceOps 把旧契约的 old_string/new_string 降级成一条行锚定 op。
//
// 匹配的起点或终点都可能落在行中间，因此这里按「前后相同的行」求公共
// 前后缀，只锚定真正变化的那几行；替换前后没有任何变化时返回空串。
func LegacyReplaceOps(text string, start int, old, new string) string {
	replaced := text[:start] + new + text[start+len(old):]
	oldLines := SplitLines(text)
	newLines := SplitLines(replaced)

	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	oldEnd := len(oldLines) - suffix
	newSpan := newLines[prefix : len(newLines)-suffix]

	var builder strings.Builder
	switch {
	case prefix == oldEnd:
		if len(newSpan) == 0 {
			return ""
		}
		if prefix == 0 {
			builder.WriteString("PUT <1:\n")
		} else {
			builder.WriteString("PUT >" + itoa(prefix) + ":\n")
		}
	case len(newSpan) == 0:
		return "CUT " + itoa(prefix+1) + ".=" + itoa(oldEnd) + "\n"
	default:
		builder.WriteString("PUT " + itoa(prefix+1) + ".=" + itoa(oldEnd) + ":\n")
	}
	for _, line := range newSpan {
		builder.WriteByte('+')
		builder.WriteString(line)
		builder.WriteByte('\n')
	}
	return builder.String()
}
