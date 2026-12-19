import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ClipboardEvent } from 'react'
import { Input, App as AntApp, Drawer, Segmented, Tooltip } from 'antd'
import {
  ArrowDownOutlined,
  ArrowUpOutlined,
  BulbOutlined,
  ClearOutlined,
  ExportOutlined,
  FolderOutlined,
  PictureOutlined,
  PlusOutlined,
  RedoOutlined,
  LoadingOutlined,
  StopOutlined,
} from '@ant-design/icons'
import { backend, type Message, type ProviderView, type Session } from '../api/backend'
import {
  EVENT_APPROVAL,
  EVENT_ASK,
  EVENT_COMPACTING,
  EVENT_COMPACTION_WARNING,
  EVENT_DELTA,
  EVENT_DONE,
  EVENT_ERROR,
  EVENT_QUEUED,
  EVENT_RETRY,
  EVENT_RETRY_OK,
  EVENT_SUMMARIZE,
  EVENT_TODOS,
  EVENT_TOOL,
  EVENT_USAGE,
  EVENT_USER,
  onEvent,
  type ApprovalPayload,
  type AskPayload,
  type CompactingPayload,
  type DeltaPayload,
  type DonePayload,
  type ErrorPayload,
  type QueuedPayload,
  type QueuedItem,
  type RetryPayload,
  type SummarizePayload,
  type TodoItem as TodoPayloadItem,
  type TodosPayload,
  type ToolPayload,
  type UsagePayload,
  type UserPayload,
} from '../api/events'
import MessageList from '../components/MessageList'
import FilePreview from '../components/FilePreview'
import ModelPicker, { type PickerSection } from '../components/ModelPicker'
import SessionFiles from '../components/SessionFiles'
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
import { checkAttachmentFile, draftToAttachment, kindOf, pasteWithImages, readAttachmentFile } from '../lib/images'
import { CANCELLED_TOOL_RESULT, INTERRUPTED_TOOL_RESULT, TOOL_FAILURE_RESULT, turnStarts } from '../types/chat'
import type {
  AttachmentDraft,
  AttachmentView,
  ChatContextState,
  ChatItem,
  MessageFeedback,
  ToolCallView,
  ToolStatus,
} from '../types/chat'

interface Props {
  session: Session
  providers: ProviderView[]
  /** 协议 → 可选推理级别。档位跟着供应商协议走，不是全局一份枚举。 */
  protocolLevels: Record<string, string[]>
  onFinished: (title?: string) => void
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

const INITIAL_MESSAGE_INDEX = 1_000_000_000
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
  const seconds = Math.max(0, Math.floor((now - progress.startedAt) / 1000))
  return (
    <div className="status-bar">
      <span className="status-chip working">
        <LoadingOutlined className="spin" />
        {progress.manual ? '正在手动压缩' : '正在自动压缩'}
        {progress.model && ` · ${progress.model}`}
        {progress.sync ? ' · 同步' : ` · 已生成 ${progress.runes.toLocaleString()} 字`} · {seconds}s
      </span>
    </div>
  )
}

/** 单会话对话面板：订阅 agent:* 事件做流式渲染。 */
export default function ChatPanel({
  session,
  providers,
  protocolLevels,
  onFinished,
  onSessionChanged,
  onSelectSession,
  onCreateSession,
  onOpenPalette,
  onOpenSettings,
  onSuggest,
  onContext,
}: Props) {
  // 消息与虚拟索引一起更新，前插历史时保持视口锚点。
  const [historyState, setHistoryState] = useState({
    items: [] as ChatItem[],
    firstItemIndex: INITIAL_MESSAGE_INDEX,
    beforeSeq: 0,
    earlierTurns: 0,
    hasMore: false,
    truncated: false,
  })
  const { items, firstItemIndex, earlierTurns, hasMore: hasOlderMessages, truncated: historyTruncated } = historyState
  const historyRef = useRef(historyState)
  useLayoutEffect(() => { historyRef.current = historyState }, [historyState])
  const setItems = useCallback((update: ChatItem[] | ((previous: ChatItem[]) => ChatItem[])) => {
    setHistoryState((current) => ({
      ...current,
      items: typeof update === 'function' ? update(current.items) : update,
    }))
  }, [])
  const [input, setInput] = useState('')
  const [chatRunning, setRunning] = useState(false)
  const [loading, setLoading] = useState(false)
  // 待裁决的审批：并行工具调用会同时产生多个，必须全部保留。
  // 单槽 state 会被后到的覆盖，第一个永远收不到裁决 → 它所在分支被收尾成「已中断」。
  const [approvals, setApprovals] = useState<ApprovalPayload[]>([])
  // 模型发起的带选项提问：可能同时存在多个，按 requestId 区分。
  // 单槽 state 会让后到的 agent:ask 直接覆盖前一个，用户只能回答最后一个，
  // 而其余几个会让对应的 run_subagent/ask_user 永远阻塞。
  const [asks, setAsks] = useState<AskPayload[]>([])
  const [usage, setUsage] = useState<UsagePayload | null>(null)
  const [streamContext, setStreamContext] = useState<number | null>(null)
  const [todos, setTodos] = useState<TodoPayloadItem[]>([])
  // 用户向上滚动后不再自动跟随，改为显示「回到底部」。
  const [pinned, setPinned] = useState(true)
  const historyRequestRef = useRef(createRequestEpoch())
  const historyLoadingRef = useRef(false)
  const [loadingOlderMessages, setLoadingOlderMessages] = useState(false)
  const loadingOlderRef = useRef(false)
  // 排队中的消息条数：>0 时输入区显示「已排队 N 条」。
  const [pending, setPending] = useState(0)
  // 排队消息的快照：展开的抽屉直接渲染它，顺序即后端执行顺序。
  const [queued, setQueued] = useState<QueuedItem[]>([])
  // 本轮已发生的重试记录：成功（retry-ok）后立即清空，
  // 因为抽屉的语义是「当前这一轮」，不是历史累积。
  // null 表示尚未收到快照或事件；[] 表示明确已清空，不能被迟到的快照复活。
  const [retries, setRetries] = useState<RetryPayload[] | null>(null)
  const runEndedRef = useRef(false)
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
  // 正文里的路径引用打开后要预览的路径；空表示弹层关闭。
  // 正文链接打开的预览目标；path 为空表示弹层关闭。
  // line 来自 `[x](a.go#L22)` 这类行号锚点，0 表示从头显示。
  const [previewPath, setPreviewPath] = useState<{ path: string; line: number } | null>(null)
  // 模型弹层：斜杠命令直接把它打开并高亮对应分区。
  const [pickerOpen, setPickerOpen] = useState(false)
  const [pickerFocus, setPickerFocus] = useState<PickerSection | undefined>(undefined)
  // 待发送的附件草稿：已读成 data URL，随消息一起送后端落盘。
  const [drafts, setDrafts] = useState<AttachmentDraft[]>([])
  // 文件选择框：点「图片」按钮时触发。
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const { message, modal } = AntApp.useApp()

  const sessionId = session.id
  const messageScrollRef = useRef<((index: number, align?: 'start' | 'end') => void) | null>(null)
  const inputRef = useRef<HTMLTextAreaElement | null>(null)
  // 当前轮的起始时间，用于计算「用时」。
  const turnStartedAtRef = useRef(0)
  // 本轮是否被用户主动停止，决定尾部显示「已停止」还是「完成」。
  const stoppedRef = useRef(false)
  // 当前正在累积的助手消息 id；流式事件同时按所属用户消息序号索引。
  const streamIdRef = useRef('')
  const streamIdsByUserSeqRef = useRef(new Map<number, string>())
  const activeTurnUserSeqRef = useRef(0)
  const turnStartedAtByUserSeqRef = useRef(new Map<number, number>())
  // 本轮用户气泡的本地占位 id，等后端回传落库 id/seq 后消掉。
  // 忙时可能连发多条：后端按落库顺序推 agent:user，因此这里必须按队列保存，
  // 只留最后一个会让先发的那几条永远拿不到真实 id（删除/分支被前端拦）。
  const pendingUserIdsRef = useRef<string[]>([])
  // 占位 id → 待落库消息内容。
  //
  // 排队期间不往消息流插气泡（只在队列抽屉里展示），
  // 因此 agent:user 回执到达时要从这里取出正文/附件才能把气泡补进去；
  // 回执本身只带 id 与 seq。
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
      const take = Math.min(3, pending.length)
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
  const loadHistory = useCallback(async (inFlight = false): Promise<ChatItem[]> => {
    const request = historyRequestRef.current.begin()
    // 刷新历史会废弃正在进行的旧页请求；必须同时复位它的门闩，
    // 否则旧请求的 finally 因 request 过期而不能替新状态清理。
    loadingOlderRef.current = false
    setLoadingOlderMessages(false)
    const oldestSeq = historyRef.current.beforeSeq
    const knownAtStart = new Set(historyRef.current.items.map((item) => item.id))
    historyLoadingRef.current = true
    loadingOlderRef.current = false
    setLoadingOlderMessages(false)
    setLoading(true)
    try {
      let page = await backend.listMessagePage(sessionId, 0, 80)
      let history = page.messages
      // 删除与压缩后刷新已浏览的窗口，所有页都按数据库事实重建。
      while (historyRequestRef.current.isCurrent(request) && page.hasMore && oldestSeq > 0 && (history[0]?.seq ?? 0) > oldestSeq) {
        page = await backend.listMessagePage(sessionId, history[0].seq, 80)
        history = [...page.messages, ...history]
      }
      if (!historyRequestRef.current.isCurrent(request)) return []
      const loaded = groupHistory(history, inFlight)
      const firstSeq = history[0]?.seq ?? 0
      const lastSeq = history[history.length - 1]?.seq ?? 0
      setHistoryState((previous) => {
        let reconciled = loaded
        if (inFlight) {
          // 历史请求可能与实时 delta 并发：库里已出现刚 flush 的 assistant，
          // 但前端 stream-* 气泡还在继续累积。合并成同一项，避免切会话时偶现拆成两条。
          const tailIndex = loaded.length - 1
          const persisted = loaded[tailIndex]
          const persistedTurnUserSeq = persisted?.role === 'assistant'
            ? persisted.turnUserSeq
            : [...loaded].reverse().find((item) => item.role === 'user')?.seq
          const live = [...previous.items].reverse().find((item) =>
            item.role === 'assistant' && item.pending &&
            (!persistedTurnUserSeq || item.turnUserSeq === persistedTurnUserSeq),
          )
          if (live?.id.startsWith('stream-') && persisted?.role === 'assistant') {
            const content = live.content.startsWith(persisted.content)
              ? live.content
              : persisted.content.startsWith(live.content)
                ? persisted.content
                : joinParagraphs(persisted.content, live.content)
            const reasoning = live.reasoning.startsWith(persisted.reasoning)
              ? live.reasoning
              : persisted.reasoning.startsWith(live.reasoning)
                ? persisted.reasoning
                : joinParagraphs(persisted.reasoning, live.reasoning)
            const tools = [...persisted.tools]
            for (const tool of live.tools) {
              const index = tools.findIndex((item) => tool.callId
                ? item.callId === tool.callId
                : item.index === tool.index && item.name === tool.name)
              if (index < 0) tools.push(tool)
              else tools[index] = { ...tools[index], ...tool }
            }
            reconciled = [...loaded]
            reconciled[tailIndex] = {
              ...persisted,
              ...live,
              id: live.id,
              seq: persisted.seq,
              content,
              reasoning,
              tools,
              promptTokens: Math.max(persisted.promptTokens, live.promptTokens),
              completionTokens: Math.max(persisted.completionTokens, live.completionTokens),
              feedback: live.feedback || persisted.feedback,
              error: live.error || persisted.error,
              pending: true,
            }
          }
        }
        const positions = new Map(reconciled.map((item, index) => [item.id, index]))
        const extra = previous.items.filter((item) => !positions.has(item.id) && (
          item.pending || item.id.startsWith('stream-') || (!knownAtStart.has(item.id) && item.seq > lastSeq)
        ))
        const anchor = previous.items.findIndex((item) => positions.has(item.id))
        const nextAnchor = positions.get(previous.items[anchor]?.id) ?? 0
        return {
          items: sortBySeq([...reconciled, ...extra]),
          firstItemIndex: previous.firstItemIndex + (anchor >= 0 ? anchor - nextAnchor : 0),
          beforeSeq: page.nextBeforeSeq || firstSeq,
          earlierTurns: page.earlierTurns,
          hasMore: page.hasMore,
          truncated: page.truncated,
        }
      })
      return loaded
    } catch (err) {
      if (historyRequestRef.current.isCurrent(request)) message.error(actionError('加载消息失败', err))
      return []
    } finally {
      if (historyRequestRef.current.isCurrent(request)) {
        historyLoadingRef.current = false
        setLoading(false)
      }
    }
  }, [sessionId, message])

  const loadOlderMessages = useCallback(async () => {
    const { beforeSeq, hasMore } = historyRef.current
    if (!hasMore || historyLoadingRef.current || loadingOlderRef.current || beforeSeq <= 0) return false
    const request = historyRequestRef.current.current()
    setPinned(false)
    loadingOlderRef.current = true
    setLoadingOlderMessages(true)
    try {
      const page = await backend.listMessagePage(sessionId, beforeSeq, 80)
      if (!historyRequestRef.current.isCurrent(request)) return false
      const older = groupHistory(page.messages)
      setHistoryState((previous) => {
        const known = new Set(previous.items.map((item) => item.id))
        const added = older.filter((item) => !known.has(item.id))
        return {
          items: [...added, ...previous.items],
          firstItemIndex: previous.firstItemIndex - added.length,
          beforeSeq: page.nextBeforeSeq || page.messages[0]?.seq || beforeSeq,
          earlierTurns: page.earlierTurns,
          hasMore: page.hasMore && added.length > 0,
          truncated: page.truncated,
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
        contextUsed: state.contextUsed,
      })
    } catch {
      // 回读失败不影响后续实时事件。
    }
  }, [sessionId])

  /** 回填会话当前的待办清单：清单只在后端内存里，切换会话后需要重新拉取。 */
  const loadTodos = useCallback(async () => {
    try {
      const list = await backend.sessionTodos(sessionId)
      setTodos(
        list.map((item) => ({
          id: item.id,
          content: item.content,
          activeForm: item.activeForm,
          status: normalizeTodoStatus(item.status),
        })),
      )
    } catch {
      setTodos([])
    }
  }, [sessionId])

  useEffect(() => {
    let active = true
    liveRunRef.current = false
    resetTypewriter()
    streamIdRef.current = ''
    streamIdsByUserSeqRef.current.clear()
    turnStartedAtByUserSeqRef.current.clear()
    activeTurnUserSeqRef.current = 0
    pendingUserIdsRef.current = []
    historyLoadingRef.current = false
    loadingOlderRef.current = false
    setLoading(false)
    setLoadingOlderMessages(false)
    setHistoryState({ items: [], firstItemIndex: INITIAL_MESSAGE_INDEX, beforeSeq: 0, earlierTurns: 0, hasMore: false, truncated: false })
    setRunning(false)
    setPending(0)
    setQueued([])
    pendingUserIdsRef.current = []
    pendingUserDraftsRef.current.clear()
    setCompacting(undefined)
    setPinned(true)
    setTab('chat')
    setCompletion(null)
    setTurnCursor(0)
    setAsks([])
    setApprovals([])
    // 先问运行状态再回读历史：回合可能仍在跑（例如卡在审批），
    // 这时未配对的工具调用要画成「运行中」而不是「已中断」。
    void (async () => {
      runEndedRef.current = false
      let runningNow = false
      try {
        const state = await backend.sessionRunState(sessionId)
        if (!active) return
        setRetries((current) => {
          const snapshot = state.retries ?? []
          if (!current) return snapshot
          // 回读期间可能正好收到第 N 次重试；保留这组事件之前的记录。
          const first = current[0]
          if (!first || first.attempt === 1) return current
          return [...snapshot.filter((item) => item.attempt < first.attempt), ...current]
        })
        setCompacting((live) => live === undefined ? state.compacting ?? null : live)
        runningNow = state.running && !state.compacting?.manual && !runEndedRef.current
        if (!liveRunRef.current) setRunning(runningNow)
        setPending(state.pending)
        setQueued(state.queued ?? [])
      } catch {
        // 查不到就按空闲处理：宁可不显示停止按钮，也不要凭空报错。
      }
      if (!active) return
      const loaded = await loadHistory(runningNow)
      if (!active || !runningNow || runEndedRef.current || streamIdRef.current) return
      // 回合还在跑：把流式气泡接回已有的回合气泡。
      //
      // 不接的话，后续 delta / tool 事件会 ensureStreamId() 新建一个
      // `stream-*` 气泡，而历史里那一条助手消息已经画了同一轮，
      // 于是同一轮出现两个气泡——其中一个永远停在「已中断」。
      // 末尾项必定是助手消息（库以 user 开头、后续都是它的输出）。
      const tail = loaded[loaded.length - 1]
      const lastUser = [...loaded].reverse().find((item) => item.role === 'user')
      const activeUserSeq = tail?.role === 'assistant' ? tail.turnUserSeq || lastUser?.seq : lastUser?.seq
      activeTurnUserSeqRef.current = activeUserSeq ?? 0
      if (!tail || tail.role !== 'assistant') return
      streamIdRef.current = tail.id
      if (activeUserSeq) {
        streamIdsByUserSeqRef.current.set(activeUserSeq, tail.id)
        turnStartedAtByUserSeqRef.current.set(activeUserSeq, Date.now())
      }
      turnStartedAtRef.current = Date.now()
      setItems((prev) =>
        prev.map((it) => (it.id === tail.id ? { ...it, pending: true } : it)),
      )
    })()
    void loadUsage()
    void loadTodos()
    // 审批与提问同样只在后端内存里，切回来必须查回去：
    // 否则回合仍在阻塞，界面上却既没卡片也无法推进。
    void backend
      .pendingInteractions(sessionId)
      .then((value) => {
        // 全部回填：并行工具调用可能同时挂起多个审批，
        // 只取第一个会让其余永远收不到裁决。
        setApprovals(value.approvals ?? [])
        setAsks(value.asks ?? [])
      })
      .catch(() => {})
    return () => {
      active = false
      historyRequestRef.current.invalidate()
    }
  }, [loadHistory, loadUsage, loadTodos, resetTypewriter, sessionId])

  // 事件只在当前会话内生效。
  useEffect(() => {
    const isCurrent = (id: string) => id === sessionId

    /** 取得（必要时创建）与用户消息序号对应的助手流气泡。 */
    const ensureStreamId = (userSeq = activeTurnUserSeqRef.current) => {
      const existing = userSeq > 0 ? streamIdsByUserSeqRef.current.get(userSeq) : ''
      if (existing) {
        if (!activeTurnUserSeqRef.current || userSeq >= activeTurnUserSeqRef.current) streamIdRef.current = existing
        return existing
      }
      if (userSeq <= 0 && streamIdRef.current) return streamIdRef.current
      const id = `stream-${userSeq || Date.now()}-${Math.random().toString(36).slice(2, 8)}`
      if (userSeq > 0) streamIdsByUserSeqRef.current.set(userSeq, id)
      if (!activeTurnUserSeqRef.current || userSeq >= activeTurnUserSeqRef.current) {
        streamIdRef.current = id
        activeTurnUserSeqRef.current = userSeq
      }
      setItems((prev) => insertBySeq(prev, {
        id,
        seq: 0,
        role: 'assistant',
        turnUserSeq: userSeq > 0 ? userSeq : undefined,
        content: '',
        reasoning: '',
        tools: [],
        attachments: [],
        pending: true,
        error: '',
        createdAt: Date.now(),
        promptTokens: 0,
        completionTokens: 0,
        feedback: '',
        durationMs: 0,
        stopped: false,
        continued: false,
      }))
      return id
    }

    const offDelta = onEvent<DeltaPayload>(EVENT_DELTA, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      // 首个增量就是「这一轮真的开始了」的权威信号：
      // 发送后到首个 delta 之间可能有一段空窗（排队、建连、模型预热），
      // 那条路径上界面不能先变成空闲，否则停止按钮会消失、用户以为发丢了。
      const isActiveTurn = !payload.userSeq || !activeTurnUserSeqRef.current || payload.userSeq >= activeTurnUserSeqRef.current
      if (isActiveTurn) {
        liveRunRef.current = true
        runEndedRef.current = false
        setRunning(true)
        if (payload.contextUsed != null) setStreamContext(payload.contextUsed)
      }
      if (payload.userSeq) {
        activeTurnUserSeqRef.current = Math.max(activeTurnUserSeqRef.current, payload.userSeq)
        if (!turnStartedAtByUserSeqRef.current.has(payload.userSeq)) {
          turnStartedAtByUserSeqRef.current.set(payload.userSeq, Date.now())
        }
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

    const offUser = onEvent<UserPayload>(EVENT_USER, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      liveRunRef.current = true
      runEndedRef.current = false
      turnStartedAtRef.current = Date.now()
      if (payload.seq > 0) {
        activeTurnUserSeqRef.current = Math.max(activeTurnUserSeqRef.current, payload.seq)
        turnStartedAtByUserSeqRef.current.set(payload.seq, Date.now())
      }
      stoppedRef.current = false
      setRunning(true)
      setRetries([])
      // 按后端回传的占位 id 配对：引导插队会改变落库顺序，
      // 按到达顺序认领会把真实 id/seq 贴到错的用户气泡上。
      const localId = payload.localId || pendingUserIdsRef.current[0]
      if (!localId || payload.seq <= 0) return
      pendingUserIdsRef.current = pendingUserIdsRef.current.filter((id) => id !== localId)
      // 后排期间没有预插气泡，回执是「这条终于被消费」的唯一信号：
      // 到这里才把用户气泡加进消息流（包含正文与附件）。
      const draft = pendingUserDraftsRef.current.get(localId)
      pendingUserDraftsRef.current.delete(localId)
      setItems((prev) => {
        const existing = prev.find((item) => item.id === localId || item.id === payload.messageId)
        if (!draft && !existing) return prev
        const confirmed: ChatItem = existing
          ? { ...existing, id: payload.messageId, seq: payload.seq, role: 'user', pending: false }
          : {
              id: payload.messageId,
              seq: payload.seq,
              role: 'user',
              content: draft!.content,
              reasoning: '',
              tools: [],
              attachments: draft!.attachments,
              pending: false,
              error: '',
              createdAt: Date.now(),
              promptTokens: 0,
              completionTokens: 0,
              feedback: '',
              durationMs: 0,
              stopped: false,
              continued: false,
            }
        // 回执 seq 是持久顺序；不要简单 append，否则慢回执会落到后续回复之后。
        const rest = prev.filter((item) => item.id !== localId && item.id !== payload.messageId)
        return insertBySeq(rest, confirmed)
      })
    })

    const offTool = onEvent<ToolPayload>(EVENT_TOOL, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      const next: ToolCallView = {
        callId: payload.callId ?? '',
        index: payload.index,
        name: payload.toolName,
        arguments: payload.arguments ?? '',
        content: payload.content ?? '',
        status: normalizeToolStatus(payload.status),
        durationMs: payload.durationMs ?? 0,
        error: payload.error ?? '',
      }
      if (next.callId && (next.status === 'cancelled' || next.status === 'interrupted')) {
        // 只撤掉这个调用挂起的交互，保留并行工具的审批和提问。
        setApprovals((prev) => prev.filter((item) => item.callId !== next.callId))
        setAsks((prev) => prev.filter((item) => item.callId !== next.callId))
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
          const exists = it.tools.some(matches)
          if (!id && !it.tools.some((tool) => matches(tool) && tool.status === 'running')) return it
          const tools = exists
            ? it.tools.map((tool) => (matches(tool) ? next : tool))
            : [...it.tools, next]
          return { ...it, tools }
        }),
      )
    })

    const offDone = onEvent<DonePayload>(EVENT_DONE, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      const isActiveTurn = !payload.userSeq || payload.userSeq === activeTurnUserSeqRef.current
      if (isActiveTurn) {
        liveRunRef.current = true
        runEndedRef.current = !payload.more
        if (!payload.error || payload.stopped || payload.more) setRetries([])
      }
      if (payload.compactionError) message.warning(actionError('自动压缩失败，已保留历史', payload.compactionError))
      const id = payload.userSeq
        ? streamIdsByUserSeqRef.current.get(payload.userSeq) ?? (isActiveTurn ? streamIdRef.current : '')
        : streamIdRef.current
      const startedAt = payload.userSeq
        ? turnStartedAtByUserSeqRef.current.get(payload.userSeq) ?? 0
        : turnStartedAtRef.current
      const elapsed = startedAt ? Date.now() - startedAt : 0
      if (id) {
        flushTypewriter(id)
        setItems((prev) => {
          const updated = prev.map((it) =>
            it.id === id
              ? {
                  ...it,
                  // 流式期间用的是本地占位 id，必须换成落库后的真实 id，
                  // 否则评价与分支会用不存在的 id 去写库。
                  id: payload.messageId || it.id,
                  seq: payload.seq ?? it.seq,
                  pending: false,
                  durationMs: elapsed,
                  stopped: payload.stopped || (isActiveTurn && stoppedRef.current),
                  continued: payload.more || false,
                  error: payload.error
                    ? humanizeError(payload.error, '这一轮执行失败了')
                    : it.error,
                }
              : it,
          )
          const finalized = updated.find((item) => item.id === (payload.messageId || id))
          if (!finalized || finalized.seq <= 0) return updated
          return insertBySeq(updated.filter((item) => item.id !== finalized.id), finalized)
        })
        resetTypewriter(id)
      } else if (payload.error && isActiveTurn) {
        // 没拿到流式气泡但又真的报错了：建一条只带错误的气泡，不能静默。
        setItems((prev) => insertBySeq(prev, {
          id: `err-${Date.now()}`,
          seq: payload.seq ?? 0,
          role: 'assistant',
          turnUserSeq: payload.userSeq,
          content: '',
          reasoning: '',
          tools: [],
          attachments: [],
          pending: false,
          error: humanizeError(payload.error, '这一轮执行失败了'),
          createdAt: Date.now(),
          promptTokens: 0,
          completionTokens: 0,
          feedback: '',
          durationMs: elapsed,
          stopped: false,
          continued: false,
        }))
      }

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
      stoppedRef.current = false
      if (payload.more) {
        // 队列里还有下一轮：保持「执行中」，下一轮由自己的 userSeq 建立流式气泡。
        setCompacting(null)
        onFinished(payload.title)
        return
      }
      activeTurnUserSeqRef.current = 0
      setRunning(false)
      setCompacting(null)
      onFinished(payload.title)
    })

    const offError = onEvent<ErrorPayload>(EVENT_ERROR, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      liveRunRef.current = true
      runEndedRef.current = true
      const id = streamIdRef.current
      const elapsed = turnStartedAtRef.current ? Date.now() - turnStartedAtRef.current : 0
      // 流式错误同样是后端原文，统一走收口函数后再展示。
      const reason = humanizeError(payload.message, '这一轮执行失败了')
      if (id) {
        flushTypewriter(id)
        setItems((prev) =>
          prev.map((it) =>
            it.id === id
              ? { ...it, pending: false, error: reason, durationMs: elapsed }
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
      stoppedRef.current = false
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
    const offCompactionWarning = onEvent<ErrorPayload>(EVENT_COMPACTION_WARNING, (payload) => {
      if (isCurrent(payload.sessionId)) message.warning(actionError('自动压缩失败，继续使用原历史', payload.message))
    })
    const offCompacting = onEvent<CompactingPayload>(EVENT_COMPACTING, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      // 桥上滞后的进度不能把已结束的压缩重新挂起。
      if (payload.startedAt <= finishedCompactionRef.current) return
      if (payload.finished) finishedCompactionRef.current = payload.startedAt
      if (payload.manual) {
        liveRunRef.current = true
        runEndedRef.current = true
        setRunning(false)
        if (!payload.finished && payload.runes === 0) setRetries([])
      }
      setCompacting((prev) => {
        if (prev?.model && prev.startedAt > payload.startedAt) return prev
        if (payload.finished) return null
        if (prev?.startedAt === payload.startedAt && prev.runes > payload.runes) return prev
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
      if (!isCurrent(payload.sessionId)) return
      setAsks((prev) =>
        prev.some((item) => item.requestId === payload.requestId) ? prev : [...prev, payload],
      )
    })

    const offQueued = onEvent<QueuedPayload>(EVENT_QUEUED, (payload) => {
      if (!isCurrent(payload.sessionId)) return
      setPending(payload.pending)
      setQueued(payload.items ?? [])
    })

    const offApproval = onEvent<ApprovalPayload>(EVENT_APPROVAL, (payload) => {
      if (!isCurrent(payload.sessionId)) return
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
      offTool()
      offDone()
      offError()
      offSummarize()
      offCompacting()
      offCompactionWarning()
      offQueued()
      offRetry()
      offRetryOK()
      offAsk()
      offApproval()
      offUsage()
      offTodos()
    }
  }, [sessionId, message, onFinished, resetTypewriter, startTypewriter, flushTypewriter, loadHistory])

  const handleVirtualizerReady = useCallback((scroll: (index: number, align?: 'start' | 'end') => void) => {
    messageScrollRef.current = scroll
  }, [])

  // 仅在消息数量、运行状态或视图切换时定位；流式内容每次增量更新都强制滚动，
  // 会与 Virtuoso 的尺寸测量/滚动锚点抢位置，造成列表上下抖动。
  useLayoutEffect(() => {
    if (pinned && items.length > 0) messageScrollRef.current?.(items.length - 1, 'end')
  }, [items.length, running, tab, loading])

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
      setApprovals((prev) => prev.filter((item) => item.requestId !== request.requestId))
      void backend
        .resolveApproval(request.requestId, approved, alwaysAllow, reason)
        .catch((err: unknown) => {
          setApprovals((prev) =>
            prev.some((item) => item.requestId === request.requestId) ? prev : [...prev, request],
          )
          message.error(actionError('提交审批结果失败', err))
        })
    },
    [message],
  )

  /** 回传提问的回答；失败时把卡片放回列表，用户可重试。 */
  const handleAnswer = useCallback(
    (request: AskPayload, answer: string) => {
      // 先移除再请求：确认一个消失一个，失败才加回去。
      setAsks((prev) => prev.filter((item) => item.requestId !== request.requestId))
      void backend.resolveAsk(request.requestId, answer).catch((err: unknown) => {
        setAsks((prev) =>
          prev.some((item) => item.requestId === request.requestId) ? prev : [...prev, request],
        )
        message.error(actionError('提交回答失败', err))
      })
    },
    [message],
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

  const handleSend = useCallback(
    async () => {
      const text = input.trim()
      // 允许只发图：图片本身也是内容，不必强迫用户再打一行字。
      if (!text && drafts.length === 0) return

      // 发送永远只是「入队」：空闲时后端立即开始，忙时排到队尾。
      // 「插队引导」是队列里另一条消息上的独立动作，不再由发送入口携带。
      const pendingFiles = drafts
      setInput('')
      setDrafts([])
      const localUserId = `user-${Date.now()}`
      // 记住这个占位 id：后端把用户消息落库后会推 agent:user 回来。
      // 注意：这里**不**先插本地气泡。排队期间消息只应出现在队列抽屉里，
      // 真正被消费（落库）后才由 agent:user 回执把它加进消息流。
      // 先插再“还原”会让同一条消息在抽屉与消息流各出现一次，
      // 而且位置在回执到达时跳一下。
      pendingUserIdsRef.current = [...pendingUserIdsRef.current, localUserId]
      // 回执只带 id/seq，正文与附件先暂存在这里，等它到达时才能补气泡。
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
        await backend.sendTrackedMessage(sessionId, text, '', localUserId, files)
        // 进入执行态：空闲时后端会立即开始，首条 delta 之前也要能看到停止按钮。
        // 忙时这次只是排队，不置 running（真正的开始信号来自 delta 或队列变化）。
        if (!running && pending === 0 && pendingUserIdsRef.current.includes(localUserId)) {
          liveRunRef.current = true
          setRunning(true)
          turnStartedAtRef.current = Date.now()
          stoppedRef.current = false
        }
      } catch (err) {
        // 这条没发出去：后端不会再推它的 agent:user，把占位 id 与草稿清掉即可。
        pendingUserIdsRef.current = pendingUserIdsRef.current.filter((id) => id !== localUserId)
        pendingUserDraftsRef.current.delete(localUserId)
        message.error(actionError('发送失败', err))
      }
    },
    [input, drafts, sessionId, message, running, pending],
  )

  /** 把队列里的某一条提到队头并打断当前回合（引导）。 */
  const handleSteerQueued = useCallback(
    async (item: QueuedItem) => {
      if (!item.localId) {
        message.warning('这条排队消息缺少标识，无法引导；可以等它自然执行')
        return
      }
      try {
        await backend.steerQueuedMessage(sessionId, item.localId)
        message.success('已插入引导，正在切换方向')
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

  /** 把一批附件文件加入草稿：逐个校验，坏文件单独提示后跳过。 */
  const addAttachmentFiles = useCallback(
    async (files: File[]) => {
      if (files.length === 0) return
      const accepted: AttachmentDraft[] = []
      for (const file of files) {
        const reason = checkAttachmentFile(file)
        if (reason) {
          message.warning(reason)
          continue
        }
        try {
          accepted.push(await readAttachmentFile(file))
        } catch (err) {
          message.error(actionError('读取文件失败', err))
        }
      }
      if (accepted.length > 0) {
        setDrafts((prev) => [...prev, ...accepted])
      }
    },
    [message],
  )

  const handlePaste = useCallback(
    (event: ClipboardEvent<HTMLTextAreaElement>) => {
      pasteWithImages(event, addAttachmentFiles, (reason) => message.warning(reason))
    },
    [addAttachmentFiles, message],
  )

  /** 移除一个待发送的附件。 */
  const removeDraft = useCallback((id: string) => {
    setDrafts((prev) => prev.filter((item) => item.id !== id))
  }, [])

  /**
   * 取消一次正在执行的工具调用。
   *
   * 与 handleStop 的区别：整轮停止会丢掉模型后面要说的话，
   * 这里只止住那个卡住的调用，模型拿到「用户手动取消」后自己继续。
   * 因此这里不改 running 与 streamId，只等后端推回 cancelled 快照。
   */
  const handleCancelTool = useCallback(
    (tool: ToolCallView) => {
      void backend.cancelToolCall(sessionId, tool.callId).catch((err: unknown) => {
        message.error(actionError('取消失败', err))
      })
    },
    [sessionId, message],
  )

  const handleStop = useCallback(() => {
    const userSeq = activeTurnUserSeqRef.current
    const id = streamIdRef.current || (userSeq ? streamIdsByUserSeqRef.current.get(userSeq) ?? '' : '')
    const elapsed = userSeq
      ? Date.now() - (turnStartedAtByUserSeqRef.current.get(userSeq) ?? Date.now())
      : turnStartedAtRef.current ? Date.now() - turnStartedAtRef.current : 0
    // 主动停止不是失败：标记 stopped，尾部显式区分「已停止」与「完成」。
    stoppedRef.current = true
    if (id) {
      flushTypewriter(id)
      setItems((prev) =>
        prev.map((it) =>
          it.id === id ? { ...it, pending: false, stopped: true, durationMs: elapsed } : it,
        ),
      )
    }
    resetTypewriter(id || undefined)
    setRunning(false)
    // 后端停止会一并释放挂起的审批与提问，但它们的卡片只活在前端 state 里。
    // 不在这里清掉，界面会留着一张永远无法推进的卡：点下去只会拿到
    // 「审批请求已失效」，而行又不会再跑——看起来就是「点了没反应」。
    //
    // 清空放在发请求之前：界面的「已停止」是用户的意图，不应该因为 RPC
    // 失败而留在「运行中 + 审批卡」的旧画面上。失败已经由下面的提示告知。
    setApprovals([])
    setAsks([])
    setRetries([])

    void backend.stopMessage(sessionId).catch((err: unknown) => {
      message.error(actionError('停止失败', err))
    })
  }, [sessionId, message, resetTypewriter, flushTypewriter])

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
    const provisional = { sessionId, manual: true, sync: session.compactionSync, model: '', startedAt: Date.now(), runes: 0, finished: false }
    setCompacting(provisional)
    stoppedRef.current = false
    try {
      const result = await backend.compactSession(sessionId)
      setRetries([])
      message.success(
        `已压缩到第 ${result.summarizedUntil} 条消息，摘要 ${result.summaryRunes} 字`,
      )
      // 摘要事件负责回读。这里再覆盖一次会冲掉刚起跑的排队消息。
      setTurnCursor(0)
      onFinished(session.title)
    } catch (err) {
      if (!stoppedRef.current) message.error(actionError('压缩历史失败', err))
    } finally {
      // RPC 已结束时即使桥丢了一条 finished，也不能卡在「执行中」。
      setCompacting((current) => current?.manual ? null : current)
    }
  }, [running, sessionId, session.title, session.compactionSync, message, onFinished])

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
          setLoading(false)
          setLoadingOlderMessages(false)
          setHistoryState({ items: [], firstItemIndex: INITIAL_MESSAGE_INDEX, beforeSeq: 0, earlierTurns: 0, hasMore: false, truncated: false })
          // 待办清单随历史一起清掉（后端已删，这里同步本地）：
          setTodos([])
          setTurnCursor(0)
          message.success('聊天记录已清空')
          setPending(0)
          onFinished(session.title)
        } catch (err) {
          message.error(actionError('清空聊天记录失败', err))
        }
      },
    })
  }, [running, sessionId, session.title, message, modal, onFinished])

  // 导航和重新生成共用轮次索引，输入草稿不需要重新扫描历史。
  const turns = useMemo(() => turnStarts(items), [items])
  const lastUser = turns[turns.length - 1] ?? -1
  const canRegenerate = lastUser >= 0 && lastUser < items.length - 1

  /**
   * 重新生成：后端删掉上一轮输出后重跑，前端丢弃最后一条用户消息之后的所有项。
   *
   * 工具结果可能占了多行 item，因此按最后一条用户消息为界截断，而不是只删一条。
   */
  const handleRegenerate = useCallback(async () => {
    if (running) return
    if (!canRegenerate) {
      message.warning('最后一轮没有可重做的回答')
      return
    }
    setRunning(true)
    setRetries([])
    setPinned(true)
    setTab('chat')
    streamIdRef.current = ''
    streamIdsByUserSeqRef.current.clear()
    turnStartedAtByUserSeqRef.current.clear()
    activeTurnUserSeqRef.current = 0
    resetTypewriter()
    setItems((prev) => prev.slice(0, lastUser + 1))
    // 重跑是新一轮：耗时与停止标记都必须重置，否则会沿用上一轮的旧值。
    turnStartedAtRef.current = Date.now()
    stoppedRef.current = false
    try {
      await backend.regenerateMessage(sessionId)
    } catch (err) {
      setRunning(false)
      turnStartedAtRef.current = 0
      // 后端拒绝时把历史重新拉一遍，避免界面与存储不一致。
      void loadHistory()
      message.error(actionError('重新生成失败', err))
    }
  }, [running, canRegenerate, lastUser, sessionId, message, resetTypewriter, loadHistory])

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
            // 删除会影响工具消息配对与轮次编号，必须回读真实历史。
            await loadHistory()
            message.success('已删除')
          } catch (err) {
            message.error(actionError('删除消息失败', err))
          }
        },
      })
    },
    [running, sessionId, message, modal, loadHistory],
  )

  /** 导出会话为 Markdown 文件；空会话直接拒绝，不生成空文件。 */
  const handleExport = useCallback(async () => {
    try {
      const markdown = await backend.exportSessionMarkdown(sessionId)
      if (!markdown.trim()) {
        message.warning('当前会话还没有可导出的内容')
        return
      }
      const blob = new Blob([markdown], { type: 'text/markdown;charset=utf-8' })
      const url = URL.createObjectURL(blob)
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = `${(session.title || 'session').replace(/[\\/:*?"<>|]/g, '_')}.md`
      anchor.click()
      // 立即 revoke 在部分浏览器会取消下载，等下一帧再释放。
      window.setTimeout(() => URL.revokeObjectURL(url), 0)
      message.success('已导出 Markdown')
    } catch (err) {
      message.error(actionError('导出失败', err))
    }
  }, [sessionId, session.title, message])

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
          void handleExport()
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

  const handleOpenPath = useCallback((path: string, line?: number) => {
    setPreviewPath({ path, line: line ?? 0 })
  }, [])

  const canSend = (input.trim().length > 0 || drafts.length > 0) && !running
  const showEmpty = !loading && items.length === 0
  const totalTurns = earlierTurns + turns.length
  const currentTurn = turnCursor > 0 ? Math.min(turnCursor, totalTurns) : totalTurns

  // 把实时状态上报给外层：待办、运行中、会话累计用量。
  useEffect(() => {
    if (!onContext) return
    onContext({
      todos,
      running,
      promptTokens: usage?.totalPromptTokens ?? 0,
      completionTokens: usage?.totalCompletionTokens ?? 0,
      contextUsed: streamContext ?? usage?.contextUsed ?? session.contextUsed,
    })
  }, [onContext, todos, running, usage, streamContext, session.contextUsed])

  /** 跳到指定轮：滚到该轮用户消息的位置，切换回对话视图。 */
  const jumpToTurn = useCallback(async (turn: number) => {
    setTurnCursor(turn)
    setPinned(false)
    setTab('chat')
    if (turn <= historyRef.current.earlierTurns && !await loadOlderMessages()) return
    window.setTimeout(() => {
      const current = historyRef.current
      const index = turnStarts(current.items)[turn - current.earlierTurns - 1]
      if (index !== undefined) messageScrollRef.current?.(index, 'start')
    }, 0)
  }, [loadOlderMessages])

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
            <button type="button" className="composer-icon-btn" onClick={() => void handleExport()}>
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
            protocolLevels={protocolLevels}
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

      {tab === 'trace' ? (
        <TracePanel items={items} earlierTurns={earlierTurns} hasOlderMessages={hasOlderMessages}
          loadingOlderMessages={loadingOlderMessages} onLoadOlder={loadOlderMessages} />
      ) : (
        <>
          {/* 消息流 */}
          <div className="thread">
            {loading && items.length === 0 ? (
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
                firstItemIndex={firstItemIndex}
                earlierTurns={earlierTurns}
                hasOlderMessages={hasOlderMessages}
                historyTruncated={historyTruncated}
                loadingOlderMessages={loadingOlderMessages}
                onLoadOlder={loadOlderMessages}
                onRegenerate={handleRegenerate}
                onFeedback={handleFeedback}
                onBranch={handleBranchRow}
                onDelete={handleDeleteMessage}
                onCancelTool={handleCancelTool}
                onOpenPath={handleOpenPath}
                sessionId={sessionId}
                onVirtualizerReady={handleVirtualizerReady}
                onCurrentTurnChange={handleCurrentTurnChange}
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

          {!pinned ? (
            <button type="button" className="scroll-bottom" onClick={scrollToBottom}>
              <ArrowDownOutlined /> 回到底部
            </button>
          ) : null}

          <TodoPanel items={todos} onJump={jumpToTodo} />
        </>
      )}

      {compacting ? <CompactionStatus progress={compacting} /> : null}

      {/* 排队与提问都是可展开的抽屉：不抢输入区，多重提问也能同时存在。 */}
      <QueueDrawer
        items={queued}
        onSteer={handleSteerQueued}
        onEdit={handleEditQueued}
        onCancel={handleCancelQueued}
      />
      <QueuedEditor
        sessionId={sessionId}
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
          <div className="composer">
            {drafts.length > 0 ? (
              <div className="composer-drafts">
                {drafts.map((item) => (
                  <div key={item.id} className="composer-draft">
                    {kindOf(item.mimeType) === 'image' ? (
                      <img src={item.dataUrl} alt={item.name} />
                    ) : (
                      // 视频/音频不内嵌播放器：开稿只需要认出是哪个文件。
                      <span className="composer-draft-name">{item.name || item.mimeType}</span>
                    )}
                    <button
                      type="button"
                      className="composer-draft-remove"
                      title="移除"
                      onClick={() => removeDraft(item.id)}
                    >
                      ×
                    </button>
                  </div>
                ))}
              </div>
            ) : null}
            <Input.TextArea
              ref={(node) => {
                inputRef.current = node?.resizableTextArea?.textArea ?? null
              }}
              value={input}
              onChange={(e) => {
                setInput(e.target.value)
                const caret = e.target.selectionStart ?? e.target.value.length
                setCompletion(detectCompletion(e.target.value, caret, completion))
              }}
              onBlur={() => setCompletion(null)}
              onSelect={(e) => {
                if (!completion) return
                const { selectionStart, selectionEnd } = e.currentTarget
                if (selectionStart !== selectionEnd || selectionStart !== completionRange(completion)[1]) {
                  setCompletion(null)
                }
              }}
              placeholder="发消息，/ 命令，@ 引用文件，可粘贴图片或添加文件"
              autoSize={{ minRows: 1, maxRows: 10 }}
              variant="borderless"
              style={{ padding: 0, background: 'transparent', fontSize: 14 }}
              onPaste={handlePaste}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing || e.keyCode === 229 || e.shiftKey) return
                if (completionRef.current?.handleKey(e.key)) {
                  e.preventDefault()
                  e.stopPropagation()
                  return
                }
                if (e.key === 'Enter') {
                  e.preventDefault()
                  setCompletion(null)
                  void handleSend()
                }
              }}
            />
            <div className="composer-bar">
              <span className="composer-hint">
                {running
                  ? pending > 0
                    ? `正在执行 · 已排队 ${pending} 条 · 可在队列里选择「引导」插队`
                    : '正在执行 · Enter 排到队尾'
                  : 'Shift+Enter 换行 · / 命令 · @ 文件 · 可粘贴图片或添加文件'}
              </span>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <input
                  ref={fileInputRef}
                  type="file"
                  accept="image/png,image/jpeg,image/gif,image/webp,video/mp4,video/webm,video/quicktime,audio/mpeg,audio/wav,audio/ogg,audio/mp4"
                  multiple
                  style={{ display: 'none' }}
                  onChange={(event) => {
                    const files = Array.from(event.target.files ?? [])
                    // 清空 value：同一个文件连续选两次也要能触发 change。
                    event.target.value = ''
                    void addAttachmentFiles(files)
                  }}
                />
                {!running ? (
                  <Tooltip title="添加附件">
                    <button
                      type="button"
                      className="composer-icon-btn"
                      onClick={() => fileInputRef.current?.click()}
                    >
                      <PictureOutlined />
                    </button>
                  </Tooltip>
                ) : null}
                {!running && canRegenerate ? (
                  <Tooltip title="重新生成上一轮回答">
                    <button
                      type="button"
                      className="composer-icon-btn"
                      onClick={() => void handleRegenerate()}
                    >
                      <RedoOutlined />
                    </button>
                  </Tooltip>
                ) : null}
                {running ? (
                  <>
                    {/* 忙时的发送就是「排到队尾」；插队是队列表中某一条上的独立动作。 */}
                    <Tooltip title="排到队尾：当前回合结束后依次发送">
                      <button
                        type="button"
                        className="stop-btn"
                        disabled={input.trim().length === 0 && drafts.length === 0}
                        onClick={() => void handleSend()}
                      >
                        <PlusOutlined /> 排队
                      </button>
                    </Tooltip>
                    <button type="button" className="stop-btn" onClick={handleStop}>
                      <StopOutlined /> 停止
                    </button>
                  </>
                ) : (
                  <Tooltip title="发送 (Enter)">
                    <button
                      type="button"
                      className="send-btn"
                      disabled={!canSend}
                      onClick={() => void handleSend()}
                    >
                      <ArrowUpOutlined />
                    </button>
                  </Tooltip>
                )}
              </div>
            </div>
          </div>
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
      <FilePreview
        path={previewPath?.path ?? null}
        line={previewPath?.line}
        sessionId={sessionId}
        onClose={() => setPreviewPath(null)}
      />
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
  if (content.startsWith(TOOL_FAILURE_RESULT)) return 'error'
  return 'ok'
}

/** 把持久化消息组装成界面项：一轮模型输出只占一个气泡，工具结果按 id 回填。 */
function groupHistory(history: Message[], inFlight = false): ChatItem[] {
  const items: ChatItem[] = []
  let turnUserSeq = 0
  // toolCallId → 该调用在 items 中的落点，用于回填工具结果。
  const pending = new Map<string, { itemIndex: number; toolIndex: number }>()
  // 当前轮助手气泡在 items 中的下标；-1 表示还没有。
  // 一轮会落多行（助手发起调用 → 工具结果 → 助手最终回答），
  // 它们必须合成一个气泡，否则删除时看起来只删掉了一段。
  let bubbleIndex = -1

  for (const msg of history) {
    if (msg.role === 'user') {
      bubbleIndex = -1
      turnUserSeq = msg.seq
      items.push({
        id: msg.id,
        seq: msg.seq,
        role: 'user',
        content: msg.content,
        reasoning: '',
        tools: [],
        attachments: (msg.attachments ?? []).map((item) => ({
          id: item.id,
          name: item.name,
          mimeType: item.mimeType,
          path: item.path,
          bytes: item.bytes,
        })),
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
          ...tool,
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
    const baseIndex = bubbleIndex >= 0 ? items[bubbleIndex].tools.length : 0
    const tools: ToolCallView[] = (msg.toolCalls ?? []).map((call, offset) => {
      const index = baseIndex + offset
      pending.set(call.id, { itemIndex: bubbleIndex >= 0 ? bubbleIndex : items.length, toolIndex: index })
      return {
        callId: call.id,
        index,
        name: call.name,
        arguments: call.arguments,
        content: '',
        // 历史里的 tool_call 只有在「回合已经结束」时才给定局：
        // 未配对上就保持「已中断」。
        // 回合仍在跑（重挂载撞上审批挂起）时它还没拿到结果，
        // 必须显示「运行中」——否则用户会看到「失败」而误以为工具挂了。
        status: (inFlight ? 'running' : 'interrupted') as ToolStatus,
        durationMs: 0,
        error: '',
      }
    })

    if (bubbleIndex >= 0) {
      // 同一轮的后续段落：并入已有气泡，序号取最后一条（它是分支与删除的边界）。
      const prev = items[bubbleIndex]
      items[bubbleIndex] = {
        ...prev,
        id: msg.id,
        seq: msg.seq,
        content: joinParagraphs(prev.content, msg.content),
        reasoning: joinParagraphs(prev.reasoning, msg.reasoning || ''),
        tools: [...prev.tools, ...tools],
        promptTokens: prev.promptTokens + msg.promptTokens,
        completionTokens: prev.completionTokens + msg.completionTokens,
        feedback: normalizeFeedback(msg.feedback) || prev.feedback,
        // 失败文案落在该轮最后一条助手行上；前面的段落没有值，
        // 因此不能拿空串把它覆盖成「没失败」。
        error: msg.error || prev.error,
        stopped: msg.stopped || prev.stopped,
      }
      continue
    }

    bubbleIndex = items.length
    items.push({
      id: msg.id,
      seq: msg.seq,
      role: 'assistant',
      turnUserSeq,
      content: msg.content,
      reasoning: msg.reasoning || '',
      tools,
      attachments: [],
      pending: false,
      createdAt: msg.createdAt,
      promptTokens: msg.promptTokens,
      completionTokens: msg.completionTokens,
      feedback: normalizeFeedback(msg.feedback),
      // 历史消息没有 recorded 耗时：从相邻时间戳推算会引入噪声，直接置 0。
      durationMs: 0,
      // 停止是数据库事实：由后端随消息写入，回放时直接读回，
      // 不能靠 done 事件或本地变量——两者都活不过面板重挂载。
      stopped: msg.stopped || false,
      // 失败同理：只靠 done 事件的 payload.error 会丢在重挂载里，
      // 切回会话后那一轮会被画成「完成」（用户实际报障）。
      error: msg.error || '',
      continued: false,
    })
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

/** 后端工具状态是字符串，归一化成界面联合类型。 */
function normalizeToolStatus(status: string): ToolStatus {
  if (
    status === 'ok' ||
    status === 'denied' ||
    status === 'error' ||
    status === 'interrupted' ||
    status === 'cancelled'
  ) {
    return status
  }
  return 'running'
}

/** 后端评价字段是字符串，只接受 good / bad，其余一律按未评价处理。 */
function normalizeFeedback(feedback: string): MessageFeedback {
  if (feedback === 'good' || feedback === 'bad') return feedback
  return ''
}
