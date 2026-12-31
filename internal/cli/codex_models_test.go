package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"
	"lathe/internal/config"
)

type catalogTransport struct{ http.Handler }

func (tr catalogTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	tr.ServeHTTP(w, r)
	return w.Result(), nil
}

func TestCodexGatewayCatalog(t *testing.T) {
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = catalogTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-secret" || r.Method != "GET" || r.URL.Host != "fixture.invalid" {
			t.Error("unexpected request")
		}
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"gpt-6.3-astra"},{"id":"gpt-6.3-astra"},{"id":"hidden","hidden":true}]}`)
		case "/catalog/models":
			fmt.Fprint(w, `{"models":[{"slug":"gpt-6-astra"}]}`)
		case "/unauthorized/models":
			http.Error(w, "synthetic-secret", 401)
		case "/redirect/models":
			http.Redirect(w, r, "/catalog/models", 302)
		default:
			t.Error("unexpected endpoint")
			w.WriteHeader(400)
		}
	})}
	const host = "https://fixture.invalid"
	o := Options{Protocol: config.ProtocolCodexCLI, Source: config.CLIAuthKey, BaseURL: host + "/v1/", APIKey: "synthetic-secret"}
	ids, err := ListCodexModels(t.Context(), o)
	if err != nil || !slices.Equal(ids, []string{"gpt-6.3-astra"}) {
		t.Fatal(ids, err)
	}
	o.BaseURL = host + "/catalog"
	if ids, err = ListCodexModels(t.Context(), o); err != nil || !slices.Equal(ids, []string{"gpt-6-astra"}) {
		t.Fatal(ids, err)
	}
	for _, address := range []string{host + "/catalog?key=synthetic-secret", host + "/redirect", host + "/unauthorized"} {
		o.BaseURL = address
		if _, err = ListCodexModels(t.Context(), o); err == nil || strings.Contains(err.Error(), "synthetic-secret") {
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

func TestCodexLocalProviderSelection(t *testing.T) {
	for _, raw := range []string{
		`{}`,
		`{"defaultProviderId":"missing","data":[{"id":"openai"}]}`,
		`{"defaultProviderId":" ","data":[{"id":" "}]}`,
		`{"defaultProviderId":"local","data":{"id":"local"}}`,
		`{"defaultProviderId":7,"data":[{"id":7}]}`,
	} {
		if _, err := localCodexProvider(gjson.Parse(raw)); err == nil {
			t.Fatal("invalid default provider accepted")
		}
	}
	for _, id := range []string{"openai", "custom-gateway"} {
		providers := gjson.Parse(fmt.Sprintf(`{"defaultProviderId":%q,"data":[{"id":"other"},{"id":%q}]}`, id, id))
		if got, err := localCodexProvider(providers); err != nil || got != id {
			t.Fatal("did not follow the selected provider", got, err)
		}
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
	if _, err := prepareRequest([]*schema.Message{msg}, nil, catalog{}, Options{Protocol: "claude-cli"}); err == nil {
		t.Fatal("retired CLI accepted a Codex request")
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
