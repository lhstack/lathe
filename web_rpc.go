//go:build web

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"

	"lathe/internal/chat"
)

// 对照 frontend/src/api/backend.ts 显式授权；宿主生命周期、事件注入、剪贴板和系统对话框不对外开放。
const webMethods = `
ListProviders CreateProvider UpdateProvider CreateProviderWithOptions UpdateProviderWithOptions DeleteProvider ClearProviderKey TestProvider SyncModels CreateModel UpdateModel DeleteModel DeleteModels
CLIStatus InstallCLI InstallCLIManager StartCLIInstall CLIInstallStatus CancelCLIInstall
ListCodexModels ListCodexAccounts CheckCodexAccount StartCodexLogin CodexLoginStatus CancelCodexLogin
ListModelCapabilityPresets CreateModelCapabilityPreset UpdateModelCapabilityPreset DeleteModelCapabilityPresets ImportModelCapabilityPresets DownloadModelCapabilityTemplate
SyncModelCapabilityPresets
GenerationSettings SaveGenerationProvider SaveGenerationModel DeleteGenerationEntry SaveGenerationSelection
ProbeGenerationModels ImportGenerationModels DeleteGenerationPresets RestoreGenerationPresets
NativeToolRules SetSessionNativeTools SetCodexSandbox
CreateSession ListSessions GetSession ListMessages ListMessagePage RenameSession DeleteSession SetSessionModel SetSessionWebSearch SetSessionPinned SetSessionArchived
SendMessage SendTrackedMessage SendTrackedMessageWithOptions SendQueuedMessage SendTrackedQueuedMessage SteerQueuedMessage MoveQueuedMessage CancelQueuedMessage EditQueuedMessage QueuedMessageDetail
SteerQueuedMessageWithOptions
SessionRunState PendingInteractions AttachmentPath ReadAttachment StopMessage StopCodexTurn CancelToolCall RegenerateMessage RegenerateMessageWithOptions SearchMessages DownloadSessionMarkdown
RenewPersistentReasoning StopPersistentReasoning
SetMessageFeedback DeleteMessage BranchSession CompactSession ClearSessionMessages SetSessionCompactionModel SetSessionCompactionSync ResolveAsk
ListPrompts ListPromptPreviews GetPrompt PromptOptions SavePrompt DeletePrompts ImportPrompts ExportPrompts SetSessionPrompt
ListSchedules GetSchedule SaveSchedule EnableSchedule DeleteSchedule RunSchedule TestSchedule StopSchedule
SchedulePreview ScheduleInterpreters ScheduleToolOptions ListScheduleRuns GetScheduleRun RedeliverSchedule AppendControl
ListSubAgents SaveSubAgent DeleteSubAgent SessionSubAgents SetSessionSubAgents BackgroundTasks StopBackgroundTask StopSubagentTask
StartSubagentDebug SubagentDebugRuns StopSubagentDebug DeleteSubagentDebugRuns
StartTerminal WriteTerminal ResizeTerminal PollTerminal StopTerminal
FileSystemList FileSystemPreview FileSystemSaveText FileSystemDelete FileSystemMove FileSystemRename FileSystemDownload FileSystemCreateFile
ReasoningLevels Protocols ProtocolReasoningLevels ReasoningLevelsForProtocol ApprovalModes SetSessionApproval ResolveApproval ListApprovals
SessionUsage UsageTotals UsageBySession WorkDir GetSettings SaveSettings ShellCatalog RuntimeInfo BrowseDir WorkspaceFilePaths ReadWorkspaceFile
GetDefaultSessionModel SaveDefaultSessionModel
SaveDefaultPolishModel SaveSessionPreferences BrowseRuleFiles ContextBreakdown SystemPromptPreview ComposerDraft SaveComposerDraft PolishDraft
ControlChat StopControlReasoning ControlStatus RequestControlCommand ControlPolishModel PolishControlDraft
ControlProgress ResolveControlAsk SubmitControlProviderKey ControlHistory NewControlThread ControlMemories ChangeControlMemory ControlMemorySource
DesktopDirectory
SetExtensionPreference ResetProjectOverrides
OpenMediaPreview
ReadWorkspaceBinary BrowseDirectories CreateDirectory DeleteWorkspace RenameWorkspace MoveWorkspace DownloadWorkspace DownloadPreviewWorkspace WorkspacePathInfo CreateWorkspaceFile CreateWorkspaceDirectory SaveWorkspaceText SessionTodos
MCPStatus DebugMCPTool SaveMCPServer DeleteMCPServer SetMCPServerEnabled
SkillStatus SaveSkill DeleteSkill SetSkillEnabled ImportSkills CreateSkillPackage ListSkillFiles ReadSkillFile SaveSkillFile CreateSkillEntry DeleteSkillEntry`

// 200 MiB 的文件编码成 base64 后约 267 MiB；另外给 JSON 和正文留出余量。
const webAttachmentRequestBytes = 320 << 20

func webRPCBodyLimit(method string) int64 {
	switch method {
	case "SaveSchedule", "TestSchedule":
		return 12 << 20
	case "AppendControl":
		return 64 << 10
	case "StopCodexTurn":
		return 8 << 10
	case "ControlChat":
		return (2 << 20) + (chat.MaxControlAudioBytes+chat.MaxControlFileBytes+2)/3*4
	case "StopControlReasoning", "ControlPolishModel", "ControlProgress", "CLIStatus", "InstallCLI", "InstallCLIManager",
		"StartCLIInstall", "CLIInstallStatus", "CancelCLIInstall",
		"ListCodexModels", "ListCodexAccounts", "CheckCodexAccount", "StartCodexLogin", "CodexLoginStatus", "CancelCodexLogin":
		return 1 << 10
	case "RequestControlCommand":
		return 2 << 20
	case "GenerationSettings", "SaveGenerationProvider", "SaveGenerationModel", "DeleteGenerationEntry", "SaveGenerationSelection",
		"ProbeGenerationModels", "ImportGenerationModels", "DeleteGenerationPresets", "RestoreGenerationPresets":
		return 256 << 10
	case "SendMessage", "SendTrackedMessage", "SendTrackedMessageWithOptions",
		"SendQueuedMessage", "SendTrackedQueuedMessage", "EditQueuedMessage", "SaveComposerDraft", "PolishDraft", "PolishControlDraft", "StartSubagentDebug":
		return webAttachmentRequestBytes
	case "ImportPrompts":
		return chat.PromptFileMaxBytes*6 + 1024
	case "ImportModelCapabilityPresets":
		// JSON 中单个字节最多可写成六字节转义，再给数组和引号留余量。
		return chat.ModelCapabilityCSVMaxBytes*6 + 1024
	default:
		return 128 << 20
	}
}

func webRPC(app *App) http.HandlerFunc {
	methods := make(map[string]reflect.Value)
	for _, name := range strings.Fields(webMethods) {
		fn := reflect.ValueOf(app).MethodByName(name)
		if !fn.IsValid() {
			panic("missing Web method: " + name)
		}
		methods[name] = fn
	}
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("method")
		method, ok := methods[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		limit := webRPCBodyLimit(name)
		rejectBody := func() {
			if limit < 1<<20 {
				http.Error(w, fmt.Sprintf("请求读取失败或超过 %d KiB", limit>>10), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, fmt.Sprintf("请求读取失败或超过 %d MiB", limit>>20), http.StatusRequestEntityTooLarge)
		}
		if r.ContentLength > limit {
			rejectBody()
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			rejectBody()
			return
		}
		var raw []json.RawMessage
		if json.Unmarshal(body, &raw) != nil || raw == nil || len(raw) != method.Type().NumIn() {
			http.Error(w, "请求参数数量或格式错误", 400)
			return
		}
		args := make([]reflect.Value, len(raw))
		for i, arg := range raw {
			dest := reflect.New(method.Type().In(i))
			kind := dest.Elem().Kind()
			if (string(arg) == "null" && kind != reflect.Map && kind != reflect.Slice) || json.Unmarshal(arg, dest.Interface()) != nil {
				http.Error(w, "请求参数类型错误", 400)
				return
			}
			args[i] = dest.Elem()
		}
		// 主控推理可能长时间等待，Web 断开时取消这一条请求，不影响其他页面和会话。
		if name == "ControlChat" {
			method = reflect.ValueOf(func(in chat.ControlRequest) (chat.ControlReply, error) {
				return app.controlChat(r.Context(), in)
			})
		} else if name == "AppendControl" {
			method = reflect.ValueOf(func(id, text string) error { return app.appendControl(r.Context(), id, text, false) })
		} else if name == "PolishControlDraft" {
			method = reflect.ValueOf(func(in chat.PolishRequest) ([]string, error) {
				return app.polishControlDraft(r.Context(), in)
			})
		}
		values := method.Call(args)
		if last := values[len(values)-1]; last.Type() == reflect.TypeFor[error]() {
			if !last.IsNil() {
				http.Error(w, last.Interface().(error).Error(), 400)
				return
			}
			values = values[:len(values)-1]
		}
		var result any
		if len(values) > 0 {
			result = values[0].Interface()
		}
		response, err := json.Marshal(result)
		if err != nil {
			http.Error(w, "结果序列化失败", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(response)
	}
}
