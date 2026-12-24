package provider

import (
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

func TestUserInstructionRequiresExplicitCompatibility(t *testing.T) {
	for _, protocol := range config.Protocols() {
		for _, target := range []struct{ provider, model string }{
			{"gateway", config.DeepSeekFlash}, {"test", "deepseek-v4.1-flash"},
			{"other", "custom-model"}, {MockProviderName, MockModelName},
		} {
			c := Credentials{ProviderName: target.provider, ModelName: target.model, Protocol: protocol}
			for _, mode := range []string{"", config.InstructionNative, config.InstructionCompat} {
				c.Responses.InstructionMode = mode
				wantPrefix := ""
				if mode == config.InstructionCompat {
					wantPrefix = InstructionPrefix
				}
				if c.usesUserInstructions() != (mode == config.InstructionCompat) || c.UserInstructionPrefix() != wantPrefix {
					t.Errorf("%s/%s/%s: unexpected instruction policy for mode %q", protocol, target.provider, target.model, mode)
				}
			}
		}
	}
	opts := config.ResponsesOptions{InstructionMode: config.InstructionCompat}
	summary := Credentials{Responses: opts, Compaction: true}
	if !summary.usesUserInstructions() || summary.UserInstructionPrefix() != "" {
		t.Error("compatible summaries must not inherit the chat prefix")
	}
}

func TestUserInstructionRemovesSystemFieldsAndReplaysOnce(t *testing.T) {
	m := &instructionModel{prefix: InstructionPrefix}
	input := []*schema.Message{
		schema.SystemMessage("rules"),
		schema.UserMessage("past summary"),
		schema.SystemMessage("historical context"),
		schema.UserMessage("task"),
		schema.ToolMessage("output", "call"),
	}
	for i := 0; i < 2; i++ {
		got := m.userInput(input)
		if len(got) != len(input) || got[0].Role != schema.User || got[0].Content != InstructionPrefix+"rules" ||
			got[1] != input[1] || got[2].Role != schema.User || got[2].Content != input[2].Content || got[3] != input[3] || got[4] != input[4] {
			t.Fatalf("unexpected compatibility input: %#v", got)
		}
		for _, msg := range got {
			if msg != nil && msg.Role == schema.System {
				t.Fatal("compatibility input retained a system message")
			}
		}
	}
	if input[0].Role != schema.System || input[0].Content != "rules" || input[2].Role != schema.System || input[2].Content != "historical context" {
		t.Fatal("compatibility conversion modified agent history")
	}
	noRules := []*schema.Message{schema.UserMessage("task")}
	if got := m.userInput(noRules); len(got) != 1 || got[0] != noRules[0] {
		t.Fatal("input without system messages should be passed through")
	}
	emptySystem := []*schema.Message{schema.SystemMessage(" \n "), schema.UserMessage("task")}
	got := m.userInput(emptySystem)
	if len(got) != 1 || got[0] != emptySystem[1] {
		t.Fatalf("compatibility input retained an empty system message: %#v", got)
	}
}

func TestUserInstructionRetryAfterToolBinding(t *testing.T) {
	cm := &instructionModel{ToolCallingChatModel: newFlaky(1), prefix: InstructionPrefix}
	attempts := 0
	policy := RetryPolicy{Max: 1, Observe: func(attempt int, messages []*schema.Message, tools []*schema.ToolInfo) func(AttemptUsage, error) {
		attempts++
		if len(tools) != 1 || len(messages) != 2 || messages[0].Role != schema.User || messages[0].Content != InstructionPrefix+"rules" || messages[1].Content != "question" {
			t.Errorf("attempt %d did not see exactly one converted instruction", attempt)
		}
		return nil
	}}
	bound, err := WithRetry(cm, policy).WithTools([]*schema.ToolInfo{{Name: "read"}})
	if err != nil {
		t.Fatal(err)
	}
	input := []*schema.Message{schema.SystemMessage("rules"), schema.UserMessage("question")}
	if _, err := bound.Generate(t.Context(), input); err != nil || attempts != 2 || input[0].Role != schema.System {
		t.Fatalf("attempts=%d, error=%v", attempts, err)
	}
}
