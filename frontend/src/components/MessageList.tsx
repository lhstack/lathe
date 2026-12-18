import { forwardRef, memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Tooltip } from 'antd'
import {
  CaretDownOutlined,
  CaretRightOutlined,
  CheckOutlined,
  CopyOutlined,
  DislikeFilled,
  DislikeOutlined,
  FileImageOutlined,
  ForkOutlined,
  DeleteOutlined,
  LikeFilled,
  LikeOutlined,
  RedoOutlined,
} from '@ant-design/icons'
import Markdown from './Markdown'
import { Virtuoso, type ListProps, type VirtuosoHandle } from 'react-virtuoso'
import MessageAttachments from './MessageAttachments'
import ToolCard from './ToolCard'
import { copyImage } from './AttachmentContextMenu'
import { backend } from '../api/backend'
import { actionError } from '../lib/errors'
import { kindOf } from '../lib/images'
import {
  formatDuration,
  formatRelativeTime,
  formatTokens,
  TURN_STATUS_LABELS,
  turnStatus,
  type AttachmentView,
  type ChatItem,
  type MessageFeedback,
  type ToolCallView,
  type ToolStatus,
} from '../types/chat'

interface Props {
  items: ChatItem[]
  firstItemIndex?: number
  earlierTurns?: number
  hasOlderMessages?: boolean
  /** 当前页是否因超大轮次按消息块分段，提示用户继续向上加载。 */
  historyTruncated?: boolean
  loadingOlderMessages?: boolean
  onLoadOlder?: () => void
  onRegenerate?: (item: ChatItem) => void
  onFeedback?: (item: ChatItem, feedback: MessageFeedback) => void
  /** 分支：回调带上这一轮最后一条已落库消息的序号。 */
  onBranch?: (turn: number, untilSeq: number) => void
  /** 删除单条消息；未落库（seq 为 0）与运行中的消息不会触发。 */
  onDelete?: (item: ChatItem) => void
  /**
   * 取消一次运行中的工具调用。
   *
   * 不传时工具卡不显示取消按钮（例如轨迹面板等只读场景）。
   */
  onCancelTool?: (tool: ToolCallView) => void
  /**
   * 会话 id：正文里的图片与路径引用要靠它读取工作区文件。
   *
   * 不传时图片只能展示外链，本地路径直接提示无法显示。
   */
  sessionId?: string
  /**
   * 点击正文里的路径引用（如 `internal/tools/tools.go`）时触发。
   *
   * 不传时引用只是普通行内代码，不做成可点击但打不开的假链接。
   */
  onOpenPath?: (path: string, line?: number) => void
  /** 暴露虚拟列表定位入口，使轨迹/待办仍可跳到原消息索引。 */
  onVirtualizerReady?: (scroll: (index: number, align?: 'start' | 'end') => void) => void
  /** 当前视口首个可见消息所属轮次。 */
  onCurrentTurnChange?: (turn: number) => void
  onAtBottomChange?: (atBottom: boolean) => void
}

/** 思考内容：默认折叠，与 Codex 一致，避免占据过多版面。 */
function Reasoning({ text }: { text: string }) {
  const [open, setOpen] = useState(false)
  const lines = text.split('\n').length
  return (
    <div className="reasoning">
      <button type="button" className="reasoning-toggle" onClick={() => setOpen((v) => !v)}>
        {open ? (
          <CaretDownOutlined style={{ fontSize: 10 }} />
        ) : (
          <CaretRightOutlined style={{ fontSize: 10 }} />
        )}
        思考过程{lines > 1 ? ` · ${lines} 行` : ''}
      </button>
      {open ? <div className="reasoning-body">{text}</div> : null}
    </div>
  )
}

/** 复制按钮：成功后短暂反馈，失败不伪造成功。 */
function CopyButton({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)
  const { message } = AntApp.useApp()

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1500)
    } catch (err) {
      message.error(actionError('复制失败', err))
    }
  }

  return (
    <button type="button" className="msg-action" onClick={() => void handleCopy()}>
      {copied ? <CheckOutlined /> : <CopyOutlined />} {copied ? '已复制' : '复制'}
    </button>
  )
}

/**
 * 复制图片按钮：气泡底部操作行里的「复制图片」，与「复制正文」并列。
 *
 * 图片的 dataURL 要先从附件读回来，所以这里按 path 自行回读一次，
 * 不复用缩略图组件的状态——缩略图可以卸载（例如折叠），而按钮常在。
 * 尚未落盘的草稿（path 为空）没有可读来源，此时只认本地 dataUrl。
 */
function CopyImageButton({ item }: { item: AttachmentView }) {
  const [busy, setBusy] = useState(false)
  const { message } = AntApp.useApp()
  const label = item.name || '图片'

  const handleCopy = async () => {
    setBusy(true)
    try {
      const dataUrl =
        item.dataUrl || (item.path ? await backend.readAttachment(item.path, item.mimeType) : '')
      if (!dataUrl) {
        throw new Error('这张图片还没有存到磁盘，暂时不能复制')
      }
      await copyImage(item, dataUrl)
      message.success('图片已复制')
    } catch (err) {
      message.error(actionError('复制图片失败', err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Tooltip title={`复制图片：${label}`}>
      <button
        type="button"
        className="msg-action"
        disabled={busy}
        onClick={() => void handleCopy()}
      >
        <FileImageOutlined /> 复制图片
      </button>
    </Tooltip>
  )
}

/** 把一轮里所有工具调用耗时相加，作为该轮的额外成本提示。 */
function totalToolDuration(item: ChatItem): string {
  const total = item.tools.reduce((sum, tool) => sum + (tool.durationMs || 0), 0)
  return formatDuration(total)
}

/**
 * 助手消息的操作条。
 *
 * 只在轮次结束后出现：流式输出期间任何操作都会与正在写入的消息打架。
 * 分支只允许在最后一轮上使用——中间轮分支出来的会话缺后续上下文。
 */
function AssistantActions({
  item,
  turn,
  branchSeq,
  isLastTurn,
  onRegenerate,
  onFeedback,
  onBranch,
  onDelete,
}: {
  item: ChatItem
  turn: number
  branchSeq: number
  isLastTurn: boolean
  onRegenerate?: Props['onRegenerate']
  onFeedback?: Props['onFeedback']
  onBranch?: Props['onBranch']
  onDelete?: Props['onDelete']
}) {
  const status = turnStatus(item)
  const duration = formatDuration(item.durationMs)

  return (
    <div className="msg-actions">
      <span className="msg-actions-status">
        {/*
         * 未落地的回合不能标「完成」：pending 表示这一轮还在流式生成中。
         * 早前只看 error/stopped，会把正在跑的回合也写成完成，
         * 于是同一个气泡上同时出现「完成」和工具卡片的「运行中」。
         */}
        <span className={`turn-status ${item.pending ? 'running' : status}`}>
          {item.pending ? '执行中' : TURN_STATUS_LABELS[status]}
        </span>
        {duration ? <span className="msg-actions-duration">{`用时 ${duration}`}</span> : null}
        {item.createdAt ? (
          <span className="msg-actions-time">{formatRelativeTime(item.createdAt)}</span>
        ) : null}
      </span>

      <span className="msg-actions-buttons">
        {item.content ? <CopyButton text={item.content} /> : null}
        {onFeedback ? (
          <>
            <Tooltip title="回答不错">
              <button
                type="button"
                className={`msg-action${item.feedback === 'good' ? ' active' : ''}`}
                onClick={() => onFeedback(item, item.feedback === 'good' ? '' : 'good')}
              >
                {item.feedback === 'good' ? <LikeFilled /> : <LikeOutlined />}
              </button>
            </Tooltip>
            <Tooltip title="回答有问题">
              <button
                type="button"
                className={`msg-action${item.feedback === 'bad' ? ' active bad' : ''}`}
                onClick={() => onFeedback(item, item.feedback === 'bad' ? '' : 'bad')}
              >
                {item.feedback === 'bad' ? <DislikeFilled /> : <DislikeOutlined />}
              </button>
            </Tooltip>
          </>
        ) : null}
        {onRegenerate ? (
          <Tooltip title="重新生成这一轮">
            <button type="button" className="msg-action" onClick={() => onRegenerate(item)}>
              <RedoOutlined />
            </button>
          </Tooltip>
        ) : null}
        {onBranch ? (
          <Tooltip
            title={
              branchSeq > 0
                ? isLastTurn
                  ? '从这一轮末尾分支出新会话'
                  : '只能在最后一轮上新建分支'
                : '这一轮还没落库，暂时不能分支'
            }
          >
            <button
              type="button"
              className="msg-action"
              disabled={!isLastTurn || branchSeq <= 0}
              onClick={() => onBranch(turn, branchSeq)}
            >
              <ForkOutlined />
            </button>
          </Tooltip>
        ) : null}
        {onDelete ? (
          <Tooltip title={item.seq > 0 ? '删除这一轮（提问与全部回复，含工具记录）' : '这一轮还没落库，暂时不能删除'}>
            <button
              type="button"
              className="msg-action danger"
              disabled={item.seq <= 0}
              onClick={() => onDelete(item)}
            >
              <DeleteOutlined />
            </button>
          </Tooltip>
        ) : null}
      </span>
    </div>
  )
}

/** 工具组摘要用的状态文案与图标。 */
const TOOL_STATUS_TEXT: Record<ToolStatus, string> = {
  running: '运行中',
  ok: '完成',
  denied: '已拒绝',
  error: '失败',
  interrupted: '已中断',
  cancelled: '已取消',
}

/**
 * 工具调用组：把同一轮的全部工具卡收进一个可折叠区块。
 *
 * **总是默认收起**，只显示一行摘要（例如「12 次工具调用 · 2 个失败」）。
 * 理由与 PI-Desktop 一致：一次复杂任务的工具调用可达几十个，
 * 全部铺开会把回复正文挤出视野，用户实际上只想先看结论。
 *
 * 运行中也不例外：摘要行已经点名了最后一个工具及其状态（如
 * 「3 次工具调用 · 1 个运行中 · run_command 运行中」），
 * 足以判断卡在哪个工具上；要看向下展开即可。
 */
function ToolGroup({
  item,
  onCancelTool,
}: {
  item: ChatItem
  onCancelTool?: Props['onCancelTool']
}) {
  const [open, setOpen] = useState(false)

  const failed = item.tools.filter(
    (tool) => tool.status === 'error' || tool.status === 'denied',
  ).length
  const interrupted = item.tools.filter((tool) => tool.status === 'interrupted').length
  const cancelled = item.tools.filter((tool) => tool.status === 'cancelled').length
  const running = item.tools.filter((tool) => tool.status === 'running').length

  // 摘要里点名最后一个工具：用户扫一眼就知道这轮在做什么。
  const last: ToolCallView = item.tools[item.tools.length - 1]

  return (
    <div className={open ? 'tool-group open' : 'tool-group'}>
      <button
        type="button"
        className="tool-group-head"
        onClick={() => setOpen((v) => !v)}
        title={open ? '收起工具调用' : '展开工具调用'}
      >
        {open ? (
          <CaretDownOutlined style={{ fontSize: 10 }} />
        ) : (
          <CaretRightOutlined style={{ fontSize: 10 }} />
        )}
        <span className="tool-group-title">
          {item.tools.length} 次工具调用
          {running > 0 ? ` · ${running} 个运行中` : ''}
          {failed > 0 ? ` · ${failed} 个失败` : ''}
          {interrupted > 0 ? ` · ${interrupted} 个已中断` : ''}
          {cancelled > 0 ? ` · ${cancelled} 个已取消` : ''}
        </span>
        {open ? null : (
          <span className="tool-group-preview">
            {last.name}
            <span className="tool-group-preview-status">
              {TOOL_STATUS_TEXT[last.status]}
            </span>
          </span>
        )}
      </button>
      {open ? (
        <div className="msg-tools">
          {item.tools.map((tool) => (
            <ToolCard
              key={`${item.id}-tool-${tool.callId || tool.index}`}
              tool={tool}
              onCancel={onCancelTool}
            />
          ))}
        </div>
      ) : null}
    </div>
  )
}

/** 助手消息：思考 → 工具调用 → 正文 → 错误 → 操作条。 */
const AssistantMessage = memo(function AssistantMessage(props: {
  item: ChatItem
  index: number
  turn: number
  branchSeq: number
  isLastTurn: boolean
  onRegenerate?: Props['onRegenerate']
  onFeedback?: Props['onFeedback']
  onBranch?: Props['onBranch']
  onDelete?: Props['onDelete']
  onCancelTool?: Props['onCancelTool']
  onOpenPath?: Props['onOpenPath']
  sessionId?: string
}) {
  const { item, index, turn, branchSeq, isLastTurn, onRegenerate, onFeedback, onBranch, onDelete, onCancelTool, onOpenPath, sessionId } = props
  const toolDuration = totalToolDuration(item)

  return (
    <div className="msg-assistant" data-turn={turn} data-index={index}>
      <div className="msg-role-line">
        <span className="msg-role">助手</span>
        {turn > 0 ? <span className="msg-turn">第 {turn} 轮</span> : null}
        {item.tools.length > 0 ? (
          <span className="msg-turn">
            {item.tools.length} 次工具调用{toolDuration ? ` · ${toolDuration}` : ''}
          </span>
        ) : null}
        {item.promptTokens > 0 || item.completionTokens > 0 ? (
          <span className="msg-turn">
            {formatTokens(item.promptTokens)} 入 / {formatTokens(item.completionTokens)} 出
          </span>
        ) : null}
      </div>

      {item.reasoning ? <Reasoning text={item.reasoning} /> : null}

      {item.tools.length > 0 ? <ToolGroup item={item} onCancelTool={onCancelTool} /> : null}

      {item.content ? (
        <Markdown content={item.content} sessionId={sessionId} onOpenPath={onOpenPath} />
      ) : null}

      {item.pending ? <span className="caret" /> : null}

      {item.error ? <div className="msg-error">{item.error}</div> : null}

      {!item.pending ? (
        <AssistantActions
          item={item}
          turn={turn}
          branchSeq={branchSeq}
          isLastTurn={isLastTurn}
          onRegenerate={onRegenerate}
          onFeedback={onFeedback}
          onBranch={onBranch}
          onDelete={onDelete}
        />
      ) : null}
    </div>
  )
})

/** 每个会话只渲染视口附近的消息节点，Virtuoso 按实测高度维护锚点。 */
const VirtualList = forwardRef<HTMLDivElement, ListProps>(function VirtualList({ children, style, ...props }, ref) {
  return <div ref={ref} style={style} data-testid={props['data-testid']} className="thread-inner">{children}</div>
})

type HistoryContext = Pick<Props, 'hasOlderMessages' | 'historyTruncated' | 'loadingOlderMessages' | 'onLoadOlder'>

function HistoryHeader({ context }: { context: HistoryContext }) {
  if (!context.hasOlderMessages) return null
  return (
    <div className="history-load-more" aria-live="polite">
      <button type="button" disabled={context.loadingOlderMessages} onClick={context.onLoadOlder}>
        {context.loadingOlderMessages ? '正在加载更早消息…' : context.historyTruncated ? '加载更早消息（当前轮次较长）' : '加载更早消息'}
      </button>
    </div>
  )
}

const virtualComponents = { List: VirtualList, Header: HistoryHeader }

function MessageList({
  items, onRegenerate, onFeedback, onBranch, onDelete, onCancelTool, onOpenPath, sessionId,
  onVirtualizerReady, onCurrentTurnChange, onAtBottomChange, firstItemIndex = 0, earlierTurns = 0,
  hasOlderMessages = false, historyTruncated = false, loadingOlderMessages = false, onLoadOlder,
}: Props) {
  const listRef = useRef<VirtuosoHandle>(null)
  const visibleScrollerRef = useRef<HTMLElement | null>(null)
  const visibleTurnFrameRef = useRef<number | null>(null)
  const loadOlder = useCallback(() => {
    if (hasOlderMessages && !loadingOlderMessages) onLoadOlder?.()
  }, [hasOlderMessages, loadingOlderMessages, onLoadOlder])
  const scrollTo = useCallback((index: number, align: 'start' | 'end' = 'start') => {
    // Virtuoso 的定位 API 使用数组下标，itemContent 回调才带 firstItemIndex 偏移。
    if (index >= 0) listRef.current?.scrollToIndex({ index, align, behavior: 'auto' })
  }, [])
  useEffect(() => { onVirtualizerReady?.(scrollTo) }, [onVirtualizerReady, scrollTo])
  const { branchSeq, lastTurnIndex, turnByIndex } = useMemo(() => indexTurns(items, earlierTurns), [items, earlierTurns])
  const turnByIndexRef = useRef(turnByIndex)
  turnByIndexRef.current = turnByIndex
  const onCurrentTurnChangeRef = useRef(onCurrentTurnChange)
  onCurrentTurnChangeRef.current = onCurrentTurnChange
  const refreshVisibleTurn = useCallback(() => {
    const scroller = visibleScrollerRef.current
    if (!scroller) return
    const scrollerBounds = scroller.getBoundingClientRect()
    const viewportTop = scrollerBounds.top + scroller.clientTop
    const viewportBottom = viewportTop + scroller.clientHeight
    let firstVisible: { index: number; top: number } | null = null
    for (const element of scroller.querySelectorAll<HTMLElement>('[data-index]')) {
      const bounds = element.getBoundingClientRect()
      if (bounds.bottom <= viewportTop || bounds.top >= viewportBottom) continue
      const index = Number(element.dataset.index)
      if (!Number.isInteger(index) || index < 0) continue
      if (!firstVisible || bounds.top < firstVisible.top) firstVisible = { index, top: bounds.top }
    }
    if (!firstVisible) return
    const turn = turnByIndexRef.current[firstVisible.index]
    if (turn > 0) onCurrentTurnChangeRef.current?.(turn)
  }, [])
  const scheduleVisibleTurnRefresh = useCallback(() => {
    if (visibleTurnFrameRef.current !== null) window.cancelAnimationFrame(visibleTurnFrameRef.current)
    visibleTurnFrameRef.current = window.requestAnimationFrame(() => {
      visibleTurnFrameRef.current = null
      refreshVisibleTurn()
    })
  }, [refreshVisibleTurn])
  const handleScrollerRef = useCallback((element: HTMLElement | Window | null) => {
    const next = element instanceof HTMLElement ? element : null
    if (visibleScrollerRef.current === next) return
    visibleScrollerRef.current?.removeEventListener('scroll', scheduleVisibleTurnRefresh)
    visibleScrollerRef.current = next
    next?.addEventListener('scroll', scheduleVisibleTurnRefresh, { passive: true })
    scheduleVisibleTurnRefresh()
  }, [scheduleVisibleTurnRefresh])
  useEffect(() => {
    scheduleVisibleTurnRefresh()
    return () => {
      visibleScrollerRef.current?.removeEventListener('scroll', scheduleVisibleTurnRefresh)
      if (visibleTurnFrameRef.current !== null) window.cancelAnimationFrame(visibleTurnFrameRef.current)
    }
  }, [scheduleVisibleTurnRefresh])
  if (items.length === 0) return null

  return (
    <Virtuoso<ChatItem, HistoryContext>
      ref={listRef}
      className="thread-virtual"
      data={items}
      firstItemIndex={firstItemIndex}
      context={{ hasOlderMessages, historyTruncated, loadingOlderMessages, onLoadOlder: loadOlder }}
      initialTopMostItemIndex={{ index: items.length - 1, align: 'end' }}
      computeItemKey={(_index, item) => item.id}
      itemContent={(index, item) => {
        const relativeIndex = index - firstItemIndex
        if (item.role === 'system') return <div className="msg-system" data-index={relativeIndex}>{item.content}</div>
        if (item.role === 'user') return (
          <div className="msg-user" data-index={relativeIndex}>
            <div className="msg-user-stack">
              <MessageAttachments items={item.attachments} />
              {item.content ? <div className="msg-user-bubble">{item.content}</div> : null}
              <div className="msg-user-actions">
                {item.createdAt ? <span className="msg-actions-time">{formatRelativeTime(item.createdAt)}</span> : null}
                <CopyButton text={item.content} />
                {item.attachments.filter((att) => kindOf(att.mimeType) === 'image').map((att) => (
                  <CopyImageButton key={`${item.id}-copy-${att.id}`} item={att} />
                ))}
                {onDelete ? (
                  <Tooltip title={item.seq > 0 ? '删除这一轮（提问与全部回复）' : '这条消息还没落库'}>
                    <button type="button" className="msg-action danger" disabled={item.seq <= 0} onClick={() => onDelete(item)}><DeleteOutlined /></button>
                  </Tooltip>
                ) : null}
              </div>
            </div>
          </div>
        )
        return <AssistantMessage
          item={item}
          index={relativeIndex}
          turn={turnByIndex[relativeIndex]}
          branchSeq={branchSeq[relativeIndex]}
          isLastTurn={lastTurnIndex >= 0 && relativeIndex > lastTurnIndex}
          onRegenerate={onRegenerate}
          onFeedback={onFeedback}
          onOpenPath={onOpenPath}
          sessionId={sessionId}
          onBranch={onBranch}
          onDelete={onDelete}
          onCancelTool={onCancelTool}
        />
      }}
      components={virtualComponents}
      atBottomStateChange={onAtBottomChange}
      scrollerRef={handleScrollerRef}
      rangeChanged={scheduleVisibleTurnRefresh}
      followOutput="auto"
      increaseViewportBy={{ top: 700, bottom: 900 }}
      style={{ height: '100%' }}
    />
  )
}

export default memo(MessageList)
/** 从后往前记录本轮最后一条已落库消息，避免每个气泡重复扫描历史。 */
function indexTurns(items: ChatItem[], earlierTurns: number) {
	const branchSeq: number[] = new Array(items.length)
	const turnByIndex: number[] = new Array(items.length)
	let turn = earlierTurns
	for (let i = 0; i < items.length; i += 1) {
		if (items[i].role === 'user') turn += 1
		turnByIndex[i] = turn
	}
	let lastTurnIndex = -1
	let seq = 0
	for (let i = items.length - 1; i >= 0; i -= 1) {
		const item = items[i]
		if (item.role === 'user') {
			if (lastTurnIndex < 0) lastTurnIndex = i
			seq = 0
			continue
		}
		if (seq === 0 && item.seq > 0) seq = item.seq
		branchSeq[i] = seq
	}
	return { branchSeq, lastTurnIndex, turnByIndex }
}
