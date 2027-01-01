package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

func TestCodexControlSearchPolicy(t *testing.T) {
	dir := t.TempDir()
	response := fields{
		"thread": fields{"id": "temp", "ephemeral": true}, "cwd": dir, "modelProvider": "lathe", "model": "test",
		"approvalPolicy": "never", "approvalsReviewer": "user", "instructionSources": []string{},
		"sandbox": fields{"type": "readOnly", "networkAccess": false}, "isolatedDynamicTools": false,
	}
	verify := func() error {
		data, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		return verifyControlSearchThread(gjson.ParseBytes(data), dir, "lathe", "test")
	}
	if err := verify(); err != nil {
		t.Fatal(err)
	}
	for k, invalid := range map[string]any{
		"thread": fields{"id": "normal", "ephemeral": false}, "cwd": t.TempDir(), "isolatedDynamicTools": true,
		"instructionSources": []string{"unexpected"}, "sandbox": fields{"type": "readOnly", "networkAccess": true},
	} {
		before := response[k]
		response[k] = invalid
		if verify() == nil {
			t.Fatalf("accepted unsafe thread: %s", k)
		}
		response[k] = before
	}
	off := strings.Join(codexArgs(Options{}), " ")
	on := strings.Join(codexArgs(Options{ephemeralSearch: func(events.SearchRecord) {}}), " ")
	if !strings.Contains(off, `web_search="disabled"`) || strings.Contains(off, `web_search="live"`) || strings.Contains(on, `web_search="disabled"`) {
		t.Fatal("wrong search mode")
	}
	for _, arg := range []string{`web_search="live"`, "features.shell_tool=false", "features.view_image=false", "features.plugins=false", "agents.enabled=false", "sandbox_workspace_write.network_access=false"} {
		if !strings.Contains(on, arg) {
			t.Fatal("missing", arg)
		}
	}
}

func TestCodexControlSearchEvents(t *testing.T) {
	var records []events.SearchRecord
	c := newCodexItems(&turn{catalog: catalog{names: map[string]string{"read": "read"}}})
	start := gjson.Parse(`{"threadId":"tmp","turnId":"one","item":{"id":"search","type":"webSearch","query":"sample"}}`)
	if err := c.observeControlSearch("item/started", start, "tmp", "one"); !errors.Is(err, errIsolation) {
		t.Fatal("accepted an unrequested search", err)
	}
	c.t.ephemeralSearch = func(r events.SearchRecord) { records = append(records, r) }
	if c.t.codexToolName(gjson.Parse(`{"tool":"read"}`)) != "" || c.t.codexToolName(gjson.Parse(`{"tool":"read","namespace":"lathe_control"}`)) != "read" {
		t.Fatal("wrong control tool namespace")
	}
	if c.observeControlSearch("item/started", start, "other", "one") != errPair || c.observeControlSearch("item/started", start, "tmp", "two") != errPair {
		t.Fatal("crossed thread or turn")
	}
	if err := c.observeControlSearch("item/started", start, "tmp", "one"); err != nil {
		t.Fatal(err)
	}
	end := gjson.Parse(`{"threadId":"tmp","turnId":"one","item":{"id":"search","type":"webSearch","status":"failed","error":"HTTP 401 fixture-secret"}}`)
	for range 2 {
		if err := c.observeControlSearch("item/completed", end, "tmp", "one"); err != nil {
			t.Fatal(err)
		}
	}
	if len(records) != 2 || records[0].Status != "running" || records[1].Status != "error" || records[1].Revision != 2 || strings.Contains(records[1].Error, "fixture-secret") {
		t.Fatal("invalid search lifecycle or leaked diagnostics")
	}
}
