import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Drawer, Segmented, Tooltip } from 'antd'
import {
  ArrowDownOutlined,
  BulbOutlined,
  ClearOutlined,
  ExportOutlined,
  FolderOutlined,
  PlusOutlined,
  RedoOutlined,
  LoadingOutlined,
  StopOutlined,
} from '@ant-design/icons'
import { backend, type Message, type NativeTool, type ProviderView, type Session, type TurnToolSelection } from '../api/backend'
import { availableNativeTools } from '../lib/nativeTools'
import NativeToolsButton from '../components/NativeToolsButton'
import {
  EVENT_APPROVAL,
  EVENT_APPROVAL_CLOSED,
  EVENT_ASK,
  EVENT_COMPACTING,
  EVENT_DELTA,
  EVENT_DONE,
  EVENT_ERROR,
  EVENT_GENERATION_WARNING,
  EVENT_QUEUED,
  EVENT_RETRY,
  EVENT_RETRY_OK,
  EVENT_SEARCH,
  EVENT_SUMMARIZE,
  EVENT_TASK,
  EVENT_TODOS,
  EVENT_TOOL,
  EVENT_USAGE,
  EVENT_USER,
  onEvent,
  type ApprovalClosedPayload,
  type ApprovalPayload,
  type AskPayload,
  type CompactingPayload,
  type DeltaPayload,
  type DonePayload,
  type ErrorPayload,
  type PersistentReasoning,
  type QueuedPayload,
  type QueuedItem,
  type RetryPayload,
  type SearchPayload,
  type SteeringTarget,
  type SummarizePayload,
  type TaskNotice,
  type TaskPayload,
  type TodoItem as TodoPayloadItem,
  type TodosPayload,
  type ToolPayload,
  type UsagePayload,
  type UserPayload,
} from '../api/events'
import { isWeb } from '../api/web'
import MessageList from '../components/MessageList'
import type { Commands } from './useCommands'
import { useSubagentRuns } from './useSubagentRuns'
import { workspaceImage } from '../lib/chatImages'
import { previewKind } from '../lib/previewKind'
import WorkspaceImage from '../components/WorkspaceImage'
import FilePreview, { desktopLinkPreview, type WorkspacePreview } from '../components/FilePreview'
import ModelPicker, { type PickerSection } from '../components/ModelPicker'
import SessionFiles from '../components/SessionFiles'
import { sessionMarkdownDownload, useDownload } from '../components/DownloadProvider'
import ApprovalDrawer from '../components/ApprovalDrawer'
import { createRequestEpoch } from '../lib/requestEpoch.js'
import QueueDrawer from '../components/QueueDrawer'
import AskDrawer from '../components/AskDrawer'
import QueuedEditor from '../components/QueuedEditor'
import RetryDrawer from '../components/RetryDrawer'
import TracePanel from '../components/TracePanel'
import ComposerCompletion, {
  completionRange,
  detectCompletion,
  type CompletionHandle,
  type CompletionState,
  type SlashCommand,
} from '../components/ComposerCompletion'
import TodoPanel from '../components/TodoPanel'
import { actionError, humanizeError } from '../lib/errors'
import { draftToAttachment } from '../lib/images'
import MessageComposer, { ComposerSendButton } from '../components/MessageComposer'
import { useAttachmentInput } from '../components/useAttachmentInput'
import { useComposerDraft } from '../components/useComposerDraft'
import PolishButton from '../components/PolishButton'
import { CANCELLED_TOOL_RESULT, DENIED_TOOL_RESULT, INTERRUPTED_TOOL_RESULT, TOOL_FAILURE_RESULT, isTurnInput, toolCallView, turnStarts } from '../types/chat'
import type {
  AttachmentView,
  ChatContextState,
  ChatItem,
  MessageFeedback,
  SteeringInput,
  ToolCallView,
  ToolStatus,
} from '../types/chat'

interface Props {
  polishModelId?: string
  commands: Commands
  session: Session
  providers: ProviderView[]
  onFinished: (title?: string) => void
  pendingTools?: NativeTool[]
  onNativeToolsChange: (session: Session, tools: NativeTool[]) => void
  onSessionChanged: () => void
  /** 分支会话创建后切换到新会话。 */
  onSelectSession: (sessionId: string) => void
  /** 新建会话，供 `/new` 命令使用。 */
  onCreateSession: () => void
  /** 命令面板与设置页入口，供 `/search` `/settings` 使用。 */
  onOpenPalette: () => void
  onOpenSettings: () => void
  /** 空状态里选中一条建议时，把它填进输入框。 */
  onSuggest?: (text: string) => void
  /** 把待办、运行状态与会话用量回报给外层，供右侧面板与状态条使用。 */
  onContext?: (state: ChatContextState) => void
}

/** 会话主区的两个视图：对话与轨迹。 */
type ChatTab = 'chat' | 'trace'

const HISTORY_TURNS_PER_PAGE = 10
/** 空状态展示的起步建议，覆盖工具链的主要入口。 */
const SUGGESTIONS = [
  '帮我看看当前工作目录里有什么，并总结项目结构',
  '列出所有 Go 文件，找出入口函数的位置',
  '搜索代码里所有 TODO 注释，按文件归类',
  '读取 AGENTS.md，告诉我这个项目有哪些约定',
]

function CompactionStatus({ progress }: { progress: CompactingPayload }) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [])
  const seconds = Math.max(0, Math.floor((now - (progress.attemptStartedAt || progress.startedAt)) / 1000))
  const attempt = progress.attempt ?? 1
  let detail = progress.native ? 'Codex 正在整理上下文' : '等待模型返回'
  if (progress.waitingRetry) {
    detail = `等待第 ${attempt} 次重试`
    if (progress.runes > 0) detail += ` · 上次正文 ${progress.runes.toLocaleString()} 字`
    else if (progress.reasoningRunes) detail += ` · 上次推理 ${progress.reasoningRunes.toLocaleString()} 字`
  } else if (progress.sync) detail = '同步 · 等待模型返回'
  else if (progress.runes > 0) detail = `已生成 ${progress.runes.toLocaleString()} 字`
  else if (progress.reasoningRunes) detail = `推理中 · ${progress.reasoningRunes.toLocaleString()} 字`
  return (
    <div className="status-bar">
      <span className="status-chip working">
        <LoadingOutlined className="spin" />
        {progress.manual ? '正在手动压缩' : '正在自动压缩'}
        {progress.model && ` · ${progress.model}`}
        {!progress.waitingRetry && attempt > 1 && ` · 第 ${attempt - 1} 次重试`}
        {` · ${detail} · ${seconds}s`}
      </span>
    </div>
  )
}

/** 同轮的实时工具快照可能先于历史返回。按调用标识更新，保留历史中的参数和顺序。 */
function mergeToolSnapshots(stored: ToolCallView[], incoming: ToolCallView[], segmentStart = 0): ToolCallView[] {
  if (!incoming.length) return stored
  // 同一份快照内的调用已经按段配对，不能在 done 时再次按 ID 合并它们。
  if (!stored.length) return incoming
  const tools = [...stored]
  for (const next of incoming) {
    // 有的模型（含离线 Mock）在引导后复用调用 ID。从后往前配对；只有明确的新启动
    // 才能与前段已结束的同名调用分开，跨段仍在运行的调用继续原位更新。
    let index = stored.length - 1
    for (; index >= 0; index--) {
      const tool = tools[index]
      if (next.callId ? tool.callId === next.callId : tool.index === next.index && tool.name === next.name) break
    }
    if (index < 0 || (index < segmentStart && next.status === 'running' && tools[index].status !== 'running' && !next.callId.startsWith('codex:'))) {
      tools.push(next)
      continue
    }
    const old = tools[index]
    if (old.status !== 'running' && next.status === 'running') continue
    tools[index] = { ...next, callId: old.callId || next.callId, index: old.index, arguments: next.arguments || old.arguments }
  }
  return tools
}

// 已结束的轮次不再有可取消的调用。与历史中缺少配对结果的状态一致。
function settleTools(tools: ToolCallView[]): ToolCallView[] {
  return tools.map(tool => tool.status === 'running' ? { ...tool, codex: undefined, status: 'interrupted' } : tool)
}

// 轮首尚未确认时，未配对的历史调用暂按中断展示。真实终态不能被后到的 running 覆盖。
type HistoryTool = ToolCallView & { pendingAtRead?: boolean }

function historyTool(tool: ToolCallView, active: boolean): HistoryTool {
  if (active || tool.status !== 'running') return tool
  return { ...tool, status: 'interrupted', codex: undefined, pendingAtRead: true }
}

function resumeTool(tool: HistoryTool): ToolCallView {
  if (!tool.pendingAtRead) return tool
  // 只恢复展示状态，取消权限等下一条实时工具事件确认。
  const { pendingAtRead: _, ...call } = tool
  return { ...call, status: 'running' }
}

// 只接回历史末轮。普通工具跟随已落库的助手行；Codex 尚未落助手行时卡片在轮首。
function streamTarget(items: ChatItem[], userSeq: number) {
  const tail = items[items.length - 1]
  if (!tail || userSeq <= 0 || tail.continued || tail.stopped || tail.error) return
  if (tail.role === 'assistant' && tail.turnUserSeq === userSeq) return tail
  if (isTurnInput(tail.role) && tail.seq === userSeq && tail.tools.length) return tail
}

// 快照、历史及首个实时事件抵达的次序不固定。用最新的列表接回，不能另开空气泡。
function attachStream(items: ChatItem[], id: string, userSeq: number): ChatItem[] {
  const target = streamTarget(items, userSeq)
  const tools = target?.tools.map(resumeTool) ?? []
  if (target?.role === 'assistant') {
    return [...items.slice(0, -1), { ...target, id, tools, pending: true }]
  }
  const reply: ChatItem = {
    id, seq: 0, role: 'assistant', turnUserSeq: userSeq > 0 ? userSeq : undefined,
    content: '', reasoning: '', tools, attachments: [], pending: true, error: '', createdAt: Date.now(),
    promptTokens: 0, completionTokens: 0, feedback: '', durationMs: 0, stopped: false, continued: false,
  }
  if (!target) return insertBySeq(items, reply)
  return [...items.slice(0, -1), { ...target, tools: [] }, reply]
}

interface Completion {
  payload: DonePayload
  id?: string
  elapsed: number
  at: number
}

// 实时更新和在途历史共用同一收尾逻辑。done 的正文和思考包含切回会话之前的部分。
function settleTurn(items: ChatItem[], { payload, id, elapsed, at }: Completion): ChatItem[] {
  const stopped = Boolean(payload.stopped)
  const error = payload.error ? humanizeError(payload.error, '这一轮执行失败了') : ''
  if (!payload.messageId && payload.userSeq) {
    // 首字前结束时没有助手行。保留原生卡片并归还轮首，与重新加载的历史一致。
    const native = items.find(item => item.role === 'assistant' && item.turnUserSeq === payload.userSeq && item.id.startsWith('stream-'))
    const tools = settleTools(native?.tools.filter(tool => tool.callId.startsWith('codex:')) ?? [])
    return items.filter(item => item !== native && !(item.id === id && item.id.startsWith('stream-')))
      .map(item => isTurnInput(item.role) && item.seq === payload.userSeq
        ? { ...item, tools: mergeToolSnapshots(settleTools(item.tools), tools), error, stopped, pending: false, searches: payload.searches } : item)
  }
  const existing = items.find((item) => item.id === id || item.id === payload.messageId)
    ?? items.find((item) => item.role === 'assistant' && payload.userSeq && item.turnUserSeq === payload.userSeq)
  if (!existing && !payload.messageId && !error) return items
  // 历史请求可能在首字前取数、在 done 后才返回。此时原生卡片还在轮首。
  const owner = items.find(item => isTurnInput(item.role) && item.seq === payload.userSeq && item.tools.length)
  const final: ChatItem = {
    role: 'assistant', turnUserSeq: payload.userSeq, attachments: [],
    createdAt: at, promptTokens: 0, completionTokens: 0, feedback: '', continued: false,
    ...existing,
    tools: settleTools(mergeToolSnapshots(owner?.tools ?? [], existing?.tools ?? [])),
    id: payload.messageId || existing?.id || `err-${at}`,
    seq: payload.seq ?? existing?.seq ?? 0,
    content: payload.content ?? existing?.content ?? '',
    reasoning: payload.reasoning ?? existing?.reasoning ?? '',
    searches: payload.searches ?? existing?.searches,
    pending: false, durationMs: elapsed, stopped, error,
  }
  const rest = items.filter((item) => item !== existing && item.id !== final.id)
  return insertBySeq(owner ? rest.map(item => item === owner ? { ...item, tools: [] } : item) : rest, final)
}

/** 单会话对话面板：订阅 agent:* 事件做流式渲染。 */
export default function ChatPanel({
  commands,
  session,
  polishModelId,
  providers,
  onFinished,
  pendingTools,
  onNativeToolsChange,
  onSessionChanged,
  onSelectSession,
  onCreateSession,
  onOpenPalette,
  onOpenSettings,
  onSuggest,
  onContext,
}: Props) {
  // 按完整轮次加载历史，轮次偏移和消息在一次提交中更新。
  const [historyState, setHistoryState] = useState({
    items: [] as ChatItem[],
    beforeSeq: 0,
    earlierTurns: 0,
    hasMore: false,
  })
  const { items, earlierTurns, hasMore: hasOlderMessages } = historyState
  const historyRef = useRef(historyState)
  useLayoutEffect(() => { historyRef.current = historyState }, [historyState])
  const setItems = useCallback((update: ChatItem[] | ((previous: ChatItem[]) => ChatItem[])) => {
    setHistoryState((current) => ({
      ...current,
      items: typeof update === 'function' ? update(current.items) : update,
    }))
  }, [])
  const composer = useComposerDraft(session.id)
  const { input, drafts, setInput, setDrafts, failedDraft, setFailedDraft, beginSend } = composer
  const polishModel = providers.flatMap(p => p.models ?? []).find(m => m.id === polishModelId)
  const [chatRunning, setRunning] = useState(false)
  const [persistent, setPersistent] = useState<PersistentReasoning>()
  // ChatPanel 按会话 id 挂载。首批历史与实时消息合并后再显示列表；刷新时保留阅读位置。
  const [historyPhase, setHistoryPhase] = useState<'opening' | 'refreshing' | 'ready'>('opening')
  const loading = historyPhase !== 'ready'
  // 待裁决的审批：并行工具调用会同时产生多个，必须全部保留。
  // 单槽 state 会被后到的覆盖，第一个永远收不到裁决 → 它所在分支被收尾成「已中断」。
  const [approvals, setApprovals] = useState<ApprovalPayload[]>([])
  // 仅在快照在途期间记录已结束的请求，避免迟到的快照复活审批和提问。
  const restoringInteractions = useRef<Set<string> | null>(null)
  const decidingApprovals = useRef(new Map<string, ApprovalPayload>())
  // 模型发起的带选项提问：可能同时存在多个，按 requestId 区分。
  // 单槽 state 会让后到的 agent:ask 直接覆盖前一个，用户只能回答最后一个，
  // 而其余几个会让对应的 run_subagent/ask_user 永远阻塞。
  const [asks, setAsks] = useState<AskPayload[]>([])
  const [usage, setUsage] = useState<UsagePayload | null>(null)
  const [streamContext, setStreamContext] = useState<number | null>(null)
  const [todos, setTodos] = useState<TodoPayloadItem[]>([])
  // 每次打开会话默认跟随。阅读历史时，输出事件只更新内容，不改变滚动意图。
  const [pinned, setPinned] = useState(true)
  const [hasNewContent, setHasNewContent] = useState(false)
  const tail = items[items.length - 1]
  const previousTail = useRef(tail)
  useEffect(() => {
    const prev = previousTail.current
    previousTail.current = tail
    if (pinned) setHasNewContent(false)
    else if (tail && prev && (tail.id !== prev.id || tail.content !== prev.content ||
      tail.reasoning !== prev.reasoning || tail.tools !== prev.tools || tail.searches !== prev.searches || tail.error !== prev.error)) {
      setHasNewContent(true)
    }
  }, [pinned, tail])
  const historyRequestRef = useRef(createRequestEpoch())
  const historyLoadingRef = useRef(false)
  const [loadingOlderMessages, setLoadingOlderMessages] = useState(false)
  const loadingOlderRef = useRef(false)
  // 排队中的消息条数：>0 时输入区显示「已排队 N 条」。
  const [pending, setPending] = useState(0)
  // 排队消息的快照：展开的抽屉直接渲染它，顺序即后端执行顺序。
  const [queued, setQueued] = useState<QueuedItem[]>([])
  const [pendingTasks, setPendingTasks] = useState<TaskNotice[]>([])
  // 本轮已发生的重试记录：成功（retry-ok）后立即清空，
  // 因为抽屉的语义是「当前这一轮」，不是历史累积。
  // null 表示尚未收到快照或事件；[] 表示明确已清空，不能被迟到的快照复活。
  const [retries, setRetries] = useState<RetryPayload[] | null>(null)
  const runEndedRef = useRef(false)
  const queueRevision = useRef(-1)
  const steeringTarget = useRef<SteeringTarget>()
  const historyCompletions = useRef<Completion[]>([])
  // 轮首尚未挂载时收到的轮内回执可能比正在读取的页面新。
  const inlineSeq = useRef(0)
  // 面板挂载时的运行快照可能晚于实时事件返回。
  const liveRunRef = useRef(false)
  // 正在编辑的排队消息；null 表示编辑器关闭。
  const [editingQueued, setEditingQueued] = useState<QueuedItem | null>(null)
  // undefined 等待快照，null 表示已收到结束事件，迟到的快照不能恢复旧进度。
  const [compacting, setCompacting] = useState<CompactingPayload | null>()
  const finishedCompactionRef = useRef(0)
  const running = chatRunning || Boolean(compacting)
  // 对话与轨迹是两个独立视图，轨迹有自己的滚动区，因此分开记录 tab。
  const [tab, setTab] = useState<ChatTab>('chat')
  // 补全弹层的派生状态；null 表示未触发。
  const [completion, setCompletion] = useState<CompletionState | null>(null)
  const completionRef = useRef<CompletionHandle>(null)
  const completionCaret = useRef<number | null>(null)
  // 当前查看的轮次（1 起）；0 表示跟随最新一轮。
  const [turnCursor, setTurnCursor] = useState(0)
  // 本会话文件浏览抽屉；文件浏览跟着会话走，不再是独立视图。
  const [filesOpen, setFilesOpen] = useState(false)
  const referenceCaret = useRef<number | null>(null)
  const pathRequestRef = useRef(createRequestEpoch())
  // 正文链接打开的预览目标；path 为空表示弹层关闭。
  // line 来自 `[x](a.go#L22)` 这类行号锚点，0 表示从头显示。
  const [previewPath, setPreviewPath] = useState<{ path: string; line: number; initial?: WorkspacePreview; image?: string } | null>(null)
  // 模型弹层：斜杠命令直接把它打开并高亮对应分区。
  const [pickerOpen, setPickerOpen] = useState(false)
  const [pickerFocus, setPickerFocus] = useState<PickerSection | undefined>(undefined)
  const { message, modal } = AntApp.useApp()

  const sessionId = session.id
  const { runs: subagents, links: subagentLinks, receive: receiveSubagent } = useSubagentRuns(sessionId)
  const [subagentFocus, setSubagentFocus] = useState<{ id: string }>()
  const openSubagent = useCallback((id: string) => {
    setTab('chat')
    setPinned(false)
    setSubagentFocus({ id })
  }, [])
  const activeProvider = providers.find((item) => item.id === session.providerId)
  const activeModel = activeProvider?.models?.find((item) => item.id === session.modelId)
  // 运行时按主回合的真实模式展示，空闲时才读取下一轮选择（含模型默认值）。
  const persistentMode = running ? Boolean(persistent) : activeProvider?.protocol === 'openai-responses'
    && activeModel?.reasoningLevels.includes('persistent')
    && (session.reasoning || activeModel?.reasoning) === 'persistent'
  const availableTools = useMemo(() => availableNativeTools(activeModel), [activeModel])
  const enabledTools = useMemo(() => {
    const selected = pendingTools ?? session.enabledNativeTools ?? (session.webSearch ? ['web_search'] : [])
    return availableTools.filter(tool => selected.includes(tool))
  }, [availableTools, pendingTools, session.enabledNativeTools, session.webSearch])
  const turnTools = useMemo<TurnToolSelection>(() => session.enabledNativeTools == null && !enabledTools.includes('read_url')
    ? { webSearch: enabledTools.includes('web_search') } : { nativeTools: enabledTools }, [session.enabledNativeTools, enabledTools])
  const messageScrollRef = useRef<((index: number, align?: 'start' | 'end') => void) | null>(null)
  const inputRef = useRef<HTMLTextAreaElement | null>(null)
  // 当前轮的起始时间，用于计算「用时」。
  const turnStartedAtRef = useRef(0)
  // 多轮回执可能先于各自的 delta/done 到达。记录最新终态，仍在途的旧轮按各自序号结算。
  const latestDoneSeqRef = useRef(0)
  // 当前正在累积的助手消息 id；流式事件同时按所属用户消息序号索引。
  const streamIdRef = useRef('')
  const streamIdsByUserSeqRef = useRef(new Map<number, string>())
  const activeTurnUserSeqRef = useRef(0)
  const openingDeltas = useRef<DeltaPayload[] | null>(null)
  const lastDelta = useRef({ seq: 0, revision: 0 })
  const turnStartedAtByUserSeqRef = useRef(new Map<number, number>())
  // 本轮用户气泡的本地占位 id，等后端回传落库 id/seq 后消掉。
  // 忙时可能连发多条：后端按落库顺序推 agent:user，因此这里必须按队列保存，
  // 只留最后一个会让先发的那几条永远拿不到真实 id（删除/分支被前端拦）。
  const pendingUserIdsRef = useRef<string[]>([])
  // 占位 id → 待落库消息内容。
  //
  // 排队期间不往消息流插气泡（只在队列抽屉里展示），
  // 因此 agent:user 回执到达时要从这里取出正文/附件才能把气泡补进去；
  // 兼容只有 id 与 seq 的旧回执。新版优先使用后端实际落库的内容。
  const pendingUserDraftsRef = useRef<
    Map<string, { content: string; attachments: AttachmentView[] }>
  >(new Map())
  // 流式消息逐字显示的缓冲与定时器按助手气泡隔离，避免跨回合事件共享状态。
  const buffersRef = useRef(new Map<string, string>())
  const timersRef = useRef(new Map<string, number>())

  /** 清空指定气泡的打字机状态；不传 id 时清理当前会话全部状态。 */
  const resetTypewriter = useCallback((id?: string) => {
    const ids = id ? [id] : [...timersRef.current.keys()]
    for (const target of ids) {
      const timer = timersRef.current.get(target)
      if (timer !== undefined) window.clearInterval(timer)
      timersRef.current.delete(target)
      buffersRef.current.delete(target)
    }
  }, [])

  /** 把缓冲内容逐步写入目标消息，形成打字机效果。 */
  const startTypewriter = useCallback((id: string) => {
    if (timersRef.current.has(id)) return
    const timer = window.setInterval(() => {
      const pending = buffersRef.current.get(id) ?? ''
      if (!pending) {
        // 缓冲区排空后立刻停表，避免空转定时器累积。
        resetTypewriter(id)
        return
      }
      // 大段返回时按积压量追赶，切片边界不拆开 UTF-16 代理对。
      let take = Math.min(pending.length, Math.max(3, Math.ceil(pending.length / 6)))
      if (take < pending.length && /[\uD800-\uDBFF]/.test(pending[take - 1])) take++
      const chunk = pending.slice(0, take)
      buffersRef.current.set(id, pending.slice(take))
      setItems((prev) =>
        prev.map((it) => (it.id === id ? { ...it, content: it.content + chunk } : it)),
      )
    }, 16)
    timersRef.current.set(id, timer)
  }, [resetTypewriter])

  /** 刷新指定气泡的缓冲（结束后立刻补齐，避免还在慢慢打字）。 */
  const flushTypewriter = useCallback((id: string) => {
    const rest = buffersRef.current.get(id) ?? ''
    resetTypewriter(id)
    if (!rest) return
    setItems((prev) =>
      prev.map((it) => (it.id === id ? { ...it, content: it.content + rest } : it)),
    )
  }, [resetTypewriter])

  /**
   * 回读最新的历史窗口并重建消息流；更早消息由滚动到顶时分页补载。
   */
  const loadHistory = useCallback(async (): Promise<ChatItem[]> => {
    const request = historyRequestRef.current.begin()
    // 刷新历史会废弃正在进行的旧页请求；必须同时复位它的门闩，
    // 否则旧请求的 finally 因 request 过期而不能替新状态清理。
    loadingOlderRef.current = false
    setLoadingOlderMessages(false)
    const oldestSeq = historyRef.current.beforeSeq
    const knownAtStart = new Set(historyRef.current.items.map((item) => item.id))
    historyLoadingRef.current = true
    inlineSeq.current = 0
    historyCompletions.current = []
    setHistoryPhase((phase) => phase === 'opening' ? phase : 'refreshing')
    try {
      let page = await backend.listMessagePage(sessionId, 0, HISTORY_TURNS_PER_PAGE)
      let history = page.messages
      // 轮内回执已提交事务。只在读取期间又有更新且页面落后时补读一次新版本。
      let requestedSeq = 0
      while (historyRequestRef.current.isCurrent(request) && inlineSeq.current > Math.max(requestedSeq, history[history.length - 1]?.seq ?? 0)) {
        requestedSeq = inlineSeq.current
        page = await backend.listMessagePage(sessionId, 0, HISTORY_TURNS_PER_PAGE)
        history = page.messages
      }
      // 删除与压缩后刷新已浏览的窗口，所有页都按数据库事实重建。
      while (historyRequestRef.current.isCurrent(request) && page.hasMore && oldestSeq > 0 && page.nextBeforeSeq > oldestSeq) {
        page = await backend.listMessagePage(sessionId, page.nextBeforeSeq, HISTORY_TURNS_PER_PAGE)
        history = [...page.messages, ...history]
      }
      if (!historyRequestRef.current.isCurrent(request)) return []
      // 交接时队列会短暂报告 0。已接回的流仍须与同一轮的历史合并，直到 done 解除绑定。
      const lastInputSeq = [...history].reverse().find(msg => isTurnInput(msg.role))?.seq ?? 0
      const currentSeq = activeTurnUserSeqRef.current
      const liveId = streamIdsByUserSeqRef.current.get(lastInputSeq)
      const bound = liveId && liveId === streamIdRef.current
      const activeUserSeq = !runEndedRef.current && (currentSeq === lastInputSeq || (currentSeq === 0 && bound))
        ? lastInputSeq : 0
      // 在途页面可能早于 done 取数。对同一快照重放收尾，保留工具并补齐整轮正文。
      const completions = historyCompletions.current
      const loaded = completions.reduce(settleTurn, groupHistory(history, activeUserSeq))
      // 待显示的尾部也可能已写进返回页，先补齐，再与数据库中的同段内容去重。
      if (activeUserSeq && liveId) flushTypewriter(liveId)
      const completedIds = new Set(completions.map(({ payload }) => payload.messageId))
      const completedInputs = new Set(completions.filter(({ payload }) => !payload.messageId).map(({ payload }) => payload.userSeq))
      const lastSeq = history[history.length - 1]?.seq ?? 0
      setHistoryState((previous) => {
        // done 带整轮正文但不带工具结果。合回这次读取期间已经结算的工具，
        // 否则旧快照中的未配对调用会把刚收到的结果覆盖成「已中断」。
        let reconciled = completedIds.size ? loaded.map((item) => {
          const completed = item.role === 'assistant' ? completedIds.has(item.id)
            : isTurnInput(item.role) && completedInputs.has(item.seq)
          if (!completed) return item
          const live = previous.items.find((it) => it.id === item.id)
          if (!live?.tools.length) return item
          const results = live.tools.filter((tool) => tool.status !== 'running')
          return { ...item, tools: mergeToolSnapshots(item.tools, results) }
        }) : loaded
        const tailIndex = loaded.length - 1
        const persisted = loaded[tailIndex]
        if (activeUserSeq > 0 && persisted?.role === 'assistant' && persisted.turnUserSeq === activeUserSeq) {
          // 历史请求可能与实时 delta 并发：库里已出现刚 flush 的 assistant，
          // 但前端 stream-* 气泡还在继续累积。合并成同一项，避免切会话时偶现拆成两条。
          const live = previous.items.find((item) =>
            item.role === 'assistant' && item.pending && item.turnUserSeq === activeUserSeq,
          )
          if (live) {
            const savedInput = loaded.find(it => isTurnInput(it.role) && it.seq === activeUserSeq)
            const liveInput = previous.items.find(it => isTurnInput(it.role) && it.seq === activeUserSeq)
            const { content, reasoning } = mergeStreamText(persisted, live, savedInput?.steering, liveInput?.steering)
            const guides = savedInput?.steering
            const tools = mergeToolSnapshots(persisted.tools, live.tools, guides?.[guides.length - 1]?.before.tools)
            reconciled = [...reconciled]
            reconciled[tailIndex] = {
              ...persisted,
              ...live,
              id: live.id,
              seq: persisted.seq,
              content,
              reasoning,
              tools,
              searches: live.searches ?? persisted.searches,
              promptTokens: Math.max(persisted.promptTokens, live.promptTokens),
              completionTokens: Math.max(persisted.completionTokens, live.completionTokens),
              feedback: live.feedback || persisted.feedback,
              error: live.error || persisted.error,
              stopped: live.stopped || persisted.stopped,
              continued: live.continued || persisted.continued,
              pending: true,
            }
          }
        }
        const liveInputs = new Map(previous.items.filter(item => item.steering?.length).map(item => [item.id, item.steering!]))
        if (liveInputs.size) reconciled = reconciled.map(item => {
          const incoming = liveInputs.get(item.id)?.filter(input => input.seq > lastSeq)
          return incoming?.length ? addSteering(item, incoming) : item
        })
        const loadedIds = new Set(reconciled.map((item) => item.id))
        const extra = previous.items.filter((item) => !loadedIds.has(item.id) && (
          item.pending || item.id.startsWith('stream-') || (!knownAtStart.has(item.id) && item.seq > lastSeq)
        ))
        return {
          items: sortBySeq([...reconciled, ...extra]),
          beforeSeq: page.nextBeforeSeq,
          earlierTurns: page.earlierTurns,
          hasMore: page.hasMore,
        }
      })
      return loaded
    } catch (err) {
      if (historyRequestRef.current.isCurrent(request)) message.error(actionError('加载消息失败', err))
      return []
    } finally {
      if (historyRequestRef.current.isCurrent(request)) {
        historyLoadingRef.current = false
        historyCompletions.current = []
        setHistoryPhase('ready')
      }
    }
  }, [sessionId, message, flushTypewriter])

  const loadOlderMessages = useCallback(async () => {
    const { beforeSeq, hasMore } = historyRef.current
    if (!hasMore || historyLoadingRef.current || loadingOlderRef.current || beforeSeq <= 0) return false
    const request = historyRequestRef.current.current()
    setPinned(false)
    loadingOlderRef.current = true
    setLoadingOlderMessages(true)
    try {
      const page = await backend.listMessagePage(sessionId, beforeSeq, HISTORY_TURNS_PER_PAGE)
      if (!historyRequestRef.current.isCurrent(request)) return false
      const older = groupHistory(page.messages)
      setHistoryState((previous) => {
        const known = new Set(previous.items.map((item) => item.id))
        const added = older.filter((item) => !known.has(item.id))
        return {
          items: [...added, ...previous.items],
          beforeSeq: page.nextBeforeSeq,
          earlierTurns: page.earlierTurns,
          hasMore: page.hasMore && added.length > 0,
        }
      })
      return older.length > 0
    } catch (err) {
      if (historyRequestRef.current.isCurrent(request)) message.error(actionError('加载更早消息失败', err))
      return false
    } finally {
      if (historyRequestRef.current.isCurrent(request)) {
        loadingOlderRef.current = false
        setLoadingOlderMessages(false)
      }
    }
  }, [sessionId, message])

  const loadUsage = useCallback(async () => {
    try {
      const [totals, state] = await Promise.all([
        backend.sessionUsage(sessionId),
        backend.getSession(sessionId),
      ])
      // 回读慢于实时事件时，不能用旧快照覆盖新用量。面板以 session.id 为 key。
      setUsage((current) => current ?? {
        sessionId,
        promptTokens: 0,
        completionTokens: 0,
        totalPromptTokens: totals.promptTokens,
        totalCompletionTokens: totals.completionTokens,
        totalCachedTokens: totals.cachedTokens,
        contextUsed: state.contextUsed,
      })
    } catch {
      // 回读失败不影响后续实时事件。
    }
  }, [sessionId])

  /** 回填会话当前的待办清单：切换会话或重启后从会话快照恢复。 */
  const todoRevision = useRef(0)
  const loadTodos = useCallback(async () => {
    const revision = ++todoRevision.current
    try {
      const list = await backend.sessionTodos(sessionId)
      if (revision !== todoRevision.current) return
      setTodos(
        list.map((item) => ({
          id: item.id,
          content: item.content,
          activeForm: item.activeForm,
          status: normalizeTodoStatus(item.status),
        })),
      )
    } catch (err) {
      if (revision === todoRevision.current) message.error(actionError('读取待办清单失败', err))
    }
  }, [message, sessionId])

  const isLeadingTurn = useCallback((seq?: number) => !seq || (
    seq > latestDoneSeqRef.current && seq >= activeTurnUserSeqRef.current
  ), [])

  /** 取得（必要时创建）与用户消息序号对应的助手流气泡。 */
  const ensureStreamId = useCallback((userSeq = activeTurnUserSeqRef.current, savedId?: string) => {
    const existing = userSeq > 0 ? streamIdsByUserSeqRef.current.get(userSeq) : ''
    if (existing) {
      if (isLeadingTurn(userSeq)) streamIdRef.current = existing
      return existing
    }
    if (userSeq <= 0 && streamIdRef.current) return streamIdRef.current
    const id = savedId ?? `stream-${userSeq || Date.now()}-${Math.random().toString(36).slice(2, 8)}`
    if (userSeq > 0) streamIdsByUserSeqRef.current.set(userSeq, id)
    if (isLeadingTurn(userSeq)) {
      streamIdRef.current = id
      activeTurnUserSeqRef.current = userSeq
    }
    setItems((prev) => attachStream(prev, id, userSeq))
    return id
  }, [isLeadingTurn, setItems])

  const reconnectHistory = useCallback((rows: ChatItem[], userSeq: number) => {
    if (runEndedRef.current || streamIdRef.current || !isLeadingTurn(userSeq)) return
    const target = streamTarget(rows, userSeq)
    if (!target) return
    ensureStreamId(userSeq, target.role === 'assistant' ? target.id : undefined)
    turnStartedAtRef.current = Date.now()
    turnStartedAtByUserSeqRef.current.set(userSeq, turnStartedAtRef.current)
  }, [ensureStreamId, isLeadingTurn])

  const applySearch = useCallback(({ sessionId: target, userSeq, search }: SearchPayload) => {
    if (target !== sessionId || userSeq < activeTurnUserSeqRef.current) return
    const id = ensureStreamId(userSeq)
    setItems((prev) => prev.map((item) => {
      if (item.id !== id) return item
      const searches = [...(item.searches ?? [])]
      const index = searches.findIndex((r) => r.id === search.id)
      if (index < 0) searches.push(search)
      else if (searches[index].revision < search.revision) searches[index] = search
      else return item
      return { ...item, searches }
    }))
  }, [sessionId, ensureStreamId, setItems])

  useEffect(() => {
    let active = true
    liveRunRef.current = false
    queueRevision.current = -1
    steeringTarget.current = undefined
    setPersistent(undefined)
    resetTypewriter()
    streamIdRef.current = ''
    streamIdsByUserSeqRef.current.clear()
    turnStartedAtByUserSeqRef.current.clear()
    activeTurnUserSeqRef.current = 0
    latestDoneSeqRef.current = 0
    openingDeltas.current = []
    lastDelta.current = { seq: 0, revision: 0 }
    historyLoadingRef.current = false
    loadingOlderRef.current = false
    setHistoryPhase('opening')
    setLoadingOlderMessages(false)
    setHistoryState({ items: [], beforeSeq: 0, earlierTurns: 0, hasMore: false })
    setRunning(false)
    setPending(0)
    setQueued([])
    setPendingTasks([])
    pendingUserIdsRef.current = []
    pendingUserDraftsRef.current.clear()
    setCompacting(undefined)
    setPinned(true)
    setTab('chat')
    setCompletion(null)
    setTurnCursor(0)
    setAsks([])
    setTodos([])
    setApprovals([])
    decidingApprovals.current.clear()
    // 先问运行状态再回读历史：回合可能仍在跑（例如卡在审批），
    // 这时未配对的工具调用要画成「运行中」而不是「已中断」。
    void (async () => {
      runEndedRef.current = false
      try {
        // 让同一次挂载的事件订阅先就绪；Wails 绑定可在调用期间同步推送事件。
        await Promise.resolve()
        if (!active) return
        const state = await backend.sessionRunState(sessionId)
        if (!active) return
        state.subagents?.forEach(receiveSubagent)
        setRetries((current) => {
          const snapshot = state.retries ?? []
          if (!current) return snapshot
          // 回读期间可能正好收到第 N 次重试；保留这组事件之前的记录。
          const first = current[0]
          if (!first || first.attempt === 1) return current
          return [...snapshot.filter((item) => item.attempt < first.attempt), ...current]
        })
        setCompacting((live) => live === undefined ? state.compacting ?? null : live)
        const runningNow = state.running && !state.compacting?.manual && !runEndedRef.current
        // 排队变化会推进队列版本，但同一执行轮的正文快照仍有效。结束或交接后不能接回旧轮。
        const sameTurn = state.activeUserSeq === activeTurnUserSeqRef.current && openingDeltas.current !== null
        if (runningNow && state.activeUserSeq > 0 && (sameTurn || (state.queueRevision ?? 0) >= queueRevision.current)) {
          activeTurnUserSeqRef.current = Math.max(activeTurnUserSeqRef.current, state.activeUserSeq)
          const preview = state.preview
          if (preview?.revision && preview.sessionId === sessionId && preview.userSeq === activeTurnUserSeqRef.current
            && preview.userSeq === state.activeUserSeq) {
            const id = ensureStreamId(preview.userSeq)
            resetTypewriter(id)
            let content = preview.content, reasoning = preview.reasoning ?? '', revision = preview.revision
            // 快照与增量可能交叉抵达。只重放快照之后的部分，包括重试撤回。
            for (const delta of openingDeltas.current ?? []) {
              if (delta.userSeq !== preview.userSeq || !delta.revision || delta.revision <= revision) continue
              content = (delta.replace ? '' : content) + delta.content
              reasoning = (delta.replace ? '' : reasoning) + (delta.reasoning ?? '')
              revision = delta.revision
            }
            lastDelta.current = { seq: preview.userSeq, revision }
            setItems(items => items.map(item => item.id === id ? { ...item, content, reasoning, fullPreview: true } : item))
          }
          // 事件订阅先于运行状态回读。快照补漏，已到达的同轮实时事件优先；
          // 随后的历史合并按 callId 去重，即使尚无助手正文也只建一个气泡。
          const cards = (state.codexTools ?? []).filter(tool =>
            tool.sessionId === sessionId && tool.userSeq === state.activeUserSeq && tool.callId)
          if (cards.length && state.activeUserSeq === activeTurnUserSeqRef.current) {
            const id = ensureStreamId(state.activeUserSeq)
            const tools = cards.map(toolCallView)
            setItems(items => items.map(item => item.id === id
              ? { ...item, tools: mergeToolSnapshots(tools, item.tools) } : item))
          }
          state.searches?.forEach(applySearch)
        }
        if ((state.queueRevision ?? 0) > queueRevision.current) {
          if (!liveRunRef.current) setRunning(runningNow)
          queueRevision.current = state.queueRevision ?? 0
          steeringTarget.current = state.steeringTarget
          setPersistent(state.persistent)
          setPending(state.pending)
          setQueued(state.queued ?? [])
          setPendingTasks(state.tasks ?? [])
        }
      } catch (err) {
        if (active) message.error(actionError('读取会话运行状态失败', err))
      } finally {
        if (active) openingDeltas.current = null
      }
      if (!active) return
      const loaded = await loadHistory()
      if (active) reconnectHistory(loaded, activeTurnUserSeqRef.current)
    })()
    void loadUsage()
    void loadTodos()
    // 切回会话后恢复实时交互和上次退出时尚未回答的问题：
    // 否则回合仍在阻塞，界面上却既没卡片也无法推进。
    const closed = new Set<string>()
    restoringInteractions.current = closed
    void backend
      .pendingInteractions(sessionId)
      .then((value) => {
        if (!active) return
        const pending = (value.approvals ?? []).filter(item => !closed.has(item.requestId)
          && (item.subagentName || (!closed.has('stop') && !(item.callId && closed.has(`call:${item.callId}`)))))
        const ids = new Set(pending.map(item => item.requestId))
        setApprovals(live => [...pending, ...live.filter(item => !ids.has(item.requestId))])
        const asks = (value.asks ?? []).filter(item => !closed.has(item.restored ? 'restored' : 'stop') && !closed.has(item.requestId)
          && !(item.callId && closed.has(`call:${item.callId}`)))
        const askIDs = new Set(asks.map(item => item.requestId))
        setAsks(live => [...asks, ...live.filter(item => !askIDs.has(item.requestId))])
      })
      .catch((err: unknown) => {
        if (active) message.error(actionError('读取待审批和提问失败', err))
      })
      .finally(() => { if (active) restoringInteractions.current = null })
    return () => {
      active = false
      historyRequestRef.current.invalidate()
      todoRevision.current++
    }
  }, [applySearch, ensureStreamId, loadHistory, loadUsage, loadTodos, message, receiveSubagent, reconnectHistory, resetTypewriter, sessionId, setItems])

  // 事件只在当前会话内生效。
  useEffect(() => {
    const isCurrent = (id: string) => id === sessionId
    const inFlight = (seq: number) => turnStartedAtByUserSeqRef.current.has(seq) || streamIdsByUserSeqRef.current.has(seq)
    const lateEvent = (seq?: number) => seq ? !isLeadingTurn(seq) && !inFlight(seq) : runEndedRef.current

    // 清理主会话的交互，不影响独立子代理；回读和提交失败都不能复活已结束的卡片。
    const closeInteractions = (callId?: string, keepRestored = false) => {
      if (!callId && !keepRestored) restoringInteractions.current?.add('restored')
      restoringInteractions.current?.add(callId ? `call:${callId}` : 'stop')
      const keep = (item: ApprovalPayload) => Boolean(item.subagentName || (callId && item.callId !== callId))
      for (const [id, request] of decidingApprovals.current) {
        if (!keep(request)) decidingApprovals.current.delete(id)
      }
      setApprovals(prev => prev.filter(keep))
      setAsks(prev => prev.filter(item => callId ? item.callId !== callId : keepRestored && item.restored))
    }

    const offDelta = onEvent<DeltaPayload>(EVENT_DELTA, (payload) => {
      if (!isCurrent(payload.sessionId) || lateEvent(payload.userSeq)) return
      if (payload.userSeq && payload.revision) {
        const last = lastDelta.current
        if (payload.userSeq === last.seq && payload.revision <= last.revision) return
        lastDelta.current = { seq: payload.userSeq, revision: payload.revision }
        openingDeltas.current?.push(payload)
      }
      // 首个增量就是「这一轮真的开始了」的权威信号：
      // 发送后到首个 delta 之间可能有一段空窗（排队、建连、模型预热），
      // 那条路径上界面不能先变成空闲，否则停止按钮会消失、用户以为发丢了。
      if (isLeadingTurn(payload.userSeq)) {
        if (payload.userSeq) activeTurnUserSeqRef.current = payload.userSeq
        liveRunRef.current = true
        runEndedRef.current = false
        setRunning(true)
        if (payload.contextUsed != null) setStreamContext(payload.contextUsed)
      }
      if (payload.userSeq) {
        if (!turnStartedAtByUserSeqRef.current.has(payload.userSeq)) {
          turnStartedAtByUserSeqRef.current.set(payload.userSeq, Date.now())
        }
      }
      if (payload.replace) {
        // 已经画出的文字和打字机中未显示的尾部都属于上一次尝试。
        const id = ensureStreamId(payload.userSeq)
        resetTypewriter(id)
        setItems((prev) => prev.map((it) => it.id === id
          ? { ...it, content: payload.content, reasoning: payload.reasoning ?? '', fullPreview: Boolean(payload.revision) }
          : it))
        return
      }
      if (payload.content) {
        const id = ensureStreamId(payload.userSeq)
        buffersRef.current.set(id, (buffersRef.current.get(id) ?? '') + payload.content)
        startTypewriter(id)
      }
      if (payload.reasoning) {
        const id = ensureStreamId(payload.userSeq)
        setItems((prev) =>
          prev.map((it) =>
            it.id === id ? { ...it, reasoning: it.reasoning + payload.reasoning } : it,
          ),
        )
      }
    })

    const receiveInput = (payload: UserPayload, task?: TaskNotice) => {
      if (!isCurrent(payload.sessionId)) return
      if (payload.inTurnSeq) {
        // 确认旧片段时排空打字机；后续增量仍用同一个执行 ID、计时和审批。
        inlineSeq.current = Math.max(inlineSeq.current, payload.seq)
        if (payload.localId) {
          pendingUserIdsRef.current = pendingUserIdsRef.current.filter(id => id !== payload.localId)
          pendingUserDraftsRef.current.delete(payload.localId)
        }
        const id = streamIdsByUserSeqRef.current.get(payload.inTurnSeq)
        if (id) flushTypewriter(id)
        else if (payload.inTurnSeq === activeTurnUserSeqRef.current && (payload.preceding?.content || payload.preceding?.reasoning)) {
          ensureStreamId(payload.inTurnSeq)
        }
        const at = payload.createdAt ?? Date.now()
        setItems(prev => receiveSteering(prev, payload, at))
        return
      }
      liveRunRef.current = true
      runEndedRef.current = false
      turnStartedAtRef.current = Date.now()
      if (payload.seq > 0) {
        latestDoneSeqRef.current = Math.min(latestDoneSeqRef.current, payload.seq - 1)
        activeTurnUserSeqRef.current = Math.max(activeTurnUserSeqRef.current, payload.seq)
        turnStartedAtByUserSeqRef.current.set(payload.seq, Date.now())
      }
      setRunning(true)
      setRetries([])
      // 按后端回传的占位 id 配对：引导插队会改变落库顺序，
      // 按到达顺序认领会把真实 id/seq 贴到错的用户气泡上。
      if (payload.seq <= 0) return
      restoringInteractions.current?.add('restored')
      setAsks(prev => prev.filter(item => !item.restored))
      const role = task ? 'task' : 'user'
      if (task) setPendingTasks((prev) => prev.filter((item) => item.id !== task.id))
      const localId = payload.localId || (payload.content === undefined ? pendingUserIdsRef.current[0] : undefined)
      const draft = payload.content !== undefined
        ? { content: payload.content, attachments: payload.attachments ?? [] }
        : localId ? pendingUserDraftsRef.current.get(localId) : undefined
      if (localId) {
        pendingUserIdsRef.current = pendingUserIdsRef.current.filter((id) => id !== localId)
        pendingUserDraftsRef.current.delete(localId)
      }
      setItems((prev) => {
        const existing = prev.find((item) => item.id === localId || item.id === payload.messageId)
        if (!draft && !existing) return prev
        const confirmed: ChatItem = existing
          ? { ...existing, id: payload.messageId, seq: payload.seq, role, task, scheduleSources: payload.scheduleSources, pending: false }
          : {
              id: payload.messageId,
              seq: payload.seq,
              role,
              task,
              scheduleSources: payload.scheduleSources,
              content: draft!.content,
              reasoning: '',
              tools: [],
              attachments: draft!.attachments,
              pending: false,
              error: '',
              createdAt: task?.finishedAt ?? Date.now(),
              promptTokens: 0,
              completionTokens: 0,
              feedback: '',
              durationMs: 0,
              stopped: false,
              continued: false,
            }
        // 回执 seq 是持久顺序；不要简单 append，否则慢回执会落到后续回复之后。
        const rest = prev.filter((item) => item.id !== localId && item.id !== payload.messageId)
        // more 只是意向。下一条消息落库后才能确定上一轮确实接续。
        return insertBySeq(payload.continuedSeq ? rest.map((item) => item.seq === payload.continuedSeq
          ? { ...item, continued: true } : item) : rest, confirmed)
      })
    }
    const offUser = onEvent<UserPayload>(EVENT_USER, (payload) => receiveInput(payload))
    const offTask = onEvent<TaskPayload>(EVENT_TASK, (payload) => {
      if (!payload.inTurnSeq) return receiveInput(payload, payload.task)
      if (!isCurrent(payload.sessionId)) return
      // 轮内通知不是轮首：不得清除流式气泡、重试、计时器或认领用户草稿。
      inlineSeq.current = Math.max(inlineSeq.current, payload.seq)
      setPendingTasks(prev => prev.filter(item => item.id !== payload.task.id))
      setItems(prev => {
        const index = prev.findIndex(item => isTurnInput(item.role) && item.seq === payload.inTurnSeq)
        if (index < 0) return prev
        const owner = prev[index]
        const results = owner.taskResults ?? []
        if (results.some(result => result.id === payload.messageId)) return prev
        const next = prev.slice()
        // 同批续跑的其余通知先于任何助手片段，属于重做时必须保留的轮首输入。
        const initial = owner.role === 'task' && !prev.some(item => item.role === 'assistant' && item.turnUserSeq === owner.seq)
        const receipt = { id: payload.messageId, seq: payload.seq, task: payload.task, content: payload.content, initial }
        next[index] = { ...owner, taskResults: [...results, receipt].sort((a, b) => a.seq - b.seq) }
        return next
      })
    })

    const offSearch = onEvent<SearchPayload>(EVENT_SEARCH, (payload) => {
      if (!isCurrent(payload.sessionId) || !isLeadingTurn(payload.userSeq)) return
      liveRunRef.current = true
      runEndedRef.current = false
      setRunning(true)
      applySearch(payload)
    })

    const offTool = onEvent<ToolPayload>(EVENT_TOOL, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      const next = toolCallView(payload)
      if (lateEvent(payload.userSeq)) {
        // 终态可以补全同轮已经存在的未配对结果，但不能重新创建气泡或撤掉新轮交互。
        if (!payload.userSeq || !next.callId || next.status === 'running') return
        setItems(prev => prev.map(item => ((item.role === 'assistant' && item.turnUserSeq === payload.userSeq)
          || (next.callId.startsWith('codex:') && isTurnInput(item.role) && item.seq === payload.userSeq))
          && item.tools.some(tool => tool.callId === next.callId && (tool.status === 'interrupted' || tool.status === 'running'))
          ? { ...item, tools: mergeToolSnapshots(item.tools, [next]) } : item))
        return
      }
      const leading = isLeadingTurn(payload.userSeq)
      if (leading && next.callId && next.status !== 'running') closeInteractions(next.callId)
      if (leading && next.status === 'running' && payload.userSeq) {
        liveRunRef.current = true
        runEndedRef.current = false
        setRunning(true)
      }
      // 工具可能先于正文到达。按用户消息序号建/取所属气泡，避免跨回合共用流指针。
      const id = payload.userSeq
        ? ensureStreamId(payload.userSeq)
        : next.status === 'running' ? ensureStreamId() : streamIdRef.current
      const matches = (tool: ToolCallView) =>
        next.callId ? tool.callId === next.callId : tool.index === next.index
      setItems((prev) =>
        prev.map((it, index) => {
          // callId 只在本轮内配对，不能覆盖历史中复用了相同标识的工具。
          // 整轮停止时流式 id 已清空，仍要接住尾部气泡上正在运行的工具结局。
          if (id ? it.id !== id : index !== prev.length - 1) return it
          if (!id && !it.tools.some((tool) => matches(tool) && tool.status === 'running')) return it
          const guides = prev.find(row => isTurnInput(row.role) && row.seq === it.turnUserSeq)?.steering
          return { ...it, tools: mergeToolSnapshots(it.tools, [next], guides?.[guides.length - 1]?.before.tools) }
        }),
      )
    })

    const offDone = onEvent<DonePayload>(EVENT_DONE, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      if (payload.userSeq && payload.userSeq <= latestDoneSeqRef.current && !inFlight(payload.userSeq)) return
      const isActiveTurn = isLeadingTurn(payload.userSeq)
        && (payload.queueRevision == null || payload.queueRevision >= queueRevision.current)
      if (payload.userSeq) latestDoneSeqRef.current = Math.max(latestDoneSeqRef.current, payload.userSeq)
      if (payload.queueRevision != null) queueRevision.current = Math.max(queueRevision.current, payload.queueRevision)
      if (isActiveTurn) {
        closeInteractions()
        lastDelta.current = { seq: 0, revision: 0 }
        openingDeltas.current = null
        liveRunRef.current = true
        runEndedRef.current = !payload.more
        setPersistent(payload.more ? undefined : payload.persistent)
        if ((!payload.error && !payload.compactionError) || payload.stopped || payload.more) setRetries([])
      }
      if (payload.compactionError) message.warning(actionError('自动压缩失败，已保留历史', payload.compactionError))
      const id = payload.userSeq
        ? streamIdsByUserSeqRef.current.get(payload.userSeq) ?? (isActiveTurn ? streamIdRef.current : '')
        : streamIdRef.current
      const startedAt = payload.userSeq
        ? turnStartedAtByUserSeqRef.current.get(payload.userSeq) ?? 0
        : turnStartedAtRef.current
      if (id) {
        if (payload.content == null) flushTypewriter(id)
        else resetTypewriter(id)
      }
      const completion: Completion = {
        payload, id, at: Date.now(), elapsed: startedAt ? Date.now() - startedAt : 0,
      }
      if (historyLoadingRef.current) historyCompletions.current.push(completion)
      setItems((prev) => settleTurn(prev, completion))

      // 不再为「本轮没有文本输出」造一条假消息；停止/空输出的语义由轮次状态与工具卡片承载。
      if (payload.userSeq) {
        streamIdsByUserSeqRef.current.delete(payload.userSeq)
        turnStartedAtByUserSeqRef.current.delete(payload.userSeq)
      }
      if (!isActiveTurn) {
        onFinished(payload.title)
        return
      }
      if (streamIdRef.current === id) streamIdRef.current = ''
      turnStartedAtRef.current = 0
      // more 只表示队列非空，不能把刚结束的轮次重新挂到在途历史上。
      activeTurnUserSeqRef.current = 0
      steeringTarget.current = undefined
      if (payload.more) {
        setRunning(true)
        // 队列里还有下一轮：保持「执行中」，下一轮由自己的 userSeq 建立流式气泡。
        setCompacting(null)
        onFinished(payload.title)
        return
      }
      setRunning(false)
      setCompacting(null)
      onFinished(payload.title)
    })

    const offGenerationWarning = onEvent<ErrorPayload>(EVENT_GENERATION_WARNING, (payload) => {
      if (isCurrent(payload.sessionId)) message.warning(humanizeError(payload.message, '生成工具暂不可用'))
    })

    const offError = onEvent<ErrorPayload>(EVENT_ERROR, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      if (payload.localId) {
        pendingUserIdsRef.current = pendingUserIdsRef.current.filter((id) => id !== payload.localId)
        pendingUserDraftsRef.current.delete(payload.localId)
        message.error(actionError('排队消息发送失败', payload.message))
        return
      }
      liveRunRef.current = true
      runEndedRef.current = true
      closeInteractions()
      const id = streamIdRef.current
      const elapsed = turnStartedAtRef.current ? Date.now() - turnStartedAtRef.current : 0
      // 流式错误同样是后端原文，统一走收口函数后再展示。
      const reason = humanizeError(payload.message, '这一轮执行失败了')
      if (id) {
        flushTypewriter(id)
        setItems((prev) =>
          prev.map((it) =>
            it.id === id
              ? { ...it, pending: false, tools: settleTools(it.tools), error: reason, durationMs: elapsed }
              : it,
          ),
        )
      } else {
        setItems((prev) => [
          ...prev,
          {
            id: `err-${Date.now()}`,
            seq: 0,
            role: 'assistant',
            content: '',
            reasoning: '',
            tools: [],
            attachments: [],
            pending: false,
            error: reason,
            createdAt: Date.now(),
            promptTokens: 0,
            completionTokens: 0,
            feedback: '',
            durationMs: elapsed,
            stopped: false,
            continued: false,
          },
        ])
      }
      const userSeq = activeTurnUserSeqRef.current
      if (userSeq) {
        streamIdsByUserSeqRef.current.delete(userSeq)
        turnStartedAtByUserSeqRef.current.delete(userSeq)
      }
      resetTypewriter(id || undefined)
      streamIdRef.current = ''
      activeTurnUserSeqRef.current = 0
      turnStartedAtRef.current = 0
      setRunning(false)
      setCompacting(null)
    })

    const offSummarize = onEvent<SummarizePayload>(EVENT_SUMMARIZE, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      // 摘要写入与执行结束是两个事件。由 compacting.finished 结算进度。
      // 压缩会改写历史，重新回读才是实事（本地拼接会与摘要边界错位）。
      void loadHistory()
    })

    // 压缩可能跑很久：没有开始事件时整段时间界面毫无反馈，
    // 用户无法区分「在压缩」与「卡住了」。自动压缩也会走这条。
    const offCompacting = onEvent<CompactingPayload>(EVENT_COMPACTING, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      // 桥上滞后的进度不能把已结束的压缩重新挂起。
      if (payload.startedAt <= finishedCompactionRef.current) return
      if (payload.finished) finishedCompactionRef.current = payload.startedAt
      if (payload.manual) {
        liveRunRef.current = true
        runEndedRef.current = true
        setRunning(false)
        if (!payload.finished && !payload.waitingRetry && !payload.reasoningRunes && payload.runes === 0 && (payload.attempt ?? 1) === 1) setRetries([])
      }
      setCompacting((prev) => {
        if (prev?.model && prev.startedAt > payload.startedAt) return prev
        if (payload.finished) return null
        if (prev?.startedAt === payload.startedAt) {
          const attempt = payload.attempt ?? 1
          const previous = prev.attempt ?? 1
          if (attempt < previous) return prev
          if (attempt === previous && (prev.waitingRetry || prev.runes > payload.runes ||
            (prev.reasoningRunes ?? 0) > (payload.reasoningRunes ?? 0))) return prev
        }
        return payload
      })
    })

    // 重试不回答就永远看不到：失败-等待-再试可能持续很久，
    // 没有这条订阅用户只能看到界面停在「正在生成」然后突然报错。
    const offRetry = onEvent<RetryPayload>(EVENT_RETRY, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      // 第一次重试开启一组新记录，不与上一次失败的请求混在一起。
      setRetries((prev) => {
        if (payload.attempt === 1) return [payload]
        if (prev?.some((item) => item.attempt === payload.attempt && item.at === payload.at)) return prev
        return [...(prev ?? []), payload]
      })
    })

    // 重试成功：本轮重试结束，抽屉必须销毁。
    // 若把它留到下一轮，新一轮的抽屉就会带着上一轮的旧异常，
    // 与「重新出现且只含新异常」相反。
    const offRetryOK = onEvent<{ sessionId: string }>(EVENT_RETRY_OK, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      setRetries([])
    })

    // 提问不回答就永远挂起：没有这条订阅，界面既看不到问题也无法推进。
    // 多条提问可以同时存在（模型一轮里多次 ask_user），因此追加而不是覆盖。
    const offAsk = onEvent<AskPayload>(EVENT_ASK, (payload) => {
      if (!isCurrent(payload.sessionId) || runEndedRef.current) return
      setAsks((prev) =>
        prev.some((item) => item.requestId === payload.requestId) ? prev : [...prev, payload],
      )
    })

    const offQueued = onEvent<QueuedPayload>(EVENT_QUEUED, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      const revision = payload.queueRevision ?? queueRevision.current + 1
      if (revision < queueRevision.current) return
      queueRevision.current = revision
      steeringTarget.current = payload.steeringTarget
      setPersistent(payload.persistent)
      setPending(payload.pending)
      setQueued(payload.items ?? [])
      setPendingTasks(payload.tasks ?? [])
      if (payload.running != null) {
        liveRunRef.current = true
        runEndedRef.current = !payload.running
        setRunning(payload.running)
        if (!payload.running) {
          activeTurnUserSeqRef.current = 0
          // 预检失败或事务操作也会释放执行槽，不能把未消费的恢复卡片一起丢掉。
          closeInteractions(undefined, true)
        } else if (payload.activeUserSeq != null) {
          activeTurnUserSeqRef.current = payload.activeUserSeq
          // 切回时可能正处于交接空窗，轮首确认晚于历史页。
          reconnectHistory(historyRef.current.items, payload.activeUserSeq)
        }
      }
    })

    const offApprovalClosed = onEvent<ApprovalClosedPayload>(EVENT_APPROVAL_CLOSED, ({ sessionId, requestId }) => {
      if (!isCurrent(sessionId)) return
      restoringInteractions.current?.add(requestId)
      decidingApprovals.current.delete(requestId)
      setApprovals(prev => prev.filter(item => item.requestId !== requestId))
    })

    const offApproval = onEvent<ApprovalPayload>(EVENT_APPROVAL, (payload) => {
      if (!isCurrent(payload.sessionId) || (runEndedRef.current && !payload.subagentName)) return
      // 并行工具调用会同时挂起多个审批：追加而不是覆盖。
      setApprovals((prev) =>
        prev.some((item) => item.requestId === payload.requestId) ? prev : [...prev, payload],
      )
    })

    const offUsage = onEvent<UsagePayload>(EVENT_USAGE, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      setStreamContext(null)
      setUsage(payload)
    })

    const offTodos = onEvent<TodosPayload>(EVENT_TODOS, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      todoRevision.current++
      setTodos(
        (payload.items ?? []).map((item) => ({
          ...item,
          status: normalizeTodoStatus(item.status),
        })),
      )
    })

    return () => {
      offDelta()
      offUser()
      offTask()
      offSearch()
      offTool()
      offDone()
      offError()
      offGenerationWarning()
      offSummarize()
      offCompacting()
      offQueued()
      offRetry()
      offRetryOK()
      offAsk()
      offApproval()
      offApprovalClosed()
      offUsage()
      offTodos()
    }
  }, [sessionId, message, onFinished, resetTypewriter, startTypewriter, flushTypewriter, loadHistory, ensureStreamId, isLeadingTurn, reconnectHistory, applySearch])

  const handleScrollReady = useCallback((scroll: (index: number, align?: 'start' | 'end') => void) => {
    messageScrollRef.current = scroll
  }, [])

  const handleCurrentTurnChange = useCallback((turn: number) => {
    setTurnCursor((current) => current === turn ? current : turn)
  }, [])

  const handleAtBottomChange = useCallback((atBottom: boolean) => setPinned(atBottom), [])

  useEffect(() => {
    return () => { resetTypewriter() }
  }, [resetTypewriter])

  const scrollToBottom = useCallback(() => {
    setPinned(true)
    if (items.length > 0) messageScrollRef.current?.(items.length - 1, 'end')
  }, [items.length])

  /** 回传审批裁决；裁决一个少一个，失败则把它放回列表。 */
  const handleDecide = useCallback(
    (request: ApprovalPayload, approved: boolean, alwaysAllow: boolean, reason: string) => {
      const { requestId } = request
      restoringInteractions.current?.add(requestId)
      decidingApprovals.current.set(requestId, request)
      setApprovals(prev => prev.filter(item => item.requestId !== requestId))
      void backend
        .resolveApproval(requestId, approved, alwaysAllow, reason)
        .then(() => { decidingApprovals.current.delete(requestId) })
        .catch((err: unknown) => {
          if (decidingApprovals.current.delete(requestId)) {
            setApprovals(prev => prev.some(item => item.requestId === requestId) ? prev : [...prev, request])
          }
          message.error(actionError('提交审批结果失败', err))
        })
    },
    [message],
  )

  /** 等待提交成功再卸载卡片；失败时保留输入，也不会把已取消的提问加回来。 */
  const handleAnswer = useCallback(
    async (request: AskPayload, answer: string) => {
      try {
        await backend.resolveAsk(request.requestId, answer)
        restoringInteractions.current?.add(request.requestId)
        setAsks(prev => prev.filter(item => item.requestId !== request.requestId))
        if (request.restored) void loadHistory()
      } catch (err) {
        message.error(actionError('提交回答失败', err))
      }
    },
    [loadHistory, message],
  )

  /** 切换审批模式。 */
  const handleApprovalModeChange = useCallback(
    async (mode: string) => {
      try {
        await backend.setSessionApproval(sessionId, mode)
        onSessionChanged()
      } catch (err) {
        message.error(actionError('切换审批模式失败', err))
      }
    },
    [sessionId, onSessionChanged, message],
  )

  const nativeCodex = activeProvider?.protocol === 'codex-cli'
  const { importFiles, readingAttachments, dropTarget } = useAttachmentInput(sessionId, setDrafts, composer.reads, nativeCodex)
  const localSequence = useRef(0)

  const handleSend = useCallback(
    async (steer = false) => {
      if (!composer.ready || readingAttachments()) return
      const text = input.trim()
      // 允许只发附件。
      if (!text && drafts.length === 0) return

      // 普通发送忙时排队；组合键将新消息直接提交为引导，避免先发后调序的竞态。
      const pendingFiles = drafts
      const busy = running || pending > 0 || pendingUserIdsRef.current.length > 0
      scrollToBottom()
      const finishSend = beginSend()
      const localUserId = `user-${Date.now()}-${++localSequence.current}`
      // 记住这个占位 id：后端把用户消息落库后会推 agent:user 回来。
      // 注意：这里**不**先插本地气泡。排队期间消息只应出现在队列抽屉里，
      // 真正被消费（落库）后才由 agent:user 回执把它加进消息流。
      // 先插再“还原”会让同一条消息在抽屉与消息流各出现一次，
      // 而且位置在回执到达时跳一下。
      pendingUserIdsRef.current = [...pendingUserIdsRef.current, localUserId]
      // 兼容旧版回执；调序或编辑后的内容以新版回执为准。
      pendingUserDraftsRef.current.set(localUserId, {
        content: text,
        attachments: pendingFiles.map(draftToAttachment),
      })
      inputRef.current?.focus()

      const files = pendingFiles.map((item) => ({
        name: item.name,
        mimeType: item.mimeType,
        base64Data: item.dataUrl,
      }))

      try {
        if (steer && busy) {
          // 引导绑定当前执行；仅在需要独立开一轮时使用这条消息的授权快照。
          await backend.sendTrackedQueuedMessage(sessionId, text, '', localUserId, files, true, turnTools, steeringTarget.current?.runId)
        } else {
          await backend.sendTrackedMessage(sessionId, text, '', localUserId, files, turnTools)
        }
        finishSend(true)
        // 进入执行态：空闲时后端会立即开始，首条 delta 之前也要能看到停止按钮。
        // 忙时这次只是排队，不置 running（真正的开始信号来自 delta 或队列变化）。
        if (!running && pending === 0 && pendingUserIdsRef.current.includes(localUserId)) {
          liveRunRef.current = true
          setRunning(true)
          turnStartedAtRef.current = Date.now()
        }
      } catch (err) {
        // 这条没发出去：后端不会再推它的 agent:user，把占位 id 与草稿清掉即可。
        pendingUserIdsRef.current = pendingUserIdsRef.current.filter((id) => id !== localUserId)
        pendingUserDraftsRef.current.delete(localUserId)
        finishSend(false)
        message.error(actionError('发送失败', err))
      }
    },
    [input, drafts, sessionId, message, running, pending, turnTools, scrollToBottom, readingAttachments, beginSend, composer.ready],
  )

  const handleMoveQueued = useCallback(async (item: QueuedItem, direction: -1 | 1) => {
    if (!item.localId) return
    try {
      await backend.moveQueuedMessage(sessionId, item.localId, direction)
    } catch (err) {
      message.error(actionError('调整排队顺序失败', err))
    }
  }, [sessionId, message])

  /** 将等待项转为本轮引导，不取消当前工具。 */
  const handleSteerQueued = useCallback(
    async (item: QueuedItem) => {
      if (!item.localId) {
        message.warning('这条排队消息缺少标识，无法引导；可以等它自然执行')
        return
      }
      try {
        await backend.steerQueuedMessage(sessionId, item.localId, steeringTarget.current)
        message.success('已加入引导，当前工具完成后追加')
      } catch (err) {
        message.error(actionError('插入引导失败', err))
      }
    },
    [sessionId, message],
  )

  /** 取消一条尚未开始执行的排队消息。队列快照由后端重推，这里不改本地 state。 */
  const handleCancelQueued = useCallback(
    async (item: QueuedItem) => {
      if (!item.localId) {
        message.warning('这条排队消息缺少标识，无法取消')
        return
      }
      try {
        await backend.cancelQueuedMessage(sessionId, item.localId)
        pendingUserIdsRef.current = pendingUserIdsRef.current.filter((id) => id !== item.localId)
        pendingUserDraftsRef.current.delete(item.localId)
        message.success('已取消这条排队消息')
      } catch (err) {
        message.error(actionError('取消排队消息失败', err))
      }
    },
    [sessionId, message],
  )

  /** 打开排队消息编辑器。详情只在点开时按需取（快照不带附件 base64）。 */
  const handleEditQueued = useCallback((item: QueuedItem) => {
    if (!item.localId) {
      message.warning('这条排队消息缺少标识，无法编辑')
      return
    }
    setEditingQueued(item)
  }, [message])

  /** 移除一个待发送的附件。 */
  const removeDraft = useCallback((id: string) => {
    setDrafts((prev) => prev.filter((item) => item.id !== id))
  }, [])

  /**
   * 取消一次正在执行的工具调用。
   *
   * 与 handleStop 的区别：整轮停止会丢掉模型后面要说的话，
   * 这里只取消单次调用，不修改 running 与 streamId。Codex 仍由原生终端返回真实结果，
   * 以协议确认后的工具快照为准。
   */
  const handleCancelTool = useCallback(
    async (tool: ToolCallView) => {
      try {
        await backend.cancelToolCall(sessionId, tool.callId)
        return true
      } catch (err) {
        message.error(actionError('取消失败', err))
        return false
      }
    },
    [sessionId, message],
  )

  const stopCodexDialog = useRef<{ destroy: () => void } | null>(null)
  useLayoutEffect(() => () => {
    stopCodexDialog.current?.destroy()
    stopCodexDialog.current = null
  }, [sessionId])

  const handleStopCodexTurn = useCallback((turnId: string, callId: string) => {
    const seq = activeTurnUserSeqRef.current
    const stillActive = () => seq > 0 && seq === activeTurnUserSeqRef.current && !runEndedRef.current &&
      historyRef.current.items.some(item => item.role === 'assistant' && item.turnUserSeq === seq && (
        item.tools.some(tool => tool.callId === callId && tool.status === 'running' &&
          tool.codex?.turnId === turnId && tool.codex.action === 'stopTurn') ||
        item.searches?.some(record => record.id === callId && record.status === 'running' &&
          record.codex?.turnId === turnId && record.codex.action === 'stopTurn')
      ))
    if (!stillActive()) return
    stopCodexDialog.current?.destroy()
    const dialog = modal.confirm({
      title: '停止本轮对话？',
      content: '这项 Codex 操作不能单独取消。停止本轮会中断当前回复和本轮其他正在执行的工具，已完成的操作不会撤销。',
      okText: '停止本轮',
      okButtonProps: { danger: true },
      cancelText: '继续执行',
      onOk: async () => {
        if (stopCodexDialog.current !== dialog || !stillActive()) {
          message.warning('调用已结束或状态已变化，未停止当前回合')
          return
        }
        try {
          await backend.stopCodexTurn(sessionId, turnId, callId)
        } catch (err) {
          message.error(actionError('停止失败', err))
        }
      },
      afterClose: () => {
        if (stopCodexDialog.current === dialog) stopCodexDialog.current = null
      },
    })
    stopCodexDialog.current = dialog
  }, [sessionId, modal, message])

  const handleStop = useCallback(() => {
    // 停止请求本身不是终态：后端仍需终止工具、保存已生成内容并发布
    // agent:done。这里不提前改 running、气泡或交互卡片，避免停止失败、
    // 进程树仍在收尾时出现「界面空闲但后端仍在运行」的假状态。
    void backend.stopMessage(sessionId).then(() => {
      if (!running) {
        restoringInteractions.current?.add('restored')
        setAsks(prev => prev.filter(item => !item.restored))
      }
    }).catch((err: unknown) => {
      message.error(actionError('停止失败', err))
    })
  }, [sessionId, message, running])

  /**
   * 手动压缩：把历史摘要成一条系统消息，返回新的摘要边界。
   *
   * 压缩后这些轮次不再回放原文，因此不能再用「重新生成」。
   * 前端不自行改历史：摘要已落库，刷新消息列表才是真实状态。
   */
  const handleCompact = useCallback(async () => {
    if (running) {
      message.warning('当前正在执行，先停止再压缩')
      return
    }
    // 本地先亮起：后端事件要等连接建好才到，中间会有一段完全无反馈的空白。
    liveRunRef.current = true
    const native = activeProvider?.protocol === 'codex-cli'
    const provisional = { sessionId, manual: true, native, sync: !native && session.compactionSync, model: '', startedAt: Date.now(), runes: 0, finished: false }
    setCompacting(provisional)
    try {
      const result = await backend.compactSession(sessionId)
      setRetries([])
      if (result.native) {
        message.success('Codex 已压缩上下文，聊天记录已保留')
        void loadHistory()
      } else {
        message.success(`已压缩到第 ${result.summarizedUntil} 条消息，摘要 ${result.summaryRunes} 字`)
      }
      // 摘要事件负责回读。这里再覆盖一次会冲掉刚起跑的排队消息。
      setTurnCursor(0)
      onSessionChanged()
    } catch (err) {
      if (humanizeError(err) === '操作已取消') message.info('已停止手动压缩')
      else message.error(actionError('压缩历史失败', err))
    } finally {
      // RPC 已结束时即使桥丢了一条 finished，也不能卡在「执行中」。
      setCompacting((current) => current?.manual ? null : current)
    }
  }, [running, sessionId, session.compactionSync, activeProvider?.protocol, loadHistory, message, onSessionChanged])

  /** 清空会话的聊天记录与摘要，保留标题、工作目录与模型设置。 */
  const handleClear = useCallback(() => {
    if (running) {
      message.warning('当前正在执行，先停止再清空')
      return
    }
    modal.confirm({
      title: '清空聊天记录？',
      content: '本会话的消息与压缩摘要会被删除，不可恢复；标题、工作目录与模型设置保留。',
      okText: '清空',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          await backend.clearSessionMessages(sessionId)
          setRetries([])
          historyRequestRef.current.invalidate()
          historyLoadingRef.current = false
          loadingOlderRef.current = false
          setHistoryPhase('ready')
          setLoadingOlderMessages(false)
          // 清空 RPC 返回前，后端可能已接手在此期间入队的消息。
          void loadHistory()
          todoRevision.current++
          setTodos([])
          restoringInteractions.current?.add('restored')
          setAsks([])
          setTurnCursor(0)
          message.success('聊天记录已清空')
          onSessionChanged()
        } catch (err) {
          message.error(actionError('清空聊天记录失败', err))
        }
      },
    })
  }, [running, sessionId, message, modal, onSessionChanged, loadHistory])

  // 导航按用户提问计数；重做只替换最后一次执行的输出（可能是后台续跑）。
  const turns = useMemo(() => turnStarts(items), [items])
  const lastInput = useMemo(() => {
    for (let i = items.length - 1; i >= 0; i--) {
      if (isTurnInput(items[i].role)) return i
    }
    return -1
  }, [items])
  const question = items[lastInput]
  const canRegenerate = question && (lastInput < items.length - 1 || question.stopped || question.continued || Boolean(question.error))

  /** 按执行入口截断，保留同一展示轮中更早的回复。 */
  const handleRegenerate = useCallback(async () => {
    if (running) return
    if (!canRegenerate) {
      message.warning('最后一轮没有可重做的回答')
      return
    }
    liveRunRef.current = true
    runEndedRef.current = false
    setRunning(true)
    setRetries([])
    setPinned(true)
    setTab('chat')
    streamIdRef.current = ''
    streamIdsByUserSeqRef.current.clear()
    turnStartedAtByUserSeqRef.current.clear()
    activeTurnUserSeqRef.current = question.seq
    latestDoneSeqRef.current = Math.min(latestDoneSeqRef.current, question.seq - 1)
    resetTypewriter()
    setItems((prev) => [...prev.slice(0, lastInput), {
      ...prev[lastInput], steering: undefined, taskResults: prev[lastInput].taskResults?.filter(result => result.initial),
      tools: [], searches: undefined, stopped: false, continued: false, error: '',
    }])
    // 重跑是新一轮：耗时与停止标记都必须重置，否则会沿用上一轮的旧值。
    turnStartedAtRef.current = Date.now()
    try {
      await backend.regenerateMessage(sessionId, turnTools, question.id)
      restoringInteractions.current?.add('restored')
      setAsks(prev => prev.filter(item => !item.restored))
    } catch (err) {
      // 准备失败后队列可能已接手另一轮，不能把它一起停掉。
      if (activeTurnUserSeqRef.current === question.seq) {
        activeTurnUserSeqRef.current = 0
        setRunning(false)
        turnStartedAtRef.current = 0
      }
      // 后端拒绝时把历史重新拉一遍，避免界面与存储不一致。
      void loadHistory()
      message.error(actionError('重新生成失败', err))
    }
  }, [running, canRegenerate, lastInput, question, sessionId, message, resetTypewriter, loadHistory, turnTools])

  /** 记录用户对一条回复的评价；同一评价再点一次视为撤销。 */
  const handleFeedback = useCallback(
    (item: ChatItem, feedback: MessageFeedback) => {
      const previous = item.feedback
      setItems((prev) =>
        prev.map((it) => (it.id === item.id ? { ...it, feedback } : it)),
      )
      void backend.setMessageFeedback(item.id, feedback).catch((err: unknown) => {
        // 写库失败就把界面改回原值，不留下假的已评价状态。
        setItems((prev) =>
          prev.map((it) => (it.id === item.id ? { ...it, feedback: previous } : it)),
        )
        message.error(actionError('提交评价失败', err))
      })
    },
    [message],
  )

  /** 从某一轮分支出新会话，成功后直接切过去。 */
  const handleBranchRow = useCallback(
    async (turn: number, untilSeq: number) => {
      if (untilSeq <= 0) {
        message.warning('这一轮还没落库，暂时不能分支')
        return
      }
      try {
        const branch = await backend.branchSession(sessionId, untilSeq)
        message.success(`已从第 ${turn} 轮分支`)
        onSelectSession(branch.id)
      } catch (err) {
        message.error(actionError('分支失败', err))
      }
    },
    [sessionId, message, onSelectSession],
  )

  /** 删除一整轮（提问 + 全部回复）；二次确认后重新拉取历史，不在本地拼接。 */
  const handleDeleteMessage = useCallback(
    (item: ChatItem) => {
      if (running) {
        message.warning('这一轮还在生成，请先停止再删除')
        return
      }
      if (item.seq <= 0) {
        message.warning('这条消息还没落库，暂时不能删除')
        return
      }
      modal.confirm({
        title: '删除这一轮？',
        content: '这一轮的提问与全部回复（含工具调用记录）会一并删除，且不可恢复。',
        okText: '删除',
        okButtonProps: { danger: true },
        cancelText: '取消',
        onOk: async () => {
          try {
            await backend.deleteMessage(sessionId, item.id)
            if (item.seq >= question.seq) {
              restoringInteractions.current?.add('restored')
              setAsks(prev => prev.filter(item => !item.restored))
            }
            // 删除会影响工具消息配对与轮次编号，必须回读真实历史。
            await loadHistory()
            message.success('已删除')
          } catch (err) {
            message.error(actionError('删除消息失败', err))
          }
        },
      })
    },
    [running, sessionId, message, modal, loadHistory, question],
  )

  const requestDownload = useDownload()
  const handleExport = useCallback(() => {
    requestDownload(sessionMarkdownDownload(sessionId))
  }, [requestDownload, sessionId])

  /** 打开模型弹层并高亮指定分区；不带分区就是普通打开。 */
  const openPicker = useCallback((section: PickerSection) => {
    setPickerFocus(section)
    setPickerOpen(true)
  }, [])

  // 受控文本更新后再设光标，避免在句中插入时光标跳到末尾。
  useLayoutEffect(() => {
    const caret = completionCaret.current
    if (caret === null) return
    completionCaret.current = null
    inputRef.current?.focus()
    inputRef.current?.setSelectionRange(caret, caret)
  }, [input, completion])

  /** 斜杠命令：先替换文本，再执行对应动作。 */
  const handlePickSlash = useCallback(
    (command: SlashCommand) => {
      const state = completion
      if (state) {
        // 命令本身不留在输入框里：它不是要发给模型的内容。
        const [start, end] = completionRange(state)
        setInput((prev) => prev.slice(0, start) + prev.slice(end))
        setCompletion(null)
      }
      switch (command.name) {
        case 'model':
          openPicker('model')
          break
        case 'mode':
          openPicker('approval')
          break
        case 'reasoning':
          openPicker('reasoning')
          break
        case 'compact':
          void handleCompact()
          break
        case 'new':
          onCreateSession()
          break
        case 'export':
          handleExport()
          break
        case 'regenerate':
          void handleRegenerate()
          break
        case 'settings':
          onOpenSettings()
          break
        case 'search':
          onOpenPalette()
          break
      }
      inputRef.current?.focus()
    },
    [
      completion,
      handleCompact,
      handleExport,
      handleRegenerate,
      onOpenPalette,
      onOpenSettings,
      onCreateSession,
    ],
  )

  /** 文件引用：把 `@关键词` 换成 `@相对路径`，便于模型自己读文件。 */
  const handlePickFile = useCallback(
    (entry: { path: string; isDir: boolean }) => {
      if (completion?.kind !== 'file') return
      const [start, end] = completionRange(completion)
      const keyword = entry.path + (entry.isDir ? '/' : '')
      const inserted = `@${keyword}${entry.isDir ? '' : ' '}`
      completionCaret.current = start + inserted.length
      setInput((prev) => prev.slice(0, start) + inserted + prev.slice(end))
      // 程序写入不会触发 onChange：选中目录时主动转入下一层。
      setCompletion(entry.isDir ? { kind: 'file', start, keyword } : null)
    },
    [completion],
  )

  // 只插入相对路径，不自动发送、不把预览内容塞进对话。
  function referenceFile(path: string) {
    const start = inputRef.current?.selectionStart ?? input.length
    const end = inputRef.current?.selectionEnd ?? start
    const prefix = input.slice(0, start)
    const inserted = `${/\S$/.test(prefix) ? ' ' : ''}@${path} `
    referenceCaret.current = start + inserted.length
    setInput(prefix + inserted + input.slice(end))
    setCompletion(null)
    setFilesOpen(false)
  }

  const handleSuggestion = (text: string) => {
    if (onSuggest) {
      onSuggest(text)
      return
    }
    setInput(text)
    inputRef.current?.focus()
  }

  // 切换会话或连续点击时，过期的路径检查不能再打开目录或覆盖预览。
  useLayoutEffect(() => {
    const requests = pathRequestRef.current
    return () => { requests.invalidate() }
  }, [sessionId])

  const handleOpenPath = useCallback(async (path: string, line?: number) => {
    const requests = pathRequestRef.current
    const request = requests.begin()
    try {
      const info = await backend.workspacePathInfo(sessionId, path)
      if (!requests.isCurrent(request)) return
      if (!info.exists) {
        void message.info('引用的文件或目录不存在或不可访问')
        return
      }
      if (!info.isDir && previewKind(path) === 'image') {
        const image = await workspaceImage(sessionId, path).read(info)
        if (requests.isCurrent(request)) setPreviewPath({ path, line: 0, image })
        return
      }
      if (isWeb) {
        if (info.isDir) void message.info('目录仅支持在桌面端打开')
        else setPreviewPath({ path, line: line ?? 0 })
        return
      }
      const initial = info.isDir ? null : await desktopLinkPreview(sessionId, path, info.size)
      if (!requests.isCurrent(request)) return
      if (initial) setPreviewPath({ path, line: line ?? 0, initial })
      else await backend.revealWorkspace(sessionId, path)
    } catch (err) {
      if (requests.isCurrent(request)) message.error(actionError('打开资源失败', err))
    }
  }, [message, sessionId])

  const hasDraft = composer.ready && (input.trim().length > 0 || drafts.length > 0)
  const canSend = hasDraft && !running
  const showEmpty = !loading && items.length === 0
  const totalTurns = earlierTurns + turns.length
  const currentTurn = turnCursor > 0 ? Math.min(turnCursor, totalTurns) : totalTurns

  // 把实时状态上报给外层：待办、运行中、会话累计用量。
  useEffect(() => {
    if (!onContext) return
    onContext({
      persistent: persistentMode ? { sessionId, clock: persistent } : undefined,
      subagents: subagentLinks,
      openSubagent,
      todos,
      running,
      promptTokens: usage?.totalPromptTokens ?? 0,
      completionTokens: usage?.totalCompletionTokens ?? 0,
      modelContextWindow: usage?.modelContextWindow,
      cachedTokens: usage?.totalCachedTokens,
      reasoningTokens: usage?.reasoningTokens,
      contextUsed: streamContext ?? usage?.contextUsed ?? session.contextUsed,
    })
  }, [onContext, subagentLinks, openSubagent, todos, running, persistentMode, persistent, usage, streamContext, session.contextUsed, sessionId])

  /** 跳到指定轮：滚到该轮用户消息的位置，切换回对话视图。 */
  const jumpToTurn = useCallback(async (turn: number) => {
    setTurnCursor(turn)
    setPinned(false)
    setTab('chat')
    const needsHistory = turn <= historyRef.current.earlierTurns
    if (needsHistory && !await loadOlderMessages()) return
    const jump = () => {
      const current = historyRef.current
      const index = turnStarts(current.items)[turn - current.earlierTurns - 1]
      if (index !== undefined) messageScrollRef.current?.(index, 'start')
    }
    if (needsHistory || tab !== 'chat') window.requestAnimationFrame(jump)
    else jump()
  }, [loadOlderMessages, tab])

  /**
   * 待办跳转：找到正文提到这一项的最后一轮并滚过去。
   *
   * 待办本身不带轮次号，因此只能按文本匹配定位；都匹配不上时退到最后一轮，
   * 而不是静默无反应——用户点了就必须有可见的位移。
   */
  const jumpToTodo = useCallback(
    (item: TodoPayloadItem) => {
      setTab('chat')
      const needles = [item.activeForm, item.content].filter(Boolean)
      let target = -1
      items.forEach((entry, index) => {
        if (!entry.content) return
        if (needles.some((needle) => entry.content.includes(needle))) {
          target = index
        }
      })
      window.setTimeout(() => {
        const index = target >= 0 ? target : items.length - 1
        if (index >= 0) messageScrollRef.current?.(index, target >= 0 ? 'start' : 'end')
      }, 0)
    },
    [items],
  )

  return (
    <div className="main-pane" style={{ position: 'relative' }}>
      {/* 顶部：会话标题 + 视图切换 + 模型/审批选择器 */}
      <div className="chat-head">
        <span className="chat-head-title" title={session.title || '未命名'}>
          {session.title || '未命名'}
        </span>
        <Segmented
          size="small"
          value={tab}
          onChange={(value) => setTab(value as ChatTab)}
          options={[
            { label: '对话', value: 'chat' },
            { label: '轨迹', value: 'trace' },
          ]}
        />
        {turns.length > 0 ? (
          <span className="chat-turn-nav">
            <button
              type="button"
              className="icon-btn"
              disabled={currentTurn <= 1 || loading || loadingOlderMessages}
              title="上一轮"
              onClick={() => void jumpToTurn(Math.max(currentTurn - 1, 1))}
            >
              ‹
            </button>
            <span className="chat-turn-label">
              第 {currentTurn} / {totalTurns} 轮
            </span>
            <button
              type="button"
              className="icon-btn"
              disabled={currentTurn >= totalTurns || loading || loadingOlderMessages}
              title="下一轮"
              onClick={() => void jumpToTurn(Math.min(currentTurn + 1, totalTurns))}
            >
              ›
            </button>
          </span>
        ) : null}
        <div className="chat-head-actions">
          <Tooltip title="浏览本会话文件">
            <button
              type="button"
              className="composer-icon-btn"
              onClick={() => setFilesOpen(true)}
            >
              <FolderOutlined />
            </button>
          </Tooltip>
          <Tooltip title="导出为 Markdown">
            <button type="button" className="composer-icon-btn" aria-label="导出为 Markdown" onClick={handleExport}>
              <ExportOutlined />
            </button>
          </Tooltip>
          <Tooltip title="清空本会话聊天记录">
            <button type="button" className="composer-icon-btn" onClick={handleClear}>
              <ClearOutlined />
            </button>
          </Tooltip>
          <ModelPicker
            sessionId={sessionId}
            providers={providers}
            approval={session.approval}
            disabled={running}
            onSessionChanged={onSessionChanged}
            onApprovalChange={(mode) => void handleApprovalModeChange(mode)}
            open={pickerOpen}
            onOpenChange={(next) => {
              setPickerOpen(next)
              // 关闭时清掉高亮，下次普通打开不能还带着上次的命令痕迹。
              if (!next) setPickerFocus(undefined)
            }}
            focus={pickerFocus}
          />
        </div>
      </div>

      {/* 切到轨迹时只遮住对话，保留阅读位置和已展开的工具。 */}
      <div className="chat-views">
        <div className="thread" style={{ visibility: tab === 'trace' ? 'hidden' : 'visible' }}>
          {historyPhase === 'opening' || (loading && items.length === 0) ? (
            <div style={{ textAlign: 'center', marginTop: 60, color: 'var(--text-muted)' }}>
              正在加载…
            </div>
          ) : showEmpty ? (
            <div className="empty-state">
              <div className="empty-title">开始一段新对话</div>
              <div style={{ fontSize: 12.5 }}>
                助手可以读写工作区文件、搜索代码、执行命令，每一步都会先问你
              </div>
              <div className="suggestion-grid">
                {SUGGESTIONS.map((text) => (
                  <button
                    key={text}
                    type="button"
                    className="suggestion"
                    onClick={() => handleSuggestion(text)}
                  >
                    <BulbOutlined style={{ marginRight: 6, color: 'var(--text-muted)' }} />
                    {text}
                  </button>
                ))}
              </div>
            </div>
          ) : (
            <MessageList
              items={items}
              commands={commands}
              pendingTasks={pendingTasks}
              subagents={subagents}
              subagentFocus={subagentFocus}
              earlierTurns={earlierTurns}
              hasOlderMessages={hasOlderMessages}
              loadingOlderMessages={loadingOlderMessages}
              onLoadOlder={loadOlderMessages}
              onRegenerate={handleRegenerate}
              onFeedback={handleFeedback}
              onBranch={handleBranchRow}
              onDelete={handleDeleteMessage}
              onCancelTool={handleCancelTool}
              onStopCodexTurn={handleStopCodexTurn}
              onOpenPath={handleOpenPath}
              sessionId={sessionId}
              onScrollReady={handleScrollReady}
              onCurrentTurnChange={handleCurrentTurnChange}
              pinned={pinned}
              onAtBottomChange={handleAtBottomChange}
            />
          )}
          {running && !compacting ? (
            <div
              className="thread-inner"
              style={{ paddingTop: 0, paddingBottom: 10, color: 'var(--text-muted)', fontSize: 11.5 }}
            >
              <span>正在生成…</span>
            </div>
          ) : null}
        </div>

        {tab === 'trace' && (
          <TracePanel items={items} earlierTurns={earlierTurns} hasOlderMessages={hasOlderMessages}
            loadingOlderMessages={loadingOlderMessages} onLoadOlder={loadOlderMessages} />
        )}
      </div>
      {tab === 'chat' && items.length > 0 && !pinned ? (
        <button type="button" className="scroll-bottom" title="回到底部" onClick={scrollToBottom}>
          <ArrowDownOutlined /> {hasNewContent ? '有新内容' : '回到底部'}
        </button>
      ) : null}

      {tab === 'chat' && <TodoPanel items={todos} onJump={jumpToTodo} />}

      {compacting ? <CompactionStatus progress={compacting} /> : null}

      {/* 排队与提问都是可展开的抽屉：不抢输入区，多重提问也能同时存在。 */}
      <QueueDrawer
        sessionId={sessionId}
        items={queued}
        onSteer={handleSteerQueued}
        onMove={handleMoveQueued}
        onEdit={handleEditQueued}
        onCancel={handleCancelQueued}
      />
      <QueuedEditor
        sessionId={sessionId}
        codex={nativeCodex}
        item={editingQueued}
        onClose={() => setEditingQueued(null)}
        onSaved={() => {
          setEditingQueued(null)
          message.success('已更新这条排队消息')
        }}
      />
      <AskDrawer asks={asks} onAnswer={handleAnswer} />
      <ApprovalDrawer approvals={approvals} onDecide={handleDecide} />

      {/* 重试抽屉：必须紧贴输入区上方而不是消息流末尾。
          消息很长时那个位置在视野外，用户就看不到「正在重试」，
          只能感觉界面卡住然后突然报错。
          只在「本轮正在重试」时出现，成功后销毁。 */}
      {retries?.length ? <RetryDrawer items={retries} active={running} /> : null}

      {/* 输入区不再被审批卡替换：审批可能多个并存，放在抽屉里
          既不遮挡上下文，也不会让用户以为必须先裁决才能输入。 */}
      {composer.error && <div role="alert" className="msg-error">
        {composer.error} <button type="button" onClick={() => void composer.retry()}>重试</button>
        {composer.ready && <button type="button" onClick={() => modal.confirm({
          title: '重新载入已保存的草稿？', content: '将替换本窗口尚未保存的文字和附件，请先备份需要保留的内容。',
          okText: '重新载入', cancelText: '取消', onOk: composer.reload,
        })}>重新载入</button>}
      </div>}
      {composer.missing.length > 0 && <div role="alert" className="msg-error">
        草稿附件缺失：{composer.missing.join('、')}。请恢复文件后重试，或移除缺失的附件继续编辑。
        <button type="button" onClick={() => void composer.retry()}>重试</button>
        <button type="button" onClick={composer.keepAvailable}>仅保留可用内容</button>
      </div>}
      {failedDraft && (
        <div className="status-bar">
          <span>上一条发送失败，附件 {failedDraft.drafts.length} 个</span>
          <button type="button" className="stop-btn" disabled={!composer.ready || Boolean(input || drafts.length)}
            title="输入框为空时可恢复" onClick={() => {
              setInput(failedDraft.input)
              setDrafts(failedDraft.drafts)
              setFailedDraft(null)
            }}>恢复草稿</button>
          <button type="button" className="stop-btn" onClick={() => setFailedDraft(null)}>忽略</button>
        </div>
      )}
      <div className="composer-wrap">
          {completion ? (
            <ComposerCompletion
              key={completion.kind}
              ref={completionRef}
              state={completion}
              sessionId={sessionId}
              onPickSlash={handlePickSlash}
              onPickFile={handlePickFile}
              onClose={() => setCompletion(null)}
            />
          ) : null}
          <MessageComposer
            inputRef={inputRef}
            readOnly={!composer.ready}
            drafts={composer.ready ? drafts : []}
            onRemove={removeDraft}
            dropHandlers={dropTarget(composer.ready)}
            importFiles={composer.ready ? importFiles : undefined}
            hideAttachment={running}
            value={input}
            onChange={e => {
              setInput(e.target.value)
              const caret = e.target.selectionStart ?? e.target.value.length
              setCompletion(detectCompletion(e.target.value, caret, completion))
            }}
            onBlur={() => { setCompletion(null); void composer.flush() }}
            onSelect={e => {
              if (!completion) return
              const { selectionStart, selectionEnd } = e.currentTarget
              if (selectionStart !== selectionEnd || selectionStart !== completionRange(completion)[1]) {
                setCompletion(null)
              }
            }}
            placeholder={nativeCodex ? '发消息，/ 命令，@ 引用文件，可粘贴图片、音频和其他文件' : '发消息，/ 命令，@ 引用文件，可粘贴图片、音视频和其他文件'}
            onCompletionKey={key => completionRef.current?.handleKey(key)}
            onEnter={steer => { setCompletion(null); void handleSend(steer) }}
            hint={running
              ? pending > 0
                ? `正在执行 · 已排队 ${pending} 条 · ⌘/Ctrl+Enter 引导`
                : 'Enter 排队 · ⌘/Ctrl+Enter 引导'
              : 'Shift+Enter 换行 · / 命令 · @ 文件 · 可粘贴或拖入附件'}
            tools={<NativeToolsButton key={session.modelId} available={availableTools} enabled={enabledTools}
              saving={pendingTools !== undefined} running={running}
              deepSeek={activeProvider?.protocol === 'deepseek-responses'}
              reasoning={session.reasoning || activeModel?.reasoning || ''}
              onChange={tools => onNativeToolsChange(session, tools)} />}
          >
            {!running && asks.some(item => item.restored) && (
              <button type="button" className="stop-btn" onClick={handleStop}><StopOutlined /> 取消问答</button>
            )}
            {!running && canRegenerate && <Tooltip title="重新生成上一轮回答">
              <button type="button" className="composer-icon-btn" onClick={() => void handleRegenerate()}>
                <RedoOutlined />
              </button>
            </Tooltip>}
            {composer.ready && polishModel && <PolishButton key={polishModel.id} sessionId={sessionId} modelId={polishModel.id}
              codex={providers.find(p => p.id === polishModel.providerId)?.protocol === 'codex-cli'}
              modelLabel={polishModel.label || polishModel.name} text={input} files={drafts} reading={readingAttachments}
              apply={(next, attachments) => { composer.replace(next, attachments); setCompletion(null); inputRef.current?.focus() }} />}
            {running ? <>
              <Tooltip title="排到队尾：当前回合结束后依次发送">
                <button type="button" className="stop-btn" disabled={!hasDraft} onClick={() => void handleSend()}>
                  <PlusOutlined /> 排队
                </button>
              </Tooltip>
              <button type="button" className="stop-btn" onClick={handleStop}>
                <StopOutlined /> 停止
              </button>
            </> : <ComposerSendButton disabled={!canSend} onClick={() => void handleSend()} />}
          </MessageComposer>
      </div>

      <Drawer
        title="本会话文件"
        placement="right"
        width={720}
        open={filesOpen}
        onClose={() => setFilesOpen(false)}
        afterOpenChange={(open) => {
          const caret = referenceCaret.current
          if (open || caret === null) return
          referenceCaret.current = null
          inputRef.current?.focus()
          inputRef.current?.setSelectionRange(caret, caret)
        }}
        styles={{ body: { padding: 0, display: 'flex', minHeight: 0 } }}
      >
        <SessionFiles sessionId={sessionId} open={filesOpen} onReference={referenceFile} />
      </Drawer>
      {/* 预览必须单独挂在 Drawer 之外：Drawer 关闭时不会挂载子节点，
          放在里面会让「点击正文路径」永远打不开弹层（这正是真实报障）。 */}
      {previewPath?.image ? <WorkspaceImage mode="link" sessionId={sessionId} path={previewPath.path}
        src={previewPath.image} alt={previewPath.path} visible onVisibleChange={open => { if (!open) setPreviewPath(null) }}
        onError={() => {
          workspaceImage(sessionId, previewPath.path).invalidate()
          setPreviewPath(null)
          message.error(actionError('图片预览失败', '浏览器无法解码此图片'))
        }} /> : <FilePreview
        path={previewPath?.path ?? null}
        initial={previewPath?.initial}
        line={previewPath?.line}
        sessionId={sessionId}
        onClose={() => setPreviewPath(null)}
      />}
    </div>
  )
}

/**
 * 把落库的工具结果正文折成界面状态。
 *
 * 停止 / 单次取消 / 工具自身失败都带有固定前缀，历史回放靠它还原结局：
 * 没有这段判定，重启一次后失败的调用会被画成「完成」。
 */
function toolStatusOfResult(content: string): ToolStatus {
  if (content.startsWith(INTERRUPTED_TOOL_RESULT)) return 'interrupted'
  if (content.startsWith(CANCELLED_TOOL_RESULT)) return 'cancelled'
  if (content.startsWith(DENIED_TOOL_RESULT)) return 'denied'
  if (content.startsWith(TOOL_FAILURE_RESULT)) return 'error'
  return 'ok'
}

function replyBoundary(reply?: ChatItem): SteeringInput['before'] {
  return {
    content: reply?.content.length ?? 0,
    reasoning: reply?.reasoning.length ?? 0,
    tools: reply?.tools.length ?? 0,
    searches: reply?.searches?.length ?? 0,
  }
}

function receiveSteering(items: ChatItem[], payload: UserPayload, createdAt: number): ChatItem[] {
  const owner = items.find(it => isTurnInput(it.role) && it.seq === payload.inTurnSeq)
  if (owner?.steering?.some(input => input.id === payload.messageId)) return items
  const reply = items.find(it => it.role === 'assistant' && it.turnUserSeq === payload.inTurnSeq)
  // 开屏时轮首还在查询中，旧片段会随已提交的引导一起读回，只保留之后的增量。
  if (!owner) return reply && !payload.steeringBefore ? items.map(it => it === reply
    ? { ...it, content: '', reasoning: '', fullPreview: false } : it) : items
  const prior = owner.steering?.[owner.steering.length - 1]?.before
  const confirmed = payload.preceding
  const completed = reply && confirmed ? {
    ...reply,
    content: reply.content.slice(0, prior?.content ?? 0) + confirmed.content,
    reasoning: reply.reasoning.slice(0, prior?.reasoning ?? 0) + confirmed.reasoning,
  } : reply
  const input: SteeringInput = {
    id: payload.messageId, seq: payload.seq, createdAt, content: payload.content ?? '',
    scheduleSources: payload.scheduleSources,
    attachments: payload.attachments ?? [], before: payload.steeringBefore ?? replyBoundary(completed),
  }
  return items.map(it => {
    if (it === owner) return addSteering(it, [input])
    return it === reply && completed ? completed : it
  })
}

// 已封口的段以历史为准。只合并同一引导后的在途文字，不能用整轮前缀判断：
// 两次模型请求完全可能以相同的字句开头。
function mergeStreamText(saved: ChatItem, live: ChatItem, stored?: SteeringInput[], current?: SteeringInput[]) {
  // 有版本的快照和重试撤回包含完整轮次；无版本的替换仅覆盖本地预览，仍需合并持久段。
  const cut = stored?.[stored.length - 1]
  if (live.fullPreview) return { content: live.content, reasoning: live.reasoning }
  const local = cut && current?.find(input => input.id === cut.id)
  function merge(key: 'content' | 'reasoning') {
    const offset = cut?.before[key] ?? 0
    const prefix = saved[key].slice(0, offset)
    const persisted = saved[key].slice(offset)
    const incoming = live[key].slice(local?.before[key] ?? 0)
    if (incoming.startsWith(persisted)) return prefix + incoming
    if (persisted.startsWith(incoming)) return saved[key]
    return cut ? saved[key] + incoming : joinParagraphs(saved[key], incoming)
  }
  return { content: merge('content'), reasoning: merge('reasoning') }
}

function addSteering(owner: ChatItem, inputs: SteeringInput[]): ChatItem {
  const unique = new Map(owner.steering?.map(input => [input.id, input]))
  for (const input of inputs) unique.set(input.id, input)
  return { ...owner, steering: [...unique.values()].sort((a, b) => a.seq - b.seq) }
}

/** 把持久化消息组装成界面项：一轮模型输出只占一个气泡，工具结果按 id 回填。 */
function groupHistory(history: Message[], activeUserSeq = 0): ChatItem[] {
  const items: ChatItem[] = []
  let ownerSeq = 0
  // 引导的分界、回执、replace 和 done 都基于模型原文。回放同一轮时也不在模型请求
  // 之间另插空行，否则会改变片段内容和后续分界。普通历史仍用原来的段落格式。
  const rawTurns = new Set<number>()
  for (const msg of history) {
    if (isTurnInput(msg.role)) ownerSeq = msg.seq
    if (msg.role === 'steer') rawTurns.add(ownerSeq)
  }
  let turnUserSeq = 0
  // toolCallId → 该调用在 items 中的落点，用于回填工具结果。
  const pending = new Map<string, { itemIndex: number; toolIndex: number }>()
  // 当前轮助手气泡在 items 中的下标；-1 表示还没有。
  // 一轮会落多行（助手发起调用 → 工具结果 → 助手最终回答），
  // 它们必须合成一个气泡，否则删除时看起来只删掉了一段。
  let bubbleIndex = -1
  let inputIndex = -1
  const nativeCounts = new Map<number, number>()

  for (const msg of history) {
    if (msg.role === 'steer' && inputIndex >= 0) {
      const owner = items[inputIndex]
      owner.steering ??= []
      owner.steering.push({ id: msg.id, seq: msg.seq, content: msg.content, createdAt: msg.createdAt,
        scheduleSources: msg.scheduleSources,
        attachments: msg.attachments ?? [], before: msg.steeringBefore ?? replyBoundary(items[bubbleIndex]) })
      continue
    }
    if (msg.role === 'task_result' && msg.task && inputIndex >= 0) {
      const owner = items[inputIndex]
      owner.taskResults ??= []
      owner.taskResults.push({ id: msg.id, seq: msg.seq, task: msg.task, content: msg.content, initial: owner.role === 'task' && bubbleIndex < 0 })
      continue
    }
    if (isTurnInput(msg.role)) {
      inputIndex = items.length
      bubbleIndex = -1
      pending.clear()
      turnUserSeq = msg.seq
      items.push({
        id: msg.id,
        seq: msg.seq,
        searches: msg.searches,
        role: msg.role,
        task: msg.task,
        scheduleSources: msg.scheduleSources,
        content: msg.content,
        reasoning: '',
        tools: (msg.nativeItems ?? []).map(tool => historyTool(toolCallView(tool), msg.seq === activeUserSeq)),
        attachments: (msg.attachments ?? []).map((item) => ({
          id: item.id,
          name: item.name,
          mimeType: item.mimeType,
          path: item.path,
          bytes: item.bytes,
        })),
        pending: false,
        error: msg.error ? humanizeError(msg.error, '这一轮执行失败了') : '',
        createdAt: msg.createdAt,
        promptTokens: msg.promptTokens,
        completionTokens: msg.completionTokens,
        feedback: '',
        durationMs: 0,
        stopped: Boolean(msg.stopped),
        continued: Boolean(msg.continued),
      })
      continue
    }

    if (msg.role === 'tool') {
      const target = pending.get(msg.toolCallId)
      if (!target) {
        // 找不到配对的调用结果单独成行，避免信息丢失；
        // 断开的行之后不能再往旧气泡里追加，否则展示顺序会错位。
        bubbleIndex = -1
        items.push({
          id: msg.id,
          seq: msg.seq,
          role: 'assistant',
          turnUserSeq,
          content: '',
          reasoning: '',
          tools: [
            {
              callId: msg.toolCallId,
              index: 0,
              name: msg.toolName || '工具',
              arguments: '',
              // 失败文本已回传给模型、也落库了，但界面上只放在「错误」区：
              // 两处显示同一句话只会增噪。
              content: toolStatusOfResult(msg.content) === 'error' ? '' : msg.content,
              status: toolStatusOfResult(msg.content),
              durationMs: 0,
              error: toolStatusOfResult(msg.content) === 'error' ? msg.content : '',
            },
          ],
          attachments: [],
          pending: false,
          error: '',
          createdAt: msg.createdAt,
          promptTokens: 0,
          completionTokens: 0,
          feedback: '',
          durationMs: 0,
          stopped: false,
          continued: false,
        })
        continue
      }
      const item = items[target.itemIndex]
      const tools = item.tools.map((tool, i) => {
        if (i !== target.toolIndex) return tool
        const status = toolStatusOfResult(msg.content)
        return {
          ...resumeTool(tool),
          content: status === 'error' ? '' : msg.content,
          error: status === 'error' ? msg.content : tool.error,
          // 后端为中止的回合补写了占位结果：它不是真实输出，
          // 历史回放时必须仍然显示「已中断」而不是「完成」。
          // 单次取消同理：取消文案也落库了，回放时要显示「已取消」，
          // 否则重启一次，被取消的工具看上去就执行成功了。
          // 工具自身失败也落库了（失败文本回传给模型），同样要还原成「失败」。
          status,
        }
      })
      items[target.itemIndex] = { ...item, tools }
      pending.delete(msg.toolCallId)
      continue
    }

    // assistant
    // Native items live on the input even if the turn stopped before producing
    // text. Move them once to the grouped reply, never into the tool-call map.
    const owner = bubbleIndex < 0 ? items[inputIndex] : undefined
    const native = owner?.tools ?? []
    const baseIndex = bubbleIndex >= 0 ? items[bubbleIndex].tools.length : native.length
    const tools: ToolCallView[] = (msg.toolCalls ?? []).map((call, offset) => {
      const index = baseIndex + offset
      pending.set(call.id, { itemIndex: bubbleIndex >= 0 ? bubbleIndex : items.length, toolIndex: index })
      return historyTool({
        callId: call.id,
        index,
        name: call.name,
        arguments: call.arguments,
        content: '',
        status: 'running',
        durationMs: 0,
        error: '',
      }, activeUserSeq > 0 && turnUserSeq === activeUserSeq)
    })

    if (bubbleIndex >= 0) {
      // 同一轮的后续段落：并入已有气泡，序号取最后一条（它是分支与删除的边界）。
      const prev = items[bubbleIndex]
      items[bubbleIndex] = {
        ...prev,
        id: msg.id,
        seq: msg.seq,
        content: rawTurns.has(turnUserSeq) ? prev.content + msg.content : joinParagraphs(prev.content, msg.content),
        reasoning: rawTurns.has(turnUserSeq) ? prev.reasoning + (msg.reasoning || '') : joinParagraphs(prev.reasoning, msg.reasoning || ''),
        tools: [...prev.tools, ...tools],
        searches: msg.searches ?? prev.searches,
        promptTokens: prev.promptTokens + msg.promptTokens,
        completionTokens: prev.completionTokens + msg.completionTokens,
        feedback: normalizeFeedback(msg.feedback) || prev.feedback,
        // 失败文案落在该轮最后一条助手行上；前面的段落没有值，
        // 因此不能拿空串把它覆盖成「没失败」。
        error: msg.error ? humanizeError(msg.error, '这一轮执行失败了') : prev.error,
        stopped: msg.stopped || prev.stopped,
        continued: msg.continued || prev.continued,
      }
      continue
    }

    bubbleIndex = items.length
    if (native.length) nativeCounts.set(bubbleIndex, native.length)
    items.push({
      id: msg.id,
      seq: msg.seq,
      role: 'assistant',
      turnUserSeq,
      content: msg.content,
      reasoning: msg.reasoning || '',
      searches: msg.searches,
      tools: [...native, ...tools],
      attachments: [],
      pending: false,
      createdAt: msg.createdAt,
      promptTokens: msg.promptTokens + (owner?.promptTokens ?? 0),
      completionTokens: msg.completionTokens + (owner?.completionTokens ?? 0),
      feedback: normalizeFeedback(msg.feedback),
      // 历史消息没有 recorded 耗时：从相邻时间戳推算会引入噪声，直接置 0。
      durationMs: 0,
      // 停止是数据库事实：由后端随消息写入，回放时直接读回，
      // 不能靠 done 事件或本地变量——两者都活不过面板重挂载。
      stopped: msg.stopped || false,
      // 失败同理：只靠 done 事件的 payload.error 会丢在重挂载里，
      // 切回会话后那一轮会被画成「完成」（用户实际报障）。
      error: msg.error ? humanizeError(msg.error, '这一轮执行失败了') : '',
      continued: msg.continued || false,
    })
    if (owner) {
      owner.tools = []
      owner.promptTokens = owner.completionTokens = 0
    }
  }

  // 结果按 callId 回填完毕后，才将轮首的原生卡插回它们在全部调用中的位置。
  // 这样普通工具不会被后续原生卡挤到下一条引导之后。
  for (const [index, count] of nativeCounts) {
    const tools = items[index].tools
    if (tools.length === count) continue
    const native = tools.splice(0, count)
    for (const card of native) tools.splice(card.index, 0, card)
  }

  // Codex 先于助手文字发出工具卡。切回来时即使还没有助手行，也要接回同一个流气泡。
  const owner = items[inputIndex]
  if (activeUserSeq > 0 && owner?.seq === activeUserSeq && bubbleIndex < 0 && owner.tools.length > 0) {
    return attachStream(items, `stream-native-${owner.id}`, activeUserSeq)
  }
  return items
}

/** 拼接同一轮内的多段文本：空串不引入多余空行。 */
function joinParagraphs(prev: string, next: string): string {
  if (!next) return prev
  if (!prev) return next
  return `${prev}\n\n${next}`
}

/** 按数据库 seq 插入已确认消息，保留尚未落库的流式项相对位置。 */
function insertBySeq(items: ChatItem[], item: ChatItem): ChatItem[] {
  return sortBySeq([...items.filter((current) => current.id !== item.id), item])
}

function sortBySeq(items: ChatItem[]): ChatItem[] {
  const order = (candidate: ChatItem) => candidate.seq > 0
    ? candidate.seq
    : candidate.role === 'assistant' && candidate.turnUserSeq
      ? candidate.turnUserSeq + 0.5
      : Number.POSITIVE_INFINITY
  return [...items].sort((left, right) => order(left) - order(right))
}

/** 后端返回的待办状态是字符串，归一化成界面联合类型；未知值按 pending 处理。 */
function normalizeTodoStatus(status: string): 'pending' | 'in_progress' | 'completed' {
  if (status === 'completed' || status === 'in_progress') {
    return status
  }
  return 'pending'
}

/** 后端评价字段是字符串，只接受 good / bad，其余一律按未评价处理。 */
function normalizeFeedback(feedback: string): MessageFeedback {
  if (feedback === 'good' || feedback === 'bad') return feedback
  return ''
}
