package tools

import (
	"errors"
	"strings"
	"testing"
	"time"

	"lathe/internal/process"
	"lathe/internal/shell"
)

// toolDescription 按名字取出工具的完整描述。
func toolDescription(t *testing.T, workDir, shellID, name string) string {
	t.Helper()
	for _, item := range Builtin(BuiltinOptions{WorkDir: workDir, ShellID: shellID}) {
		if item.Name == name {
			return item.Description
		}
	}
	t.Fatalf("tool %q not found", name)
	return ""
}

// TestBashDescriptionNamesShell 守住「模型能从描述里看出该用哪种方言」。
//
// 工具描述是模型唯一的线索：它在 PowerShell 里写 ls -la 不会有人拦它，
// 只会在工具结果里收到一句看起来很像是「命令写错了」的报错，
// 然后反复换写法而不是换方言。
func TestBashDescriptionNamesShell(t *testing.T) {
	desc := toolDescription(t, t.TempDir(), "", "bash")
	if !strings.Contains(desc, "命令由") {
		t.Fatalf("描述里没有说明由哪个 shell 执行：%q", desc)
	}
	if !strings.Contains(desc, "语法是") {
		t.Fatalf("描述里没有方言语法提示：%q", desc)
	}
}

// TestBackgroundToolDescriptionNamesShell 验证后台工具同样点明 shell。
//
// 后台命令与 bash 现在是同一个 shell（见 process.Manager.Start），
// 因此两份描述里的「命令由 X 执行」必须一致：
// 不一致就说明两个入口其中一处没拿到配置值。
func TestBackgroundToolDescriptionNamesShell(t *testing.T) {
	manager := process.NewManager()
	workDir := t.TempDir()

	bashDesc := toolDescription(t, workDir, "", "bash")
	var backgroundDesc string
	for _, item := range BackgroundTools(workDir, "", manager) {
		if item.Name == "run_command_background" {
			backgroundDesc = item.Description
		}
	}
	if backgroundDesc == "" {
		t.Fatal("没有 run_command_background 工具")
	}

	if !strings.Contains(backgroundDesc, "命令由") || !strings.Contains(backgroundDesc, "语法是") {
		t.Fatalf("后台工具描述没点明 shell：%q", backgroundDesc)
	}
	// 两处描述的「命令由 … 执行」段落必须逐字相同。
	if shellSentence(bashDesc) != shellSentence(backgroundDesc) {
		t.Fatalf("前台与后台的 shell 说明不一致：\n bash: %q\n后台: %q",
			shellSentence(bashDesc), shellSentence(backgroundDesc))
	}
}

// shellSentence 截出描述里「命令由 …执行。」那一段，用于比对两处一致。
func shellSentence(description string) string {
	const marker = "命令由 "
	start := strings.Index(description, marker)
	if start < 0 {
		return ""
	}
	end := strings.Index(description[start:], "。")
	if end < 0 {
		return description[start:]
	}
	return description[start : start+end+len("。")]
}

func TestStopBackgroundTaskKeepsSessionAlive(t *testing.T) {
	choice := shell.CatalogQuery("").Effective
	if choice == nil {
		t.Skip("没有可用的 shell")
	}
	ctx := t.Context()
	manager := process.NewManager()
	dir := t.TempDir()
	t.Cleanup(manager.StopAll)
	task, err := manager.Start(ctx, dir, choice.ID, "echo completed")
	if err != nil {
		t.Fatal(err)
	}
	before, err := manager.Wait(ctx, task.ID, 10*time.Second)
	if err != nil || before.Status != process.StatusOK {
		t.Fatalf("wait: %+v err=%v", before, err)
	}
	tools := BackgroundTools(dir, choice.ID, manager)
	run := func(name, args string) (string, error) {
		t.Helper()
		for _, item := range tools {
			if item.Name == name {
				return item.Run(ctx, args)
			}
		}
		t.Fatalf("missing tool %s", name)
		return "", nil
	}
	args := `{"id":"` + task.ID + `"}`
	for range 2 {
		out, err := run("stop_background_task", args)
		if err != nil || out != "任务已结束，无需停止" {
			t.Fatalf("stop: %q err=%v", out, err)
		}
	}
	if _, err := run("stop_background_task", `{"id":"missing"}`); !errors.Is(err, process.ErrNotFound) {
		t.Fatalf("无效 ID 应当报错，实际 %v", err)
	}
	manager.StopAll()
	out, err := run("check_background_task", args)
	if ctx.Err() != nil || err != nil || !strings.Contains(out, "completed") {
		t.Fatalf("后续工具调用失败: %q err=%v ctx=%v", out, err, ctx.Err())
	}
	if after, err := manager.Snapshot(task.ID); err != nil || after != before {
		t.Fatalf("已结束的任务不应被改变: %+v err=%v", after, err)
	}
}

// TestBackgroundToolsWithoutManagerIsEmpty 验证没管理器时不注册工具。
func TestBackgroundToolsWithoutManagerIsEmpty(t *testing.T) {
	if tools := BackgroundTools(t.TempDir(), "", nil); len(tools) != 0 {
		t.Fatalf("没有 Manager 时不应注册工具，got=%d", len(tools))
	}
}
