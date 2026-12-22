package main

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestAstraPersistentReasoningIsAvailableOnlyWithResponses(t *testing.T) {
	app, _ := newTestApp(t)
	for _, protocol := range []string{config.ProtocolOpenAIResponses, config.ProtocolOpenAIChat} {
		p, err := app.CreateProvider(protocol, "", "fixture", "gpt-6.3-astra", protocol)
		if err != nil || len(p.Models) != 1 {
			t.Fatalf("create Astra: %+v, %v", p, err)
		}
		got := slices.Contains(p.Models[0].ReasoningLevels, config.ReasoningPersistent)
		if got != (protocol == config.ProtocolOpenAIResponses) || p.Models[0].Reasoning == config.ReasoningPersistent {
			t.Fatalf("%s: unexpected levels/default: %+v", protocol, p.Models[0])
		}
	}
}

func TestModelCatalogCSVTemplateAndImport(t *testing.T) {
	app, _ := newTestApp(t)
	download, err := app.DownloadModelCapabilityTemplate()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(download.Data)
	const header = "\ufeffmodel_id,label,aliases,context_window,max_output_tokens,capabilities,reasoning_levels,web_search_protocol\r\n"
	const sample = "example-provider/example-model,示例模型,\"example-model,example-latest\",252000,32768,\"text,image,audio,video\",\"low,medium,high,xhigh,max,persistent\",\"{\"\"openai-responses\"\":[\"\"web_search\"\"]}\"\r\n"
	if err != nil || download.Name != "model-capability-template.csv" || download.MimeType != "text/csv;charset=utf-8" || !strings.HasPrefix(string(raw), strings.Replace(header, "web_search_protocol", "native_tools", 1)+sample) {
		t.Fatalf("unexpected template: %+v, %q, %v", download, raw, err)
	}
	for _, value := range []string{"# 填写说明", "必填", "可选", "deepseek-responses", "read_url", "no_think", "第三方自定义 ID", "gemini", "anthropic"} {
		if !strings.Contains(string(raw), value) {
			t.Errorf("missing CSV help: %s", value)
		}
	}
	if _, err := app.ImportModelCapabilityPresets(strings.Replace(string(raw), sample, "", 1)); err == nil || !strings.Contains(err.Error(), "没有可导入") {
		t.Fatalf("imported notes as data: %v", err)
	}
	if result, err := app.ImportModelCapabilityPresets(string(raw)); err != nil || result != (store.ModelCapabilityImportResult{Added: 1}) {
		t.Fatalf("template example should be importable: %+v, %v", result, err)
	}
	p := store.ModelCapabilityPreset{ModelID: " local-demo ", Label: " 原始预设 ", ContextWindow: 64000}
	if err := app.CreateModelCapabilityPreset(p); err != nil {
		t.Fatal(err)
	}
	p.ModelID, p.Label = "LOCAL-DEMO", "不得覆盖"
	if err := app.CreateModelCapabilityPreset(p); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("expected duplicate error, got %v", err)
	}
	before, err := app.ListModelCapabilityPresets()
	if err != nil || !slices.ContainsFunc(before, func(p store.ModelCapabilityPreset) bool {
		return p.ModelID == "local-demo" && p.Label == "原始预设"
	}) {
		t.Fatalf("create did not preserve original preset: %v", err)
	}
	const update = "LOCAL-DEMO,\"视觉,实验版\",\"alt,alias\",32000,1000,image,\"low,persistent\",openai-responses\r\n"
	const add = "added,新模型,,48000,,,,\r\n"
	for _, c := range []struct{ csv, msg string }{
		{header, "没有可导入"},
		{"wrong,header\n", "表头"},
		{header + update + "added,模型,,NaN,,,,\n", "第 3 行"},
		{header + update + "Local-Demo,重复,,48000,,,,\n", "重复"},
		{header + update + "incomplete,too-few-columns\n", "第 3 行"},
	} {
		if _, err := app.ImportModelCapabilityPresets(c.csv); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Fatalf("expected %q, got %v", c.msg, err)
		}
		if got, err := app.ListModelCapabilityPresets(); err != nil || !slices.Equal(got, before) {
			t.Fatalf("failed import changed the catalog, %v", err)
		}
	}
	result, err := app.ImportModelCapabilityPresets(header + update + add)
	if err != nil || result != (store.ModelCapabilityImportResult{Added: 1, Updated: 1}) {
		t.Fatalf("unexpected result: %+v, %v", result, err)
	}
	got, err := app.ListModelCapabilityPresets()
	want := []store.ModelCapabilityPreset{
		{ModelID: "local-demo", Label: "视觉,实验版", Aliases: "alt,alias", ContextWindow: 32000, MaxOutputTokens: 1000,
			Capabilities: "text,image", ReasoningLevels: "low,persistent", WebSearchProtocol: "openai-responses", NativeTools: `{"openai-responses":["web_search"]}`},
		{ModelID: "added", Label: "新模型", ContextWindow: 48000, Capabilities: "text", NativeTools: `{}`},
	}
	if err != nil || len(got) != len(before)+1 || !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
		t.Fatalf("CSV data not applied: %v", err)
	}
}
