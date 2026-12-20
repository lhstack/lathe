package hashline

import (
	"sync"
	"time"
)

// 快照存储的上限，全部来自 PI 的 spec 18 §4.4 实测取值。
const (
	// maxPathsPerSession 是单会话保留的路径数，超出按 LRU 淘汰最冷的。
	maxPathsPerSession = 64
	// maxVersionsPerPath 是单路径保留的历史版本数。
	maxVersionsPerPath = 4
	// maxRetainedBytes 是单会话保留正文的总字节上限。
	maxRetainedBytes = 8 * 1024 * 1024
	// maxNamedRegisters 是单会话命名寄存器的数量上限。
	maxNamedRegisters = 16
)

// Snapshot 是一个被记录过的文件版本。
//
// Text 只有 Retained 为真时才有内容：超过单文件上限的文件仍然算得出 tag、
// 仍然能做版本校验，只是无法做漂移恢复。
type Snapshot struct {
	// Text 是规范化后的全文（LF、无 BOM）。
	Text string
	// Tag 是整文件指纹。
	Tag string
	// RecordedAt 用于 LRU 排序。
	RecordedAt time.Time
	// SeenLines 记录真正完整展示给会话的行号（1 起）。
	//
	// nil 表示「没有出处记录」，此时出处校验整条跳过而不是失败关闭：
	// 外部铸造的或已淘汰的 tag 因此退化成只做版本校验。
	// 空集合表示「一行都没看过」，此时任何锚点都会被拒绝。
	// 这两者的区别是刻意保留的，不得合并。
	SeenLines map[int]bool
	// Retained 表示正文被保留下来了。
	Retained bool
}

// Register 是命名寄存器捕获的内容。
type Register struct {
	Lines []string
}

// pathHistory 是单个路径的版本历史，新版本在前。
type pathHistory struct {
	versions []Snapshot
}

// sessionData 是单会话的全部快照与寄存器。
type sessionData struct {
	paths         map[string]*pathHistory
	lru           []string
	registers     map[string]Register
	registerLRU   []string
	retainedBytes int
}

// Store 是进程内的会话快照存储。
//
// 它只活在内存里，从不落库：上一次运行留下的 tag 必然不被识别，
// 于是正确地逼迫模型重新 read 一次。淘汰也是安全的——丢掉快照只会
// 丢掉「从漂移里恢复」和「校验出处」这两件事，两者都退化成拒绝或警告，
// 绝不会退化成一次错误的写入。
type Store struct {
	mu       sync.Mutex
	sessions map[string]*sessionData
}

// NewStore 构造一个空的快照存储。
func NewStore() *Store {
	return &Store{sessions: make(map[string]*sessionData)}
}

// DropSession 丢弃某个会话的全部状态。
func (s *Store) DropSession(sessionID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sessionID)
}

// InvalidatePath 丢弃某个路径的历史（删除或移动文件后调用）。
func (s *Store) InvalidatePath(sessionID, canonicalPath string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		return
	}
	history, ok := session.paths[canonicalPath]
	if !ok {
		return
	}
	for _, snap := range history.versions {
		if snap.Retained {
			session.retainedBytes -= len(snap.Text)
		}
	}
	delete(session.paths, canonicalPath)
	session.lru = removeString(session.lru, canonicalPath)
}

// Record 记录一个版本并返回 tag。
//
// seenLines 语义：nil 表示「不知道」、非 nil 空集合表示「一行都没看过」。
// tag 完全相同且全文也完全相同的版本会被提升到头部并合并 seenLines；
// 只比对 tag 会把两份不同文本合成一份，那正是造成错行写入的路径。
func (s *Store) Record(sessionID, canonicalPath string, file NormalizedFile, tag string, seenLines map[int]bool) string {
	if s == nil {
		return tag
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	session, ok := s.sessions[sessionID]
	if !ok {
		session = &sessionData{
			paths:     make(map[string]*pathHistory),
			registers: make(map[string]Register),
		}
		s.sessions[sessionID] = session
	}
	session.touchPath(canonicalPath)

	history, ok := session.paths[canonicalPath]
	if !ok {
		history = &pathHistory{}
		session.paths[canonicalPath] = history
	}

	if index := findSnapshot(history.versions, tag, file.Text); index >= 0 {
		existing := &history.versions[index]
		existing.RecordedAt = time.Now()
		switch {
		case existing.SeenLines == nil && seenLines != nil:
			existing.SeenLines = copyLineSet(seenLines)
		case existing.SeenLines != nil && seenLines != nil:
			mergeLineSet(existing.SeenLines, seenLines)
		}
		return tag
	}

	retained := len(file.Text) <= MaxSingleFileBytes
	snapshot := Snapshot{
		Tag:        tag,
		RecordedAt: time.Now(),
		SeenLines:  copyLineSet(seenLines),
		Retained:   retained,
	}
	if retained {
		snapshot.Text = file.Text
		session.retainedBytes += len(snapshot.Text)
	}
	history.versions = append([]Snapshot{snapshot}, history.versions...)
	for len(history.versions) > maxVersionsPerPath {
		dropped := history.versions[len(history.versions)-1]
		history.versions = history.versions[:len(history.versions)-1]
		if dropped.Retained {
			session.retainedBytes -= len(dropped.Text)
		}
	}
	session.evictWhileOver()
	return tag
}

// LatestMatchingText 找出正文与给定文本完全相同的保留快照（最近的一个）。
func (s *Store) LatestMatchingText(sessionID, canonicalPath, text string) (Snapshot, bool) {
	if s == nil {
		return Snapshot{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		return Snapshot{}, false
	}
	history, ok := session.paths[canonicalPath]
	if !ok {
		return Snapshot{}, false
	}
	for _, snap := range history.versions {
		if snap.Retained && snap.Text == text {
			snap.SeenLines = copyLineSet(snap.SeenLines)
			return snap, true
		}
	}
	return Snapshot{}, false
}

// LookupTag 按 tag 找出最近记录的匹配版本。
func (s *Store) LookupTag(sessionID, canonicalPath, tag string) (Snapshot, bool) {
	if s == nil {
		return Snapshot{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		return Snapshot{}, false
	}
	history, ok := session.paths[canonicalPath]
	if !ok {
		return Snapshot{}, false
	}
	for _, snap := range history.versions {
		if equalFoldASCII(snap.Tag, tag) {
			snap.SeenLines = copyLineSet(snap.SeenLines)
			return snap, true
		}
	}
	return Snapshot{}, false
}

// MergeSeenLines 把已经完整展示过的行并入快照的 seenLines。
func (s *Store) MergeSeenLines(sessionID, canonicalPath, text string, extra map[int]bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		return
	}
	history, ok := session.paths[canonicalPath]
	if !ok {
		return
	}
	for index := range history.versions {
		snap := &history.versions[index]
		if !snap.Retained || snap.Text != text {
			continue
		}
		if snap.SeenLines == nil {
			snap.SeenLines = copyLineSet(extra)
			return
		}
		mergeLineSet(snap.SeenLines, extra)
		return
	}
}

// PutRegister 写入命名寄存器，超出上限按 LRU 淘汰。
func (s *Store) PutRegister(sessionID, name string, lines []string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		session = &sessionData{
			paths:     make(map[string]*pathHistory),
			registers: make(map[string]Register),
		}
		s.sessions[sessionID] = session
	}
	session.registerLRU = append(removeString(session.registerLRU, name), name)
	session.registers[name] = Register{Lines: append([]string(nil), lines...)}
	for len(session.registers) > maxNamedRegisters && len(session.registerLRU) > 0 {
		cold := session.registerLRU[0]
		session.registerLRU = session.registerLRU[1:]
		delete(session.registers, cold)
	}
}

// GetRegister 读取命名寄存器。
func (s *Store) GetRegister(sessionID, name string) (Register, bool) {
	if s == nil {
		return Register{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		return Register{}, false
	}
	register, ok := session.registers[name]
	return register, ok
}

// touchPath 把路径标记为最近使用。
func (d *sessionData) touchPath(key string) {
	d.lru = append(removeString(d.lru, key), key)
}

// evictWhileOver 按 LRU 淘汰，直到路径数与保留字节都回到上限内。
//
// 淘汰天然安全：丢掉的快照只影响恢复与出处校验，两者都会退化成拒绝。
func (d *sessionData) evictWhileOver() {
	for len(d.paths) > maxPathsPerSession || d.retainedBytes > maxRetainedBytes {
		if len(d.lru) == 0 {
			return
		}
		cold := d.lru[0]
		d.lru = d.lru[1:]
		history, ok := d.paths[cold]
		if !ok {
			continue
		}
		for _, snap := range history.versions {
			if snap.Retained {
				d.retainedBytes -= len(snap.Text)
			}
		}
		delete(d.paths, cold)
	}
}

// findSnapshot 找出 tag 与全文都相同的版本下标。
func findSnapshot(versions []Snapshot, tag, text string) int {
	for index, snap := range versions {
		if equalFoldASCII(snap.Tag, tag) && snap.Text == text {
			return index
		}
	}
	return -1
}

// removeString 返回去掉指定元素后的切片（去掉全部出现）。
func removeString(items []string, target string) []string {
	out := items[:0]
	for _, item := range items {
		if item != target {
			out = append(out, item)
		}
	}
	return out
}

// copyLineSet 复制行号集合，nil 保持 nil。
func copyLineSet(source map[int]bool) map[int]bool {
	if source == nil {
		return nil
	}
	out := make(map[int]bool, len(source))
	for line := range source {
		out[line] = true
	}
	return out
}

// mergeLineSet 把 extra 并入 target。
func mergeLineSet(target, extra map[int]bool) {
	for line := range extra {
		target[line] = true
	}
}

// equalFoldASCII 比较两个 ASCII 字符串，忽略大小写。
func equalFoldASCII(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := 0; index < len(left); index++ {
		if lowerASCII(left[index]) != lowerASCII(right[index]) {
			return false
		}
	}
	return true
}

// lowerASCII 把 ASCII 大写字母转小写，其余原样返回。
func lowerASCII(item byte) byte {
	if item >= 'A' && item <= 'Z' {
		return item + ('a' - 'A')
	}
	return item
}
