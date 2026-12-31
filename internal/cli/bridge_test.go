package cli

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

func TestCLIAuthSourceBoundaries(t *testing.T) {
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, BaseURL: "https://example.org", APIKey: "test-key"}
	if err := ValidateProvider(o, false); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(o)
	if err != nil || strings.Contains(string(raw), "test-key") || strings.Contains(string(raw), "example.org") {
		t.Fatal("credentials serialized")
	}
	for _, source := range []string{config.CLIAuthLocal, config.CLIAuthOfficial} {
		profile := o
		profile.Source = source
		if !errors.Is(ValidateProvider(profile, false), errSource) {
			t.Fatal("profile accepted explicit credentials")
		}
		if _, err := gatewayModels(t.Context(), profile); !errors.Is(err, errSource) {
			t.Fatal("profile reached direct gateway")
		}
	}
	for _, url := range []string{"", "http://example.org", "https://u:p@example.org", "https://example.org/?token=a", "https://example.org/#secret"} {
		o.BaseURL = url
		if err := ValidateProvider(o, false); err == nil {
			t.Error("invalid endpoint accepted")
		}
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
	in, err := prepareRequest([]*schema.Message{schema.SystemMessage("system"), schema.UserMessage("old"), schema.AssistantMessage("done", nil), schema.UserMessage("new")}, nil, catalog{}, Options{Protocol: config.ProtocolCodexCLI})
	if err != nil || in.system != "system" || len(in.codexInput) != 1 {
		t.Fatal("invalid Codex request", err)
	}
	text, ok := in.codexInput[0]["text"].(string)
	if !ok || !strings.Contains(text, "done") || !strings.HasSuffix(text, "new") {
		t.Fatal("history not reconstructed")
	}
	if _, err := parts(&schema.Message{UserInputMultiContent: []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeAudioURL}}}, true); !errors.Is(err, errMedia) {
		t.Fatal("raw audio not rejected")
	}
}

func TestCLIReservedNamesAndManagedSettings(t *testing.T) {
	cat, err := makeCatalog(&model.Options{Tools: []*schema.ToolInfo{{Name: "mcp"}, {Name: "mcp__server__echo"}, {Name: "read"}}}, config.ProtocolCodexCLI)
	if err != nil || len(cat.specs) != 3 || cat.names["mcp"] != "" || cat.names["mcp__server__echo"] != "" || cat.names["read"] != "read" {
		t.Fatal("reserved dynamic tool name", err)
	}
	for _, s := range cat.specs {
		if cat.names[s.Name] == "" {
			t.Fatal("lost original tool name")
		}
	}
	providers := `{"defaultProviderId":"openai","data":[{"id":"openai","settings":{"type":"openai"},"baseUrl":null}]}`
	if !officialCodexProvider(gjson.Parse(providers)) || officialCodexProvider(gjson.Parse(strings.Replace(providers, "null", `"https://example.org"`, 1))) {
		t.Fatal("wrong Codex provider origin")
	}
}

func TestCLIRetiredProtocolRejected(t *testing.T) {
	opts := Options{Protocol: "claude-cli", Source: config.CLIAuthOfficial}
	if !errors.Is(ValidateProvider(opts, false), errSource) || !errors.Is(Check(t.Context(), opts), errSource) {
		t.Fatal("retired client reached executable selection")
	}
	if program(opts.Protocol) != "" || packageName(opts.Protocol) != "" {
		t.Fatal("retired client still has an executable or installer")
	}
}

func TestCodexContextWindowArgs(t *testing.T) {
	for _, source := range []string{config.CLIAuthOfficial, config.CLIAuthKey, config.CLIAuthLocal} {
		t.Run(source, func(t *testing.T) {
			o := Options{Protocol: config.ProtocolCodexCLI, Source: source}
			if strings.Contains(strings.Join(codexArgs(o), " "), "model_context_window") {
				t.Fatal("an unset model window must not override Codex")
			}
			o.ContextWindow = 272000
			args := " " + strings.Join(codexArgs(o), " ") + " "
			if strings.Count(args, "model_context_window=") != 1 || !strings.Contains(args, " -c model_context_window=272000 ") ||
				strings.Contains(args, "model_auto_compact_token_limit") {
				t.Fatal("expected exactly the configured total without changing auto-compaction")
			}
		})
	}
}

func TestCLICodexReadOnlyLoginCheck(t *testing.T) {
	args := strings.Join(codexArgs(Options{Source: config.CLIAuthOfficial}), " ")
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
		_, err = codexInit(t.Context(), p, Options{Source: config.CLIAuthOfficial})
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
