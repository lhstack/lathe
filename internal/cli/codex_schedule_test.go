package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
	"lathe/internal/events"
)

func TestScheduledThreadContracts(t *testing.T) {
	dir := t.TempDir()
	r := fields{"thread": fields{"id": "tmp", "ephemeral": true}, "cwd": dir, "modelProvider": "lathe", "model": "fixture",
		"approvalPolicy": "never", "approvalsReviewer": "user", "instructionSources": []string{}, "sandbox": fields{"type": "dangerFullAccess"}}
	verify := func(search bool) error {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return verifyScheduledThread(gjson.ParseBytes(b), dir, "lathe", "fixture", search)
	}
	if verify(true) != nil || verify(false) == nil {
		t.Fatal("wrong routing for omitted isolatedDynamicTools")
	}
	r["isolatedDynamicTools"] = true
	if verify(false) != nil || verify(true) == nil {
		t.Fatal("dynamic-only router must not claim search support")
	}
	for key, invalid := range (fields{"model": "other", "modelProvider": "other", "cwd": t.TempDir(), "thread": fields{"id": "persistent"},
		"sandbox": fields{"type": "readOnly"}, "instructionSources": []string{"extra"}, "approvalPolicy": "on-request"}) {
		before := r[key]
		r[key] = invalid
		if !errors.Is(verify(false), errIsolation) {
			t.Fatal("unsafe receipt", key)
		}
		r[key] = before
	}
	if scheduledEventAllowed("item/started", gjson.Parse(`{"item":{"type":"commandExecution"}}`)) || scheduledEventAllowed("item/fileChange/outputDelta", gjson.Result{}) {
		t.Fatal("accepted a native tool")
	}
	tr := turn{scheduled: true, ephemeralSearch: func(events.SearchRecord) {}, catalog: catalog{names: map[string]string{"bash": "bash"}}}
	if tr.codexToolName(gjson.Parse(`{"tool":"bash","namespace":"lathe_schedule"}`)) != "bash" || tr.codexToolName(gjson.Parse(`{"tool":"bash","namespace":"lathe_control"}`)) != "" || tr.codexToolName(gjson.Parse(`{"tool":"other","namespace":"lathe_schedule"}`)) != "" {
		t.Fatal("accepted a different catalog")
	}
}

// Explicit opt-in only. Use a real local CLI with a disposable static-key
// profile and a loopback stub. No credentials, real upstream or tool dispatch.
func TestScheduledCodexLoopback(t *testing.T) {
	if os.Getenv("LATHE_TEST_CODEX_LOOPBACK") != "1" {
		t.Skip("requires local Codex CLI")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ZDOTDIR", t.TempDir())
	for _, live := range []bool{false, true} {
		for _, tool := range []bool{false, true} {
			t.Run(fmt.Sprintf("search=%t/tool=%t", live, tool), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				seen := make(chan []string, 2)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/responses" {
						http.NotFound(w, r)
						return
					}
					b, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					var names []string
					for _, spec := range gjson.GetBytes(b, "tools").Array() {
						switch spec.Get("type").Str {
						case "function":
							names = append(names, spec.Get("name").Str)
						case "namespace":
							for _, child := range spec.Get("tools").Array() {
								names = append(names, spec.Get("name").Str+"."+child.Get("name").Str)
							}
						default:
							names = append(names, spec.Get("type").Str)
						}
					}
					select {
					case seen <- names:
					default:
						t.Error("unexpected model retry")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					if tool && !strings.Contains(string(b), "fixture-result") {
						writeScheduledCall(t, w, live)
						return
					}
					for _, msg := range []string{
						`{"type":"response.created","response":{"id":"resp_1"}}`,
						`{"type":"response.output_item.added","item":{"type":"message","id":"m1","role":"assistant","content":[]}}`,
						`{"type":"response.output_text.delta","item_id":"m1","output_index":0,"content_index":0,"delta":"scheduled-ok"}`,
						`{"type":"response.output_item.done","item":{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"scheduled-ok"}]}}`,
						`{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`,
					} {
						fmt.Fprintf(w, "data: %s\n\n", msg)
					}
				}))
				defer srv.Close()
				m, err := NewScheduled(ctx, Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, Model: "gpt-5.4", APIKey: "fixture", BaseURL: srv.URL + "/v1", DataDir: t.TempDir()}, live, func(events.SearchRecord) {})
				if err != nil {
					t.Fatal(err)
				}
				defer m.Close()
				var want []string
				if tool {
					m.tools = []*schema.ToolInfo{{Name: "bash", Desc: "fixture only"}}
					if live {
						want = append(want, "lathe_schedule.bash")
					} else {
						want = append(want, "bash")
					}
				}
				if live {
					want = append(want, "web_search")
				}
				input := []*schema.Message{schema.UserMessage("offline fixture")}
				msg, err := m.Generate(ctx, input)
				requests := 1
				if tool {
					if err != nil || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Name != "bash" {
						t.Fatalf("tool=%v err=%v", msg, err)
					}
					// Never execute the fake tool. Verify the real protocol pairs a synthetic result.
					input = append(input, msg, schema.ToolMessage("fixture-result", msg.ToolCalls[0].ID, schema.WithToolName("bash")))
					msg, err = m.Generate(ctx, input)
					requests++
				}
				if err != nil || msg.Content != "scheduled-ok" {
					t.Fatalf("result=%v err=%v", msg, err)
				}
				if len(seen) != requests {
					t.Fatalf("requests=%d want=%d", len(seen), requests)
				}
				for range requests {
					got := <-seen
					slices.Sort(got)
					if !slices.Equal(got, want) {
						t.Fatalf("tools %v, want %v", got, want)
					}
				}
			})
		}
	}
}

func writeScheduledCall(t *testing.T, w http.ResponseWriter, live bool) {
	item := fields{"type": "function_call", "name": "bash", "id": "fc_1", "call_id": "call1", "arguments": `{}`}
	if live {
		item["namespace"] = scheduleNamespace
	}
	fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_tool\"}}\n\n")
	for _, kind := range []string{"response.output_item.added", "response.output_item.done"} {
		payload, err := json.Marshal(fields{"type": kind, "item": item})
		if err != nil {
			t.Error(err)
		}
		fmt.Fprintf(w, "data: %s\n\n", payload)
	}
	fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_tool\",\"status\":\"completed\"}}\n\n")
}

func TestScheduledRejectsUnconfirmedLiveRouter(t *testing.T) {
	router := fields{"enabled": false, "direct_only_tool_namespaces": []string{"web", scheduleNamespace}, "excluded_tool_namespaces": []string{"functions"}}
	flags := fields{"code_mode": router, "skip_host_skill_discovery": true}
	for _, key := range []string{"code_mode_only", "code_mode_only_strict_3p_tools", "shell_tool", "view_image", "hooks", "goals", "image_generation", "multi_agent", "multi_agent_v2", "apps", "plugins", "memories", "request_permissions", "skill_mcp_dependency_install"} {
		flags[key] = false
	}
	config := fields{"features": flags, "web_search": "live", "mcp_servers": fields{}, "agents": fields{"enabled": false}, "skills": fields{"bundled": fields{"enabled": false}, "include_instructions": false}}
	verify := func() error {
		b, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		return verifyScheduledConfig(gjson.ParseBytes(b), true)
	}
	if err := verify(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		group fields
		key   string
		value any
	}{
		{config, "web_search", "disabled"}, {flags, "shell_tool", true}, {flags, "goals", nil}, {flags, "hooks", true},
		{router, "direct_only_tool_namespaces", []string{"web", "functions"}}, {router, "excluded_tool_namespaces", nil},
	} {
		original := change.group[change.key]
		change.group[change.key] = change.value
		if !errors.Is(verify(), errIsolation) {
			t.Fatal("ignored configuration mismatch", change.key)
		}
		change.group[change.key] = original
	}
}
