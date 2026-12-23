package provider

import (
	"testing"

	"github.com/cloudwego/eino/schema"

	"lathe/internal/config"
)

func TestInstructionMirrorPolicyAndReplay(t *testing.T) {
	c := Credentials{ModelName: config.DeepSeekFlash, Protocol: config.ProtocolOpenAIResponses}
	if !c.MirrorInstruction() {
		t.Fatal("Flash gateway missing compatibility")
	}
	c.Responses.InstructionMode = config.InstructionNative
	if c.MirrorInstruction() {
		t.Fatal("native override ignored")
	}
	c.ModelName = "other"
	c.Responses.InstructionMode = ""
	if c.MirrorInstruction() {
		t.Fatal("ordinary models must retain the native contract")
	}
	c.Responses.InstructionMode = config.InstructionCompat
	if !c.MirrorInstruction() {
		t.Fatal("explicit compatibility ignored")
	}
	c.Compaction = true
	if c.MirrorInstruction() {
		t.Fatal("summary requests must not inherit the dialog instruction")
	}
	input := []*schema.Message{schema.SystemMessage("rules"), schema.UserMessage("past summary"), schema.UserMessage("task"), schema.ToolMessage("output", "call")}
	for i := 0; i < 2; i++ {
		got := mirrorInstruction(input)
		if len(got) != 5 || got[0] != input[0] || got[1].Role != schema.User || got[1].Content != InstructionPrefix+"rules" || got[2] != input[1] || got[3] != input[2] || got[4] != input[3] || input[1].Content != "past summary" {
			t.Fatal("modified input or duplicated history")
		}
	}
}
