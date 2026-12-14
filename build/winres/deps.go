//go:build tools

// 这个文件没有任何逻辑，只为把生成器的依赖钉在 go.mod 里。
//
// 为什么需要它：main.go 带 `//go:build ignore`，`go mod tidy` 不会把它算作
// 模块的一部分，于是 tidy 会认定 `github.com/tc-hib/winres` 无用并删除，
// 下次想重新生成图标就得先手工 go get，图标也就失去了可重现性。
//
// 用自定义标签 `tools`（而不是 `ignore`）是关键：`go mod tidy` 会考虑所有
// 非 `ignore` 的构建约束，因此这些 import 会被保留；而 `tools` 这个标签
// 从不会被常规 `go build` 开启，所以它也不会跑进 lathe 主程序的构建。
package winres

import (
	_ "github.com/tc-hib/winres"
	_ "github.com/tc-hib/winres/version"
)
