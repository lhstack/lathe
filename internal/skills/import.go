// 技能包的批量导入：把一整批技能目录复制进某个作用域。
//
// 导入是「复制」而不是「链接」或「移动」：用户挑的往往是别处的技能合集，
// 导入后应当独立存在于本项目自己的目录里，后续编辑不影响来源。
//
// 三条稳定规则：
//   - 只认直接子目录里的 SKILL.md，不是技能的目录直接忽略（来源目录常混着 .git 等）；
//   - 同名技能一律跳过，绝不覆盖：覆盖一个已在用的技能是破坏性的，要改请显式打开编辑；
//   - 目录名先过 validateName 校验，不合格就整条失败并给出原因，不猜不纠正。
package skills

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 导入结果状态。
const (
	// ImportImported 表示已复制进目标作用域。
	ImportImported = "imported"
	// ImportSkipped 表示目标已存在同名技能，未覆盖。
	ImportSkipped = "skipped"
	// ImportFailed 表示这一个技能没能导入，其余技能不受影响。
	ImportFailed = "failed"
)

// maxImportBytes 限制单个技能目录的体积。
//
// 技能包通常只有 SKILL.md 加少量脚本；一旦有人不小心挑了含 node_modules 的目录，
// 没有上限就会把数据目录撑爆，而且模型也读不完。
const maxImportBytes = 8 << 20

// ImportResult 是单个技能目录的导入结果。
type ImportResult struct {
	// Name 是导入后的技能名；失败时可能是源目录名。
	Name string
	// Source 是该技能在来源目录里的绝对路径。
	Source string
	// Status 是 ImportImported / ImportSkipped / ImportFailed。
	Status string
	// Reason 说明跳过或失败的原因，成功时为空。
	Reason string
}

// Import 把 sourceDir 下的技能复制进目标作用域。
//
// 两种来源形状：
//   - sourceDir 自身含 SKILL.md：它就是单个技能，按单技能安装；
//   - 否则把它下面的每个含 SKILL.md 的直接子目录当作一个技能。
//
// 返回逐条结果供界面展示；只有整个来源目录读不了时才返回 error，
// 单个技能的问题记在它自己的结果里，不影响其它技能。
func Import(dataDir, workDir, scope, sourceDir string) ([]ImportResult, error) {
	target, err := ScopeDir(dataDir, workDir, scope)
	if err != nil {
		return nil, err
	}
	root := strings.TrimSpace(sourceDir)
	if root == "" {
		return nil, errors.New("请选择要导入的技能根目录")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("读取技能来源目录 %s 失败：%w", root, err)
	}

	// 用户也可能直接指着某个技能目录说「装这个」：这时整目录就是一个技能，
	// 不存在「扫描子目录」这回事。
	if _, statErr := os.Stat(filepath.Join(root, FileName)); statErr == nil {
		result, _ := importOne(target, root, filepath.Base(root))
		return []ImportResult{result}, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("读取 %s 失败：%w", filepath.Join(root, FileName), statErr)
	}

	results := make([]ImportResult, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		source := filepath.Join(root, entry.Name())
		result, ok := importOne(target, source, entry.Name())
		if !ok {
			// 不是技能目录：来源里混着的 .git、docs 之类不该出现在结果里。
			continue
		}
		results = append(results, result)
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	return results, nil
}

// importOne 导入单个技能目录；ok 为 false 表示它根本不是技能。
func importOne(target, source, dirName string) (ImportResult, bool) {
	parsed, err := parseFile(filepath.Join(source, FileName), dirName, ScopeGlobal)
	if err != nil {
		// 有 SKILL.md 但读不了：这是一个坏技能，应当让用户看见原因。
		return ImportResult{Name: dirName, Source: source, Status: ImportFailed, Reason: err.Error()}, true
	}
	if parsed == nil {
		return ImportResult{}, false
	}

	name, err := validateName(parsed.Name)
	if err != nil {
		return ImportResult{Name: parsed.Name, Source: source, Status: ImportFailed, Reason: err.Error()}, true
	}
	destination := filepath.Join(target, name)
	if _, statErr := os.Stat(destination); statErr == nil {
		return ImportResult{
			Name:   name,
			Source: source,
			Status: ImportSkipped,
			Reason: "目标已存在同名技能，未覆盖",
		}, true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return ImportResult{Name: name, Source: source, Status: ImportFailed, Reason: statErr.Error()}, true
	}

	if err := copyTree(source, destination); err != nil {
		// 半成品目录必须清掉，否则下次导入会被当成「已存在」而永远跳过。
		_ = os.RemoveAll(destination)
		return ImportResult{Name: name, Source: source, Status: ImportFailed, Reason: err.Error()}, true
	}
	return ImportResult{Name: name, Source: source, Status: ImportImported}, true
}

// copyTree 递归复制目录，保留相对结构（技能包常带脚本与参考资料）。
func copyTree(source, destination string) error {
	var total int64
	return filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return fmt.Errorf("读取 %s 失败：%w", path, err)
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return fmt.Errorf("计算相对路径失败：%w", err)
		}
		targetPath := filepath.Join(destination, relative)

		switch {
		case info.IsDir():
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return fmt.Errorf("创建目录 %s 失败：%w", targetPath, err)
			}
			return nil
		case info.Mode()&os.ModeSymlink != 0:
			// 符号链接可能指到技能目录之外，复制它会把这个边界带进数据目录。
			return fmt.Errorf("%s 是符号链接，技能包里不支持", relative)
		case !info.Mode().IsRegular():
			return fmt.Errorf("%s 不是普通文件，技能包里不支持", relative)
		}

		total += info.Size()
		if total > maxImportBytes {
			return fmt.Errorf("技能目录超过 %d MiB，拒绝导入", maxImportBytes>>20)
		}
		if err := copyFile(path, targetPath); err != nil {
			return err
		}
		return nil
	})
}

// copyFile 复制单个文件的内容。
func copyFile(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("打开 %s 失败：%w", source, err)
	}
	defer in.Close()

	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("写入 %s 失败：%w", destination, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("复制到 %s 失败：%w", destination, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("关闭 %s 失败：%w", destination, err)
	}
	return nil
}
