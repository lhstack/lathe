package chat

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/mcps"
	"lathe/internal/skills"
	"lathe/internal/store"
)

func TestScheduledBashOnlyWithGrant(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	ctx := t.Context()
	var calls atomic.Int32
	s, _, dir := contextGateway(t, config.ProtocolOpenAIChat, 64000, func(w http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		if gjson.GetBytes(b, "tools.#").Int() != 1 || gjson.GetBytes(b, "tools.0.function.name").Str != "bash" {
			t.Error("wrong tool catalog")
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1)%2 == 1 {
			fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"call1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"cat marker; cd ..\"}"}}]},"finish_reason":"tool_calls"}]}`)
			return
		}
		marker := "default-marker"
		if calls.Load() == 4 {
			marker = "explicit-marker"
		}
		if !strings.Contains(string(b), marker) {
			t.Error("wrong initial directory or command not executed", marker)
		}
		fmt.Fprint(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	})
	project := t.TempDir()
	for root, text := range map[string]string{dir: "default-marker", project: "explicit-marker"} {
		if err := os.WriteFile(filepath.Join(root, "marker"), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	task := store.ScheduledTask{Type: "llm", Config: store.ScheduleDefinition{Agent: true, Tools: []string{"bash"}, MaxIterations: 4, Requirement: "fixture", ProviderID: "p1", ModelID: "m1"}}
	if _, err := s.ExecuteScheduleLLM(ctx, task, "test"); err == nil || calls.Load() != 0 {
		t.Fatal("unconfirmed bash ran")
	}
	task.Config.BashAuthorized = true
	for _, wd := range []string{"", project} {
		task.Config.WorkDir = wd
		if err := s.ValidateSchedule(ctx, task); err != nil {
			t.Fatal(err)
		}
		out, err := s.ExecuteScheduleLLM(ctx, task, "test")
		if err != nil || out.Text != "done" || !slices.Equal(out.Tools, []string{"bash"}) {
			t.Fatal(out, err)
		}
	}
	task.Config.WorkDir = filepath.Join(project, "invalid")
	if _, err := s.ExecuteScheduleLLM(ctx, task, "test"); err == nil || calls.Load() != 4 {
		t.Fatal("used fallback directory")
	}
	for _, req := range []agent.ApprovalRequest{{ToolName: "other", Policy: agent.PolicyExec}, {ToolName: "bash", Policy: agent.PolicyWrite}, {ToolName: "bash", Policy: agent.PolicyExec, Once: true}} {
		if d, err := approveScheduleBash(ctx, req); err == nil || d.Approved {
			t.Fatal("overbroad grant", req)
		}
	}
}

func TestScheduledExtensionScopeAndSelection(t *testing.T) {
	ctx := t.Context()
	s, _, _, _ := newTestService(t)
	defer s.Close()
	dir := t.TempDir()
	s.cfg.WorkDir = dir
	global, project := newLocalMCP(t, "lookup"), newLocalMCP(t, "lookup")
	for _, cfg := range []struct{ dir, scope, url, root string }{
		{"", "global", global.URL, skills.GlobalDir(s.cfg.DataDir)},
		{dir, "project", project.URL, skills.ProjectDir(dir)},
	} {
		if err := s.SaveMCPServer(ctx, cfg.dir, mcps.ServerConfig{Name: "shared", Transport: mcps.TransportHTTP, URL: cfg.url}, cfg.scope); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"fixture", "unselected"} {
			base := filepath.Join(cfg.root, name)
			if err := os.MkdirAll(base, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: fixture\n---\n"+cfg.scope), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.ScheduleToolOptions(ctx, "", "p1", "invalid", "mcp"); err == nil || global.opens.Load() != 0 {
		t.Fatal("discovery bypassed model validation")
	}
	var selected store.ScheduleDefinition
	for _, scope := range []string{"global", "project"} {
		wd := ""
		if scope == "project" {
			wd = dir
		}
		before := global.opens.Load() + project.opens.Load()
		skillOptions, err := s.ScheduleToolOptions(ctx, wd, "p1", "m1", "skill")
		if err != nil || len(skillOptions) != 2 || skillOptions[0].ID != "skill:"+scope+":fixture" || global.opens.Load()+project.opens.Load() != before {
			t.Fatal("skills must not connect MCP", skillOptions, err)
		}
		options, err := s.ScheduleToolOptions(ctx, wd, "p1", "m1", "mcp")
		if err != nil || len(options) != 1 {
			t.Fatal(options, err)
		}
		selected = store.ScheduleDefinition{Agent: true, WorkDir: wd, Tools: []string{"skill:" + scope + ":fixture"}}
		for _, item := range options {
			if strings.HasPrefix(item.ID, "mcp:"+scope+":shared:") {
				selected.Tools = append(selected.Tools, item.ID)
			}
		}
		set, err := s.scheduleTools(ctx, selected, "")
		if err != nil || len(set.tools) != 2 || set.approve != nil || strings.Contains(set.catalog, "unselected") {
			t.Fatal(options, err)
		}
		if text, err := set.tools[0].Run(ctx, `{"name":"fixture"}`); err != nil || strings.TrimSpace(text) != scope {
			t.Fatal(text, err)
		}
		for _, raw := range []string{`{"name":"unselected"}`, `{"name":"fixture","path":"other.md"}`} {
			if _, err := set.tools[0].Run(ctx, raw); err == nil {
				t.Fatal("read unselected content")
			}
		}
		if _, err := set.tools[1].Run(ctx, `{}`); err != nil {
			t.Fatal(err)
		}
		set.release()
	}
	if project.calls.Load() != 1 || global.calls.Load() != 1 {
		t.Fatal("wrong MCP scope")
	}
	if err := s.SetMCPServerEnabled(dir, "project", "shared", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.scheduleTools(ctx, selected, ""); err == nil {
		t.Fatal("disabled project MCP replaced")
	}
	selected.Tools = selected.Tools[:1]
	if err := os.Rename(filepath.Join(skills.ProjectDir(dir), "fixture"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.scheduleTools(ctx, selected, ""); err == nil {
		t.Fatal("missing project skill replaced by global namesake")
	}
}
