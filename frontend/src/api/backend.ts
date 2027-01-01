import { isWeb, webApp } from './web'

// 桌面直接调用 Wails 注入的 window.go.main.App，Web 通过同签名的 HTTP 接口调用。
//
// 字段名与 Go 侧 json tag 一一对应。

import type { ToolCallView } from '../types/chat'
import type { ScheduledTask, ScheduleOption, SchedulePageData, ScheduleRun, ScheduleRunSummary, ScheduleSummary, ScheduleTrigger } from '../types/schedule'
import type { ScheduleSource, SteeringBoundary, ToolPayload } from './events'
import type { ApprovalPayload, AskPayload, CompactingPayload, PersistentReasoning, QueuedItem, RetryPayload, SearchPayload, SearchRecord, SteeringTarget, SubagentPayload, SubagentRun, TaskNotice } from './events'

export interface FileSystemEntry {
  name: string
  path: string
  isDir: boolean
  isSymlink: boolean
  editable: boolean
  size: number
  modTime: number
}
export interface FileSystemListing {
  path: string
  parent: string
  entries: FileSystemEntry[]
  truncated: boolean
}
export interface FileSystemPreview {
  path: string
  name: string
  mimeType: string
  content: string
  dataUrl: string
  size: number
  totalLines: number
  revision: string
  editable: boolean
  binary: boolean
  truncated: boolean
}
export interface FileSystemDownload {
  name: string
  mimeType: string
  data: string
}

/** 桌面下载待确认时只返回一次性标识与目标路径，尚未写入。 */
export interface SaveResult { path: string; conflictToken?: string }

export interface TerminalSnapshot {
  id: string
  shellId: string
  workDir: string
  output: string
  offset: number
  exited: boolean
  outputTruncated: boolean
  cleared?: boolean
  exitText?: string
}

export type NativeTool = 'web_search' | 'read_url'
export type NativeToolMap = Record<string, NativeTool[]>
export interface NativeToolRule {
  protocol: string
  models?: string[]
  gatewayOnly?: boolean
  tools: NativeTool[]
}
export type TurnToolSelection = { nativeTools: NativeTool[] } | { webSearch: boolean }

interface StoredModel {
  id: string
  providerId: string
  name: string
  label: string
  contextWindow: number
  /** 单次回复的输出预算（思考 + 正文 + 工具参数共享），0 表示不指定。 */
  maxOutputTokens: number
  reasoning: string
  /** 模型能力，逗号分隔（text,image,video,audio,web_search,read_url）。 */
  capabilities: string
  createdAt: number
}

export interface ProviderModel extends StoredModel {
  /** 供应商视图按模型预设和协议计算的可选档位；空数组表示只可跟随默认。 */
  reasoningLevels: string[]
  supportedNativeTools?: NativeTool[]
}

export interface ModelCapabilityPreset {
  modelId: string
  label: string
  aliases: string
  contextWindow: number
  maxOutputTokens: number
  capabilities: string
  reasoningLevels: string
  webSearchProtocol: string
  nativeTools?: NativeToolMap
}

export interface ModelCapabilityImportResult {
  added: number
  updated: number
}

/** 附件元信息，与 internal/store.Attachment 一一对应。 */
export interface MessageAttachment {
  id: string
  /** 用户附上时的原始文件名，仅用于展示与模型识别。 */
  name: string
  mimeType: string
  /** 相对数据目录的存储路径。 */
  path: string
  /** 已发送附件在工作区的副本，不用于原件预览或下载。 */
  workspacePath?: string
  bytes: number
}

/** 待发送的附件，与 internal/chat.Attachment 一一对应。 */
export interface AttachmentInput {
  /** 原始文件名，粘贴的图片可能为空。 */
  name: string
  mimeType: string
  /** 允许带 data URL 前缀；后端会自己去掉。 */
  base64Data: string
}

export type CLIProtocol = 'codex-cli'
export type CLIManager = 'npm' | 'pnpm' | 'bun'
export type CLIAction = 'install' | 'update'
interface CLIVersion {
  missing: boolean
  installed: string
  latest: string
  update: boolean
  problem?: string
  registryProblem?: string
}
export interface CLIStatus extends CLIVersion {
  protocol: CLIProtocol
}
export interface CLIManagerStatus extends CLIVersion {
  name: CLIManager
  installer?: string
  command?: string
  hint?: string
  pnpmDir?: 'configured' | 'missing' | 'error'
}
export interface CLIInstallState {
  id: string
  target: CLIManager | CLIProtocol
  installer: string
  action: CLIAction
  privateDir: boolean
  phase: '' | 'running' | 'cancelling' | 'checking' | 'succeeded' | 'failed' | 'cancelled'
  problem?: string
}
export interface CLISnapshot {
  shell: string
  clients: CLIStatus[]
  managers: CLIManagerStatus[]
  checkedAt: number
}

export interface ResponsesOptions {
  codexAccountId?: string
  cliAuth?: 'official' | 'key' | 'local'
  instructionMode?: 'native' | 'developer' | 'compat'
  transport: 'sse' | 'ws'
  cacheTTL: '' | '30m' | '12h'
  diagnostics: boolean
}

export interface ProviderView {
  responses?: ResponsesOptions
  id: string
  name: string
  baseURL: string
  /** 请求协议：openai-chat | openai-responses | deepseek-responses | anthropic | gemini。 */
  protocol: string
  nativeToolGateway?: boolean
  hasAPIKey: boolean
  apiKeyPreview: string
  models: ProviderModel[] | null
}

export interface PromptOption {
  id: string
  name: string
}

export interface Prompt extends PromptOption {
  content: string
  createdAt: number
  updatedAt: number
}

export interface PromptPage {
  total: number
  items: Prompt[]
}

export interface PromptPreview extends Omit<Prompt, 'content'> {
  excerpt: string
  charCount: number
}

export interface PromptPreviewPage {
  total: number
  items: PromptPreview[]
}

export interface Session {
  promptId?: string
  id: string
  title: string
  providerId: string
  modelId: string
  reasoning: string
  webSearch: boolean
  enabledNativeTools?: NativeTool[]
  /** 审批档位：suggest | auto-edit | full-auto。 */
  approval: string
  /** 创建时快照的工作目录；会话创建后不可更改。 */
  workDir: string
  /** 通过默认目录创建，独立于同路径的项目分组。 */
  useDefaultDir: boolean
  /** 压缩摘要专用的供应商与模型；两者都为空表示跟随会话当前模型。 */
  compactionProviderId: string
  compactionModelId: string
  compactionSync: boolean
  /** 最近一次请求边界的上下文占用，非会话累计用量。 */
  contextUsed: number
  /** 是否置顶。置顶会话在列表最前，不受更新时间影响。 */
  pinned: boolean
  /** 是否归档。归档会话默认收进「已归档」分组。 */
  archived: boolean
  createdAt: number
  lastReplyAt: number
  running: boolean
  updatedAt: number
}

/** 一次工具审批的审计记录，与 internal/store.ApprovalRecord 一一对应。 */
export interface ApprovalRecord {
  id: string
  sessionId: string
  requestId: string
  toolName: string
  policy: string
  arguments: string
  approved: boolean
  alwaysAllow: boolean
  reason: string
  createdAt: number
}

/** 未回报的计费数据不等于零。 */
interface ResponseCounters {
  cacheWriteTokens?: number
  cacheWrite30m?: number
  cacheWrite12h?: number
  webSearchRequests?: number
  webFetchRequests?: number
  imageSearchRequests?: number
}

export interface CacheDiagnostic {
  type: 'cache_hit' | 'cache_miss' | 'comparison_response_not_found' | 'unavailable'
  reason?: string
  missedTokens?: number
  reusableTokens?: number
}

/** 某个会话的用量汇总，与 internal/store.SessionUsageRow 一一对应。 */
export interface SessionUsageRow extends ResponseCounters {
  cacheDiagnostic?: CacheDiagnostic
  sessionId: string
  title: string
  promptTokens: number
  completionTokens: number
  cacheInputTokens: number
  cachedTokens: number
  messages: number
  updatedAt: number
}

/** 工作区目录条目，与 internal/tools.DirEntry 一一对应。 */
export interface DirEntry {
  name: string
  path: string
  isDir: boolean
  editable: boolean
  size: number
  modTime: number
}

/** 正文链接与右键菜单共用；超出预览限制的媒体无需读取内容。 */
export interface WorkspacePathInfo {
  version?: string
  exists: boolean
  isDir: boolean
  size: number
}

/** 一次工作区目录浏览结果。 */
export interface DirListing {
  path: string
  parent: string
  entries: DirEntry[] | null
  truncated: boolean
}

/** 一次工作区文件读取结果。 */
export interface FileContent {
  path: string
  content: string
  size: number
  language: string
  /** 与磁盘内容对应的 SHA-256 版本，用于保存时检测并发修改。 */
  revision: string
  editable: boolean
  /** 内容总行数，供预览侧渲染行号列。 */
  totalLines: number
  binary: boolean
  truncated: boolean
}

export type MediaPreviewRequest =
  | { scope: 'workspace'; sessionId: string; path: string }
  | { scope: 'filesystem'; path: string }
  | { scope: 'attachment'; path: string; mimeType: string }

export interface MediaPreview {
  path: string
  mimeType: string
  size: number
  streamUrl: string
}

/** 二进制预览结果，与 internal/tools.BinaryContent 一一对应。 */
export interface BinaryContent {
  version?: string
  path: string
  /** 可直接赋给 img/video/audio 的 src。 */
  dataUrl: string
  mimeType: string
  size: number
  /** 超过读取上限时只拿到前一部分，媒体通常无法解码，界面必须提示。 */
  truncated: boolean
}

export interface WorkspaceDownload { name: string; mimeType: string; data: string }

export interface MessagePage {
  messages: Message[]
  hasMore: boolean
  earlierTurns: number
  /** 下一页的排他游标。有更早轮次时，它是本页第一条提问的序号。 */
  nextBeforeSeq: number
}

export interface SessionUsage extends ResponseCounters {
  sessionCount?: number
  usedSessionCount?: number
  promptTokens: number
  completionTokens: number
  cachedTokens: number
  cacheInputTokens: number
}
/** 子代理定义，与 internal/store.SubAgent 一一对应。 */
export interface SubAgentView {
  id: string
  name: string
  description: string
  providerId: string
  modelId: string
  instruction: string
  allowBash: boolean
  createdAt: number
  updatedAt: number
}

/** 后台命令任务，与 internal/chat.BackgroundTaskView 一一对应。 */
export interface BackgroundTaskView {
  sessionId: string
  originId: string
  revision: number
  id: string
  command: string
  /**
   * 这条命令实际由哪个 shell 执行（稳定 ID，见 internal/shell）。
   *
   * 设置改过之后，同一个工作目录里新旧任务的方言可能不同；
   * 没有这个字段就无法解释「同一条命令，昨天能跑今天不行」。
   */
  shellId: string
  status: 'running' | TaskNotice['status']
  exitCode: number
  startedAt: number
  finishedAt: number
  output: string
}

/** 全局偏好，与 internal/store.Settings 一一对应。 */
export interface Settings {
  defaultApproval: string
  contextTokens: number
  workDir: string
  /** 每轮允许的模型生成次数，包含最终回答。 */
  maxIterations: number
  /** 单次模型请求的最大重试次数，0 表示失败即报错。 */
  retryMax: number
  /** 两次重试之间的等待毫秒数。 */
  retryDelayMs: number
  /** bash 工具使用的 shell ID；空串表示平台默认。 */
  commandShell: string
}

export interface DefaultSessionModel {
  /** 空串表示自动选择；供应商由模型归属确定。 */
  modelId: string
  /** 空串表示跟随模型设置。 */
  reasoning: string
}

/** shell 目录里的一项，与 internal/shell.Option 一一对应。 */
export interface ShellOption {
  id: string
  label: string
  dialect: string
  /** 当前机器上是否真的能解析到它。 */
  available: boolean
  /** 是否平台默认项（不是当前选中项）。 */
  isDefault: boolean
  /** 不可用时的原因，供界面直接展示。 */
  detail?: string
}

/** shell 目录快照，与 internal/shell.Catalog 一一对应。 */
export interface ShellCatalog {
  /** 持久化配置的 ID（已按白名单与平台校正）。 */
  configuredId: string
  /** 真正会被使用的 shell；机器上一个都没有时缺失。 */
  effective?: ShellOption
  /** 配置项不可用、已回落到别的 shell。 */
  fallback: boolean
  choices: ShellOption[]
}

export interface RuleFile { kind: 'global' | 'project' | 'custom'; path: string; enabled: boolean }
export interface SessionPreferences {
  rules: RuleFile[]
  polishModelId: string
  skillsOnDemand: boolean
  disabledTools: string[] | null
}
export interface ContextBreakdown {
  system: number; tools: number; calls: number; results: number; user: number; assistant: number; reasoning: number
  images: number; audio: number; video: number; other: number; capturedAt: number
  promptSnapshotId?: string
  snapshotUsed?: number
  source?: 'input' | 'reported' | 'estimated' | 'mixed' | 'summary'
}
export interface ComposerDraft { text: string; revision: string; files: import('../types/chat').AttachmentDraft[]; missingFiles?: string[] }
export interface PromptSection { label: string; path?: string; separator: string; text: string }
export interface SystemPromptView {
  current: PromptSection[] | null
  currentError?: string
  warnings?: string[]
  snapshot?: PromptSection[]
  snapshotId?: string
}
export interface DraftChange { text: string; revision: string; files: AttachmentInput[]; replaceFiles: boolean }
export interface ControlMicrophoneInfo { platform: string; native: boolean; issue?: string }
export interface ControlVoiceInfo { native: boolean; onDevice: boolean; wavInput?: boolean; issue?: string }
export type ListeningSource = 'local' | 'whisper' | 'direct'
export type ListeningAction = 'read' | 'cut' | 'discard' | 'mute' | 'resume'
export interface ControlVoiceState {
  id: number
  phase: 'authorizing' | 'starting' | 'restarting' | 'listening' | 'transcribing' | 'finished' | 'error'
  level?: number
  activeMs?: number
  processing?: boolean
  full?: boolean
  wav?: string
  text?: string
  issue?: string
}
export interface ControlTurn { question: string; answer: string }
export interface ControlAudioTarget {
  providerId: string
  providerName: string
  modelName: string
  protocol: string
  baseURL: string
}
export interface ControlMemory {
  id: string; kind: 'preference' | 'fact' | 'procedure' | 'episode'; scope: string
  topic: string; content: string; pinned: boolean; source: number; updated: number
}
export interface ControlRecord {
  scheduleSources?: ScheduleSource[]
  seq: number; id: string; question: string; answer: string; status: string; created: number
  attachments?: MessageAttachment[]
  receipts?: { name: string; target: string; status: string; summary: string; callId: string; tool?: ToolCallView }[]
}
export interface ControlRequest {
  personal?: boolean
  modelId: string
  reasoning?: string
  runId?: string
  progressId: string
  nativeTools?: NativeTool[]
  text: string
  history: ControlTurn[]
  audio?: ControlAudioTarget & { mimeType: 'audio/wav'; base64Data: string }
  files?: AttachmentInput[]
}
export interface ControlBashGrant { id: string; workDir: string; shell: string }
export interface ControlReference { ref: string; sessionId: string; task?: ControlTask }
export interface ControlProgress {
  providerInput?: { requestId: string; name: string; protocol: string; baseURL: string }
  revision: number
  text?: string
  reasoning?: string
  tools?: ToolCallView[]
  ask?: import('./events').AskPayload
  searches?: SearchRecord[]
  limited?: boolean
}
export interface ControlReply {
  scheduleSources?: ScheduleSource[]
  question?: string
  receipts?: ControlRecord['receipts']
  warnings?: string[]
  progress?: ControlProgress
  failure?: string
  stopped?: boolean
  text: string
  proposal?: string
  targetRef?: string
  references?: ControlReference[]
  queries?: string[]
  bashRevoked?: boolean
}
export interface ControlTask { sessionId: string; kind: 'command' | 'subagent'; id: string; startedAt: number }
export interface ControlApproval { sessionId: string; requestId: string; toolName: string }
export interface ControlSnapshot {
  personalId?: string
  personalRevision?: number
  tasks: ControlTask[]
  approvals: ControlApproval[]
  asks: { sessionId: string; requestId: string }[]
  queued: number
  queuedBySession: Record<string, number>
  running: number
}

export interface PolishRequest { modelId: string; text: string; extra: string; files: AttachmentInput[]; useFunction?: boolean }
export interface SubagentDebugRequest { agentId: string; prompt: string; files: AttachmentInput[] }

/** 运行期生效状态，与 internal/chat.RuntimeInfo 一一对应。 */
export interface RuntimeInfo {
  sessionId?: string
  codexSandbox?: { providerId: string; enabled: boolean }
  polishModelId?: string
  preferences?: SessionPreferences
  ruleFiles?: (RuleFile & { exists: boolean; error?: string })[]
  systemTools?: string[]
  dataDir: string
  workDir: string
  workDirSource: string
  agentsMDInjected: boolean
  agentsMDPath: string
  agentsMDRunes: number
  contextTokens: number
  reasoningTokens?: number
  compactionThreshold: number
}

/** 一条命中关键词的消息，与 internal/store.MessageHit 一一对应。 */
export interface MessageHit {
  messageId: string
  sessionId: string
  sessionTitle: string
  role: string
  snippet: string
  createdAt: number
}

/** 待办项，与 internal/events.TodoItem 一一对应。 */
export interface TodoItemView {
  id: string
  content: string
  activeForm: string
  status: string
}

/** 目录选择器里的一个子目录节点。 */
export interface DirNode {
  name: string
  path: string
}

/** 一次目录导航结果，只有子目录、不含文件。 */
export interface DirTree {
  path: string
  parent: string
  dirs: DirNode[] | null
  truncated: boolean
}

export interface DirectoryFiles extends DirTree {
  files: DirNode[] | null
  filesTruncated: boolean
}

export interface MessageToolCall {  id: string
  name: string
  arguments: string
}

export interface Message extends ResponseCounters {
  steeringBefore?: SteeringBoundary
  scheduleSources?: ScheduleSource[]
  /** 原生工具的展示快照；不是待执行的模型调用。 */
  nativeItems?: ToolPayload[]
  cacheDiagnostic?: CacheDiagnostic
  cachedTokens?: number
  searches?: SearchRecord[]
  task?: TaskNotice
  id: string
  sessionId: string
  seq: number
  role: string
  content: string
  reasoning: string
  toolName: string
  toolCallId: string
  /** 助手消息发起的工具调用，回放历史时据此重建卡片。 */
  toolCalls: MessageToolCall[] | null
  /** 随消息发送的附件（只存元信息，二进制在数据目录里）。 */
  attachments: MessageAttachment[] | null
  /** 用户评价：good / bad / 空串（未评价）。 */
  feedback: string
  /** 这条助手消息所属的回合是否被用户主动停止；回放时据此恢复「已停止」。 */
  stopped: boolean
  /** 本轮结束后由队列接续下一轮（与 done.more 同源）。 */
  continued: boolean
  /**
   * 这一轮失败的文案，空串表示没失败。
   *
   * 必须从库里读回：只靠内存气泡的话，切走再回来
   * 失败的回合会显示成「完成」。
   */
  error?: string
  promptTokens: number
  completionTokens: number
  createdAt: number
}

export type ExtensionMode = 'inherit' | 'on' | 'off'
export interface ExtensionChange {
  scope: 'global' | 'project'
  source: 'global' | 'project'
  kind: 'tool' | 'server' | 'skill'
  server?: string
  names: string[]
  mode: ExtensionMode
}
export interface ExtensionState {
  enabled: boolean
  defaultEnabled: boolean
  mode: ExtensionMode
}

/** 一台 MCP 服务器，与 internal/chat.MCPServerView 一一对应。凭据值不回传，只给键名。 */
export interface MCPServerView extends ExtensionState {
  name: string
  transport: string
  command: string
  args: string[] | null
  url: string
  /** global | project */
  scope: string
  source: string
  shadowed: boolean
  active: boolean
  envKeys: string[] | null
  headerKeys: string[] | null
}

/** 一台服务器提供的工具，与 internal/chat.MCPToolView 一一对应。 */
export interface MCPToolView extends ExtensionState {
  server: string
  name: string
  exposedName: string
  description: string
  configId: string
  inputSchema?: Record<string, unknown>
}

export interface MCPDebugRequest {
  configId: string
  server: string
  name: string
  arguments: string
}

export interface MCPDebugResult {
  content: string
  isError: boolean
}

/** 某个工作目录下的 MCP 完整状态，与 internal/chat.MCPStatus 一一对应。 */
export interface MCPStatus {
  workDir: string
  servers: MCPServerView[] | null
  tools: MCPToolView[] | null
  /** 服务器名 → 启动失败原因。 */
  failures: Record<string, string> | null
  configErrors: string[] | null
}

/** 一个技能包，与 internal/chat.SkillView 一一对应。 */
export interface SkillView extends ExtensionState {
  name: string
  description: string
  body: string
  /** global | project */
  active: boolean
  scope: string
  directory: string
  path: string
}

export interface SkillPackageEntry {
  path: string
  kind: 'directory' | 'text' | 'file' | 'unsupported'
}

export interface SkillPackageText {
  content: string
  revision: string
}

/** 技能目录与清单，与 internal/chat.SkillStatus 一一对应。 */
export interface SkillStatus {
  workDir: string
  globalDir: string
  projectDir: string
  skills: SkillView[] | null
  errors: string[] | null
}

/** 批量导入里单个技能的结果，与 internal/chat.SkillImportResult 一一对应。 */
export interface SkillImportResult {
  name: string
  source: string
  /** imported | skipped | failed */
  status: string
  reason: string
}

export type GenerationKind = 'image' | 'audio' | 'video'
export type GenerationSelection = Partial<Record<GenerationKind, string>>
export interface GenerationProvider {
  listAPIs: GenerationListAPI[]
  id: string; name: string; baseURL: string; hasAPIKey: boolean; protocols: string[]
}
export interface GenerationCaps {
  generateExtra?: string; editExtra?: string
  tools: string[]; references: number; count: number; mask: boolean
  sizes: string[] | null; quality: string[] | null; formats: string[] | null; backgrounds: string[] | null
  ratios: string[] | null; resolutions: string[] | null; voices: string[] | null
  speed: boolean; pitch: boolean; duration: number; loop: boolean; influence: boolean; async: boolean
  keyframes: boolean
}
export type GenerationListAPI = 'openai' | 'gemini'
export type GenerationPick = { name: string; presetId: string }
export type GenerationDiscovery = { total: number; matches: GenerationPick[] }
export interface GenerationModel {
  aliases?: string
  id: string; providerId: string; name: string; label: string; kind: GenerationKind; protocol: string; caps: GenerationCaps
}
export interface GenerationView {
  limits: GenerationModel[]
  providers: GenerationProvider[]; models: GenerationModel[]; presets: GenerationModel[]
  global: GenerationSelection; local: GenerationSelection; effective: GenerationSelection; issues: GenerationSelection
}

declare global {
  interface Window {
    go?: {
      main: {
        App: {
          GenerationSettings(sessionId: string): Promise<GenerationView>
          ProbeGenerationModels(id: string, baseURL: string, api: GenerationListAPI): Promise<GenerationDiscovery>
          ImportGenerationModels(id: string, baseURL: string, api: GenerationListAPI, picks: GenerationPick[]): Promise<void>
          DeleteGenerationPresets(ids: string[]): Promise<void>
          RestoreGenerationPresets(): Promise<void>
          SaveGenerationProvider(id: string, name: string, baseURL: string, apiKey: string, clear: boolean): Promise<void>
          SaveGenerationModel(model: GenerationModel): Promise<void>
          DeleteGenerationEntry(id: string, provider: boolean): Promise<void>
          SaveGenerationSelection(sessionId: string, selected: GenerationSelection): Promise<void>
          // 供应商与模型
          ListProviders(): Promise<ProviderView[] | null>
          ListCodexAccounts(): Promise<CodexAccount[]>
          CheckCodexAccount(id: string): Promise<CodexAccountStatus>
          StartCodexLogin(id: string, renew: boolean): Promise<CodexLoginTicket>
          CodexLoginStatus(id: string): Promise<CodexLoginResult>
          CancelCodexLogin(id: string): Promise<void>
          CLIStatus(refresh: boolean): Promise<CLISnapshot>
          InstallCLI(protocol: CLIProtocol, manager: CLIManager, action: CLIAction): Promise<CLISnapshot>
          InstallCLIManager(name: CLIManager, installer: string, action: CLIAction): Promise<CLISnapshot>
          StartCLIInstall(target: CLIProtocol | CLIManager, installer: string, action: CLIAction, privateDir: boolean): Promise<CLIInstallState>
          CLIInstallStatus(): Promise<CLIInstallState>
          CancelCLIInstall(id: string): Promise<CLIInstallState>
          CreateProvider(
            name: string,
            baseURL: string,
            apiKey: string,
            modelName: string,
            protocol: string,
          ): Promise<ProviderView>
          UpdateProvider(
            providerId: string,
            name: string,
            baseURL: string,
            apiKey: string,
            protocol: string,
          ): Promise<void>
          CreateProviderWithOptions(name: string, baseURL: string, apiKey: string, modelName: string, protocol: string, responses: ResponsesOptions): Promise<ProviderView>
          UpdateProviderWithOptions(providerId: string, name: string, baseURL: string, apiKey: string, protocol: string, responses: ResponsesOptions): Promise<void>
          DeleteProvider(providerId: string): Promise<void>
          ClearProviderKey(providerId: string): Promise<void>
          TestProvider(providerId: string): Promise<string[] | null>
          ListCodexModels(providerId: string): Promise<string[] | null>
          SyncModels(providerId: string, modelNames: string[]): Promise<StoredModel[] | null>
          NativeToolRules(): Promise<NativeToolRule[]>
          ListModelCapabilityPresets(): Promise<ModelCapabilityPreset[] | null>
          SyncModelCapabilityPresets(): Promise<ModelCapabilityImportResult>
          CreateModelCapabilityPreset(preset: ModelCapabilityPreset): Promise<void>
          ImportModelCapabilityPresets(csvText: string): Promise<ModelCapabilityImportResult>
          ImportModelCapabilityPresetFile(path: string): Promise<ModelCapabilityImportResult>
          DownloadModelCapabilityTemplate(): Promise<WorkspaceDownload>
          SaveModelCapabilityTemplateDownload(directory: string): Promise<SaveResult>
          UpdateModelCapabilityPreset(preset: ModelCapabilityPreset): Promise<void>
          DeleteModelCapabilityPresets(modelIds: string[]): Promise<void>
          CreateModel(
            providerId: string,
            modelName: string,
            label: string,
            contextWindow: number,
            maxOutputTokens: number,
            capabilities: string[],
          ): Promise<StoredModel>
          UpdateModel(
            modelId: string,
            label: string,
            contextWindow: number,
            maxOutputTokens: number,
            reasoning: string,
            capabilities: string[],
          ): Promise<void>
          DeleteModel(modelId: string): Promise<void>
          DeleteModels(providerId: string, modelIds: string[]): Promise<void>

          // 会话
          CreateSession(title: string, workDir: string): Promise<Session>
          ListSessions(): Promise<Session[] | null>
          GetSession(sessionId: string): Promise<Session>
          ListMessages(sessionId: string): Promise<Message[] | null>
          ListMessagePage(sessionId: string, beforeSeq: number, turnLimit: number): Promise<MessagePage>
          RenameSession(sessionId: string, title: string): Promise<void>
          DeleteSession(sessionId: string): Promise<void>
          SetSessionModel(
            sessionId: string,
            providerId: string,
            modelId: string,
            reasoning: string,
          ): Promise<void>

          // 对话
          SendMessage(
            sessionId: string,
            content: string,
            reasoning: string,
            files: AttachmentInput[] | null,
          ): Promise<void>
          // 会话忙时排队或插队发送；steer 为真时先停掉当前回合。
          SendQueuedMessage(
            sessionId: string,
            content: string,
            reasoning: string,
            files: AttachmentInput[] | null,
            steer: boolean,
          ): Promise<void>
          // 带本地占位 id 的发送：排队/插队时用于把回执贴回正确的气泡。
          SendTrackedMessage(
            sessionId: string,
            content: string,
            reasoning: string,
            localId: string,
            files: AttachmentInput[] | null,
          ): Promise<void>
          SendTrackedMessageWithOptions(
            sessionId: string,
            content: string,
            reasoning: string,
            localId: string,
            files: AttachmentInput[] | null,
            options: TurnToolSelection & { steer?: boolean; steerRunId?: number },
          ): Promise<void>
          SendTrackedQueuedMessage(
            sessionId: string,
            content: string,
            reasoning: string,
            localId: string,
            files: AttachmentInput[] | null,
            steer: boolean,
          ): Promise<void>
          // 会话真实的后台执行与排队状态。
          SessionRunState(sessionId: string): Promise<{
            activeUserSeq: number
            preview?: import('./events').DeltaPayload
            codexTools?: ToolPayload[]
            steeringTarget?: SteeringTarget
            persistent?: PersistentReasoning
            queueRevision: number
            running: boolean
            pending: number
            queued?: QueuedItem[]
            tasks?: TaskNotice[]
            subagents?: SubagentRun[]
            retries?: RetryPayload[]
            searches?: SearchPayload[]
            compacting?: CompactingPayload
          }>
          RenewPersistentReasoning(sessionId: string, runId: number, deadline: string): Promise<void>
          StopPersistentReasoning(sessionId: string, runId: number): Promise<void>
          // 会话当前挂起中的审批与提问（切换会话后靠它恢复卡片）。
          PendingInteractions(sessionId: string): Promise<{
            sessionId: string
            approvals?: ApprovalPayload[]
            asks?: AskPayload[]
          }>
          // 将队列中的消息用作当前回合的引导。
          SteerQueuedMessage(sessionId: string, localId: string): Promise<void>
          SteerQueuedMessageWithOptions(sessionId: string, localId: string, target: SteeringTarget): Promise<void>
          MoveQueuedMessage(sessionId: string, localId: string, direction: -1 | 1): Promise<void>
          // 把一条尚未开始执行的排队消息撤单。
          CancelQueuedMessage(sessionId: string, localId: string): Promise<void>
          // 原地替换一条排队消息的正文与附件（不改排队位置）。
          EditQueuedMessage(
            sessionId: string,
            localId: string,
            content: string,
            files: AttachmentInput[] | null,
          ): Promise<void>
          // 按需取一条排队消息的完整内容（含附件 data URL）。
          QueuedMessageDetail(sessionId: string, localId: string): Promise<QueuedItem>
          StopMessage(sessionId: string): Promise<void>
          StopCodexTurn(sessionId: string, turnId: string, callId: string): Promise<void>
          // 单独取消一次正在执行的工具调用，回合本身继续。
          CancelToolCall(sessionId: string, callId: string): Promise<void>
          // 从界面退出应用（与托盘「退出」同一条路径）。
          Quit(): Promise<void>
          SetNativeAppearance(mode: 'light' | 'dark'): Promise<void>
          ReasoningLevels(): Promise<string[]>
          Protocols(): Promise<string[]>
          ProtocolReasoningLevels(): Promise<Record<string, string[]>>
          ReasoningLevelsForProtocol(protocol: string): Promise<string[]>
          ApprovalModes(): Promise<string[]>
          SetSessionWebSearch(sessionId: string, enabled: boolean): Promise<void>
          SetSessionNativeTools(sessionId: string, tools: NativeTool[]): Promise<void>
          SetCodexSandbox(sessionId: string, providerId: string, enabled: boolean): Promise<void>
          SetSessionApproval(sessionId: string, approval: string): Promise<void>
          ResolveApproval(
            requestId: string,
            approved: boolean,
            alwaysAllow: boolean,
            reason: string,
          ): Promise<void>
          SessionUsage(sessionId: string): Promise<SessionUsage>
          UsageTotals(): Promise<SessionUsage>
          UsageBySession(limit: number): Promise<SessionUsageRow[] | null>
          SessionTodos(sessionId: string): Promise<TodoItemView[] | null>
          WorkDir(): Promise<string>
          SetSessionPinned(sessionId: string, pinned: boolean): Promise<void>
          SetSessionArchived(sessionId: string, archived: boolean): Promise<void>
          ListApprovals(sessionId: string, limit: number): Promise<ApprovalRecord[] | null>
          BrowseDir(sessionId: string, path: string): Promise<DirListing>
          WorkspaceFilePaths(sessionId: string): Promise<{ paths: string[]; truncated: boolean }>
          ReadWorkspaceFile(sessionId: string, path: string): Promise<FileContent>
          SaveWorkspaceText(sessionId: string, path: string, content: string, expectedRevision: string): Promise<string>
          OpenMediaPreview(request: MediaPreviewRequest): Promise<MediaPreview>
          ReadWorkspaceBinary(sessionId: string, path: string): Promise<BinaryContent>
          DeleteWorkspace(sessionId: string, paths: string[]): Promise<void>
          RenameWorkspace(sessionId: string, path: string, name: string): Promise<void>
          MoveWorkspace(sessionId: string, paths: string[], destination: string): Promise<void>
          DownloadWorkspace(sessionId: string, path: string): Promise<WorkspaceDownload>
          WorkspacePathInfo(sessionId: string, path: string): Promise<WorkspacePathInfo>
          DownloadPreviewWorkspace(sessionId: string, path: string): Promise<WorkspaceDownload>
          SaveFileSystemDownload(paths: string[], directory: string): Promise<SaveResult>
          SaveWorkspaceDownload(sessionId: string, paths: string[], directory: string): Promise<SaveResult>
          SavePreviewDownload(sessionId: string, path: string, directory: string): Promise<SaveResult>
          SaveAttachmentDownload(name: string, path: string, dataURL: string, directory: string): Promise<SaveResult>
          ResolveDownloadConflict(token: string, overwrite: boolean): Promise<void>
          RevealWorkspace(sessionId: string, path: string): Promise<void>
          /** 仅桌面端：将已点击的 HTTP(S) 链接交给系统浏览器。 */
          OpenExternalURL(url: string): Promise<void>
          /** 仅桌面端：在父目录中定位工作区条目，不进入被选中的文件夹。 */
          RevealWorkspaceEntry(sessionId: string, path: string): Promise<void>
          DesktopDirectory(): Promise<string>
          BrowseDirectories(path: string): Promise<DirTree>
          BrowseModelCapabilityCSV(path: string): Promise<DirectoryFiles>
          CreateDirectory(parentPath: string, name: string): Promise<string>
          PickDirectory(): Promise<string>
          /** 粘贴事件缺少图片文件时获取系统位图，无位图返回空串。 */
          ReadClipboardImage(): Promise<string>
          /** 把附件读成 data URL，用于气泡里的缩略图。 */
          ReadAttachment(path: string, mimeType: string): Promise<string>
          /** 附件在磁盘上的绝对路径，供「复制文件路径」与「在系统中打开」使用。 */
          AttachmentPath(path: string): Promise<string>
          /** 在系统文件管理器中定位该附件。 */
          RevealAttachment(path: string): Promise<void>
          /** 仅桌面端：把已落盘的附件原件作为文件复制到系统剪贴板。 */
          CopyAttachmentFile(path: string): Promise<void>

          // 全局设置与运行期状态
          GetSettings(): Promise<Settings>
          SaveSettings(settings: Settings): Promise<void>
          GetDefaultSessionModel(): Promise<DefaultSessionModel>
          SaveDefaultSessionModel(selection: DefaultSessionModel): Promise<void>
          ShellCatalog(): Promise<ShellCatalog>
          RuntimeInfo(sessionId: string): Promise<RuntimeInfo>
          SaveDefaultPolishModel(id: string): Promise<void>
          SaveSessionPreferences(id: string, prefs: SessionPreferences): Promise<void>
          BrowseRuleFiles(path: string): Promise<DirectoryFiles>
          ContextBreakdown(id: string): Promise<ContextBreakdown>
          SystemPromptPreview(id: string): Promise<SystemPromptView>
          ComposerDraft(id: string): Promise<ComposerDraft>
          SaveComposerDraft(id: string, draft: DraftChange): Promise<string>
          PolishDraft(id: string, request: PolishRequest): Promise<string[]>
          ControlMicrophoneInfo(): Promise<ControlMicrophoneInfo>
          ConfirmMicrophoneAccess(): Promise<boolean>
          OpenMicrophoneSettings(): Promise<void>
          StartControlRecording(): Promise<ControlVoiceState>
          StartControlListening(source: ListeningSource, lang: string): Promise<ControlVoiceState>
          ReadControlListening(id: number, action: ListeningAction): Promise<ControlVoiceState>
          ControlVoiceInfo(lang: string): Promise<ControlVoiceInfo>
          StartControlVoice(lang: string): Promise<ControlVoiceState>
          StartControlWAVDictation(lang: string, data: string): Promise<ControlVoiceState>
          PollControlVoice(id: number): Promise<ControlVoiceState>
          FinishControlVoice(id: number): Promise<ControlVoiceState>
          CancelControlVoice(id: number): Promise<void>
          ControlPolishModel(): Promise<string>
          PolishControlDraft(request: PolishRequest): Promise<string[]>
          ControlProgress(id: string, after: number): Promise<ControlProgress | null>
          ResolveControlAsk(progressId: string, requestId: string, answer: string): Promise<void>
          SubmitControlProviderKey(progressId: string, requestId: string, key: string): Promise<void>
          ControlMemorySource(id: string): Promise<string>
          ControlHistory(before: number): Promise<ControlRecord[]>
          NewControlThread(): Promise<void>
          ControlMemories(): Promise<ControlMemory[]>
          ChangeControlMemory(item: ControlMemory, forget: boolean): Promise<ControlMemory>
          ControlChat(request: ControlRequest): Promise<ControlReply>
          AppendControl(id: string, text: string): Promise<void>
          ListSchedules(keyword: string, kind: string, page: number, size: number): Promise<SchedulePageData<ScheduleSummary>>
          GetSchedule(id: string): Promise<ScheduledTask>
          SaveSchedule(task: ScheduledTask): Promise<ScheduledTask>
          EnableSchedule(id: string, revision: number, enabled: boolean): Promise<ScheduledTask>
          DeleteSchedule(id: string, revision: number): Promise<void>
          SchedulePreview(rule: ScheduleTrigger): Promise<number[]>
          ScheduleInterpreters(): Promise<(ScheduleOption & { path: string })[]>
          ScheduleToolOptions(dir: string, providerId: string, modelId: string, kind: 'mcp' | 'skill'): Promise<ScheduleOption[]>
          RunSchedule(id: string): Promise<string>
          TestSchedule(task: ScheduledTask): Promise<string>
          StopSchedule(id: string): Promise<void>
          ListScheduleRuns(taskId: string, page: number, size: number): Promise<SchedulePageData<ScheduleRunSummary>>
          GetScheduleRun(id: string): Promise<ScheduleRun>
          RedeliverSchedule(runId: string, id: string): Promise<void>
          StopControlReasoning(runId: string): Promise<void>
          EnableControlBash(modelId: string): Promise<ControlBashGrant>
          DisableControlBash(grant: string): Promise<void>
          ControlChatWithBash(grant: string, request: ControlRequest): Promise<ControlReply>
          ControlStatus(): Promise<ControlSnapshot>
          RequestControlCommand(sessionId: string, command: string): Promise<boolean>

          // 重新生成与内容检索
          RegenerateMessage(sessionId: string): Promise<void>
          RegenerateMessageWithOptions(sessionId: string, options: TurnToolSelection & { expectedUserId: string }): Promise<void>
          SearchMessages(keyword: string, limit: number): Promise<MessageHit[] | null>
          DownloadSessionMarkdown(sessionId: string): Promise<WorkspaceDownload>
          SaveSessionMarkdownDownload(sessionId: string, directory: string): Promise<SaveResult>

          // 消息评价与分支会话
          SetMessageFeedback(messageId: string, feedback: string): Promise<void>
          DeleteMessage(sessionId: string, messageId: string): Promise<void>
          BranchSession(sessionId: string, untilSeq: number): Promise<Session>

          // 手动压缩历史
          CompactSession(sessionId: string): Promise<CompactResult>
          ClearSessionMessages(sessionId: string): Promise<void>
          SetSessionCompactionSync(sessionId: string, synchronous: boolean): Promise<void>
          SetSessionCompactionModel(
            sessionId: string,
            providerId: string,
            modelId: string,
          ): Promise<void>

          // 带选项的提问
          ResolveAsk(requestId: string, answer: string): Promise<void>

          // 会话提示词
          ListPrompts(keyword: string, page: number, size: number): Promise<PromptPage>
          ListPromptPreviews(keyword: string, page: number, size: number): Promise<PromptPreviewPage>
          GetPrompt(id: string): Promise<Prompt>
          PromptOptions(): Promise<PromptOption[] | null>
          SavePrompt(item: Prompt): Promise<Prompt>
          DeletePrompts(ids: string[]): Promise<void>
          ImportPrompts(json: string): Promise<number>
          BrowsePromptJSON(path: string): Promise<DirectoryFiles>
          ImportPromptFile(path: string): Promise<number>
          ExportPrompts(ids: string[]): Promise<WorkspaceDownload>
          SavePromptDownload(ids: string[], directory: string): Promise<SaveResult>
          SetSessionPrompt(sessionId: string, promptId: string): Promise<void>

          // 子代理
          ListSubAgents(): Promise<SubAgentView[] | null>
          SaveSubAgent(item: SubAgentView): Promise<SubAgentView>
          DeleteSubAgent(id: string): Promise<void>
          SessionSubAgents(
            sessionId: string,
          ): Promise<{ agents: SubAgentView[] | null; enabled: string[] | null }>
          SetSessionSubAgents(sessionId: string, ids: string[]): Promise<void>
          StartSubagentDebug(sessionId: string, req: SubagentDebugRequest): Promise<SubagentRun>
          SubagentDebugRuns(sessionId: string): Promise<SubagentRun[] | null>
          StopSubagentDebug(sessionId: string, id: string): Promise<void>
          DeleteSubagentDebugRuns(sessionId: string, agentId: string, ids: string[]): Promise<SubagentPayload[]>

          // 后台命令
          BackgroundTasks(sessionId: string): Promise<BackgroundTaskView[] | null>
          StopSubagentTask(sessionId: string, taskId: string): Promise<void>
          StopBackgroundTask(sessionId: string, taskId: string): Promise<void>

          // interactive terminal
          StartTerminal(): Promise<TerminalSnapshot>
          WriteTerminal(id: string, input: string): Promise<void>
          ResizeTerminal(id: string, cols: number, rows: number): Promise<void>
          PollTerminal(id: string, offset: number): Promise<TerminalSnapshot>
          StopTerminal(id: string): Promise<void>
          FileSystemList(path: string): Promise<FileSystemListing>
          FileSystemPreview(path: string): Promise<FileSystemPreview>
          FileSystemSaveText(path: string, content: string, expectedRevision: string): Promise<string>
          FileSystemDelete(paths: string[]): Promise<void>
          FileSystemMove(paths: string[], destination: string): Promise<void>
          FileSystemRename(path: string, newName: string): Promise<string>
          FileSystemDownload(paths: string[]): Promise<FileSystemDownload>
          FileSystemCreateFile(parentPath: string, name: string): Promise<string>
          CreateWorkspaceFile(sessionId: string, parentPath: string, name: string): Promise<string>
          CreateWorkspaceDirectory(sessionId: string, parentPath: string, name: string): Promise<string>

          // MCP 与 Skills
          MCPStatus(workDir: string, retry: boolean): Promise<MCPStatus>
          DebugMCPTool(workDir: string, request: MCPDebugRequest): Promise<MCPDebugResult>
          SaveMCPServer(
            workDir: string,
            scope: string,
            name: string,
            transport: string,
            command: string,
            args: string[] | null,
            url: string,
            env: Record<string, string> | null,
            headers: Record<string, string> | null,
          ): Promise<void>
          DeleteMCPServer(workDir: string, scope: string, name: string): Promise<void>
          SetMCPServerEnabled(workDir: string, scope: string, name: string, enabled: boolean): Promise<void>
          SetExtensionPreference(workDir: string, change: ExtensionChange): Promise<void>
          ResetProjectOverrides(workDir: string, section: 'mcp' | 'skills'): Promise<void>
          SkillStatus(workDir: string): Promise<SkillStatus>
          SaveSkill(
            workDir: string,
            scope: string,
            name: string,
            description: string,
            body: string,
          ): Promise<void>
          CreateSkillPackage(workDir: string, scope: string, directory: string, content: string): Promise<void>
          ListSkillFiles(workDir: string, scope: string, directory: string): Promise<SkillPackageEntry[]>
          ReadSkillFile(workDir: string, scope: string, directory: string, path: string): Promise<SkillPackageText>
          SaveSkillFile(workDir: string, scope: string, directory: string, path: string, content: string, revision: string): Promise<string>
          CreateSkillEntry(workDir: string, scope: string, directory: string, path: string, folder: boolean): Promise<void>
          DeleteSkillEntry(workDir: string, scope: string, directory: string, path: string): Promise<void>
          DeleteSkill(workDir: string, scope: string, name: string): Promise<void>
          SetSkillEnabled(workDir: string, scope: string, name: string, enabled: boolean): Promise<void>
          ImportSkills(
            workDir: string,
            scope: string,
            sourceDir: string,
          ): Promise<SkillImportResult[] | null>
        }
      }
    }
  }
}

/** 一次手动压缩的结果，与 internal/chat.CompactResult 一一对应。 */
export interface CompactResult {
  native?: boolean
  /** 压缩后的摘要边界，此前的消息不再回放原文。 */
  summarizedUntil: number
  /** 摘要字符数，供界面提示工作量。 */
  summaryRunes: number
}

/** 返回已注入的 Wails 绑定，未注入时抛出明确错误。 */
function app() {
  if (isWeb) return webApp
  const bound = window.go?.main?.App
  if (!bound) {
    throw new Error('后端绑定不可用：请在应用窗口内运行')
  }
  return bound
}

function hasNativeTools(selection: TurnToolSelection) {
  return 'nativeTools' in selection ? selection.nativeTools.length > 0 : selection.webSearch
}

export const backend = {
  generationSettings: (sessionId: string) => app().GenerationSettings(sessionId),
  probeGenerationModels: (p: GenerationProvider, api: GenerationListAPI) => app().ProbeGenerationModels(p.id, p.baseURL, api),
  importGenerationModels: (p: GenerationProvider, api: GenerationListAPI, picks: GenerationPick[]) => app().ImportGenerationModels(p.id, p.baseURL, api, picks),
  deleteGenerationPresets: (ids: string[]) => app().DeleteGenerationPresets(ids),
  restoreGenerationPresets: () => app().RestoreGenerationPresets(),
  saveGenerationProvider: (id: string, name: string, baseURL: string, apiKey: string, clear: boolean) =>
    app().SaveGenerationProvider(id, name, baseURL, apiKey, clear),
  saveGenerationModel: (model: GenerationModel) => app().SaveGenerationModel(model),
  deleteGenerationEntry: (id: string, provider: boolean) => app().DeleteGenerationEntry(id, provider),
  saveGenerationSelection: (sessionId: string, selected: GenerationSelection) => app().SaveGenerationSelection(sessionId, selected),
  listProviders: async () => (await app().ListProviders()) ?? [],
  listCodexAccounts: () => app().ListCodexAccounts(),
  checkCodexAccount: (id: string) => app().CheckCodexAccount(id),
  startCodexLogin: (id: string, renew: boolean) => app().StartCodexLogin(id, renew),
  codexLoginStatus: (id: string) => app().CodexLoginStatus(id),
  cancelCodexLogin: (id: string) => app().CancelCodexLogin(id),
  cliStatus: (refresh = false) => app().CLIStatus(refresh),
  installCLI: (protocol: CLIProtocol, manager: CLIManager, action: CLIAction) => app().InstallCLI(protocol, manager, action),
  installCLIManager: (name: CLIManager, installer: string, action: CLIAction) => app().InstallCLIManager(name, installer, action),
  startCLIInstall: (target: CLIProtocol | CLIManager, installer: string, action: CLIAction, privateDir: boolean) => app().StartCLIInstall(target, installer, action, privateDir),
  cliInstallStatus: () => app().CLIInstallStatus(),
  cancelCLIInstall: (id: string) => app().CancelCLIInstall(id),
  // 系统指令适用于所有协议。仅未提交选项的操作（如单独换密钥）使用旧接口。
  createProvider: (name: string, baseURL: string, apiKey: string, modelName: string, protocol: string, options?: ResponsesOptions) =>
    options
      ? app().CreateProviderWithOptions(name, baseURL, apiKey, modelName, protocol, options)
      : app().CreateProvider(name, baseURL, apiKey, modelName, protocol),
  updateProvider: (providerId: string, name: string, baseURL: string, apiKey: string, protocol: string, options?: ResponsesOptions) =>
    options
      ? app().UpdateProviderWithOptions(providerId, name, baseURL, apiKey, protocol, options)
      : app().UpdateProvider(providerId, name, baseURL, apiKey, protocol),
  deleteProvider: (providerId: string) => app().DeleteProvider(providerId),
  clearProviderKey: (providerId: string) => app().ClearProviderKey(providerId),
  testProvider: async (providerId: string) => (await app().TestProvider(providerId)) ?? [],
  listCodexModels: async (providerId: string) => (await app().ListCodexModels(providerId)) ?? [],
  syncModels: async (providerId: string, modelNames: string[]) =>
    (await app().SyncModels(providerId, modelNames)) ?? [],
  nativeToolRules: async () => (await app().NativeToolRules()) ?? [],
  listModelCapabilityPresets: async () => (await app().ListModelCapabilityPresets()) ?? [],
  syncModelCapabilityPresets: () => app().SyncModelCapabilityPresets(),
  createModelCapabilityPreset: (preset: ModelCapabilityPreset) => app().CreateModelCapabilityPreset(preset),
  importModelCapabilityPresets: (csvText: string) => app().ImportModelCapabilityPresets(csvText),
  importModelCapabilityPresetFile: (path: string) => app().ImportModelCapabilityPresetFile(path),
  downloadModelCapabilityTemplate: () => app().DownloadModelCapabilityTemplate(),
  saveModelCapabilityTemplateDownload: (directory: string) => app().SaveModelCapabilityTemplateDownload(directory),
  updateModelCapabilityPreset: (preset: ModelCapabilityPreset) => app().UpdateModelCapabilityPreset(preset),
  deleteModelCapabilityPresets: (modelIds: string[]) => app().DeleteModelCapabilityPresets(modelIds),
  createModel: (
    providerId: string,
    modelName: string,
    label: string,
    contextWindow: number,
    maxOutputTokens: number,
    capabilities: string[],
  ) => app().CreateModel(providerId, modelName, label, contextWindow, maxOutputTokens, capabilities),
  updateModel: (
    modelId: string,
    label: string,
    contextWindow: number,
    maxOutputTokens: number,
    reasoning: string,
    capabilities: string[],
  ) => app().UpdateModel(modelId, label, contextWindow, maxOutputTokens, reasoning, capabilities),
  deleteModel: (modelId: string) => app().DeleteModel(modelId),
  deleteModels: (providerId: string, modelIds: string[]) => app().DeleteModels(providerId, modelIds),

  createSession: (title: string, workDir: string) => app().CreateSession(title, workDir),
  listSessions: async () => (await app().ListSessions()) ?? [],
  getSession: (sessionId: string) => app().GetSession(sessionId),
  listMessages: async (sessionId: string) => (await app().ListMessages(sessionId)) ?? [],
  renameSession: (sessionId: string, title: string) => app().RenameSession(sessionId, title),
  deleteSession: (sessionId: string) => app().DeleteSession(sessionId),
  setSessionModel: (sessionId: string, providerId: string, modelId: string, reasoning: string) =>
    app().SetSessionModel(sessionId, providerId, modelId, reasoning),

  sendMessage: (
    sessionId: string,
    content: string,
    reasoning: string,
    files: AttachmentInput[] | null,
  ) => app().SendMessage(sessionId, content, reasoning, files),
  sendTrackedMessage: (
    sessionId: string,
    content: string,
    reasoning: string,
    localId: string,
    files: AttachmentInput[] | null,
    selection: TurnToolSelection,
  ) => hasNativeTools(selection)
    ? app().SendTrackedMessageWithOptions(sessionId, content, reasoning, localId, files, selection)
    : app().SendTrackedMessage(sessionId, content, reasoning, localId, files),
  sendTrackedQueuedMessage: (
    sessionId: string,
    content: string,
    reasoning: string,
    localId: string,
    files: AttachmentInput[] | null,
    steer: boolean,
    selection: TurnToolSelection,
    steerRunId?: number,
  ) => hasNativeTools(selection) || steerRunId
    ? app().SendTrackedMessageWithOptions(sessionId, content, reasoning, localId, files, { ...selection, steer, steerRunId })
    : app().SendTrackedQueuedMessage(sessionId, content, reasoning, localId, files, steer),
  sendQueuedMessage: (
    sessionId: string,
    content: string,
    reasoning: string,
    files: AttachmentInput[] | null,
    steer: boolean,
  ) => app().SendQueuedMessage(sessionId, content, reasoning, files, steer),
  sessionRunState: (sessionId: string) => app().SessionRunState(sessionId),
  renewPersistentReasoning: (sessionId: string, runId: number, deadline: string) =>
    app().RenewPersistentReasoning(sessionId, runId, deadline),
  stopPersistentReasoning: (sessionId: string, runId: number) => app().StopPersistentReasoning(sessionId, runId),
  pendingInteractions: async (sessionId: string) => {
    const value = await app().PendingInteractions(sessionId)
    return {
      sessionId: value?.sessionId ?? sessionId,
      approvals: value?.approvals ?? [],
      asks: value?.asks ?? [],
    }
  },
  moveQueuedMessage: (sessionId: string, localId: string, direction: -1 | 1) =>
    app().MoveQueuedMessage(sessionId, localId, direction),
  steerQueuedMessage: (sessionId: string, localId: string, target?: SteeringTarget) => target
    ? app().SteerQueuedMessageWithOptions(sessionId, localId, target)
    : app().SteerQueuedMessage(sessionId, localId),
  cancelQueuedMessage: (sessionId: string, localId: string) =>
    app().CancelQueuedMessage(sessionId, localId),
  editQueuedMessage: (
    sessionId: string,
    localId: string,
    content: string,
    files: AttachmentInput[] | null,
  ) => app().EditQueuedMessage(sessionId, localId, content, files),
  queuedMessageDetail: (sessionId: string, localId: string) =>
    app().QueuedMessageDetail(sessionId, localId),
  stopMessage: (sessionId: string) => app().StopMessage(sessionId),
  stopCodexTurn: (sessionId: string, turnId: string, callId: string) =>
    app().StopCodexTurn(sessionId, turnId, callId),
  cancelToolCall: (sessionId: string, callId: string) =>
    app().CancelToolCall(sessionId, callId),
  quit: () => app().Quit(),
  setNativeAppearance: (mode: 'light' | 'dark') => app().SetNativeAppearance(mode),
  regenerateMessage: (sessionId: string, selection: TurnToolSelection, expectedUserId: string) =>
    app().RegenerateMessageWithOptions(sessionId, { ...selection, expectedUserId }),
  searchMessages: async (keyword: string, limit: number) =>
    (await app().SearchMessages(keyword, limit)) ?? [],
  downloadSessionMarkdown: (sessionId: string) => app().DownloadSessionMarkdown(sessionId),
  saveSessionMarkdownDownload: (sessionId: string, directory: string) => app().SaveSessionMarkdownDownload(sessionId, directory),
  reasoningLevels: async () => (await app().ReasoningLevels()) ?? [],
  protocols: async () => (await app().Protocols()) ?? [],
  /** 协议 → 可选推理级别。一次拿全，避免按供应商逐个请求。 */
  protocolReasoningLevels: async () => (await app().ProtocolReasoningLevels()) ?? {},
  reasoningLevelsForProtocol: async (protocol: string) =>
    (await app().ReasoningLevelsForProtocol(protocol)) ?? [],
  approvalModes: async () => (await app().ApprovalModes()) ?? [],
  setSessionWebSearch: (sessionId: string, enabled: boolean) =>
    app().SetSessionWebSearch(sessionId, enabled),
  setSessionNativeTools: (sessionId: string, tools: NativeTool[]) =>
    app().SetSessionNativeTools(sessionId, tools),
  setCodexSandbox: (sessionId: string, providerId: string, enabled: boolean) =>
    app().SetCodexSandbox(sessionId, providerId, enabled),
  setSessionApproval: (sessionId: string, approval: string) =>
    app().SetSessionApproval(sessionId, approval),
  resolveApproval: (
    requestId: string,
    approved: boolean,
    alwaysAllow: boolean,
    reason: string,
  ) => app().ResolveApproval(requestId, approved, alwaysAllow, reason),
  sessionUsage: (sessionId: string) => app().SessionUsage(sessionId),
  usageTotals: () => app().UsageTotals(),
  usageBySession: async (limit: number) => (await app().UsageBySession(limit)) ?? [],
  sessionTodos: async (sessionId: string) => (await app().SessionTodos(sessionId)) ?? [],
  workDir: () => app().WorkDir(),

  setSessionPinned: (sessionId: string, pinned: boolean) =>
    app().SetSessionPinned(sessionId, pinned),
  setSessionArchived: (sessionId: string, archived: boolean) =>
    app().SetSessionArchived(sessionId, archived),
  listApprovals: async (sessionId: string, limit: number) =>
    (await app().ListApprovals(sessionId, limit)) ?? [],

  browseDir: (sessionId: string, path: string) => app().BrowseDir(sessionId, path),
  listMessagePage: (sessionId: string, beforeSeq: number, turnLimit: number) => app().ListMessagePage(sessionId, beforeSeq, turnLimit),
  workspaceFilePaths: (sessionId: string) => app().WorkspaceFilePaths(sessionId),
  readWorkspaceFile: (sessionId: string, path: string) =>
    app().ReadWorkspaceFile(sessionId, path),
  saveWorkspaceText: (sessionId: string, path: string, content: string, expectedRevision: string) =>
    app().SaveWorkspaceText(sessionId, path, content, expectedRevision),
  openMediaPreview: (request: MediaPreviewRequest) => app().OpenMediaPreview(request),
  readWorkspaceBinary: (sessionId: string, path: string) =>
    app().ReadWorkspaceBinary(sessionId, path),
  desktopDirectory: () => app().DesktopDirectory(),
  browseDirectories: (path: string) => app().BrowseDirectories(path),
  browseModelCapabilityCSV: (path: string) => app().BrowseModelCapabilityCSV(path),
  deleteWorkspace: (sessionId: string, paths: string[]) => app().DeleteWorkspace(sessionId, paths),
  renameWorkspace: (sessionId: string, path: string, name: string) => app().RenameWorkspace(sessionId, path, name),
  moveWorkspace: (sessionId: string, paths: string[], destination: string) => app().MoveWorkspace(sessionId, paths, destination),
  downloadPreviewWorkspace: (sessionId: string, path: string) => app().DownloadPreviewWorkspace(sessionId, path),
  downloadWorkspace: (sessionId: string, path: string) => app().DownloadWorkspace(sessionId, path) as Promise<WorkspaceDownload>,
  saveFileSystemDownload: (paths: string[], directory: string) => app().SaveFileSystemDownload(paths, directory),
  saveWorkspaceDownload: (sessionId: string, paths: string[], directory: string) => app().SaveWorkspaceDownload(sessionId, paths, directory),
  savePreviewDownload: (sessionId: string, path: string, directory: string) => app().SavePreviewDownload(sessionId, path, directory),
  saveAttachmentDownload: (name: string, path: string, dataURL: string, directory: string) => app().SaveAttachmentDownload(name, path, dataURL, directory),
  resolveDownloadConflict: (token: string, overwrite: boolean) => app().ResolveDownloadConflict(token, overwrite),
  workspacePathInfo: (sessionId: string, path: string) => app().WorkspacePathInfo(sessionId, path),
  revealWorkspace: (sessionId: string, path: string) => app().RevealWorkspace(sessionId, path),
  revealWorkspaceEntry: (sessionId: string, path: string) => app().RevealWorkspaceEntry(sessionId, path),
  openExternalURL: async (url: string) => app().OpenExternalURL(url),
  createDirectory: (parentPath: string, name: string) =>
    app().CreateDirectory(parentPath, name),
  pickDirectory: () => app().PickDirectory(),
  readClipboardImage: () => app().ReadClipboardImage(),
  readAttachment: (path: string, mimeType: string) => app().ReadAttachment(path, mimeType),
  attachmentPath: (path: string) => app().AttachmentPath(path),
  revealAttachment: (path: string) => app().RevealAttachment(path),
  copyAttachmentFile: (path: string) => app().CopyAttachmentFile(path),

  getSettings: () => app().GetSettings(),
  saveSettings: (settings: Settings) => app().SaveSettings(settings),
  getDefaultSessionModel: () => app().GetDefaultSessionModel(),
  saveDefaultSessionModel: (selection: DefaultSessionModel) => app().SaveDefaultSessionModel(selection),
  shellCatalog: () => app().ShellCatalog(),
  startTerminal: () => app().StartTerminal(),
  writeTerminal: (id: string, input: string) => app().WriteTerminal(id, input),
  resizeTerminal: (id: string, cols: number, rows: number) => app().ResizeTerminal(id, cols, rows),
  pollTerminal: (id: string, offset: number) => app().PollTerminal(id, offset),
  stopTerminal: (id: string) => app().StopTerminal(id),
  fileSystemList: (path: string) => app().FileSystemList(path),
  fileSystemPreview: (path: string) => app().FileSystemPreview(path),
  fileSystemSaveText: (path: string, content: string, expectedRevision: string) =>
    app().FileSystemSaveText(path, content, expectedRevision),
  fileSystemDelete: (paths: string[]) => app().FileSystemDelete(paths),
  fileSystemMove: (paths: string[], destination: string) => app().FileSystemMove(paths, destination),
  fileSystemRename: (path: string, newName: string) => app().FileSystemRename(path, newName),
  fileSystemDownload: (paths: string[]) => app().FileSystemDownload(paths),
  fileSystemCreateFile: (parentPath: string, name: string) => app().FileSystemCreateFile(parentPath, name),
  createWorkspaceFile: (sessionId: string, parentPath: string, name: string) => app().CreateWorkspaceFile(sessionId, parentPath, name),
  createWorkspaceDirectory: (sessionId: string, parentPath: string, name: string) => app().CreateWorkspaceDirectory(sessionId, parentPath, name),
  runtimeInfo: (sessionId: string) => app().RuntimeInfo(sessionId),
  saveDefaultPolishModel: (id: string) => app().SaveDefaultPolishModel(id),
  saveSessionPreferences: (id: string, prefs: SessionPreferences) => app().SaveSessionPreferences(id, prefs),
  browseRuleFiles: (path: string) => app().BrowseRuleFiles(path),
  contextBreakdown: (id: string) => app().ContextBreakdown(id),
  systemPromptPreview: (id: string) => app().SystemPromptPreview(id),
  composerDraft: (id: string) => app().ComposerDraft(id),
  saveComposerDraft: (id: string, draft: DraftChange) => app().SaveComposerDraft(id, draft),
  polishDraft: (id: string, request: PolishRequest) => app().PolishDraft(id, request),
  controlMicrophoneInfo: () => app().ControlMicrophoneInfo(),
  confirmMicrophoneAccess: () => app().ConfirmMicrophoneAccess(),
  openMicrophoneSettings: () => app().OpenMicrophoneSettings(),
  startControlRecording: () => app().StartControlRecording(),
  startControlListening: (source: ListeningSource, lang: string) => app().StartControlListening(source, lang),
  readControlListening: (id: number, action: ListeningAction) => app().ReadControlListening(id, action),
  controlVoiceInfo: (lang: string) => app().ControlVoiceInfo(lang),
  startControlVoice: (lang: string) => app().StartControlVoice(lang),
  startControlWAVDictation: (lang: string, data: string) => app().StartControlWAVDictation(lang, data),
  pollControlVoice: (id: number) => app().PollControlVoice(id),
  finishControlVoice: (id: number) => app().FinishControlVoice(id),
  cancelControlVoice: (id: number) => app().CancelControlVoice(id),
  controlPolishModel: () => app().ControlPolishModel(),
  polishControlDraft: (request: PolishRequest) => app().PolishControlDraft(request),
  controlProgress: (id: string, after: number) => app().ControlProgress(id, after),
  resolveControlAsk: (progressId: string, requestId: string, answer: string) => app().ResolveControlAsk(progressId, requestId, answer),
  submitControlProviderKey: (progressId: string, requestId: string, key: string) => app().SubmitControlProviderKey(progressId, requestId, key),
  controlMemorySource: (id: string) => app().ControlMemorySource(id),
  controlHistory: (before = 0) => app().ControlHistory(before),
  newControlThread: () => app().NewControlThread(),
  controlMemories: () => app().ControlMemories(),
  changeControlMemory: (item: ControlMemory, forget: boolean) => app().ChangeControlMemory(item, forget),
  controlChat: (request: ControlRequest) => app().ControlChat(request),
  appendControl: (id: string, text: string) => app().AppendControl(id, text),
  listSchedules: (keyword: string, kind: string, page: number, size: number) => app().ListSchedules(keyword, kind, page, size),
  getSchedule: (id: string) => app().GetSchedule(id),
  saveSchedule: (task: ScheduledTask) => app().SaveSchedule(task),
  enableSchedule: (id: string, revision: number, enabled: boolean) => app().EnableSchedule(id, revision, enabled),
  deleteSchedule: (id: string, revision: number) => app().DeleteSchedule(id, revision),
  schedulePreview: (rule: ScheduleTrigger) => app().SchedulePreview(rule),
  scheduleInterpreters: async () => (await app().ScheduleInterpreters()) ?? [],
  scheduleToolOptions: async (dir: string, providerId: string, modelId: string, kind: 'mcp' | 'skill') => (await app().ScheduleToolOptions(dir, providerId, modelId, kind)) ?? [],
  runSchedule: (id: string) => app().RunSchedule(id),
  testSchedule: (task: ScheduledTask) => app().TestSchedule(task),
  stopSchedule: (id: string) => app().StopSchedule(id),
  listScheduleRuns: (taskId: string, page: number, size: number) => app().ListScheduleRuns(taskId, page, size),
  getScheduleRun: (id: string) => app().GetScheduleRun(id),
  redeliverSchedule: (runId: string, id: string) => app().RedeliverSchedule(runId, id),
  stopControlReasoning: (runId: string) => app().StopControlReasoning(runId),
  enableControlBash: (modelId: string) => app().EnableControlBash(modelId),
  disableControlBash: (grant: string) => app().DisableControlBash(grant),
  controlChatWithBash: (grant: string, request: ControlRequest) => app().ControlChatWithBash(grant, request),
  controlStatus: () => app().ControlStatus(),
  requestControlCommand: (sessionId: string, command: string) => app().RequestControlCommand(sessionId, command),

  setMessageFeedback: (messageId: string, feedback: string) =>
    app().SetMessageFeedback(messageId, feedback),
  deleteMessage: (sessionId: string, messageId: string) =>
    app().DeleteMessage(sessionId, messageId),
  branchSession: (sessionId: string, untilSeq: number) =>
    app().BranchSession(sessionId, untilSeq),
  compactSession: (sessionId: string) => app().CompactSession(sessionId),
  clearSessionMessages: (sessionId: string) => app().ClearSessionMessages(sessionId),
  setSessionCompactionModel: (sessionId: string, providerId: string, modelId: string) =>
    app().SetSessionCompactionModel(sessionId, providerId, modelId),
  setSessionCompactionSync: (sessionId: string, synchronous: boolean) =>
    app().SetSessionCompactionSync(sessionId, synchronous),
  resolveAsk: (requestId: string, answer: string) => app().ResolveAsk(requestId, answer),

  listPrompts: (keyword: string, page: number, size: number) => app().ListPrompts(keyword, page, size),
  listPromptPreviews: (keyword: string, page: number, size: number) => app().ListPromptPreviews(keyword, page, size),
  getPrompt: (id: string) => app().GetPrompt(id),
  promptOptions: async () => (await app().PromptOptions()) ?? [],
  savePrompt: (item: Prompt) => app().SavePrompt(item),
  deletePrompts: (ids: string[]) => app().DeletePrompts(ids),
  importPrompts: (json: string) => app().ImportPrompts(json),
  browsePromptJSON: (path: string) => app().BrowsePromptJSON(path),
  importPromptFile: (path: string) => app().ImportPromptFile(path),
  exportPrompts: (ids: string[]) => app().ExportPrompts(ids),
  savePromptDownload: (ids: string[], directory: string) => app().SavePromptDownload(ids, directory),
  setSessionPrompt: (sessionId: string, promptId: string) => app().SetSessionPrompt(sessionId, promptId),
  listSubAgents: async () => (await app().ListSubAgents()) ?? [],
  saveSubAgent: (item: SubAgentView) => app().SaveSubAgent(item),
  deleteSubAgent: (id: string) => app().DeleteSubAgent(id),
  sessionSubAgents: async (sessionId: string) => {
    const result = await app().SessionSubAgents(sessionId)
    return { agents: result.agents ?? [], enabled: result.enabled ?? [] }
  },
  setSessionSubAgents: (sessionId: string, ids: string[]) =>
    app().SetSessionSubAgents(sessionId, ids),
  startSubagentDebug: (sessionId: string, req: SubagentDebugRequest) => app().StartSubagentDebug(sessionId, req),
  subagentDebugRuns: async (sessionId: string) => (await app().SubagentDebugRuns(sessionId)) ?? [],
  stopSubagentDebug: (sessionId: string, id: string) => app().StopSubagentDebug(sessionId, id),
  deleteSubagentDebugRuns: (sessionId: string, agentId: string, ids: string[]) => app().DeleteSubagentDebugRuns(sessionId, agentId, ids),

  backgroundTasks: async (sessionId: string) =>
    (await app().BackgroundTasks(sessionId)) ?? [],
  stopSubagentTask: (sessionId: string, taskId: string) =>
    app().StopSubagentTask(sessionId, taskId),
  stopBackgroundTask: (sessionId: string, taskId: string) =>
    app().StopBackgroundTask(sessionId, taskId),

  mcpStatus: (workDir: string, retry = false) => app().MCPStatus(workDir, retry),
  debugMCPTool: (workDir: string, request: MCPDebugRequest) => app().DebugMCPTool(workDir, request),
  saveMCPServer: (
    workDir: string,
    scope: string,
    name: string,
    transport: string,
    command: string,
    args: string[] | null,
    url: string,
    // null 表示保持原值：界面不回传凭据，后端据此保留已存的值。
    env: Record<string, string> | null,
    headers: Record<string, string> | null,
  ) => app().SaveMCPServer(workDir, scope, name, transport, command, args, url, env, headers),
  deleteMCPServer: (workDir: string, scope: string, name: string) =>
    app().DeleteMCPServer(workDir, scope, name),
  setMCPServerEnabled: (workDir: string, scope: string, name: string, enabled: boolean) =>
    app().SetMCPServerEnabled(workDir, scope, name, enabled),
  setExtensionPreference: (workDir: string, change: ExtensionChange) => app().SetExtensionPreference(workDir, change),
  resetProjectOverrides: (workDir: string, section: 'mcp' | 'skills') => app().ResetProjectOverrides(workDir, section),

  skillStatus: (workDir: string) => app().SkillStatus(workDir),
  saveSkill: (workDir: string, scope: string, name: string, description: string, body: string) =>
    app().SaveSkill(workDir, scope, name, description, body),
  createSkillPackage: (workDir: string, scope: string, directory: string, content: string) =>
    app().CreateSkillPackage(workDir, scope, directory, content),
  listSkillFiles: (workDir: string, scope: string, directory: string) => app().ListSkillFiles(workDir, scope, directory),
  readSkillFile: (workDir: string, scope: string, directory: string, path: string) => app().ReadSkillFile(workDir, scope, directory, path),
  saveSkillFile: (workDir: string, scope: string, directory: string, path: string, content: string, revision: string) =>
    app().SaveSkillFile(workDir, scope, directory, path, content, revision),
  createSkillEntry: (workDir: string, scope: string, directory: string, path: string, folder: boolean) =>
    app().CreateSkillEntry(workDir, scope, directory, path, folder),
  deleteSkillEntry: (workDir: string, scope: string, directory: string, path: string) => app().DeleteSkillEntry(workDir, scope, directory, path),
  deleteSkill: (workDir: string, scope: string, name: string) =>
    app().DeleteSkill(workDir, scope, name),
  setSkillEnabled: (workDir: string, scope: string, name: string, enabled: boolean) =>
    app().SetSkillEnabled(workDir, scope, name, enabled),
  importSkills: async (workDir: string, scope: string, sourceDir: string) =>
    (await app().ImportSkills(workDir, scope, sourceDir)) ?? [],
}

export interface CodexAccount {
  id: string
  email: string
  plan: string
  workspace: string
}
export interface CodexAccountStatus {
  loggedIn: boolean
  account: CodexAccount
}
export interface CodexLoginTicket {
  id: string
  url: string
  userCode?: string
}
export type CodexLoginResult =
  | { state: 'pending' | 'cancelled' }
  | { state: 'failed' | 'expired'; problem: string }
  | { state: 'succeeded'; account: CodexAccount }
