package chat

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
	"lathe/internal/config"
	"lathe/internal/skills"
	"lathe/internal/store"
)

func TestRelativeRuleDirectories(t *testing.T) {
	t.Chdir(t.TempDir())
	s := &Service{cfg: &config.Config{DataDir: "data"}}
	rows, _, err := s.resolveRules(store.SessionPreferences{}, "work")
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for i, dir := range []string{"data", "work"} {
		want, err := filepath.Abs(filepath.Join(dir, "AGENTS.md"))
		if err != nil || rows[i].Path != want || rows[i].Exists {
			t.Fatal(rows[i], err)
		}
	}
}

func TestSessionRuleOrderAndDraftFiles(t *testing.T) {
	ctx := t.Context()
	s, db, _, m := newTestService(t)
	defer s.Close()
	id := newSession(t, db, m).ID
	s.cfg.WorkDir = t.TempDir()
	info, err := s.RuntimeInfo(ctx, id)
	if err != nil || len(info.RuleFiles) != 2 {
		t.Fatal(info, err)
	}
	global, project := info.Preferences.Rules[0], info.Preferences.Rules[1]
	custom := store.InstructionFile{Kind: "custom", Enabled: true, Path: filepath.Join(t.TempDir(), "outside.txt")}
	for path, text := range map[string]string{global.Path: "rule-global", project.Path: "rule-project", custom.Path: "rule-outside"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	prefs := info.Preferences
	prefs.Rules = []store.InstructionFile{project, custom, global}
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	text, err := s.instruction(ctx, id)
	if err != nil || !strings.HasSuffix(text, "rule-project\n\nrule-outside\n\nrule-global") {
		t.Fatal(text, err)
	}
	if err := os.Remove(custom.Path); err != nil {
		t.Fatal(err)
	}
	prefs.Rules[2].Enabled = false
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	text, err = s.instruction(ctx, id)
	if err != nil || !strings.HasSuffix(text, "rule-project") {
		t.Fatal(text, err)
	}
	prefs.Rules = prefs.Rules[:2]
	if err := s.SaveSessionPreferences(ctx, id, prefs); err == nil {
		t.Fatal("removed builtin")
	}
	file := Attachment{Name: "a.txt", MimeType: "text/plain", Base64Data: "YQ=="}
	r, err := s.SaveComposerDraft(ctx, id, DraftChange{Text: "草稿", ReplaceFiles: true, Files: []Attachment{file}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveComposerDraft(ctx, id, DraftChange{Text: "stale"}); err == nil {
		t.Fatal("accepted stale revision")
	}
	if _, err := s.SaveComposerDraft(ctx, id, DraftChange{Text: "changed", Revision: r}); err != nil {
		t.Fatal(err)
	}
	d, err := s.ComposerDraft(ctx, id)
	if err != nil || d.Text != "changed" || len(d.Files) != 1 || !strings.HasSuffix(d.Files[0].DataURL, "YQ==") {
		t.Fatal(d, err)
	}
	meta, err := db.Draft(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	path, err := s.AttachmentPath(meta.Files[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("draft file survived deletion", err)
	}
}

func TestComposerDraftReportsMissingFileWithoutOverwritingOriginal(t *testing.T) {
	ctx := t.Context()
	s, db, _, m := newTestService(t)
	defer s.Close()
	id := newSession(t, db, m).ID
	change := DraftChange{Text: "未发送的正文", ReplaceFiles: true, Files: []Attachment{
		{Name: "missing.txt", MimeType: "text/plain", Base64Data: "YQ=="},
		{Name: "available.txt", MimeType: "text/plain", Base64Data: "Yg=="},
	}}
	rev, err := s.SaveComposerDraft(ctx, id, change)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := db.Draft(ctx, id)
	if err != nil || len(stored.Files) != 2 {
		t.Fatal(stored, err)
	}
	if err := s.files.Remove(stored.Files[0]); err != nil {
		t.Fatal(err)
	}
	d, err := s.ComposerDraft(ctx, id)
	if err != nil || d.Revision != rev || d.Text != change.Text || len(d.MissingFiles) != 1 || d.MissingFiles[0] != "missing.txt" || len(d.Files) != 1 || d.Files[0].Name != "available.txt" {
		t.Fatal(d, err)
	}
	stored, err = db.Draft(ctx, id)
	if err != nil || len(stored.Files) != 2 || stored.Revision != rev {
		t.Fatal("read altered draft", err)
	}
}

func TestSessionPolishIsIndependent(t *testing.T) {
	ctx := t.Context()
	s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req := gjson.ParseBytes(b)
		messages := req.Get("messages").Raw
		if req.Get("tools.#").Int() != 0 || req.Get("model").String() != "test-summary" || !strings.Contains(messages, "polish-history") || !strings.Contains(messages, "polish-draft") || !strings.Contains(messages, "polish-addition") || !strings.Contains(messages, "file-content") {
			t.Error("missing context, wrong model or tools registered")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"[\"one\",\"two\",\"three\",\"four\",\"five\"]"},"finish_reason":"stop"}]}`)
	})
	appendMessage(t, s.store, id, "u", "user", "polish-history")
	if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	info, err := s.RuntimeInfo(ctx, id)
	if err != nil || info.PolishModelID != "m1" {
		t.Fatal(info, err)
	}
	prefs := info.Preferences
	prefs.PolishModelID = "m-sum"
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	req := PolishRequest{Text: "polish-draft", ModelID: "m1", Extra: "polish-addition", Files: []Attachment{{Name: "notes.txt", MimeType: "text/plain", Base64Data: "data:text/plain;base64,ZmlsZS1jb250ZW50"}}}
	if _, err := s.PolishDraft(ctx, id, req); err == nil {
		t.Fatal("used stale global model")
	}
	req.ModelID = "m-sum"
	choices, err := s.PolishDraft(ctx, id, req)
	if err != nil || len(choices) != 5 || choices[4] != "five" {
		t.Fatal(choices, err)
	}
	history, err := s.store.ListMessagesAfter(ctx, id, 0)
	if err != nil || len(history) != 1 {
		t.Fatal("history polluted", err)
	}
	for _, raw := range []string{`[]`, `["a","b","c","d",""]`, `["a","b","c","d","a"]`} {
		if _, err := parseSuggestions(raw); err == nil {
			t.Error("accepted", raw)
		}
	}
	req.Files[0].MimeType = "image/png"
	if _, err := s.PolishDraft(ctx, id, req); err == nil {
		t.Error("unsupported media accepted")
	}
}

func TestNewSessionSkillDefaultsAndBranches(t *testing.T) {
	ctx := t.Context()
	s, oldID, work := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := gjson.ParseBytes(b)
		system := body.Get("messages.0.content").String()
		if strings.Contains(system, "private-fixture-name") || !strings.Contains(system, "skill_list") ||
			!body.Get(`tools.#(function.name=="skill_list")`).Exists() || !body.Get(`tools.#(function.name=="read_skill")`).Exists() ||
			body.Get(`tools.#(function.name=="skill_save")`).Exists() {
			t.Error("new session did not use on-demand skills")
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "ok", 300)
	})
	dir := filepath.Join(skills.ProjectDir(work), "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: private-fixture-name\n---\n\nsteps"), 0600); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.CreateSession(ctx, "新会话", work)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id       string
		onDemand bool
	}{{oldID, false}, {fresh.ID, true}} {
		branch, err := s.store.BranchSession(ctx, tc.id, tc.id+"-branch", "branch", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{tc.id, branch.ID} {
			p, err := s.sessionPreferences(ctx, id)
			if err != nil || p.SkillsOnDemand != tc.onDemand {
				t.Fatalf("%s preferences: %+v %v", id, p, err)
			}
			for _, name := range managementToolNames {
				if slices.Contains(p.DisabledTools, name) != (name != toolSkillList || !tc.onDemand) {
					t.Fatalf("%s unexpected %s setting: %+v", id, name, p)
				}
			}
		}
	}
	old, err := s.store.GetSession(ctx, oldID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSessionModel(ctx, fresh.ID, old.ProviderID, old.ModelID, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, fresh.ID, "检查技能", "", nil); err != nil {
		t.Fatal(err)
	}
	checkContextDone(t, s, fresh.ID)
}

func TestSessionToolSwitchAndBreakdown(t *testing.T) {
	ctx := t.Context()
	s, id, work := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := gjson.ParseBytes(b)
		system := body.Get("messages.0.content").String()
		if strings.Contains(system, "private-fixture-name") || !strings.Contains(system, "skill_list") {
			t.Error("wrong skill instruction", system)
		}
		if body.Get(`tools.#(function.name=="bash")`).Exists() || !body.Get(`tools.#(function.name=="read_skill").function.parameters.properties.path`).Exists() {
			t.Error("tool filtering or path schema missing")
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "本次回复", 700)
	})
	dir := filepath.Join(skills.ProjectDir(work), "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: private-fixture-name\n---\n\nsteps"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := s.RuntimeInfo(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	prefs := info.Preferences
	prefs.DisabledTools = []string{"bash"}
	prefs.SkillsOnDemand = true
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, id, "用户问题", "", nil); err != nil {
		t.Fatal(err)
	}
	checkContextDone(t, s, id)
	b, err := s.ContextBreakdown(ctx, id)
	if err != nil || b.CapturedAt == 0 || b.Tools == 0 || b.System == 0 || b.User == 0 || b.Assistant == 0 {
		t.Fatal(b, err)
	}
	if b.Source != "reported" || b.SnapshotUsed != 710 {
		t.Fatalf("snapshot must retain the model total: %+v", b)
	}
	addMessageTokens(&b, &schema.Message{Role: schema.Tool, Content: "工具结果", UserInputMultiContent: []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeImageURL}, {Type: schema.ChatMessagePartTypeAudioURL}, {Type: schema.ChatMessagePartTypeVideoURL}}})
	if b.Images != 1200 || b.Audio == 0 || b.Video == 0 || b.Results == 0 {
		t.Fatal(b)
	}
	raw, err := json.Marshal(b)
	if err != nil || strings.Contains(string(raw), "用户问题") {
		t.Fatal("content leaked into snapshot")
	}
}

func TestSessionAllSystemToolsDisabled(t *testing.T) {
	ctx := t.Context()
	s, id, work := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		body := gjson.ParseBytes(b)
		if body.Get("tools.#").Int() != 0 || strings.Contains(body.Get("messages.0.content").String(), "skill_list") {
			t.Error("disabled tools or skill instructions exposed")
		}
		if !strings.Contains(body.Get("messages").Raw, "notes.txt") {
			t.Error("lost attachment metadata")
		}
		writeContextAnswer(w, config.ProtocolOpenAIChat, "无工具回复", 220)
	})
	dir := filepath.Join(skills.ProjectDir(work), "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: demo\n---\n\nsteps"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := s.RuntimeInfo(ctx, id)
	if err != nil || len(info.SystemTools) == 0 {
		t.Fatal(err)
	}
	prefs := info.Preferences
	prefs.DisabledTools, prefs.SkillsOnDemand = info.SystemTools, true
	if err := s.SaveSessionPreferences(ctx, id, prefs); err != nil {
		t.Fatal(err)
	}
	files := []Attachment{{Name: "notes.txt", MimeType: "text/plain", Base64Data: "YQ=="}}
	if err := s.Send(ctx, id, "普通对话", "", files); err != nil {
		t.Fatal(err)
	}
	checkContextDone(t, s, id)
	b, err := s.ContextBreakdown(ctx, id)
	if err != nil || b.CapturedAt == 0 || b.Tools != 0 || b.Assistant == 0 {
		t.Fatal(b, err)
	}
}
