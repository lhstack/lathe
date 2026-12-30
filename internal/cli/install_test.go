package cli

import (
	"context"
	"slices"
	"testing"
)

func TestCLIManagerPlanAndValidation(t *testing.T) {
	for _, tt := range []struct {
		os, program string
		root        bool
		want        string
	}{
		{"darwin", "brew", false, "brew"}, {"darwin", "", false, ""}, {"windows", "winget", false, "winget"}, {"windows", "", false, ""},
		{"linux", "apt-get", false, ""}, {"linux", "apt-get", true, "apt-get"}, {"linux", "apk", true, "apk"}, {"linux", "dnf", true, "dnf"}, {"linux", "brew", false, "brew"},
	} {
		plan := nodePlan(tt.os, tt.root, func(p string) bool { return tt.program == p })
		if plan.program != tt.want || (plan.program == "" && plan.hint == "") || slices.Contains(plan.args, "sudo") {
			t.Fatal(tt, plan)
		}
		if tt.want == "winget" && !slices.Contains(plan.args, "user") {
			t.Fatal("missing user scope")
		}
	}
	versions := map[string]string{"npm": "10.1.2", "bun": "1.2.0"}
	m := fixtureManager(t, versions)
	m.cache.Latest = map[string]string{"bun": "1.2.1"}
	installs := 0
	m.install = func(_ context.Context, _ commandEnv, program string, args []string) error {
		installs++
		if program != "npm" || !slices.Equal(args, []string{"install", "-g", "bun@latest"}) {
			t.Fatal(program, args)
		}
		versions["bun"] = "1.2.1"
		return nil
	}
	for _, bad := range [][3]string{{"npm", "npm", "install"}, {"npm", "npm", "update"}, {"pnpm", "npm", "update"}, {"pnpm", "sh", "install"}, {"pnpm", "npm", "other"}, {"unknown", "npm", "install"}, {"bun", "npm", "install"}, {"bun", "brew", "update"}, {"bun", "", "update"}} {
		if _, err := m.InstallManager(bad[0], bad[1], bad[2]); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if installs != 0 {
		t.Fatal("installed without confirmed plan")
	}
	m.mu.Lock()
	_, err := m.InstallManager("bun", "npm", "update")
	m.mu.Unlock()
	if err == nil || installs != 0 {
		t.Fatal("concurrent installation allowed")
	}
	if s, err := m.InstallManager("bun", "npm", "update"); err != nil || installs != 1 || s.Managers[2].Update || s.Managers[2].Installed != "1.2.1" {
		t.Fatal(s, err)
	}
}
