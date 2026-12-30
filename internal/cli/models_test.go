package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"lathe/internal/config"
)

func TestCLIModelAPIBySource(t *testing.T) {
	const key = "fixture-api-key"
	for _, protocol := range []string{config.ProtocolCodexCLI, config.ProtocolClaudeCLI} {
		for _, source := range []string{config.CLIAuthKey, config.CLIAuthLocal} {
			t.Run(protocol+"/"+source, func(t *testing.T) {
				o := Options{Protocol: protocol, Source: source}
				if !config.DesktopCLI {
					if _, err := ListModels(t.Context(), o); !errors.Is(err, errDesktop) {
						t.Fatal(err)
					}
					return
				}
				t.Setenv("PATH", t.TempDir())
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/gateway/v1/models" || r.Method != http.MethodGet {
						t.Error("unexpected API operation")
					}
					if protocol == config.ProtocolClaudeCLI {
						if r.Header.Get("x-api-key") != key || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
							t.Error("wrong Anthropic auth")
						}
						if r.URL.Query().Get("after_id") == "first" {
							fmt.Fprint(w, `{"data":[{"id":"second"}],"has_more":false}`)
							return
						}
						fmt.Fprint(w, `{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`)
						return
					}
					if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("x-api-key") != "" {
						t.Error("wrong Codex auth")
					}
					fmt.Fprint(w, `{"data":[{"id":"first"},{"id":"first"},{"id":"bad id"},{"id":"fixture-api-key"},{"id":"second"}]}`)
				}))
				defer server.Close()
				base := server.URL + "/gateway/v1/"
				if source == config.CLIAuthKey {
					o.BaseURL, o.APIKey = base, key
				} else {
					dir := t.TempDir()
					t.Setenv("CODEX_HOME", dir)
					t.Setenv("CLAUDE_CONFIG_DIR", dir)
					t.Setenv("FIXTURE_API_KEY", key)
					file, data := "config.toml", `model_provider="selected"
[model_providers.selected]
base_url="`+base+`"
env_key="FIXTURE_API_KEY"
wire_api="responses"`
					if protocol == config.ProtocolClaudeCLI {
						file, data = "settings.json", `{"env":{"ANTHROPIC_BASE_URL":"`+base+`messages","ANTHROPIC_API_KEY":"`+key+`"}}`
					}
					if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				ids, err := ListModels(t.Context(), o)
				if err != nil || !slices.Equal(ids, []string{"first", "second"}) {
					t.Fatal(ids, err)
				}
			})
		}
	}
}

func TestCLIModelAPIRejectsRedirectsAndRawErrors(t *testing.T) {
	if !config.DesktopCLI {
		t.Skip("desktop HTTP calls")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect/v1/models":
			http.Redirect(w, r, "/untrusted", 302)
		case "/denied/v1/models":
			http.Error(w, "fixture-secret", 401)
		case "/bad/v1/models":
			fmt.Fprint(w, `{"error":"fixture-secret"}`)
		case "/repeat/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"m"}],"has_more":true,"last_id":"m"}`)
		default:
			t.Error("followed redirect or switched endpoints")
		}
	}))
	defer s.Close()
	for _, path := range []string{"redirect", "denied", "bad", "repeat"} {
		o := Options{Protocol: config.ProtocolClaudeCLI, Source: config.CLIAuthKey, BaseURL: s.URL + "/" + path, APIKey: "fixture-secret"}
		if ids, err := ListModels(t.Context(), o); err == nil || ids != nil || strings.Contains(err.Error(), "fixture-secret") || strings.Contains(err.Error(), s.URL) {
			t.Fatal("unexpected results or unsafe error")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := ListModels(ctx, o); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

func catalogProcess(t *testing.T, replies ...string) (*process, func() string) {
	t.Helper()
	in, err := os.CreateTemp(t.TempDir(), "requests")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close() })
	p := &process{in: in, frames: make(chan []byte, len(replies))}
	for _, r := range replies {
		p.frames <- []byte(r)
	}
	close(p.frames)
	return p, func() string {
		data, err := os.ReadFile(in.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
}

func TestCLICodexModelList(t *testing.T) {
	for _, final := range []string{`"nextCursor":null`, `"nextCursor":"next"`} {
		p, sent := catalogProcess(t, `{"id":1,"result":{}}`,
			`{"id":5,"result":{"defaultProviderId":"openai","data":[{"id":"openai","settings":{"type":"openai"},"baseUrl":null}]}}`,
			`{"id":2,"result":{"account":{"type":"chatgpt"},"requiresOpenaiAuth":true}}`,
			`{"id":6,"result":{"data":[{"id":"one","supportedReasoningEfforts":[{"reasoningEffort":"max"},{"reasoningEffort":"ultra"},{"reasoningEffort":"persistent"}],"inputModalities":["audio","video"]},{"id":"secret","hidden":true},{"id":"bad id"}],"nextCursor":"next"}}`,
			`{"id":7,"result":{"data":[{"id":"one"},{"id":"two","inputModalities":[]}],`+final+`}}`)
		var catalog CodexCatalog
		ids, err := codexModels(t.Context(), p, func(c CodexCatalog) { catalog = c })
		if strings.Contains(final, "null") {
			if err != nil || !slices.Equal(ids, []string{"one", "two"}) {
				t.Fatal(ids, err)
			}
			if len(catalog) != 2 || !slices.Equal(catalog["one"].Efforts, []string{"max", "persistent"}) || !slices.Equal(catalog["one"].Inputs, []string{"audio"}) || catalog["two"].Inputs == nil || catalog["two"].Efforts != nil {
				t.Fatalf("unexpected client capabilities: %#v", catalog)
			}
		} else if !errors.Is(err, errModelList) || ids != nil || catalog != nil {
			t.Fatal("accepted repeated cursor")
		}
		requests := sent()
		if strings.Count(requests, `"model/list"`) != 2 || !strings.Contains(requests, `"cursor":"next"`) || !strings.Contains(requests, `"includeHidden":false`) || strings.Contains(requests, "/start") {
			t.Fatal("unexpected catalog protocol", requests)
		}
	}
}

func TestCLIClaudeModelList(t *testing.T) {
	for _, mode := range []string{"dontAsk", "default"} {
		p, sent := catalogProcess(t,
			`{"type":"control_response","response":{"request_id":"initialize","subtype":"success","response":{"current_permission_mode":"`+mode+`","account":{"apiProvider":"firstParty","tokenSource":"claude.ai","email":"private"},"models":[{"value":"sonnet[1m]","displayName":"Sonnet"},{"value":"haiku"},{"displayName":"private"}]}}}`,
			`{"type":"control_response","response":{"request_id":"get_settings","subtype":"success","response":{"effective":{"disableAllHooks":true}}}}`)
		ids, err := claudeModels(&turn{ctx: t.Context()}, p)
		if mode == "dontAsk" {
			if err != nil || !slices.Equal(ids, []string{"sonnet[1m]", "haiku"}) || strings.Count(sent(), `"control_request"`) != 2 {
				t.Fatal(ids, err)
			}
		} else if !errors.Is(err, errIsolation) || ids != nil {
			t.Fatal("unverified isolation")
		}
		if strings.Contains(sent(), `"user"`) {
			t.Fatal("sent inference request")
		}
	}
}
