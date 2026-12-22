package mcps

import "testing"

func TestExposedNameSeparatesServersWithSameToolName(t *testing.T) {
	first := exposedName("docs", "search")
	second := exposedName("code", "search")
	if first != "mcp__docs__search" || second != "mcp__code__search" || first == second {
		t.Fatalf("MCP tool names must include server and tool names: %q, %q", first, second)
	}
}
