package generation

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestGenerationRemoteLists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("x-goog-api-key") != "demo-key" || r.Header.Get("Authorization") != "" {
			t.Error("bad auth or method")
		}
		switch r.URL.Path {
		case "/v1beta/models":
			if r.URL.Query().Get("pageToken") == "a&b" {
				io.WriteString(w, `{"models":[{"name":"models/gemini-omni-1.2-flash"}]}`)
				return
			}
			io.WriteString(w, `{"models":[{"name":"models/gemini-3.1-flash-image"}],"nextPageToken":"a&b"}`)
		case "/loop/models":
			io.WriteString(w, `{"models":[],"nextPageToken":"same"}`)
		case "/redirect/models":
			http.Redirect(w, r, "/unexpected", 302)
		case "/forbidden/models":
			http.Error(w, "demo-key", 401)
		case "/bad/models":
			io.WriteString(w, `{"data":[]}`)
		case "/reflected/models":
			io.WriteString(w, `{"models":[{"name":"models/gemini-3.1-flash-image-demo-key"}]}`)
		default:
			t.Error("unexpected path")
		}
	}))
	defer srv.Close()
	p := Provider{Name: "fixture", BaseURL: srv.URL + "/v1beta", Key: "demo-key"}
	names, err := p.RemoteNames(t.Context(), GeminiList)
	if err != nil || !slices.Equal(names, []string{"gemini-3.1-flash-image", "gemini-omni-1.2-flash"}) {
		t.Fatal(names, err)
	}
	for _, path := range []string{"/redirect", "/forbidden", "/bad", "/loop", "/reflected"} {
		p.BaseURL = srv.URL + path
		if _, err = p.RemoteNames(t.Context(), GeminiList); err == nil || strings.Contains(err.Error(), "demo-key") {
			t.Fatal("bad error handling", path)
		}
	}
}

func TestGenerationPresetMatching(t *testing.T) {
	p := Provider{Name: "fixture", BaseURL: "https://api.openai.com/v1"}
	presets := Presets()
	presets[0].Aliases = "image,flame,shared"
	presets[1].Aliases = "sun-flame,SHARED,gpt-image-2.6-flare"
	matcher, err := p.Matcher(OpenAIList, presets)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"GPT-image-2.6-flare": presets[0].ID, "org/Sun-Flame:1": presets[1].ID, "org/gpt-image-2.6-sunburst": presets[1].ID, "shared": "", "chat-only": "", "gemini-3.1-flash-image": ""} {
		got, ok := matcher.Match(id)
		if got.ID != want || ok != (want != "") {
			t.Errorf("%s: got %s (%v)", id, got.ID, ok)
		}
	}
}

func TestGenerationSVG(t *testing.T) {
	const valid = `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 12 12"><defs><linearGradient id="g"><stop offset="0" stop-color="red"/></linearGradient></defs><rect x="1" y="1" width="10" height="10" style="fill:url(#g);stroke:#888"/></svg>`
	c := gatewayClient(t, OpenAI, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/images/generations":
			b := parseRequest(t, r)
			if b.Get("output_format").String() != "svg" || b.Get("n").Int() != 1 {
				t.Error("missing SVG format")
			}
		case "/images/edits":
			if r.FormValue("output_format") != "svg" || r.FormValue("n") != "1" {
				t.Error("missing SVG edit format")
			}
		default:
			t.Error("unexpected target")
		}
		json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"b64_json": []byte(valid)}}})
	})
	c.Read = func(string) ([]byte, error) { return fixturePNG(t), nil }
	for tool, raw := range map[string]string{ImageTool: `{"prompt":"p","format":"svg"}`, ImageEdit: `{"prompt":"p","images":["in.png"],"format":"svg"}`} {
		files, err := c.Run(t.Context(), tool, raw)
		if err != nil || len(files) != 1 || files[0].Ext != "svg" || string(files[0].Data) != valid {
			t.Fatal(err)
		}
	}
	svgOnly := c.Model
	svgOnly.Caps.Formats = []string{"svg"}
	if err := svgOnly.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := svgOnly.parse(ImageTool, `{"prompt":"p","format":"svg","background":"transparent"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := svgOnly.parse(ImageTool, `{"prompt":"p"}`); err == nil {
		t.Fatal("SVG-only request would silently default to PNG")
	}
	for _, bad := range []string{`{"prompt":"p","format":"svg","n":2}`, `{"prompt":"p","format":"jpeg","background":"transparent"}`} {
		if _, err := c.Model.parse(ImageTool, bad); err == nil {
			t.Fatal("accepted incompatible SVG options")
		}
	}
	for _, m := range Presets() {
		_, err := m.parse(ImageTool, `{"prompt":"p","format":"svg"}`)
		if (err == nil) != strings.HasPrefix(m.Name, "gpt-image-2.") {
			t.Fatal(m.Name, err)
		}
	}
	for _, bad := range []string{`<script/>`, `<g onclick="x"/>`, `<foreignObject/>`, `<use href="https://bad.invalid"/>`, `<path style="fill:url(https://bad.invalid)"/>`, `<image/>`, `<style/>`, `<g xml:base="https://bad.invalid"/>`, `<use href="&#x6a;avascript:alert(1)"/>`, `<animate/>`, `<x:script xmlns:x="other"/>`} {
		if ValidateSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg">`+bad+`</svg>`)) == nil {
			t.Fatal(bad)
		}
	}
	for _, bad := range []string{`<!DOCTYPE svg>` + valid, `<?xml-stylesheet href="external"?>` + valid, valid + valid, `<svg>`, "not svg"} {
		if ValidateSVG([]byte(bad)) == nil {
			t.Fatal("unsafe or malformed document")
		}
	}
	if _, err := c.outputs(arguments{"format": "svg"}, [][]byte{fixturePNG(t)}); err == nil {
		t.Fatal("renamed PNG")
	}
}
