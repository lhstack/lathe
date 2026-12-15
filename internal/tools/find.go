package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"lathe/internal/agent"
)

// findTool 按 glob 模式查找文件路径。
//
// 契约对齐 PI-Desktop 的 Glob：模式同时匹配相对路径与裸文件名，
// 结果按修改时间倒序，limit 有显式上限，输出是结构化 JSON。
// 之所以要结构化，是因为「一共几条、有没有被截断、为什么截断」原来是
// 混在文本尾巴里的，模型得靠读最后一行猜。
func findTool(w *workspace) agent.Tool {
	return agent.Tool{
		Name: "find",
		Description: "按 glob 模式查找文件，如 **/*.go、internal/**/*.ts 或 *.{ts,tsx}。" +
			"结果按修改时间倒序（最新在前），最多返回 limit 条（默认 400，最大 1000）。" +
			"模式同时匹配相对路径与裸文件名，因此 src/**/*.ts 与 *.ts 都能用；" +
			"pattern 省略时等价于 **/*，即列出全部文件。" +
			"省略 path 时搜索工作目录，且尊重 .gitignore、跳过依赖与构建目录（node_modules、dist 等）；" +
			"显式给 path 表示就是要搜那里，此时只按该目录以下的忽略规则过滤，可以指进被忽略的目录。" +
			"搜索内容请用 grep。",
		Policy: agent.PolicyRead,
		Params: mustSchema(`{
			"type": "object",
			"properties": {
				"pattern": {"type": "string", "description": "glob 模式，如 **/*.go；省略等价于 **/*"},
				"path": {"type": "string", "description": "搜索目录，省略表示工作目录；显式指定可搜索被 .gitignore 忽略的目录"},
				"limit": {"type": "integer", "description": "最多返回的条目数，默认 400，最大 1000", "minimum": 1}
			}
		}`),
		Run: func(ctx context.Context, arguments string) (string, error) {
			in, err := decodeFindArgs(arguments)
			if err != nil {
				return "", err
			}
			req, err := w.searchRequest(in.Path, false)
			if err != nil {
				return "", err
			}
			matcher, err := compileGlob(in.Pattern)
			if err != nil {
				return "", err
			}

			candidates, capped, err := collectSearchCandidates(ctx, req, &matcher, globMaxCandidates)
			if err != nil {
				return "", err
			}
			return renderFindMatches(req, candidates, capped, clampFindLimit(in.Limit))
		},
	}
}

// findArgs 是 find 的参数。
type findArgs struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
	Limit   int    `json:"limit"`
}

// decodeFindArgs 解析参数并把省略的 pattern 折成 **/*。
//
// pattern 可省略是刻意的：`find` 最常见的用法就是「这个目录里有什么」，
// 逼模型先写一个 `**/*` 只是多一轮往返。
func decodeFindArgs(arguments string) (findArgs, error) {
	in := findArgs{}
	if strings.TrimSpace(arguments) != "" {
		if err := decodeArgs(arguments, &in); err != nil {
			return findArgs{}, err
		}
	}
	in.Pattern = strings.TrimSpace(in.Pattern)
	if in.Pattern == "" {
		in.Pattern = "**/*"
	}
	return in, nil
}

// clampFindLimit 把 limit 收敛到 [1, globMaxLimit]。
//
// 越界夹取而不是报错：limit 只是展示条数，不是语义参数，
// 给出 5000 说明用户想「尽量多」，直接按上限给即可。
func clampFindLimit(limit int) int {
	if limit <= 0 {
		return globDefaultLimit
	}
	if limit > globMaxLimit {
		return globMaxLimit
	}
	return limit
}

// renderFindMatches 按修改时间顺序拼出 find 的结果 JSON。
//
// 字节预算与条数上限都算在「真正要展示的路径」上，因此被截断时
// 留下的总是最新的一批。
func renderFindMatches(req searchRequest, candidates []searchCandidate, capped bool, limit int) (string, error) {
	matches := make([]string, 0, min(limit, len(candidates)))
	truncated := capped
	bytes := 0
	for _, item := range candidates {
		if len(matches) >= limit {
			truncated = true
			break
		}
		shown := req.display(item.abs)
		if bytes+len(shown)+8 > maxSearchBytes {
			truncated = true
			break
		}
		bytes += len(shown) + 8
		matches = append(matches, shown)
	}

	payload := map[string]any{
		"matches":   matches,
		"count":     len(matches),
		"truncated": truncated,
	}
	if truncated {
		payload["notice"] = fmt.Sprintf(
			"还有更多文件匹配；可以提高 limit（最大 %d）或缩小 pattern / path。结果按修改时间倒序，最新在前",
			globMaxLimit)
	}
	return marshalSearchOutput(payload)
}

// errNoPattern 是 find 与 grep 共用的空模式错误。
var errNoPattern = errors.New("pattern 不能为空")
