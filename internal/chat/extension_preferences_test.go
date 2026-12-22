package chat

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"lathe/internal/mcps"
	"lathe/internal/skills"
	"lathe/internal/store"
)

func TestExtensionToolsFilterRequestsWithoutReconnecting(t *testing.T) {
	ctx := t.Context()
	s, db, _, _ := newTestService(t)
	global := newLocalMCP(t, "read", "write")
	local := newLocalMCP(t, "read", "write")
	requests := captureModelToolNames(t, db)
	t.Cleanup(s.Close)
	create := func() store.Session {
		t.Helper()
		session, err := s.CreateSession(ctx, "test", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	a, b := create(), create()
	for _, item := range []struct{ scope, dir, name, url string }{
		{"global", "", "shared", global.URL}, {"project", a.WorkDir, "local", local.URL},
	} {
		if err := s.SaveMCPServer(ctx, item.dir, mcps.ServerConfig{Name: item.name, Transport: mcps.TransportHTTP, URL: item.url}, item.scope); err != nil {
			t.Fatal(err)
		}
	}
	check := func(session store.Session, want ...string) {
		t.Helper()
		if err := s.Send(ctx, session.ID, "test", "", nil); err != nil {
			t.Fatal(err)
		}
		waitIdleSession(t, s, session.ID)
		select {
		case got := <-requests:
			if !slices.Equal(got, want) {
				t.Fatalf("request tools %v, want %v", got, want)
			}
		default:
			t.Fatal("no model request")
		}
	}
	set := func(dir, source, kind, server, mode string, names ...string) {
		t.Helper()
		scope := "project"
		if dir == "" {
			scope = "global"
		}
		if err := s.SetExtensionPreference(ctx, dir, ExtensionChange{Scope: scope, Source: source, Kind: kind, Server: server, Names: names, Mode: mode}); err != nil {
			t.Fatal(err)
		}
	}
	const lr, lw, gr, gw = "mcp__local__read", "mcp__local__write", "mcp__shared__read", "mcp__shared__write"
	check(a, lr, lw, gr, gw)
	check(b, gr, gw)
	set("", "global", "tool", "shared", "off", "write")
	set(a.WorkDir, "project", "tool", "local", "off", "read", "write")
	set(a.WorkDir, "global", "tool", "shared", "on", "write")
	set(a.WorkDir, "global", "tool", "shared", "off", "read")
	check(a, gw)
	check(b, gr)
	status, err := s.MCPStatus(ctx, a.WorkDir, false)
	if err != nil || len(status.Tools) != 4 {
		t.Fatalf("management must retain all tools: %+v %v", status, err)
	}
	for _, tool := range status.Tools {
		if tool.Enabled != (tool.ExposedName == gw) || tool.ExposedName == gw && (tool.DefaultEnabled || tool.Mode != "on") {
			t.Fatalf("bad tool state: %+v", tool)
		}
	}
	set(a.WorkDir, "global", "tool", "shared", "inherit", "read")
	set(a.WorkDir, "project", "tool", "local", "on", "write")
	check(a, lw, gr, gw)
	if global.opens.Load() != 2 || local.opens.Load() != 1 {
		t.Fatalf("tool toggles reconnected: %d %d", global.opens.Load(), local.opens.Load())
	}
	set(a.WorkDir, "global", "server", "", "off", "shared")
	check(a, lw)
	check(b, gr)
	set(a.WorkDir, "global", "server", "", "on", "shared")
	if err := s.SetMCPServerEnabled("", "global", "shared", false); err != nil {
		t.Fatal(err)
	}
	check(a, lw)
	if global.opens.Load() != 2 {
		t.Fatal("global hard stop started a server")
	}
	if err := s.SetMCPServerEnabled("", "global", "shared", true); err != nil {
		t.Fatal(err)
	}
	check(a, lw, gr, gw)
	if err := s.ResetProjectOverrides(ctx, a.WorkDir, "mcp"); err != nil {
		t.Fatal(err)
	}
	check(a, lw, gr)
	if err := s.SaveMCPServer(ctx, a.WorkDir, mcps.ServerConfig{Name: "shared", Transport: mcps.TransportHTTP, URL: local.URL}, "project"); err != nil {
		t.Fatal(err)
	}
	check(a, lw, gr, gw) // 全局同名服务器的工具禁用不影响项目来源。
}

func TestProjectSkillVisibilityAndReset(t *testing.T) {
	ctx := t.Context()
	a, b := t.TempDir(), t.TempDir()
	s, _ := managementFixture(t, a)
	for _, name := range []string{"review", "deploy"} {
		if err := s.SaveSkill(ctx, "", "global", name, name+" description", name+" body"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetSkillEnabled("", "global", "deploy", false); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]string{"review": "off", "deploy": "on"} {
		if err := s.SetExtensionPreference(ctx, a, ExtensionChange{Scope: "project", Source: "global", Kind: "skill", Names: []string{name}, Mode: mode}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(dir, want, hidden string) {
		t.Helper()
		policy, err := s.extensionPolicy(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		items, errs := s.loadSkills(dir, policy)
		if len(errs) != 0 || len(items) != 1 || items[0].Name != want {
			t.Fatalf("unexpected skills: %+v %v", items, errs)
		}
		catalog := skills.Catalog(items)
		list, err := findTool(t, s.managementTools(ctx, "s1", policy, items), "skill_list").Run(ctx, "{}")
		if err != nil || strings.Contains(catalog, hidden) || strings.Contains(list, hidden) || !strings.Contains(list, want) || !strings.Contains(catalog, want) {
			t.Fatalf("catalog/list: %q %q %v", catalog, list, err)
		}
		if _, err := skills.Tool(items).Run(ctx, `{"name":"`+hidden+`"}`); err == nil {
			t.Fatal("hidden skill was readable")
		}
		if got, err := skills.Tool(items).Run(ctx, `{"name":"`+want+`"}`); err != nil || got != want+" body" {
			t.Fatalf("read: %q %v", got, err)
		}
	}
	check(a, "deploy", "review")
	check(b, "review", "deploy")
	if err := s.ResetProjectOverrides(ctx, a, "mcp"); err != nil {
		t.Fatal(err)
	}
	check(a, "deploy", "review")
	status, err := s.SkillStatus(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(status.Skills)
	if err != nil || !strings.Contains(string(raw), `"enabled":true,"defaultEnabled":false,"mode":"on"`) {
		t.Fatalf("missing view state %s, %v", raw, err)
	}
	if err := s.SaveSkill(ctx, a, "project", "deploy", "local", "local"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSkillEnabled(a, "project", "deploy", false); err != nil {
		t.Fatal(err)
	}
	policy, err := s.extensionPolicy(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if items, errs := s.loadSkills(a, policy); len(items) != 0 || len(errs) != 0 {
		t.Fatalf("project mask lost: %+v %v", items, errs)
	}
	if err := s.ResetProjectOverrides(ctx, a, "skills"); err != nil {
		t.Fatal(err)
	}
	check(a, "review", "deploy")
}

func TestExtensionScopeChecks(t *testing.T) {
	s, _, _, _ := newTestService(t)
	dir := t.TempDir()
	change := ExtensionChange{Scope: "project", Source: "global", Kind: "tool", Server: "x", Names: []string{"one"}, Mode: "on"}
	for _, path := range []string{"", ".", filepath.Join(dir, "missing")} {
		if err := s.SetExtensionPreference(t.Context(), path, change); err == nil {
			t.Fatalf("accepted path %q", path)
		}
	}
	change.Scope = "global"
	if err := s.SetExtensionPreference(t.Context(), dir, change); err == nil {
		t.Fatal("project wrote global preferences")
	}
	change.Source = "project"
	if err := s.SetExtensionPreference(t.Context(), "", change); err == nil {
		t.Fatal("global wrote project preferences")
	}
}
