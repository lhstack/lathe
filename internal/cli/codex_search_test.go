package cli

import (
	"errors"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

func TestCodexSearchPairingAndSteps(t *testing.T) {
	var records []events.SearchRecord
	items := newCodexItems(&turn{ephemeralSearch: func(r events.SearchRecord) { records = append(records, r) }})
	query := gjson.Parse(`{"threadId":"th","turnId":"t","item":{"id":"one","type":"webSearch","action":{"type":"search","queries":["alpha","beta"]}}}`)
	if err := items.observeControlSearch("item/started", query, "other", "t"); !errors.Is(err, errPair) {
		t.Fatal("wrong thread accepted", err)
	}
	if err := items.observeControlSearch("item/started", query, "th", "other"); !errors.Is(err, errPair) {
		t.Fatal("wrong turn accepted", err)
	}
	for _, method := range []string{"item/started", "item/completed", "item/completed"} {
		if err := items.observeControlSearch(method, query, "th", "t"); err != nil {
			t.Fatal(err)
		}
	}
	if len(records) != 2 || records[0].ID != records[1].ID || records[0].Status != "running" || records[1].Status != "ok" || records[0].Revision >= records[1].Revision || len(records[1].Steps) != 2 {
		t.Fatal("unpaired search events", records)
	}
	for _, tc := range []struct{ action, kind, query string }{
		{"openPage", "open_page", ""}, {"findInPage", "find_in_page", "term"},
	} {
		item := gjson.Parse(`{"action":{"type":"` + tc.action + `","url":"https://example.org/","pattern":"term"}}`)
		r := codexSearch("two", item, events.ToolStatusOK)
		if len(r.Steps) != 1 || r.Steps[0].Kind != tc.kind || r.Steps[0].Query != tc.query || len(r.Citations)+len(r.Pages) != 0 {
			t.Fatal("unexpected search details", r)
		}
	}
}
