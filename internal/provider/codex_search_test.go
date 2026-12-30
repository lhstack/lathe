package provider

import (
	"testing"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/events"
)

func TestCodexNativeSearchCards(t *testing.T) {
	var records []events.SearchRecord
	observe := codexSearchObserver(func(e events.SearchRecord) { records = append(records, e) })
	observe(cli.CodexSearch{ID: "one", Action: "search", Queries: []string{"hello", "hello"}})
	observe(cli.CodexSearch{ID: "two", Action: "openPage", URL: "https://example.org/a"})
	observe(cli.CodexSearch{ID: "two", Action: "openPage", URL: "https://example.org/a", Completed: true})
	observe(cli.CodexSearch{ID: "one", Action: "search", Queries: []string{"hello", "world"}, Completed: true})
	observe(cli.CodexSearch{ID: "find", Action: "findInPage", URL: "https://example.org/b", Pattern: "term"})
	observe(cli.CodexSearch{ID: "find", Action: "findInPage", URL: "file:///private", Completed: true})
	if len(records) != 6 || records[0].ID == records[1].ID || records[1].ID != records[2].ID || records[0].ID != records[3].ID || records[0].Status != "running" || records[3].Status != "ok" || records[3].Revision <= records[0].Revision {
		t.Fatal("unpaired search cards", records)
	}
	if len(records[3].Steps) != 2 || records[2].Steps[0].Kind != "open_page" || len(records[5].Steps) != 1 || records[5].Steps[0].Kind != "find_in_page" || records[5].Steps[0].Query != "term" {
		t.Fatal("incorrect search steps", records)
	}
	for _, r := range records {
		if len(r.Citations)+len(r.Pages) != 0 {
			t.Fatal("invented citations from search actions")
		}
	}
}

func TestCodexSearchOptions(t *testing.T) {
	for _, protocol := range []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI} {
		c := Credentials{Protocol: protocol}
		if c.CLIOptions().WebSearch {
			t.Fatal("search enabled by default")
		}
		c.SetNativeTools(config.NativeSearch)
		if c.CLIOptions().WebSearch != (protocol == config.ProtocolCodexCLI) {
			t.Fatal("wrong search permission")
		}
		c.SetNativeTools(0)
		if c.CLIOptions().WebSearch {
			t.Fatal("search authorization leaked to next turn")
		}
	}
}
