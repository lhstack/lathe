package chat

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

func TestSelectedPromptOrderAndLiveUpdates(t *testing.T) {
	s, db, _, model := newTestService(t)
	defer s.Close()
	ctx := t.Context()
	dir := t.TempDir()
	session, err := db.CreateSession(ctx, store.Session{ID: "prompts", WorkDir: dir, ModelID: model})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		text, err := s.instruction(ctx, session.ID)
		if err != nil || text != want {
			t.Fatalf("instruction=%q, err=%v", text, err)
		}
	}
	check(Instruction)
	p, err := s.SavePrompt(ctx, store.Prompt{Name: "  review ", Content: "  first \n"})
	if err != nil || p.Name != "review" {
		t.Fatal(p, err)
	}
	if err := s.SetSessionPrompt(ctx, session.ID, p.ID); err != nil {
		t.Fatal(err)
	}
	check(Instruction + "\n\nfirst")
	p.Content = "second"
	if _, err := s.SavePrompt(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("project"), 0600); err != nil {
		t.Fatal(err)
	}
	check(Instruction + "\n\nsecond\n\n以下是当前工作区的项目约定，如有冲突以上面的会话提示词为准：\n\nproject")
	if err := s.SetSessionPrompt(ctx, session.ID, ""); err != nil {
		t.Fatal(err)
	}
	const defaults = Instruction + "\n\n以下是当前工作区的项目约定，必须遵守：\n\nproject"
	check(defaults)
	if err := s.SetSessionPrompt(ctx, session.ID, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePrompts(ctx, []string{p.ID}); err != nil {
		t.Fatal(err)
	}
	check(defaults)
}

func TestPromptJSONRoundTrip(t *testing.T) {
	s, _, _, _ := newTestService(t)
	defer s.Close()
	ctx := t.Context()
	for _, raw := range []string{`[]`, `{}`, `[{"name":"one","content":"a"},{"name":"two","content":"  "}]`, strings.Repeat("x", PromptFileMaxBytes+1)} {
		if _, err := s.ImportPrompts(ctx, raw); err == nil {
			t.Fatal("accepted invalid prompts")
		}
	}
	if n, err := s.ImportPrompts(ctx, "\ufeff"+`[{"name":"one","content":"a\n📝","id":"foreign"},{"name":"two","content":"b"}]`); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	options, err := s.PromptOptions(ctx)
	if err != nil || len(options) != 2 || options[0].ID == "foreign" {
		t.Fatal(options, err)
	}
	ids := []string{options[0].ID, options[1].ID}
	plan, err := s.PlanPromptDownload(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	file, err := plan.Content()
	if err != nil || file.Name != "prompts.json" {
		t.Fatal(file, err)
	}
	data, err := base64.StdEncoding.DecodeString(file.Data)
	if err != nil || !json.Valid(data) {
		t.Fatal(err)
	}
	if _, err := s.ImportPrompts(ctx, string(data)); err == nil {
		t.Fatal("duplicate overwrote an existing prompt")
	}
	if err := s.DeletePrompts(ctx, ids); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ImportPrompts(ctx, string(data)); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	page, err := s.ListPrompts(ctx, "📝", 1, 10)
	if err != nil || page.Total != 1 || page.Items[0].Content != "a\n📝" || page.Items[0].ID == ids[0] {
		t.Fatal(page, err)
	}
}

// 模拟接受原生字段却不执行的网关，校验两条真实 Runner 路径，尤其是绑定工具之后。
func TestInstructionCompatibilityThroughChatAndChild(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	s, id, dir := contextGateway(t, config.ProtocolOpenAIResponses, 100000, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := gjson.ParseBytes(raw)
		want, question := Instruction+"\n\nparent\n\n以下是当前工作区的项目约定，如有冲突以上面的会话提示词为准：\n\nproject", "question"
		if calls.Add(1) == 2 {
			want, question = "child", "task"
		}
		if body.Get("instructions").String() != want || body.Get("input.#").Int() != 2 || body.Get("input.0.role").String() != "user" || body.Get("input.0.content").String() != provider.InstructionPrefix+want || body.Get("input.1.content").String() != question {
			t.Error("system, mirror or task did not survive tool binding")
		}
		writeCacheReply(w, config.ProtocolOpenAIResponses, "", true)
	})
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("project"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.CreateModel(ctx, store.Model{ID: "flash", ProviderID: "p1", Name: config.DeepSeekFlash, ContextWindow: 100000}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionModel(ctx, id, "p1", "flash", ""); err != nil {
		t.Fatal(err)
	}
	p, err := s.SavePrompt(ctx, store.Prompt{Name: "main", Content: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionPrompt(ctx, id, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, id, "question", "", nil); err != nil {
		t.Fatal(err)
	}
	checkContextDone(t, s, id)
	msgs, err := s.store.ListMessages(ctx, id)
	if err != nil || len(msgs) != 2 || msgs[0].Content != "question" {
		t.Fatal("mirror must not persist in chat history", err)
	}
	def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "review", ProviderID: "p1", ModelID: "flash", Instruction: "child"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionSubAgents(ctx, id, []string{def.ID}); err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run := findTool(t, s.subAgentTools(ctx, s.taskTargetFor(id, "origin"), dir, "", settings), "run_subagent")
	out, err := run.Run(ctx, `{"name":"review","prompt":"task"}`)
	if err != nil || !strings.HasSuffix(out, "\nok") || calls.Load() != 2 {
		t.Fatal(out, err)
	}
}
