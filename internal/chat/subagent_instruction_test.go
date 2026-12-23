package chat

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestSubAgentToolsUseCurrentInstruction(t *testing.T) {
	ctx := t.Context()
	const instruction = "只报告有证据的问题。\n输出格式：{\"result\":\"...\"}"
	s, _, session, calls := newTaskSession(t, func(n int, request string) string {
		if got := gjson.Get(request, "system.0.text").String(); got != instruction || strings.Contains(request, "旧指令") {
			t.Errorf("child request %d used the wrong system instruction: %q", n, got)
		}
		if !strings.Contains(gjson.Get(request, "messages.0.content").String(), "审查变更") || strings.Contains(gjson.Get(request, "messages").String(), "只报告") {
			t.Error("delegation must stay separate from the system instruction")
		}
		return anthropicChatTestStream
	})
	def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "Review", Description: "旧用途", ProviderID: session.ProviderID, ModelID: session.ModelID, Instruction: "旧指令"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionSubAgents(ctx, session.ID, []string{def.ID}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tools := s.subAgentTools(ctx, s.taskTargetFor(session.ID, "origin"), session.WorkDir, "", settings)
	list, run := findTool(t, tools, "list_subagents"), findTool(t, tools, "run_subagent")
	// Agent 工具表已按当前轮构建；用户在模型决定调用前更新了提示词。
	def.Instruction = instruction
	if _, err := s.SaveSubAgent(ctx, def); err != nil {
		t.Fatal(err)
	}
	if got, err := list.Run(ctx, `{}`); err != nil || !strings.Contains(got, "旧用途") || strings.Contains(got, instruction) {
		t.Errorf("catalog leaked the private system instruction: %q (%v)", got, err)
	}
	const args = `{"name":"Review","prompt":"审查变更"}`
	if got, err := run.Run(ctx, args); err != nil || !strings.HasSuffix(got, "\nok") || calls.Load() != 1 {
		t.Fatalf("child call: %q (%v)", got, err)
	}
}

func TestFindSubAgentRejectsDuplicateNames(t *testing.T) {
	_, err := findSubAgent([]store.SubAgent{
		{ID: "first", Name: "test"},
		{ID: "second", Name: "test"},
	}, "test")
	if err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("duplicate lookup error = %v", err)
	}
}

func TestSubAgentDeepSeekInstructionRoundTrip(t *testing.T) {
	ctx := t.Context()
	const instruction = "只报告有证据的问题。"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := gjson.ParseBytes(raw)
		valid := body.Get("instructions").String() == instruction && !body.Get("input.#(role=system)").Exists() &&
			body.Get("input.0.role").String() == "user" && body.Get("input.0.content").String() == "执行任务"
		if !valid {
			t.Errorf("unexpected DeepSeek child request: %s", raw)
			http.Error(w, "invalid child request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"已按提示词执行\"}\n\n")
		io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"已按提示词执行\"}]}]}}\n\n")
	}))
	defer server.Close()

	s, db, _, modelID := newTestService(t)
	defer s.Close()
	if err := db.UpdateProvider(ctx, store.Provider{ID: "p1", Name: "deepseek", BaseURL: server.URL, APIKey: "fixture", Protocol: config.ProtocolDeepSeekResponses}); err != nil {
		t.Fatal(err)
	}
	session, err := db.CreateSession(ctx, store.Session{
		ID: "deepseek-session", Title: "测试", ProviderID: "p1", ModelID: modelID, WorkDir: t.TempDir(), Approval: config.ApprovalFullAuto,
	})
	if err != nil {
		t.Fatal(err)
	}
	def, err := s.SaveSubAgent(ctx, store.SubAgent{
		Name: "Review", Description: "审查", ProviderID: "p1", ModelID: modelID, Instruction: instruction,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionSubAgents(ctx, session.ID, []string{def.ID}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run := findTool(t, s.subAgentTools(ctx, s.taskTargetFor(session.ID, "origin"), session.WorkDir, "", settings), "run_subagent")
	out, err := run.Run(ctx, `{"name":"Review","prompt":"执行任务"}`)
	if err != nil || !strings.Contains(out, "已按提示词执行") {
		t.Fatalf("DeepSeek child output = %q, %v", out, err)
	}
}
