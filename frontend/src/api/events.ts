// 事件订阅：与 internal/events 的事件名和载荷保持一致。

import type { MessageAttachment, NativeTool } from './backend'

export const EVENT_CONTROL_BACKGROUND = 'control:background'
export const EVENT_CONTROL_WINDOW_HIDDEN = 'control:window-hidden'
export const EVENT_CONTROL_HISTORY_CHANGED = 'control:history-changed'
export const EVENT_CLI_CHECKED = 'cli:checked'
export const EVENT_DELTA = 'agent:delta'
export const EVENT_USER = 'agent:user'
export const EVENT_COMMAND = 'agent:command'
export const EVENT_TASK = 'agent:task'
export const EVENT_SUBAGENT = 'agent:subagent'
export const EVENT_SUBAGENT_DEBUG = 'subagent:debug'
export const EVENT_TOOL = 'agent:tool'
export const EVENT_SEARCH = 'agent:search'
export const EVENT_DONE = 'agent:done'
export const EVENT_ERROR = 'agent:error'
export const EVENT_GENERATION_WARNING = 'generation:warning'
export const EVENT_SUMMARIZE = 'agent:summarize'
export const EVENT_APPROVAL = 'agent:approval'
export const EVENT_APPROVAL_CLOSED = 'agent:approval-closed'
export const EVENT_USAGE = 'agent:usage'
export const EVENT_TODOS = 'agent:todos'
export const EVENT_ASK = 'agent:ask'
export const EVENT_COMPACTING = 'agent:compacting'
export const EVENT_QUEUED = 'agent:queued'
/** 一次模型请求失败、即将重试；界面据此展示重试抽屉。 */
export const EVENT_RETRY = 'agent:retry'
/** 重试后的请求已成功，界面据此销毁重试抽屉。 */
export const EVENT_RETRY_OK = 'agent:retry-ok'

export interface SearchLink {
  title: string
  url: string
  /** 供应商明确标注的引用标识；不能按来源数组的下标推断。 */
  refIds?: string[]
}

/** 原生操作能力由本轮 Codex 协议确认；不含终端进程标识。 */
export interface CodexControl {
  turnId: string
  action: 'cancel' | 'cancelling' | 'stopTurn'
}

export interface SearchRecord {
  id: string
  codex?: CodexControl
  /** 检索发起时本轮已有的引导数；更新与最终快照沿用。 */
  segment?: number
  revision: number
  status: 'running' | 'ok' | 'error' | 'interrupted' | 'retried'
  steps?: { kind: 'search' | 'open_page' | 'find_in_page' | 'read_link'; query?: string; url?: string }[]
  pages?: SearchLink[]
  citations?: SearchLink[]
  error?: string
}

export interface SearchPayload {
  sessionId: string
  userSeq: number
  search: SearchRecord
}

export interface DeltaPayload {
  revision?: number
  /** 断流重试时用已确认的正文和思考替换预览。 */
  replace?: boolean
  sessionId: string
  /** 持久化用户消息序号，用于将增量关联到所属回合。 */
  userSeq?: number
  content: string
  reasoning?: string
  /** 当前流式输出的临时估算，结束时由 usage 校准。 */
  contextUsed?: number
}

/** 轮内输入之前的累计位置，文字按 JS 字符串长度计数。 */
export interface SteeringBoundary {
  content: number
  reasoning: number
  tools: number
  searches: number
}

export interface ScheduleSource { taskId: string; name: string; runId: string; deliveryId: string }

export interface UserPayload {
  scheduleSources?: ScheduleSource[]
  steeringBefore?: SteeringBoundary
  /** 当前轮内的用户补充输入，不重置助手、审批或计时。 */
  inTurnSeq?: number
  /** 只在引导落库时附带前一片段的已确认文字和落库时间。 */
  preceding?: { content: string; reasoning: string }
  createdAt?: number
  continuedSeq?: number
  sessionId: string
  /** 新版回执携带落库正文（仅附件时为空串）与附件元数据。 */
  content?: string
  attachments?: MessageAttachment[]
  /** 用户消息落库后的真实 id；前端用它替换本地占位 id。 */
  messageId: string
  /** 该消息的持久序号，0 表示后端未给出（不应发生）。 */
  seq: number
  /**
   * 前端发送时生成的占位 id，后端原样回传。
   *
   * 引导插队会改变落库顺序，因此不能只按到达顺序认领回执；
   * 空值表示这条消息不是由前端输入框发出的（例如重新生成）。
   */
  localId?: string
}

export interface TaskNotice {
  id: string
  /** 发起任务的轮首消息 ID；旧通知不包含此字段。 */
  originId?: string
  kind: 'command' | 'subagent'
  name: string
  status: 'success' | 'failed' | 'stopped'
  exitCode?: number
  startedAt: number
  finishedAt: number
}

export type CommandCard = Omit<TaskNotice, 'kind' | 'status'> & {
  kind: 'command'
  status: 'running' | TaskNotice['status']
}

interface SubagentIdentity {
  sessionId: string
  originId: string
  id: string
  revision: number
}

/** 仅供观测的累计快照。重试撤回时用整份新内容替换，不能追加到主对话。 */
export interface SubagentRun extends SubagentIdentity {
  removed?: false
  /** 独立调试记录所属的子代理，不是本次运行 ID。 */
  agentId?: string
  name: string
  prompt?: string
  status: 'running' | TaskNotice['status']
  startedAt: number
  finishedAt?: number
  content?: string
  reasoning?: string
  tools?: ToolPayload[]
  omittedTools?: number
  retry?: number
  error?: string
  messageId?: string
}

export type SubagentPayload = SubagentRun | (SubagentIdentity & { removed: true })

/** 后台任务落库回执。只有独立续跑的首条通知启动一轮。 */
export interface TaskPayload {
  inTurnSeq?: number
  sessionId: string
  messageId: string
  seq: number
  continuedSeq?: number
  task: TaskNotice
  content: string
}

export interface ToolPayload {
  sessionId: string
  /** 持久化用户消息序号，用于把工具状态关联到所属回合。 */
  userSeq?: number
  /**
   * 模型给出的工具调用标识，与消息里 toolCalls[].id 同源。
   *
   * **配对一律按 callId**：index 只是后端分配顺序，
   * 面板重挂载后新事件从 0 重新分配，对不上历史里的某次调用。
   * 空串表示后端未提供（自建调用），只能按 index 兜底展示。
   */
  callId?: string
  codex?: CodexControl
  /** 本轮内的工具调用分配序号，仅用于排序与兜底。 */
  index: number
  toolName: string
  /** 模型给出的原始 JSON 参数。 */
  arguments?: string
  /** 回传给模型的文本结果；running 阶段缺省。 */
  content?: string
  /** running | ok | denied | error | interrupted | cancelled。 */
  status: string
  durationMs?: number
  error?: string
}

export interface DonePayload {
  /** 后台结果自动续跑，不重复播报为用户对话。 */
  taskTurn?: boolean
  persistent?: PersistentReasoning
  searches?: SearchRecord[]
  queueRevision: number
  reasoning?: string
  compactionError?: string
  sessionId: string
  /** 持久化用户消息序号，用于精确结算对应的助手气泡。 */
  userSeq?: number
  content: string
  /** 本轮更新后的会话标题；缺省表示标题未变。 */
  title?: string
  /** 最后一条助手消息落库后的真实 id；前端用它把流式占位项对齐。 */
  messageId?: string
  /** 同一条消息的持久序号，用于填充分支边界。 */
  seq?: number
  /** 本轮是否为用户主动停止：停止是后端事实，跨会话切换后仍然成立。 */
  stopped?: boolean
  /**
   * 本轮结束后队列里还有下一条要执行。
   *
   * 普通队列交接会先发当前回合的 done；引导只追加输入，不结束本轮。
   * 若不带这个标志，前端会把整段结算掉（标「完成」、停止按钮消失、
   * streamId 清空），紧接着的 delta 又新建一个气泡——
   * 看起来就是「先完成了，然后又冒出回复」。
   */
  more?: boolean
  /**
   * 本轮以报错结束时的错误文本，缺省表示正常完成。
   *
   * 与 content 同属一条事件：已生成的内容已先落库。
   * 不能当成独立的 agent:error 处理——那会再建一个气泡，
   * 同一轮就变成「一段正文 + 一个错误卡」两张。
   */
  error?: string
}

export interface ErrorPayload {
  localId?: string
  sessionId: string
  message: string
}

export interface SummarizePayload {
  sessionId: string
  summary: string
  summarizedUntil: number
}

export interface ApprovalClosedPayload {
  sessionId: string
  requestId: string
}

export interface ApprovalPayload {
  once?: boolean
  sessionId: string
  subagentName?: string
  callId?: string
  requestId: string
  toolName: string
  arguments: string
  policy: string
}

export interface UsagePayload {
  modelContextWindow?: number
  totalCachedTokens?: number
  reasoningTokens?: number
  totalCacheWriteTokens?: number
  totalWebSearchRequests?: number
  totalWebFetchRequests?: number
  totalImageSearchRequests?: number
  sessionId: string
  promptTokens: number
  completionTokens: number
  totalPromptTokens: number
  totalCompletionTokens: number
  /** 最近一次有效请求用量加新增内容的估算。 */
  contextUsed: number
}

/** 带选项的提问：用户回答后才继续本轮。 */
export interface AskPayload {
  restored?: boolean
  sessionId: string
  callId?: string
  requestId: string
  question: string
  /** 空数组表示自由输入。 */
  options?: string[]
  /** 为真时允许选择多个预设选项，提交内容为 JSON 数组文本。 */
  multiple?: boolean
}

/** 压缩进度快照，startedAt 为开始时的毫秒时间戳。 */
export interface CompactingPayload {
  native?: boolean
  attempt?: number
  attemptStartedAt?: number
  waitingRetry?: boolean
  reasoningRunes?: number
  sessionId: string
  manual: boolean
  sync: boolean
  model: string
  startedAt: number
  runes: number
  finished: boolean
}

/** 本轮客户端计算的 UTC 预算截止点，不代表上游服务保证的运行时长。 */
export interface PersistentReasoning {
  sessionId: string
  runId: number
  status: 'running' | 'tools' | 'finishing' | 'stopping' | 'completed' | 'stopped' | 'failed' | 'expired'
  deadline: string
  reason: 'turn_start' | 'automatic' | 'manual'
}

/** 同一轮首重做后 runId 不同。联网设置只代表此次执行，不能从会话开关推断。 */
export interface SteeringTarget {
  runId: number
  webSearch: boolean
  nativeTools?: NativeTool[]
}

/** 消息已进入排队、开始执行或队列变化，等当前回合结束后执行。 */
export interface QueuedPayload {
  /** 已落库的执行中轮首；仅占用执行槽或正在交接时为 0。 */
  activeUserSeq: number
  steeringTarget?: SteeringTarget
  persistent?: PersistentReasoning
  queueRevision: number
  running: boolean
  sessionId: string
  /** 当前会话排队中的消息总数。 */
  pending: number
  /** 为真表示本次变化来自「引导」入队。 */
  steer: boolean
  /** 队列快照（按排队顺序）；为空表示队列已清空。 */
  items?: QueuedItem[]
  tasks?: TaskNotice[]
}

/** 队列中的一条消息：尚未落库，只能用前端生成的占位 id 识别。 */
export interface QueuedItem {
  steering?: boolean
  webSearch?: boolean
  nativeTools?: NativeTool[]
  localId?: string
  content: string
  /** 附件元数据；列表快照不带 dataUrl，取详情时才有。 */
  attachments?: QueuedAttachment[]
}

/** 一次模型请求失败后的重试通知。
 *
 * 描述的是「当前这一轮」正在发生的重试，不是历史累积：
 * 成功后推 retry-ok，下一次失败属于新的一轮。
 */
export interface RetryPayload {
  sessionId: string
  /** 第几次重试（从 1 开始）。 */
  attempt: number
  /** 本轮允许的最大重试次数。 */
  maxAttempts: number
  /** 触发重试的错误原文。 */
  error: string
  /** 本次重试前的等待毫秒数。 */
  delayMs: number
  /** 事件产生时间（毫秒）。 */
  at: number
}

/** 队列消息的附件元数据。
 *
 * 列表快照里 DataURL 为空：一张 8MB 图 base64 后近 11MB，
 * 队列每次变化都推全量会把桥撑爆。编辑时才走 queuedMessageDetail 取完整内容。
 */
export interface QueuedAttachment {
  name?: string
  mimeType: string
  bytes?: number
  dataUrl?: string
}

/** 一个会话全部挂起中的审批与提问。 */
export interface InteractionPayload {
  sessionId: string
  approvals?: ApprovalPayload[]
  asks?: AskPayload[]
}

export interface TodoItem {
  id: string
  content: string
  activeForm: string
  status: 'pending' | 'in_progress' | 'completed'
}

export interface TodosPayload {
  sessionId: string
  items: TodoItem[]
}

declare global {
  interface Window {
    runtime?: {
      EventsOn(name: string, callback: (payload: unknown) => void): () => void
      EventsOff(name: string, ...additionalNames: string[]): void
      ClipboardSetText(text: string): Promise<boolean>
    }
  }
}

/**
 * 订阅一个后端事件，返回取消订阅函数。
 * 在 wails 之外（纯浏览器预览）运行时会退化为空订阅。
 */
import { isWeb, subscribe } from './web'

export function onEvent<T>(name: string, handler: (payload: T) => void): () => void {
  if (isWeb) return subscribe(name, (payload) => handler(payload as T))
  const runtime = window.runtime
  if (!runtime) {
    return () => {}
  }
  return runtime.EventsOn(name, (payload) => handler(payload as T))
}
