package generation

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestImageDefaultsInRequests(t *testing.T) {
	data := fixturePNG(t)
	c := gatewayClient(t, OpenAI, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/images/generations":
			body := parseRequest(t, r)
			if body.Get("prompt").Str != "draw" || body.Get("model").Str == "override" || body.Get("quality").Str != "high" || body.Get("watermark").Raw != "false" || body.Get("seed").Raw != "9007199254740993" || body.Get("vendor.steps.0").Int() != 3 || body.Get("editMode").Exists() {
				t.Error("unexpected JSON defaults", body)
			}
		case "/images/edits":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
				return
			}
			if r.FormValue("prompt") != "edit" || r.FormValue("editMode") != "fast" || r.FormValue("vendor") != `{"strength":0.7}` || r.FormValue("flags") != `[false,1]` || r.FormValue("seed") != "" || len(r.MultipartForm.File["image[]"]) != 1 || len(r.MultipartForm.File["mask"]) != 1 || r.FormValue("mask") != "" || r.FormValue("image[]") != "" {
				t.Error("unexpected multipart defaults", r.MultipartForm.Value)
			}
		default:
			t.Error("unexpected endpoint", r.URL.Path)
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"b64_json": data}}}); err != nil {
			t.Error(err)
		}
	})
	c.Model.Caps.GenerateExtra = `{"prompt":"override","model":"override","quality":"low","watermark":false,"seed":9007199254740993,"vendor":{"steps":[3]}}`
	c.Model.Caps.EditExtra = `{"prompt":"override","image[]":"inject","mask":"inject","editMode":"fast","vendor":{"strength":0.7},"flags":[false,1]}`
	c.Read = func(string) ([]byte, error) { return data, nil }
	if _, err := c.Run(t.Context(), ImageTool, `{"prompt":"draw","quality":"high"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(t.Context(), ImageEdit, `{"prompt":"edit","images":["a.png"],"mask":"mask.png"}`); err != nil {
		t.Fatal(err)
	}
}

func TestImageDefaultsNestedAndValidation(t *testing.T) {
	m := preset(t, Gemini)
	m.Caps.GenerateExtra = `{"response_format":{"type":"other","extra":true},"input":"override","store":true}`
	format := map[string]any{"type": "image"}
	body := map[string]any{"response_format": format, "store": false, "input": []string{"text"}}
	if err := m.addImageDefaults(body, false); err != nil {
		t.Fatal(err)
	}
	if format["type"] != "image" || format["extra"] != true || body["store"] != false || body["input"].([]string)[0] != "text" {
		t.Fatal(body)
	}
	for _, bad := range []string{`null`, `5`, `[]`, `{} {}`, `{"a":}`, `{"line\r\nbreak":true}`} {
		m.Caps.EditExtra = bad
		if m.Validate() == nil {
			t.Error("accepted", bad)
		}
	}
	audio := preset(t, Speech)
	audio.Caps.GenerateExtra = `{"foo":1}`
	if audio.Validate() == nil {
		t.Fatal("unexpected image options on audio")
	}
}
