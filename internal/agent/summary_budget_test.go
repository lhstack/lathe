package agent

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"
)

func TestSummaryBudgetKeepsPairingAndOriginalHistory(t *testing.T) {
	log := "开始\n" + strings.Repeat("重复的日志\n", 4000) + "error: E42 中段错误\n" + strings.Repeat("普通内容\n", 4000) + "✅结束"
	call := schema.AssistantMessage("", []schema.ToolCall{{ID: "a"}, {ID: "b"}})
	original := []*schema.Message{schema.UserMessage(log), call, schema.ToolMessage(log, "a"), schema.ToolMessage(log, "b")}
	input := summaryTextInput(original)
	if len(input) != len(original) || input[0].Content != log || input[1] != call || input[2].ToolCallID != "a" || input[3].ToolCallID != "b" {
		t.Fatal("user content or tool pairing changed")
	}
	if original[2].Content != log || original[3].Content != log || !strings.HasPrefix(input[2].Content, "开始") || !strings.Contains(input[2].Content, "E42") || !strings.HasSuffix(input[2].Content, "✅结束") || !strings.Contains(input[3].Content, "省略重复") {
		t.Fatal("lost evidence or changed original tool results")
	}
	before, after := 2*utf8.RuneCountInString(log), utf8.RuneCountInString(input[2].Content+input[3].Content)
	t.Logf("synthetic tool result characters: %d -> %d", before, after)
	if after >= 4096 || !utf8.ValidString(input[2].Content) {
		t.Fatalf("invalid excerpt: %d", after)
	}
}

func TestSummaryBudgetFinalDocument(t *testing.T) {
	system := schema.SystemMessage("system")
	history := []*schema.Message{system, schema.UserMessage("question")}
	for _, n := range []int{16, 4095, 4096, 4097} {
		text := strings.Repeat("界", n-1) + "✅"
		result, err := summaryFinalizer("transcript.md")(t.Context(), history, schema.AssistantMessage(text, nil))
		if n > 4096 {
			if !errors.Is(err, ErrSummaryTooLong) || result != nil {
				t.Fatal("oversize handoff must not be committed")
			}
			continue
		}
		if err != nil || len(result) != 2 || result[0] != system || result[1].Role != schema.User || !strings.Contains(result[1].Content, text) || utf8.RuneCountInString(result[1].Content) > 4096 {
			t.Fatalf("invalid handoff for length %d: %v", n, err)
		}
		if n == 16 && !strings.Contains(result[1].Content, "transcript.md") {
			t.Fatal("missing transcript reference")
		}
	}
}
