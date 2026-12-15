package shell

import (
	"fmt"
	"strings"
)

// Describe 返回工具描述里「命令交给哪个 shell 执行」那一段。
//
// 模型看不到设置页，只能从工具描述推断可用语法。少了这一段，它会在
// PowerShell 里写 ls -la、在 cmd 里写 $(...)：两边都跑不起来，而报错文本
// 又长得像「命令本身写错了」，于是它反复换写法而不是换方言。
//
// 必须描述**生效的**那一个而不是配置值：配置的 shell 不可用时目录会回落到
// 首个可用项（Catalog.Fallback），描述里写配置值就成了新一处骗人的地方。
func Describe(configuredID string) string {
	return describeCatalog(CatalogQuery(configuredID))
}

// describeCatalog 是 Describe 的纯函数内核，便于在测试里注入可用性。
func describeCatalog(catalog Catalog) string {
	if catalog.Effective == nil {
		return "当前机器上没有任何可用的命令 shell，调用这个工具会直接失败；" +
			"请让用户先安装 PowerShell 7 或 Git Bash（Unix 上是 bash）。"
	}

	option := catalog.Effective
	var b strings.Builder
	fmt.Fprintf(&b, "命令由 %s 执行。", option.Label)
	if catalog.Fallback {
		// 回落必须让模型知道：否则它按「用户以为自己选的 pwsh」写语法，
		// 又在 5.1 上失败，而界面上找不到任何线索。
		b.WriteString("用户在设置里选的那个 shell 当前不可用，已回落到它。")
	}
	b.WriteString(syntaxHint(*option))
	return b.String()
}

// syntaxHint 给出该方言的最小语法提示。
//
// 只写「最容易踩错的那几条」：负向提醒（别写什么）比正面罗列语法更省 token，
// 也更不容易被忽略——模型写坏命令往往就是套用了别的 shell 的习惯。
func syntaxHint(option Option) string {
	switch option.Dialect {
	case DialectPowerShell:
		return "语法是 PowerShell：用 cmdlet（Get-ChildItem、Remove-Item、Select-String、Test-Path），" +
			"变量写 $name，串联用 ; 或 if (…)，不要写 bash 的 ls / rm / grep / && 与 $(…)。"
	case DialectCmd:
		return "语法是 cmd：用 dir、del、type、findstr，路径分隔符用反斜杠，" +
			"串联用 && 或 &，不要写 PowerShell 的 cmdlet 或 bash 的 $(…)。"
	case DialectPosix:
		switch option.ID {
		case IDZsh:
			return "语法是 zsh：用 ls、rm、grep，管道与 && 可用；不要依赖 Bash 专用语法。"
		case IDSh:
			return "语法是 POSIX sh：用 ls、rm、grep、[ … ]，管道与 && 可用；不要使用 Bash/Zsh 的数组或 [[ … ]]。"
		default:
			return "语法是 bash：用 ls、rm、grep，管道与 && 可用，路径分隔符用 /。"
		}
	default:
		return ""
	}
}
