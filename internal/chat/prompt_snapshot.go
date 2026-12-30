package chat

import (
	"slices"
	"strings"
	"sync"

	"github.com/cloudwego/eino/schema"
	"github.com/google/uuid"

	"lathe/internal/provider"
)

// 只记录明细观察点的系统文本，不保存请求体、消息对象、工具参数或媒体。
// 能逐字对应装配结果才标注来源，其他系统消息独立展示，不能按内容拆猜文件边界。
func observedSystemPrompt(msgs []*schema.Message, configured promptSections, instruction string) promptSections {
	var parts promptSections
	for _, msg := range msgs {
		if msg == nil || (msg.Role != schema.System && msg.Role != provider.RoleDeveloper) || msg.Content == "" {
			continue
		}
		if len(parts) == 0 && msg.Content == instruction {
			parts = append(parts, configured...)
			continue
		}
		parts = append(parts, PromptSection{Label: "其他系统消息", Separator: "\n\n", Text: msg.Content})
	}
	return parts
}

// 每个会话只保留最近一次请求；按写入顺序淘汰，超过总预算的单次请求不截断、不缓存。
const maxPromptSnapshots = 16
const maxPromptSnapshotBytes = 8 << 20

type promptSnapshot struct {
	sessionID, id string
	parts         promptSections
	size          int
}

type promptSnapshotCache struct {
	mu      sync.Mutex
	entries []promptSnapshot
	closed  bool
}

func (c *promptSnapshotCache) remember(sessionID string, parts promptSections) string {
	size := 0
	for _, p := range parts {
		size += len(p.Text) + len(p.Label) + len(p.Path) + len(p.Separator)
	}
	if len(parts) == 0 || size > maxPromptSnapshotBytes {
		c.drop(sessionID)
		return ""
	}
	// 避免被 TrimSpace 裁掉的大段空白仍由缓存引用。
	copyParts := slices.Clone(parts)
	for i := range copyParts {
		copyParts[i].Text = strings.Clone(copyParts[i].Text)
	}
	entry := promptSnapshot{sessionID: sessionID, id: uuid.NewString(), parts: copyParts, size: size}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ""
	}
	c.dropLocked(sessionID)
	for _, prev := range c.entries {
		size += prev.size
	}
	for len(c.entries) >= maxPromptSnapshots || size > maxPromptSnapshotBytes {
		size -= c.entries[0].size
		c.entries = slices.Delete(c.entries, 0, 1)
	}
	c.entries = append(c.entries, entry)
	return entry.id
}

func (c *promptSnapshotCache) get(sessionID, id string) promptSections {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.entries {
		if entry.sessionID == sessionID && entry.id == id {
			return slices.Clone(entry.parts)
		}
	}
	return nil
}

func (c *promptSnapshotCache) drop(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropLocked(sessionID)
}

func (c *promptSnapshotCache) dropLocked(sessionID string) {
	c.entries = slices.DeleteFunc(c.entries, func(entry promptSnapshot) bool { return entry.sessionID == sessionID })
}

func (c *promptSnapshotCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.entries = nil
}
