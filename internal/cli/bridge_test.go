package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func TestCLIStaticSources(t *testing.T) {
	for _, test := range []struct{ p, dir, file, body string }{
		{config.ProtocolClaudeCLI, "CLAUDE_CONFIG_DIR", "settings.json", `{"env":{"ANTHROPIC_BASE_URL":"https://example.org","ANTHROPIC_API_KEY":"test-key"}}`},
		{config.ProtocolCodexCLI, "CODEX_HOME", "config.toml", `model_provider="mine"
[model_providers.mine]
base_url="https://example.org"
env_key="DEMO_API_KEY"
wire_api="responses"`},
	} {
		dir := t.TempDir()
		t.Setenv(test.dir, dir)
		t.Setenv("DEMO_API_KEY", "test-key")
		path := filepath.Join(dir, test.file)
		if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
			t.Fatal(err)
		}
		o := Options{Protocol: test.p, Source: config.CLIAuthLocal}
		if !config.DesktopCLI {
			if err := Check(t.Context(), o); !errors.Is(err, errDesktop) {
				t.Fatal(err)
			}
			continue
		}
		got, err := localConfig(o)
		if err != nil || got.BaseURL != "https://example.org" || got.APIKey != "test-key" {
			t.Fatal("local config", err)
		}
		raw, _ := json.Marshal(got)
		if strings.Contains(string(raw), "test-key") || strings.Contains(string(raw), "example.org") {
			t.Fatal("resolved credentials serialized")
		}
		if err := os.WriteFile(path, []byte("malformed test-key"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := localConfig(o); err == nil || strings.Contains(err.Error(), "test-key") {
			t.Fatal("expected redacted error")
		}
		if err := ValidateProvider(got, false); err == nil {
			t.Fatal("local mode accepted explicit details")
		}
		got.Source = config.CLIAuthOfficial
		if err := ValidateProvider(got, false); err == nil {
			t.Fatal("official mode accepted explicit details")
		}
		got.Source = config.CLIAuthKey
		for _, url := range []string{"", "http://example.org", "https://u:p@example.org", "https://example.org/?token=a", "https://example.org/#secret"} {
			got.BaseURL = url
			if err := ValidateProvider(got, false); err == nil {
				t.Error("invalid endpoint accepted")
			}
		}
	}
}

func TestCLIIsolationAndMCPPairing(t *testing.T) {
	cat := catalog{specs: []function{{Name: "read"}}, names: map[string]string{"read": "read"}}
	for _, unexpected := range []string{`["Bash"]`, `["mcp__lathe__read","mcp__lathe__read"]`, `[]`} {
		if err := cat.validateInit(gjson.Parse(`{"permissionMode":"dontAsk","tools":` + unexpected + `,"mcp_servers":[{"name":"lathe","status":"connected"}]}`)); !errors.Is(err, errIsolation) {
			t.Fatal("accepted extra, duplicate or missing tools", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	turn := &turn{ctx: ctx, catalog: cat, events: make(chan event, 4)}
	bridge, err := turn.openMCP(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.close()
	req := httptest.NewRequest(http.MethodPost, "http://"+bridge.address+"/mcp", nil)
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, req)
	if res.Code != 403 {
		t.Fatal("accepted unauthenticated request")
	}
	close(bridge.ready)
	if !bridge.expect("a", "read", `{"b":2,"a":1}`) || bridge.expect("a", "read", `{}`) {
		t.Fatal("duplicate assistant event")
	}
	if err := bridge.claim(ctx, "a", "read", []byte(`{"b":3}`)); !errors.Is(err, errPair) {
		t.Fatal("mismatched arguments")
	}
	if err := bridge.claim(ctx, "a", "read", []byte(`{"a":1,"b":2}`)); err != nil {
		t.Fatal(err)
	}
	if err := bridge.claim(ctx, "a", "read", []byte(`{"a":1,"b":2}`)); !errors.Is(err, errPair) {
		t.Fatal("duplicate MCP call")
	}
	if len(turn.events) != 0 {
		t.Fatal("unexpected execution")
	}
}

func TestCLIResultsByIDAndHistory(t *testing.T) {
	a := &invocation{id: "a", name: "read", answer: make(chan result, 1)}
	b := &invocation{id: "b", name: "read", answer: make(chan result, 1)}
	turn := &turn{ctx: t.Context(), waiting: []*invocation{a, b}}
	one, two := schema.ToolMessage("1", "a"), schema.ToolMessage("2", "b")
	if !errors.Is(turn.resume([]*schema.Message{one, one, two}, catalog{}), errPair) || len(a.answer)+len(b.answer) != 0 {
		t.Fatal("duplicate or partial delivery")
	}
	client := &Model{state: &run{live: turn}}
	client.MarkToolFailed("a")
	if err := turn.resume([]*schema.Message{two, one, schema.UserMessage("steer")}, catalog{}); err != nil {
		t.Fatal(err)
	}
	first, second := <-a.answer, <-b.answer
	if first.codex()["success"] != false || second.codex()["success"] != true {
		t.Fatal("wrong tool status by ID")
	}
	if first.text != "1" || !strings.Contains(second.text, "2\n\n[Lathe：本轮新增输入]\nsteer") {
		t.Fatal("lost steering or reordered replies")
	}
	in, err := makeRequest([]*schema.Message{schema.SystemMessage("system"), schema.UserMessage("old"), schema.AssistantMessage("done", nil), schema.UserMessage("new")})
	if err != nil || in.system != "system" || !strings.Contains(in.text, "done") || !strings.HasSuffix(in.text, "new") {
		t.Fatal("history not reconstructed")
	}
	if _, err := parts(&schema.Message{UserInputMultiContent: []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeAudioURL}}}); !errors.Is(err, errMedia) {
		t.Fatal("raw audio not rejected")
	}
}

func TestCLIReservedNamesAndManagedSettings(t *testing.T) {
	cat, err := makeCatalog(&model.Options{Tools: []*schema.ToolInfo{{Name: "mcp"}, {Name: "mcp__server__echo"}, {Name: "read"}, {Name: "web_search"}}}, config.ProtocolCodexCLI)
	if err != nil || len(cat.specs) != 4 || cat.names["web_search"] != "" || cat.names["mcp"] != "" || cat.names["mcp__server__echo"] != "" || cat.names["read"] != "read" {
		t.Fatal("reserved dynamic tool name", err)
	}
	for _, s := range cat.specs {
		if cat.names[s.Name] == "" {
			t.Fatal("lost original tool name")
		}
	}
	if err := checkClaudeSettings(gjson.Parse(restrictedSettings)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{}`, `{"disableAllHooks":true,"env":{"ANTHROPIC_BASE_URL":"https://example.org"}}`, `{"disableAllHooks":true,"hooks":{"SessionStart":[]}}`, `{"disableAllHooks":true,"enabledPlugins":{"external":true}}`} {
		if !errors.Is(checkClaudeSettings(gjson.Parse(raw)), errIsolation) {
			t.Fatal("accepted managed overrides")
		}
	}
	providers := `{"defaultProviderId":"openai","data":[{"id":"openai","settings":{"type":"openai"},"baseUrl":null}]}`
	if !officialCodexProvider(gjson.Parse(providers)) || officialCodexProvider(gjson.Parse(strings.Replace(providers, "null", `"https://example.org"`, 1))) {
		t.Fatal("wrong Codex provider origin")
	}
}

func TestCLIClaudeAccountSources(t *testing.T) {
	for _, tc := range []struct {
		account       string
		official, key bool
	}{
		{`{"apiProvider":"firstParty","apiKeySource":"none","tokenSource":"claude.ai"}`, true, false},
		{`{"apiProvider":"firstParty","subscriptionType":"pro"}`, true, false},
		{`{"apiProvider":"firstParty","apiKeySource":"ANTHROPIC_API_KEY"}`, false, true},
		{`{"apiProvider":"firstParty","tokenSource":"other","subscriptionType":"pro"}`, false, false},
		{`{"apiProvider":"firstParty","tokenSource":"none","subscriptionType":"pro"}`, false, false},
		{`{"apiProvider":"firstParty","tokenSource":"claude.ai","apiKeySource":"ANTHROPIC_API_KEY"}`, false, false},
		{`{"apiProvider":"other","tokenSource":"claude.ai"}`, false, false},
		{`{"apiProvider":"firstParty"}`, false, false},
	} {
		account := gjson.Parse(tc.account)
		if (checkClaudeAccount(account, true) == nil) != tc.official || (checkClaudeAccount(account, false) == nil) != tc.key {
			t.Fatal("unexpected Claude credential source decision", tc.account)
		}
	}
}

func TestCLICodexReadOnlyLoginCheck(t *testing.T) {
	args := strings.Join(codexArgs(true, false), " ")
	if strings.Contains(args, "forced-login-method") || strings.Contains(args, "forced_login_method") {
		t.Fatal("a login policy could sign out an existing user")
	}
	for _, tc := range []struct {
		account string
		ok      bool
	}{
		{`{"account":{"type":"chatgpt"},"requiresOpenaiAuth":true}`, true},
		{`{"account":{"type":"apiKey"},"requiresOpenaiAuth":true}`, false},
		{`{"account":null,"requiresOpenaiAuth":true}`, false},
		{`{"account":{"type":"chatgpt"},"requiresOpenaiAuth":false}`, false},
		{`{"account":{"type":"chatgpt"}}`, false},
	} {
		in, err := os.CreateTemp(t.TempDir(), "requests")
		if err != nil {
			t.Fatal(err)
		}
		p := &process{in: in, frames: make(chan []byte, 4)}
		p.frames <- []byte(`{"id":1,"result":{}}`)
		p.frames <- []byte(`{"id":5,"result":{"defaultProviderId":"openai","data":[{"id":"openai","settings":{"type":"openai"},"baseUrl":null}]}}`)
		p.frames <- []byte(`{"id":2,"result":` + tc.account + `}`)
		p.frames <- []byte(`{"method":"account/updated","params":{"authMode":"apikey"}}`)
		close(p.frames)
		err = codexInit(t.Context(), p, true)
		if closeErr := in.Close(); closeErr != nil || (err == nil) != tc.ok {
			t.Fatalf("unexpected auth result: %v, %v", err, closeErr)
		}
		raw, err := os.ReadFile(in.Name())
		if err != nil {
			t.Fatal(err)
		}
		var methods []string
		gjson.ForEachLine(string(raw), func(msg gjson.Result) bool {
			method := msg.Get("method").String()
			methods = append(methods, method)
			if method == "account/read" && msg.Get("params.refreshToken").Type != gjson.False {
				t.Fatal("requested token refresh")
			}
			return true
		})
		if strings.Join(methods, ",") != "initialize,initialized,modelProvider/list,account/read" {
			t.Fatal("login check sent unexpected commands", methods)
		}
		if tc.ok {
			turn := &turn{ctx: t.Context()}
			if err := turn.codexEvents(p, "thread", "turn"); !errors.Is(err, errSource) {
				t.Fatal("account change did not abort the turn", err)
			}
		}
	}
}

func TestCLICodexAudioRequiresMatchingTool(t *testing.T) {
	for _, tt := range []struct {
		protocol, name, mime, data string
		failed, want               bool
	}{
		{config.ProtocolCodexCLI, "read_audio", "audio/x-wav", "AQI=", false, true},
		{config.ProtocolCodexCLI, "read_audio", "audio/wav", "AQI=", true, false},
		{config.ProtocolCodexCLI, "read_img", "audio/wav", "AQI=", false, false},
		{config.ProtocolClaudeCLI, "read_audio", "audio/wav", "AQI=", false, false},
		{config.ProtocolCodexCLI, "read_audio", "video/mp4", "AQI=", false, false},
		{config.ProtocolCodexCLI, "read_audio", "audio/wav", "!", false, false},
	} {
		cat, err := makeCatalog(&model.Options{Tools: []*schema.ToolInfo{{Name: tt.name}}}, tt.protocol)
		if err != nil {
			t.Fatal(err)
		}
		c := &invocation{id: "a", name: tt.name, answer: make(chan result, 1)}
		live := &turn{ctx: t.Context(), catalog: cat, waiting: []*invocation{c}}
		if tt.failed {
			live.failed.Store(c.id, struct{}{})
		}
		m := schema.ToolMessage("ok", c.id, schema.WithToolName(c.name))
		m.UserInputMultiContent = []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeAudioURL, Audio: &schema.MessageInputAudio{MessagePartCommon: schema.MessagePartCommon{Base64Data: &tt.data, MIMEType: tt.mime}}}}
		if _, err := parts(m); !errors.Is(err, errMedia) {
			t.Fatal("raw audio accepted")
		}
		if err := live.resume([]*schema.Message{m}, cat); (err == nil) != tt.want {
			t.Fatalf("%+v: %v", tt, err)
		}
		if tt.want {
			out := (<-c.answer).codex()["contentItems"].([]fields)
			if len(out) != 2 || out[1]["type"] != "inputAudio" || out[1]["audioUrl"] != "data:audio/wav;base64,AQI=" {
				t.Fatal("wrong Codex audio result")
			}
		} else if len(c.answer) != 0 {
			t.Fatal("unauthorized media sent")
		}
	}
}
