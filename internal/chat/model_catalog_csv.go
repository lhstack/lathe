package chat

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"lathe/internal/config"
	"lathe/internal/fileops"
	"lathe/internal/store"
)

const (
	ModelCapabilityCSVMaxBytes = 2 << 20
	modelCapabilityCSVMaxRows  = 1000
	modelCapabilityCSVNote     = "# 填写说明"
)

var modelCapabilityCSVColumns = []string{
	"model_id", "label", "aliases", "context_window", "max_output_tokens", "capabilities", "reasoning_levels", "native_tools",
}

func PlanModelCapabilityTemplateDownload() fileops.Download {
	// BOM 便于电子表格按 UTF-8 打开；用 CSV writer 为含逗号的字段加引号。
	var text strings.Builder
	text.WriteRune('\ufeff')
	w := csv.NewWriter(&text)
	w.UseCRLF = true
	// strings.Builder 的写入不会返回错误。
	rows := [][]string{modelCapabilityCSVColumns, {
		"example-provider/example-model", "示例模型", "example-model,example-latest", "252000", "32768",
		"text,image,audio,video", "low,medium,high,xhigh,max,persistent", `{"openai-responses":["web_search"]}`,
	}}
	// 说明也保留八列，电子表格重新保存后可直接导入。示例是有效数据，说明不是。
	note := func(field, help string) {
		rows = append(rows, []string{modelCapabilityCSVNote, field, help, "", "", "", "", ""})
	}
	note("导入前", "保留表头，替换或删除示例行。说明行可保留。UTF-8，最多 1000 条、2 MiB。相同 ID 会整条更新。")
	note("model_id / label", "必填：模型 ID / 显示名称。按 ID 匹配，不区分大小写。")
	note("aliases", "可选：多个 ID 别名用逗号分隔。远端 ID 包含别名即可匹配，不改写远端 ID。")
	note("context_window", "必填：上下文窗口，正整数（tokens）。")
	note("max_output_tokens", fmt.Sprintf("可选：0 到 %d 的整数，不能超过上下文窗口；0 或留空跟随供应商默认值。", config.MaxOutputTokensLimit))
	note("capabilities", "可选：text,image,video,audio。默认含 text。仅 openai-responses 自动预填音视频。")
	note("reasoning_levels", "可选：none,minimal,low,medium,high,xhigh,max,persistent,no_think。仅显示协议支持的档位，留空跟随默认。")
	note("native_tools", "可选：按协议填写 JSON，留空不预填。协议："+strings.Join(config.Protocols(), ",")+"。均支持 web_search（联网搜索）。")
	note("DeepSeek Responses", "deepseek-flash 和兼容 Flash 的第三方自定义 ID 可另选 read_url（读取链接）。deepseek-v4-pro 仅支持 web_search。")
	note("多协议示例", `{"deepseek-responses":["web_search","read_url"],"openai-responses":["web_search"]}`)
	note("多选与转义", "多个值用英文逗号分隔。手写 CSV 时，包含逗号或双引号的字段用双引号包围，内部双引号写两次。")
	_ = w.WriteAll(rows)
	return fileops.TextDownload("model-capability-template.csv", "text/csv;charset=utf-8", text.String())
}

func (s *Service) ImportModelCapabilityPresets(ctx context.Context, text string) (store.ModelCapabilityImportResult, error) {
	presets, err := parseModelCapabilityCSV(text)
	if err != nil {
		return store.ModelCapabilityImportResult{}, err
	}
	return s.store.ImportModelCapabilityPresets(ctx, presets)
}

// ImportModelCapabilityPresetFile 是桌面入口。实际导入仍走与 Web 相同的 CSV 校验和事务。
func (s *Service) ImportModelCapabilityPresetFile(ctx context.Context, path string) (store.ModelCapabilityImportResult, error) {
	text, err := readImportFile(path, "CSV", ModelCapabilityCSVMaxBytes)
	if err != nil {
		return store.ModelCapabilityImportResult{}, err
	}
	return s.ImportModelCapabilityPresets(ctx, text)
}

func readImportFile(path, format string, maxBytes int64) (string, error) {
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), "."+format) {
		return "", fmt.Errorf("请选择本机的 %s 文件", format)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("访问 %s 文件失败：%w", format, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("请选择普通 %s 文件，不支持目录或符号链接", format)
	}
	if info.Size() > maxBytes {
		return "", fmt.Errorf("%s 文件不能超过 %d MiB", format, maxBytes>>20)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("打开 %s 文件失败：%w", format, err)
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return "", fmt.Errorf("%s 文件已变更，请重新选择", format)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取 %s 文件失败：%w", format, err)
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("%s 文件不能超过 %d MiB", format, maxBytes>>20)
	}
	return string(data), nil
}

func parseModelCapabilityCSV(text string) ([]store.ModelCapabilityPreset, error) {
	if len(text) > ModelCapabilityCSVMaxBytes {
		return nil, errors.New("CSV 文件不能超过 2 MiB")
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, '\x00') {
		return nil, errors.New("请使用 UTF-8 编码的 CSV 文件")
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	header, err := reader.Read()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, modelCapabilityCSVReadError(err)
	}
	for i := range header {
		header[i] = strings.TrimSpace(header[i])
	}
	legacy := len(header) == len(modelCapabilityCSVColumns) && header[7] == "web_search_protocol"
	if legacy {
		header[7] = "native_tools"
	}
	if !slices.Equal(header, modelCapabilityCSVColumns) {
		return nil, errors.New("CSV 表头不匹配，请下载模板并保留原列名和顺序")
	}

	var presets []store.ModelCapabilityPreset
	seen := make(map[string]int)
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, modelCapabilityCSVReadError(err)
		}
		if row[0] == modelCapabilityCSVNote && !slices.ContainsFunc(row[3:], func(s string) bool { return s != "" }) {
			continue
		}
		if len(presets) == modelCapabilityCSVMaxRows {
			return nil, fmt.Errorf("CSV 每次最多导入 %d 条预设", modelCapabilityCSVMaxRows)
		}
		line, _ := reader.FieldPos(0)
		p, err := parseModelCapabilityCSVRow(row, legacy)
		if err != nil {
			return nil, fmt.Errorf("CSV 第 %d 行：%w", line, err)
		}
		key := strings.ToLower(p.ModelID)
		if first, ok := seen[key]; ok {
			return nil, fmt.Errorf("CSV 第 %d 行：模型 ID%s与第 %d 行重复", line, quoteValue(p.ModelID), first)
		}
		seen[key] = line
		presets = append(presets, p)
	}
	if len(presets) == 0 {
		return nil, errors.New("CSV 没有可导入的预设，请在表头下方填写数据")
	}
	return presets, nil
}

func parseModelCapabilityCSVRow(row []string, legacy bool) (store.ModelCapabilityPreset, error) {
	var p store.ModelCapabilityPreset
	contextWindow, err := strconv.Atoi(strings.TrimSpace(row[3]))
	if err != nil || contextWindow <= 0 {
		return p, errors.New("上下文窗口（context_window）必须是正整数")
	}
	var maxOutput int
	if value := strings.TrimSpace(row[4]); value != "" {
		maxOutput, err = strconv.Atoi(value)
		if err != nil {
			return p, errors.New("最大输出（max_output_tokens）必须是非负整数或留空")
		}
	}
	p = store.ModelCapabilityPreset{
		ModelID: row[0], Label: row[1], Aliases: row[2], ContextWindow: contextWindow, MaxOutputTokens: maxOutput,
		Capabilities: row[5], ReasoningLevels: row[6],
	}
	if legacy {
		p.WebSearchProtocol = row[7]
	} else {
		value := strings.TrimSpace(row[7])
		if value == "" {
			value = "{}"
		}
		if err := json.Unmarshal([]byte(value), &p.NativeTools); err != nil {
			return p, fmt.Errorf("原生工具（native_tools）应为按协议分组的 JSON 对象：%w", err)
		}
	}
	return p, normalizeModelCapabilityPreset(&p)
}

func modelCapabilityCSVReadError(err error) error {
	var p *csv.ParseError
	if errors.As(err, &p) {
		return fmt.Errorf("CSV 第 %d 行格式错误，请检查列数、逗号和双引号", p.Line)
	}
	return errors.New("无法读取 CSV 文件")
}
