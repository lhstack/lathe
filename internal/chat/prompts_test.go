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
	"unicode/utf8"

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
	if err != nil || len(options) != 3 || options[0].ID == "foreign" || options[2].Name != "编程" {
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

func TestPromptPreviewsAndFullText(t *testing.T) {
	s, _, _, _ := newTestService(t)
	defer s.Close()
	ctx := t.Context()
	initial, err := s.ListPromptPreviews(ctx, "", 1, 10)
	if err != nil || initial.Total != 1 || len(initial.Items) != 1 || initial.Items[0].Name != "编程" ||
		!strings.HasPrefix(initial.Items[0].Excerpt, "# 通用编码任务执行规则") {
		t.Fatal("initial prompt preview", initial, err)
	}
	text := "开头\n\t    " + strings.Repeat("K📝中", 5000) + "Needle%_" + strings.Repeat("1", 8000) + "结尾"
	p, err := s.SavePrompt(ctx, store.Prompt{Name: "长正文", Content: text})
	if err != nil {
		t.Fatal(err)
	}
	check := func(keyword, prefix string) {
		t.Helper()
		page, err := s.ListPromptPreviews(ctx, keyword, 1, 10)
		if err != nil || page.Total != 1 || len(page.Items) != 1 {
			t.Fatal(page, err)
		}
		preview := page.Items[0]
		if preview.ID != p.ID || preview.Name != p.Name || preview.CreatedAt != p.CreatedAt || preview.UpdatedAt != p.UpdatedAt || preview.CharCount != utf8.RuneCountInString(text) {
			t.Fatalf("incorrect preview metadata: %+v", preview)
		}
		if !utf8.ValidString(preview.Excerpt) || utf8.RuneCountInString(preview.Excerpt) != 120 || !strings.HasPrefix(preview.Excerpt, prefix) || !strings.HasSuffix(preview.Excerpt, "…") {
			t.Fatalf("incorrect excerpt for %q: %q", keyword, preview.Excerpt)
		}
	}
	check("开头", "开头 K📝中")
	check("长正文", "开头 K📝中")
	check("  nEEDle%_  ", "…📝中K📝中K📝中Needle%_")
	if _, err := s.ListPromptPreviews(ctx, "", 0, 10); err == nil {
		t.Fatal("invalid pagination accepted")
	}
	if got, err := s.GetPrompt(ctx, p.ID); err != nil || got != p {
		t.Fatal("preview altered full prompt", err)
	}
	if err := s.DeletePrompts(ctx, []string{p.ID}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{p.ID, " "} {
		if _, err := s.GetPrompt(ctx, id); err == nil {
			t.Fatalf("unexpected prompt for %q", id)
		}
	}
}

// 验证多行会话指令只作为独立的 user 消息发送，子代理仍使用自己的指令。
func TestInstructionCompatibilityThroughChatAndChild(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	s, id, dir := contextGateway(t, config.ProtocolOpenAIResponses, 100000, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := gjson.ParseBytes(raw)
		want, question := Instruction+"\n\nparent\n\n以下是当前工作区的项目约定，如有冲突以上面的会话提示词为准：\n\nproject", "question"
		if calls.Add(1) == 2 {
			want, question = "child", "task"
		}
		if body.Get("instructions").Exists() || body.Get("input.#").Int() != 2 ||
			body.Get("input.0.role").String() != "user" || body.Get("input.0.content").String() != provider.InstructionPrefix+want ||
			body.Get("input.1.role").String() != "user" || body.Get("input.1.content").String() != question {
			t.Error("expected separate user messages for the instruction and task, without Responses instructions")
		}
		writeCacheReply(w, config.ProtocolOpenAIResponses, "", true)
	})
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("project"), 0600); err != nil {
		t.Fatal(err)
	}
	gateway, err := s.store.GetProvider(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	gateway.Responses.InstructionMode = config.InstructionCompat
	if err := s.store.UpdateProvider(ctx, gateway); err != nil {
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
		t.Fatal("compatibility instruction must not persist in chat history", err)
	}
	def, err := s.SaveSubAgent(ctx, store.SubAgent{Name: "review", ProviderID: "p1", ModelID: "m1", Instruction: "child"})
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
