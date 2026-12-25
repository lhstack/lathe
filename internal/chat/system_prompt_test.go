package chat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/skills"
	"lathe/internal/store"
)

func TestSystemPromptPreviewMatchesRequestAfterFileChange(t *testing.T) {
	ctx := t.Context()
	var wire atomic.Value
	var requests atomic.Int32
	s, id, work := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		requests.Add(1)
		wire.Store(gjson.GetBytes(body, `messages.#(role=="system").content`).String())
		writeContextAnswer(w, config.ProtocolOpenAIChat, "fixture-answer", 1200)
	})
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	global := filepath.Join(s.cfg.DataDir, "AGENTS.md")
	project := filepath.Join(work, "AGENTS.md")
	custom := filepath.Join(t.TempDir(), "style.md")
	write(global, "global-fixture")
	write(project, "\ufeffproject-before\n")
	write(custom, "custom-fixture")
	demo := filepath.Join(skills.ProjectDir(work), "demo")
	if err := os.MkdirAll(demo, 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(demo, "SKILL.md"), "---\nname: demo\ndescription: catalog-fixture\n---\n\nnot-injected-body")
	prompt, err := s.SavePrompt(ctx, store.Prompt{Name: "审阅", Content: "prompt-before"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionPrompt(ctx, id, prompt.ID); err != nil {
		t.Fatal(err)
	}
	prefs := store.SessionPreferences{DisabledTools: []string{}, Rules: []store.InstructionFile{
		{Kind: "project", Enabled: true}, {Kind: "custom", Path: custom, Enabled: true}, {Kind: "global", Enabled: true},
	}}
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	before, err := s.SystemPromptPreview(ctx, id)
	if err != nil || len(before.Snapshot) != 0 || requests.Load() != 0 {
		t.Fatal("preview must be local and must not fabricate a snapshot", err)
	}
	if len(before.Current) != 7 || before.Current[0].Text != Instruction || !strings.Contains(before.Current[1].Text, "catalog-fixture") || before.Current[2].Label != "会话提示词 · 审阅" || before.Current[2].Text != prompt.Content || before.Current[4].Path != project || before.Current[5].Path != custom || before.Current[6].Path != global {
		t.Fatalf("unexpected ordered sources: %+v", before.Current)
	}
	if err := s.Send(ctx, id, "fixture-user-secret", "", nil); err != nil {
		t.Fatal(err)
	}
	checkContextDone(t, s, id)
	if got := promptSections(before.Current).text(); got != wire.Load() || !strings.HasSuffix(got, "project-before\n\ncustom-fixture\n\nglobal-fixture") {
		t.Fatalf("assembled preview does not match the actual request: %q", got)
	}
	b, err := s.ContextBreakdown(ctx, id)
	if err != nil || b.PromptSnapshotID == "" {
		t.Fatal("missing snapshot key", err)
	}
	raw, err := json.Marshal(b)
	if err != nil || strings.Contains(string(raw), "project-before") || strings.Contains(string(raw), "prompt-before") {
		t.Fatal("prompt body leaked into breakdown", err)
	}
	write(project, "project-after")
	prompt.Content = "prompt-after"
	if _, err := s.SavePrompt(ctx, prompt); err != nil {
		t.Fatal(err)
	}
	prefs.Rules[2].Enabled = false
	prefs.SkillsOnDemand = true
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(custom); err != nil {
		t.Fatal(err)
	}
	view, err := s.SystemPromptPreview(ctx, id)
	if err != nil || view.SnapshotID != b.PromptSnapshotID || len(view.Snapshot) != 7 || promptSections(view.Snapshot).text() != wire.Load() {
		t.Fatal("snapshot changed after editing the active prompt", err)
	}
	current := promptSections(view.Current).text()
	if !strings.Contains(current, "skill_list") || !strings.Contains(current, prompt.Content) || !strings.HasSuffix(current, "project-after") || strings.Contains(current, "global-fixture") || strings.Contains(current, "custom-fixture") || strings.Contains(current, "catalog-fixture") {
		t.Fatal("disabled, removed or modified source is wrong", current)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"fixture-user-secret", "fixture-answer", "not-injected-body", "test-key"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("non-system content leaked into preview: %s", forbidden)
		}
	}
	write(project, "\xff")
	broken, err := s.SystemPromptPreview(ctx, id)
	if err != nil || broken.CurrentError == "" || broken.Current != nil || broken.SnapshotID != b.PromptSnapshotID {
		t.Fatal("invalid current rule must not mask a good snapshot or render a partial prompt", err)
	}
	write(project, "project-restored")
	if err := s.ClearMessages(ctx, id); err != nil {
		t.Fatal(err)
	}
	cleared, err := s.SystemPromptPreview(ctx, id)
	if err != nil || len(cleared.Snapshot) != 0 || s.promptSnapshots.get(id, b.PromptSnapshotID) != nil || requests.Load() != 1 {
		t.Fatal("clear must drop the snapshot; preview must not call the model", err)
	}
}

func TestSystemPromptPreviewPerTurnInstructions(t *testing.T) {
	ctx := t.Context()
	s, db, _, model := newTestService(t)
	defer s.Close()
	id := newSession(t, db, model).ID
	creds := provider.Credentials{Protocol: config.ProtocolDeepSeekResponses, ReadURL: true}
	parts, err := s.chatInstructions(ctx, id, t.TempDir(), store.SessionPreferences{}, nil, true, creds)
	if err != nil || len(parts) != 4 || !strings.HasPrefix(parts.text(), Instruction+"\n本轮由后台任务") || !strings.Contains(parts.text(), "\n网页内容") || !strings.Contains(parts.text(), "\n如果用户要求多次搜索") {
		t.Fatalf("missing per-turn instructions: %+v %v", parts, err)
	}
	messages := []*schema.Message{schema.SystemMessage(parts.text()), schema.UserMessage("not a system message"), schema.SystemMessage("extra")}
	actual := observedSystemPrompt(messages, parts, parts.text())
	if len(actual) != 5 || actual[4].Text != "extra" || strings.Contains(actual.text(), "not a system message") {
		t.Fatal("incorrect system message boundary")
	}
	if _, err := s.SystemPromptPreview(ctx, "missing-session"); err == nil {
		t.Fatal("missing session accepted")
	}
}

func TestPromptSnapshotCacheIsBoundedAndIsolated(t *testing.T) {
	var cache promptSnapshotCache
	parts := promptSections{{Label: "source", Text: "old"}}
	first := cache.remember("one", parts)
	parts[0].Text = "changed"
	if first == "" || cache.get("one", first)[0].Text != "old" || cache.get("two", first) != nil {
		t.Fatal("mutable or cross-session snapshot")
	}
	second := cache.remember("one", parts)
	if second == first || cache.get("one", first) != nil {
		t.Fatal("previous request still matched")
	}
	for i := 0; i < maxPromptSnapshots; i++ {
		cache.remember(fmt.Sprint(i), parts)
	}
	if len(cache.entries) != maxPromptSnapshots || cache.get("one", second) != nil {
		t.Fatal("old snapshot was not evicted")
	}
	if key := cache.remember("one", promptSections{{Text: strings.Repeat("x", maxPromptSnapshotBytes+1)}}); key != "" {
		t.Fatal("oversize snapshot was mislabeled as complete")
	}
	cache.clear()
	if len(cache.entries) != 0 || cache.remember("two", parts) != "" {
		t.Fatal("late write after shutdown")
	}
}
