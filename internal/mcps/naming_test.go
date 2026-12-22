package mcps

import (
	"strings"
	"testing"
)

func TestExposedNameSeparatesServersWithSameToolName(t *testing.T) {
	first := exposedName("docs", "search")
	second := exposedName("code", "search")
	if first != "mcp__docs__search" || second != "mcp__code__search" || first == second {
		t.Fatalf("MCP tool names must include server and tool names: %q, %q", first, second)
	}
}

func TestExposedNameEncodesUnicodeAsASCIIAndStaysStable(t *testing.T) {
	first := exposedName("文档服务", "搜索文档")
	if first != exposedName("文档服务", "搜索文档") {
		t.Fatalf("encoded name is not stable: %q", first)
	}
	if len(first) > maxToolNameRunes {
		t.Fatalf("encoded name length = %d: %q", len(first), first)
	}
	for _, c := range first {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			t.Fatalf("tool name contains API-incompatible character %q: %q", c, first)
		}
	}
	if first == exposedName("文档服务", "查询文档") {
		t.Fatal("different Unicode tools received the same model name")
	}
}

func TestExposedNameBoundsLongASCIIComponentsWithoutCollisions(t *testing.T) {
	first := exposedName(strings.Repeat("s", 90), strings.Repeat("t", 90))
	second := exposedName(strings.Repeat("s", 89)+"x", strings.Repeat("t", 90))
	if len(first) > maxToolNameRunes || len(second) > maxToolNameRunes || first == second {
		t.Fatalf("long names must stay bounded and distinct: %q, %q", first, second)
	}
}
