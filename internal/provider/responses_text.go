package provider

import (
	"maps"
	"slices"
	"strings"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/responses"
)

// 同一段文字可能分别出现在 delta、文本 done、输出项 done 和最终快照。
// 只能追加严格前缀之后的内容，不能把改写过的快照当成下一段。
type responseText struct {
	sent       strings.Builder
	parts      map[[2]int64][2]int // output_index、content_index → 已发送的字节区间
	separator  string
	last       int64
	supplement int
}

func (t *responseText) append(index, part int64, delta string) string {
	if t.parts == nil {
		t.parts = make(map[[2]int64][2]int)
	}
	key := [2]int64{index, part}
	span, exists := t.parts[key]
	prefix := ""
	if !exists {
		if t.last != index && t.sent.Len() != 0 {
			prefix = t.separator
			t.sent.WriteString(prefix)
		}
		span[0] = t.sent.Len()
	}
	t.last = index
	t.sent.WriteString(delta)
	span[1] = t.sent.Len()
	t.parts[key] = span
	return prefix + delta
}

func (t *responseText) complete(index, part int64, full string) string {
	span := t.parts[[2]int64{index, part}]
	tail, ok := strings.CutPrefix(full, t.sent.String()[span[0]:span[1]])
	if !ok || tail == "" {
		return ""
	}
	t.supplement += len(tail)
	return t.append(index, part, tail)
}

func (t *responseText) remaining(full string) string {
	tail, ok := strings.CutPrefix(full, t.sent.String())
	if !ok {
		return ""
	}
	t.supplement += len(tail)
	return tail
}

// 在下一项开始前补齐当前项，避免终态才发现中间缺了一段而无法追加。
func (s *responseStream) completeDeepSeekItem(index int64, item responses.ResponseOutputItemUnion) *schema.Message {
	var tail strings.Builder
	switch item.Type {
	case "message":
		for i, p := range item.Content {
			tail.WriteString(s.text.complete(index, int64(i), p.Text+p.Refusal))
		}
		if tail.Len() != 0 {
			return schema.AssistantMessage(tail.String(), nil)
		}
	case "reasoning":
		for i, p := range item.AsReasoning().Content {
			tail.WriteString(s.reasoning.complete(index, int64(i), p.Text))
		}
		if tail.Len() != 0 {
			return &schema.Message{Role: schema.Assistant, ReasoningContent: tail.String()}
		}
	}
	return nil
}

// 部分终态快照只返回了输出项的子集。只补回已完成的推理、网页调用和消息，
// 不将 added 占位项或不完整的本地函数调用送给回放/执行路径。
func (s *responseStream) restoreDeepSeekItems(output []responses.ResponseOutputItemUnion) []responses.ResponseOutputItemUnion {
	if len(s.completedItems) == 0 {
		return output
	}
	streamIndex := make(map[string]int64, len(s.completedItems))
	for index := range s.completedItems {
		if id := s.items[index].ID; id != "" {
			streamIndex[id] = index
		}
	}
	ids := make(map[string]bool, len(output))
	for _, item := range output {
		ids[item.ID] = true
	}
	for _, index := range slices.Sorted(maps.Keys(s.completedItems)) {
		item := s.items[index]
		if index < 0 || (item.Type != "message" && item.Type != "reasoning" && item.Type != "web_search_call") {
			continue
		}
		if item.ID == "" {
			// 流式项本身没有 ID，只有后面的已知项前移到此位置才能确认它被省略。
			if index >= int64(len(output)) || streamIndex[output[index].ID] <= index {
				continue
			}
		} else if ids[item.ID] {
			continue
		} else if index < int64(len(output)) && output[index].ID == "" && output[index].Type == item.Type {
			// 终态只去掉了 ID，按原索引补全内容，不再插入一份相同的过渡句或调用。
			if deepSeekPreferDone(output[index], item) {
				output[index] = item
			}
			continue
		}
		output = slices.Insert(output, int(min(index, int64(len(output)))), item)
		ids[item.ID] = true
	}
	return output
}
