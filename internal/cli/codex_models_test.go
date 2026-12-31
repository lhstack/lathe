package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
	"lathe/internal/config"
)

func TestCodexGatewayCatalog(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-secret" || r.Method != "GET" {
			t.Error("unexpected request")
		}
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"gpt-6.3-astra"},{"id":"gpt-6.3-astra"},{"id":"hidden","hidden":true}]}`)
		case "/catalog":
			fmt.Fprint(w, `{"models":[{"slug":"gpt-6-astra"}]}`)
		case "/unauthorized":
			http.Error(w, "synthetic-secret", 401)
		case "/redirect":
			http.Redirect(w, r, "/catalog", 302)
		default:
			t.Error("unexpected endpoint")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, BaseURL: server.URL + "/v1/", APIKey: "synthetic-secret"}
	ids, err := ListCodexModels(t.Context(), o)
	if err != nil || !slices.Equal(ids, []string{"gpt-6.3-astra"}) {
		t.Fatal(ids, err)
	}
	o.Source = config.CLIAuthLocal
	o.CatalogURL = server.URL + "/catalog"
	if ids, err = gatewayModels(t.Context(), o); err != nil || !slices.Equal(ids, []string{"gpt-6-astra"}) {
		t.Fatal(ids, err)
	}
	for _, address := range []string{"https://example.invalid/catalog", server.URL + "/catalog?key=synthetic-secret", server.URL + "/redirect", server.URL + "/unauthorized"} {
		o.CatalogURL = address
		if _, err = gatewayModels(t.Context(), o); err == nil || strings.Contains(err.Error(), "synthetic-secret") {
			t.Fatal("accepted unsafe response", err)
		}
	}
	if !strings.Contains(err.Error(), "鉴权失败") {
		t.Fatal(err)
	}
}

func TestCodexOfficialCatalogPagination(t *testing.T) {
	var count int
	ids, err := codexPages(t.Context(), "openai", func(_ context.Context, id int, method string, params fields) (gjson.Result, error) {
		count++
		if id != 9+count || method != "model/list" || params["modelProvider"] != "openai" || params["includeHidden"] != false {
			t.Fatal(method, params)
		}
		if count == 1 {
			return gjson.Parse(`{"data":[{"model":"a","id":"alias"},{"model":"b","hidden":true}],"nextCursor":"page2"}`), nil
		}
		if params["cursor"] != "page2" {
			t.Fatal("missing next cursor")
		}
		return gjson.Parse(`{"data":[{"model":"a"},{"model":"c"}],"nextCursor":null}`), nil
	})
	if err != nil || count != 2 || !slices.Equal(ids, []string{"a", "c"}) {
		t.Fatal(ids, count, err)
	}
	for _, raw := range []string{`{"data":[],"nextCursor":"loop"}`, `{"data":[{"model":"not a valid id"}]}`, `{"data":null}`} {
		_, err = codexPages(t.Context(), "openai", func(context.Context, int, string, fields) (gjson.Result, error) { return gjson.Parse(raw), nil })
		if err == nil {
			t.Fatal("invalid page accepted")
		}
	}
}

func TestCodexLocalStandaloneSearch(t *testing.T) {
	dir := t.TempDir()
	env := commandEnv{profiles: map[string]string{"CODEX_HOME": dir}}
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthLocal}
	const body = `model_provider = "selected"
[model_providers.other]
supports_standalone_web_search = false
[model_providers.selected]
base_url = "https://example.invalid/v1"
api_key = "fixture"
`
	for _, value := range []string{"", "false", "true", `"not a boolean"`} {
		cfg := body
		if value != "" {
			cfg += "supports_standalone_web_search = " + value + "\n"
		}
		fixtureFile(t, filepath.Join(dir, "config.toml"), cfg)
		resolved, err := env.localConfig(t.Context(), o)
		if value == `"not a boolean"` {
			if err == nil {
				t.Fatal("accepted invalid provider flag")
			}
			continue
		}
		flag := resolved.standaloneWebSearch
		if err != nil || (flag == nil) != (value == "") || (flag != nil && *flag != (value == "true")) {
			t.Fatal("wrong selected provider flag", value, err)
		}
	}
}

func TestCodexLocalEnvOptIn(t *testing.T) {
	dir := t.TempDir()
	env := commandEnv{profiles: map[string]string{"CODEX_HOME": dir}}
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthLocal}
	t.Setenv("OPENAI_API_KEY", "synthetic-secret")
	const body = `model_provider = "OpenAI"
[model_providers.OpenAI]
base_url = "https://example.invalid/v1"
model_catalog_url = "https://example.invalid/v1/models"
wire_api = "responses"
requires_openai_auth = true
`
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := env.localConfig(t.Context(), o); err == nil || !strings.Contains(err.Error(), "env_key") {
		t.Fatal("implicit environment key accepted", err)
	}
	if err := os.WriteFile(path, []byte(body+`env_key = "OPENAI_API_KEY"`), 0600); err != nil {
		t.Fatal(err)
	}
	resolved, err := env.localConfig(t.Context(), o)
	if err != nil || resolved.CatalogURL != "https://example.invalid/v1/models" || resolved.APIKey != "synthetic-secret" {
		t.Fatal("failed to resolve explicit env_key", err)
	}
	if data, err := json.Marshal(resolved); err != nil || strings.Contains(string(data), "synthetic-secret") || strings.Contains(string(data), "example.invalid") {
		t.Fatal("serialized credentials")
	}
}

func TestCodexAudioAndDiagnostics(t *testing.T) {
	encoded := "YXVkaW8="
	msg := schema.UserMessage("audio")
	msg.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeAudioURL, Audio: &schema.MessageInputAudio{MessagePartCommon: schema.MessagePartCommon{MIMEType: "audio/wav", Base64Data: &encoded}}}}
	req, err := prepareRequest([]*schema.Message{msg}, nil, catalog{}, Options{Protocol: config.ProtocolCodexCLI})
	if err != nil {
		t.Fatal(err)
	}
	input := req.codexInput
	if len(input) != 2 || input[1]["type"] != "audio" || input[1]["url"] != "data:audio/wav;base64,YXVkaW8=" {
		t.Fatal(input)
	}
	if _, err := prepareRequest([]*schema.Message{msg}, nil, catalog{}, Options{Protocol: config.ProtocolClaudeCLI}); err == nil {
		t.Fatal("Claude accepted audio")
	}
	p := &process{diagnostic: &bounded{}, exited: make(chan struct{})}
	p.diagnostic.Write([]byte("Error: unknown configuration field `synthetic-secret`"))
	close(p.exited)
	err = p.codexExit("initialize", errProcess)
	if !strings.Contains(err.Error(), "启动选项") || strings.Contains(err.Error(), "synthetic-secret") {
		t.Fatal(err)
	}
}

func TestCodexSteerInputPreservesAudioOrder(t *testing.T) {
	voice := func(text, data string) *schema.Message {
		m := schema.UserMessage(text)
		m.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeAudioURL,
			Audio: &schema.MessageInputAudio{MessagePartCommon: schema.MessagePartCommon{MIMEType: "audio/wav", Base64Data: &data}}}}
		return m
	}
	batch := []*schema.Message{voice("a", "YQ=="), voice("b", "Yg=="), schema.UserMessage("c")}
	input, err := codexSteerInput(batch)
	if err != nil || len(input) != 5 || input[0]["text"] != "a" || input[1]["url"] != "data:audio/wav;base64,YQ==" ||
		input[2]["text"] != "b" || input[3]["url"] != "data:audio/wav;base64,Yg==" || input[4]["text"] != "c" {
		t.Fatal("steering reordered media", err)
	}
	// If a reply ended before delivery, these same messages start the next native turn.
	MarkCodexInput(batch[0])
	req, err := prepareRequest(batch, &CodexSession{}, catalog{}, Options{Protocol: config.ProtocolCodexCLI})
	if err != nil {
		t.Fatal(err)
	}
	start := req.codexInput
	if len(start) != 5 || start[0]["text"] != "a" || start[1]["url"] != "data:audio/wav;base64,YQ==" ||
		start[2]["text"] != "b" || start[3]["url"] != "data:audio/wav;base64,Yg==" || start[4]["text"] != "c" {
		t.Fatal("turn/start reordered pending audio")
	}
	if _, err := codexSteerInput([]*schema.Message{schema.ToolMessage("x", "call")}); err == nil {
		t.Fatal("tool result accepted as user steering")
	}
}
