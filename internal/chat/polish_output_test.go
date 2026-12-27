package chat

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/tidwall/gjson"

	"lathe/internal/config"
)

const validPolish = `{"steps":"三","acceptance":"五","concise":" 一 ","structured":"二","constraints":"四"}`

func TestPolishOutputValidation(t *testing.T) {
	valid := schema.ToolCall{Type: "function", Function: schema.FunctionCall{Name: polishFunction, Arguments: validPolish}}
	for _, text := range []string{
		"", "普通正文", validPolish + "{}", `[]`, `["1","2","3","4","5"]`,
		"[" + validPolish + "]", `{"result":` + validPolish + `}`, "结果：[" + validPolish + "]。",
		"结果：" + validPolish + "\n或者\n" + validPolish, "```json\n" + validPolish, validPolish + "\n```",
		"```js\n" + validPolish + "\n```", "```json\n" + validPolish + "\n```\n```json\n{}\n```",
		"说明\n" + strings.TrimSuffix(validPolish, "}"), validPolish + ` {`, validPolish + ` null`,
		"true " + validPolish, "\xff" + validPolish, strings.Repeat("字", 257) + validPolish,
		"false null " + validPolish, validPolish + "\ntrue\n结束", "~~~json\n" + validPolish + "\n```",
		`{"steps":"一"}`, `{"steps":"一","concise":"二","structured":"三"}`,
		strings.Replace(validPolish, `"三"`, `" 一"`, 1), strings.Replace(validPolish, `"三"`, `"\n "`, 1),
		strings.Replace(validPolish, `"三"`, `null`, 1), strings.Replace(validPolish, `"三"`, `3`, 1),
		strings.Replace(validPolish, `"steps"`, `"Steps"`, 1), strings.Replace(validPolish, `"steps"`, `"concise"`, 1),
		strings.TrimSuffix(validPolish, "}") + `,"extra":"六"}`, strings.TrimSuffix(validPolish, "}") + `,"steps":"六"}`,
	} {
		if _, err := parseSuggestions(text); err == nil {
			t.Errorf("accepted invalid result: %q", text)
		}
	}
	for _, function := range []bool{false, true} {
		msg := schema.AssistantMessage(validPolish, nil)
		if function {
			msg = schema.AssistantMessage("", []schema.ToolCall{valid})
		}
		if got, err := polishResult(msg, function); err != nil || !slices.Equal(got, []string{"一", "二", "三", "四", "五"}) {
			t.Fatal(got, err)
		}
		if _, err := polishResult(msg, !function); err == nil {
			t.Fatal("accepted wrong output mode")
		}
	}
	wrong := valid
	wrong.Function.Name = "bash"
	for _, msg := range []*schema.Message{nil, schema.AssistantMessage("explanation", []schema.ToolCall{valid}), schema.AssistantMessage("", []schema.ToolCall{wrong}), schema.AssistantMessage("", []schema.ToolCall{valid, valid})} {
		if _, err := polishResult(msg, true); err == nil {
			t.Fatal("accepted invalid function response")
		}
	}
}

func TestPolishNativeWrappersOnly(t *testing.T) {
	const special = `三：} { "带引号" \ 路径` + "\n```json"
	object := strings.Replace(validPolish, `"三"`, fmt.Sprintf("%q", special), 1)
	for _, text := range []string{
		"```json\n" + object + "\n```", "```\n" + object + "\n```",
		"~~~json\n" + object + "\n~~~",
		"以下是修改建议：\r\n```JSON\r\n" + object + "\r\n```\r\n请按需选择。",
		"结果：" + object, object + "\n以上是五种表达。", "Here are the suggestions:\n" + object + "\nDone.",
	} {
		got, err := polishResult(schema.AssistantMessage(text, nil), false)
		if err != nil || !slices.Equal(got, []string{"一", "二", special, "四", "五"}) {
			t.Fatalf("altered or rejected valid object: %v, %v", got, err)
		}
		call := schema.ToolCall{Type: "function", Function: schema.FunctionCall{Name: polishFunction, Arguments: text}}
		if _, err := polishResult(schema.AssistantMessage("", []schema.ToolCall{call}), true); !errors.Is(err, errPolishOutput) {
			t.Fatalf("accepted wrapped function arguments: %v", err)
		}
	}
}

func TestPolishInvalidReasons(t *testing.T) {
	for _, tc := range []struct{ text, code, hint string }{
		{" \n", "empty_result", "空响应"},
		{`{"steps":"PRIVATE-data"`, "invalid_json", "JSON"},
		{`[]`, "not_object", "JSON 对象"},
		{`{"steps":"三"}`, "missing_field", "缺少"},
		{strings.TrimSuffix(validPolish, "}") + `,"\u0073teps":"六"}`, "duplicate_field", "重复字段"},
		{strings.TrimSuffix(validPolish, "}") + `,"PRIVATE-extra":"六"}`, "unexpected_field", "未约定"},
		{strings.Replace(validPolish, `"三"`, `null`, 1), "invalid_field_type", "字符串"},
		{strings.Replace(validPolish, `"三"`, `{}`, 1), "invalid_field_type", "字符串"},
		{strings.Replace(validPolish, `"三"`, `"\t"`, 1), "empty_version", "内容为空"},
		{strings.Replace(validPolish, `"三"`, `"一"`, 1), "duplicate_version", "重复版本"},
	} {
		var invalid invalidPolish
		got, err := parseSuggestions(tc.text)
		if got != nil || !errors.Is(err, errPolishOutput) || !errors.As(err, &invalid) || invalid.code != tc.code || !strings.Contains(err.Error(), tc.hint) || strings.Contains(err.Error(), "PRIVATE-") {
			t.Errorf("expected %s (%s), got %v, %v", tc.code, tc.hint, got, err)
		}
	}
}

func TestPolishGateway(t *testing.T) {
	for _, protocol := range []string{config.ProtocolOpenAIChat, config.ProtocolOpenAIResponses, config.ProtocolDeepSeekResponses, config.ProtocolAnthropic, config.ProtocolGemini} {
		for _, fallback := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/function=%t", protocol, fallback), func(t *testing.T) {
				ctx := t.Context()
				var requests atomic.Int32
				s, id, _ := contextGateway(t, protocol, 100000, func(w http.ResponseWriter, r *http.Request) {
					data, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
						return
					}
					req := gjson.ParseBytes(data)
					w.Header().Set("Content-Type", "application/json")
					n := requests.Add(1)
					if n == 1 {
						field := checkNativePolish(t, protocol, req, !fallback)
						if fallback {
							w.WriteHeader(400)
							fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":"%s is not supported by this model","status":"INVALID_ARGUMENT"}}`, field)
							return
						}
					} else {
						checkPolishFunction(t, protocol, req)
					}
					writePolishResponse(w, protocol, n == 2)
				})
				if protocol == config.ProtocolAnthropic && !fallback {
					m, err := s.store.GetModel(ctx, "m1")
					if err != nil {
						t.Fatal(err)
					}
					m.Reasoning = "high"
					if err := s.store.UpdateModel(ctx, m); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
					t.Fatal(err)
				}
				got, err := s.PolishDraft(ctx, id, PolishRequest{ModelID: "m1", Text: "草稿"})
				if err != nil || !slices.Equal(got, []string{"一", "二", "三", "四", "五"}) {
					t.Fatalf("requests=%d, suggestions=%v, error=%T %v", requests.Load(), got, err, err)
				}
				if n := requests.Load(); n != 1 && !fallback || n != 2 && fallback {
					t.Fatalf("unexpected requests: %d", n)
				}
				checkPolishDiagnostics(t, s, id, protocol, fallback)
				q, _, _, _ := s.RunSnapshot(id)
				history, err := s.store.ListMessages(ctx, id)
				if err != nil || len(history) != 0 || q.Running || q.Pending != 0 {
					t.Fatal("polish polluted session", err)
				}
			})
		}
	}
}

func checkNativePolish(t *testing.T, protocol string, req gjson.Result, checkEffort bool) string {
	t.Helper()
	if req.Get("tools.#").Int() != 0 {
		t.Error("unexpected tools on native request")
	}
	field := "text.format"
	var definition gjson.Result
	switch protocol {
	case config.ProtocolOpenAIChat:
		field = "response_format"
		definition = req.Get("response_format.json_schema.schema")
		if !req.Get("response_format.json_schema.strict").Bool() || req.Get("response_format.type").Str != "json_schema" {
			t.Error("missing strict format")
		}
	case config.ProtocolAnthropic:
		field = "output_config.format"
		definition = req.Get("output_config.format.schema")
		if req.Get("output_config.format.type").Str != "json_schema" || checkEffort && req.Get("output_config.effort").Str != "high" {
			t.Errorf("wrong output config: %s", req.Get("output_config"))
		}
	case config.ProtocolGemini:
		field = "responseJsonSchema"
		definition = req.Get("generationConfig.responseJsonSchema")
		if req.Get("generationConfig.responseMimeType").Str != "application/json" {
			t.Errorf("wrong MIME: %s", req.Get("generationConfig"))
		}
	default:
		definition = req.Get("text.format.schema")
		if !req.Get("text.format.strict").Bool() || req.Get("text.format.type").Str != "json_schema" {
			t.Error("missing strict format")
		}
	}
	if definition.Get("additionalProperties").Raw != "false" || definition.Get("required.#").Int() != 5 || len(definition.Get("properties").Map()) != 5 {
		t.Errorf("missing native constraints: %s", definition)
	}
	return field
}

func checkPolishFunction(t *testing.T, protocol string, req gjson.Result) {
	t.Helper()
	if req.Get("response_format").Exists() || req.Get("text.format").Exists() || req.Get("output_config.format").Exists() || req.Get("generationConfig.responseJsonSchema").Exists() || req.Get("tools.#").Int() != 1 {
		t.Error("function request still uses native output format or unrelated tools")
	}
	fn, choice := req.Get("tools.0"), req.Get("tool_choice")
	forced := choice.Str == "required"
	switch protocol {
	case config.ProtocolOpenAIChat:
		fn = fn.Get("function")
		forced = forced || choice.Get("function.name").Str == polishFunction
	case config.ProtocolAnthropic:
		forced = choice.Get("type").Str == "any" || choice.Get("name").Str == polishFunction
	case config.ProtocolGemini:
		choice = req.Get("toolConfig.functionCallingConfig")
		forced = choice.Get("mode").Str == "ANY" && fn.Get("functionDeclarations.#").Int() == 1
		fn = fn.Get("functionDeclarations.0")
	}
	if !forced || fn.Get("name").Str != polishFunction || !strings.Contains(fn.Raw, "acceptance") {
		t.Errorf("expected only forced submit_polish: %s, choice=%s", fn, choice)
	}
}

func writePolishResponse(w http.ResponseWriter, protocol string, function bool) {
	if function {
		switch protocol {
		case config.ProtocolOpenAIChat:
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call","type":"function","function":{"name":"submit_polish","arguments":%q}}]},"finish_reason":"tool_calls"}]}`, validPolish)
		case config.ProtocolAnthropic:
			fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"tool_use","id":"call","name":"submit_polish","input":%s}],"stop_reason":"tool_use"}`, validPolish)
		case config.ProtocolGemini:
			fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"submit_polish","args":%s}}]},"finishReason":"STOP"}]}`, validPolish)
		default:
			fmt.Fprintf(w, `{"status":"completed","output":[{"type":"function_call","id":"fc1","call_id":"call","name":"submit_polish","arguments":%q}]}`, validPolish)
		}
		return
	}
	switch protocol {
	case config.ProtocolOpenAIChat:
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, validPolish)
	case config.ProtocolAnthropic:
		fmt.Fprintf(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, validPolish)
	case config.ProtocolGemini:
		fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":%q}]},"finishReason":"STOP"}]}`, validPolish)
	default:
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}]}`, validPolish)
	}
}

func TestPolishFailureDoesNotResubmitDraft(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		message string
	}{
		{"auth", 401, "response_format is not supported"},
		{"rate", 429, "response_format is not supported"},
		{"gateway", 502, "upstream unavailable"},
		{"unrelated", 400, "unsupported model; request contains response_format"},
		{"invalid", 400, "invalid schema for response_format: unsupported keyword"},
		{"plain", 200, "普通回答"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var requests atomic.Int32
			s, id, _ := contextGateway(t, config.ProtocolOpenAIChat, 100000, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, tc.message)
					return
				}
				fmt.Fprintf(w, `{"error":{"type":"invalid_request_error","message":%q}}`, tc.message)
			})
			if err := s.SaveDefaultPolishModel(ctx, "m1"); err != nil {
				t.Fatal(err)
			}
			rev, err := s.SaveComposerDraft(ctx, id, DraftChange{Text: "原稿"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.PolishDraft(ctx, id, PolishRequest{ModelID: "m1", Text: "原稿"})
			if err == nil || got != nil || requests.Load() != 1 || strings.HasPrefix(err.Error(), "[POLISH_SCHEMA_INVALID] ") != (tc.status == 200) {
				t.Fatalf("requests=%d, suggestions=%v, error=%v", requests.Load(), got, err)
			}
			if draft, err := s.ComposerDraft(ctx, id); err != nil || draft.Text != "原稿" || draft.Revision != rev {
				t.Fatal("original draft was changed", err)
			}
			rows := polishDiagnostics(t, s)
			last := rows[len(rows)-1]
			if last.Phase != "finish" || last.Outcome != "failed" || last.HTTPStatus != tc.status || last.ErrorCode == "" {
				t.Fatalf("no failed terminal record: %+v", rows)
			}
			if tc.status == 200 && (last.Stage != "validation" || last.ErrorCode != "invalid_json" || rows[1].Outcome != "success") {
				t.Fatalf("model success and local validation mixed up: %+v", rows)
			}
		})
	}
}
