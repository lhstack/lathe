import { memo, useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Modal, Tooltip } from 'antd'
import {
  CaretDownOutlined,
  CaretRightOutlined,
  CheckOutlined,
  CopyOutlined,
  CodeOutlined,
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
import SearchCard from './SearchCard'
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
  earlierTurns?: number
  hasOlderMessages?: boolean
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
  /** 暴露对话容器的定位入口，供轮次和待办跳转。 */
  onScrollReady?: (scroll: (index: number, align?: 'start' | 'end') => void) => void
  /** 当前视口首个可见消息所属轮次。 */
  onCurrentTurnChange?: (turn: number) => void
  pinned?: boolean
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

function MessageSource({ text, onClose }: { text: string; onClose: () => void }) {
  const source = useRef<HTMLPreElement>(null)
  useLayoutEffect(() => {
    // Ant 在入场动画结束时才接管焦点，之前 Esc 仍可能发给打开弹窗的按钮。
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.isComposing || event.defaultPrevented) return
      if (event.key === 'Escape') {
        onClose()
        return
      }
      if (!(event.ctrlKey || event.metaKey) || event.altKey || event.shiftKey || event.key.toLowerCase() !== 'a') return
      // 原文是普通文本，浏览器默认会全选整页。即使焦点在弹窗按钮上，也只选取正文。
      const body = source.current
      const selection = window.getSelection()
      if (!body || !selection) return
      event.preventDefault()
      body.focus({ preventScroll: true })
      selection.selectAllChildren(body)
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [onClose])
  return (
    <Modal
      open
      title="消息原文"
      width={800}
      onCancel={onClose}
      afterOpenChange={(visible) => { if (visible) source.current?.focus({ preventScroll: true }) }}
      footer={<CopyButton text={text} />}
    >
      <pre ref={source} tabIndex={0} className="message-source">{text}</pre>
    </Modal>
  )
}

/** 与复制使用同一份消息正文；纯文本节点保留 Markdown 和 HTML 字面量。 */
function MessageTextActions({ text }: { text: string }) {
  const [open, setOpen] = useState(false)
  if (!text) return null
  return (
    <>
      <CopyButton text={text} />
      <button type="button" className="msg-action" aria-label="原文" onClick={() => setOpen(true)}>
        <CodeOutlined /> 原文
      </button>
      {open ? <MessageSource text={text} onClose={() => setOpen(false)} /> : null}
    </>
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
    <button type="button" className="msg-action" aria-label={copied ? '已复制' : '复制'} onClick={() => void handleCopy()}>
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
        <MessageTextActions text={item.content} />
        {onFeedback && item.seq > 0 && !item.id.startsWith('stream-') ? (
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
        {onRegenerate && isLastTurn ? (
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
            <span className="tool-group-preview-name">{last.name}</span>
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
      {item.searches?.map((record) => <SearchCard key={record.id} record={record} />)}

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

// 历史按轮分页。已加载的消息始终按实际高度排版，滚动途中不替换占位或补偿行高。
function MessageList({
  items, onRegenerate, onFeedback, onBranch, onDelete, onCancelTool, onOpenPath, sessionId,
  onScrollReady, onCurrentTurnChange, onAtBottomChange, pinned = true, earlierTurns = 0,
  hasOlderMessages = false, loadingOlderMessages = false, onLoadOlder,
}: Props) {
  const rowsRef = useRef<HTMLDivElement>(null)
  const firstRow = useRef<{ node: HTMLElement; offset: number } | null>(null)
  const visibleScrollerRef = useRef<HTMLElement | null>(null)
  const visibleTurnFrameRef = useRef<number | null>(null)
  // 内容变高时旧 scrollTop 暂时不在底部，并不表示用户上翻了。
  const following = useRef(pinned)
  const lastTop = useRef(0)
  const lastBottom = useRef(0)
  // 下滚时记录这一手势要到达的底部；派发 scroll 前，下一段正文可能已经提交。
  const downTarget = useRef<number | null>(null)
  const dragging = useRef(false)
  const touchY = useRef<number | null>(null)
  // 靠近末尾时多轮可能共用同一个最大 scrollTop，点击的轮次应优先于上一轮露出的尾部。
  const selectedIndex = useRef<number | null>(null)
  const setFollowing = useCallback((next: boolean) => {
    downTarget.current = null
    if (following.current === next) return
    following.current = next
    onAtBottomChange?.(next)
  }, [onAtBottomChange])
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
    const selected = selectedIndex.current
    if (selected !== null && scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= 4) {
      const target = scroller.querySelector<HTMLElement>(`.msg-user[data-index="${selected}"]`)
      if (target && target.getBoundingClientRect().bottom > viewportTop) {
        onCurrentTurnChangeRef.current?.(turnByIndexRef.current[selected])
        return
      }
    }
    selectedIndex.current = null
    // 行按 DOM 顺序纵向排列。滚动时只需二分查找首个底边进入视口的气泡。
    const rows = rowsRef.current?.children
    if (!rows) return
    let low = 0, high = rows.length
    while (low < high) {
      const mid = (low + high) >>> 1
      if (rows[mid].getBoundingClientRect().bottom <= viewportTop) low = mid + 1
      else high = mid
    }
    if (low === rows.length || rows[low].getBoundingClientRect().top >= viewportBottom) return
    const turn = turnByIndexRef.current[low]
    if (turn > 0) onCurrentTurnChangeRef.current?.(turn)
  }, [])
  // 跟随是读者的选择；只有主动上翻或导航能暂停，不能从程序滚动推断用户意图。
  const alignBottom = useCallback(() => {
    const el = visibleScrollerRef.current
    if (!following.current || !el?.clientHeight) return
    const max = el.scrollHeight - el.clientHeight
    if (max - el.scrollTop > 1) el.scrollTop = max
    lastTop.current = el.scrollTop
  }, [])
  const scheduleVisibleTurnRefresh = useCallback(() => {
    if (visibleTurnFrameRef.current !== null) return
    visibleTurnFrameRef.current = window.requestAnimationFrame(() => {
      visibleTurnFrameRef.current = null
      alignBottom()
      refreshVisibleTurn()
    })
  }, [alignBottom, refreshVisibleTurn])
  const handleScroll = useCallback(() => {
    const el = visibleScrollerRef.current
    if (!el) return
    const top = el.scrollTop
    const max = el.scrollHeight - el.clientHeight
    if (dragging.current && top < Math.min(lastTop.current, max) - 1) setFollowing(false)
    else if (top > lastTop.current && (downTarget.current !== null || dragging.current)) {
      const target = Math.min(downTarget.current ?? max, max)
      if (top >= target - 2) setFollowing(true)
    }
    lastTop.current = top
    lastBottom.current = max
    scheduleVisibleTurnRefresh()
  }, [scheduleVisibleTurnRefresh, setFollowing])
  const scrollTo = useCallback((index: number, align: 'start' | 'end' = 'start') => {
    const el = visibleScrollerRef.current
    if (!el || index < 0) return
    selectedIndex.current = align === 'start' ? index : null
    setFollowing(align === 'end')
    if (align === 'end') {
      alignBottom()
      return
    }
    const target = rowsRef.current?.children[index]
    if (!target) return
    el.scrollTop = Math.floor(el.scrollTop + target.getBoundingClientRect().top - el.getBoundingClientRect().top - el.clientTop)
    lastTop.current = el.scrollTop
    scheduleVisibleTurnRefresh()
  }, [alignBottom, scheduleVisibleTurnRefresh, setFollowing])
  useLayoutEffect(() => { onScrollReady?.(scrollTo) }, [onScrollReady, scrollTo])
  const observerRef = useRef<ResizeObserver | null>(null)
  const handleScrollEnd = useCallback(() => { downTarget.current = null }, [])
  const handleScrollerRef = useCallback((next: HTMLDivElement | null) => {
    if (visibleScrollerRef.current === next) return
    visibleScrollerRef.current?.removeEventListener('scroll', handleScroll)
    visibleScrollerRef.current?.removeEventListener('scrollend', handleScrollEnd)
    observerRef.current?.disconnect()
    if (visibleTurnFrameRef.current !== null) window.cancelAnimationFrame(visibleTurnFrameRef.current)
    visibleTurnFrameRef.current = null
    visibleScrollerRef.current = next
    dragging.current = false
    downTarget.current = null
    if (!next) return
    lastTop.current = next.scrollTop
    lastBottom.current = next.scrollHeight - next.clientHeight
    next.addEventListener('scrollend', handleScrollEnd)
    next.addEventListener('scroll', handleScroll, { passive: true })
    const observer = new ResizeObserver(() => {
      // 正文增长时更新阅读位置对应的底部。若浏览器已先滚动，保留滚动前的值直到 scroll 派发。
      if (next.scrollTop === lastTop.current) lastBottom.current = next.scrollHeight - next.clientHeight
      alignBottom()
      scheduleVisibleTurnRefresh()
    })
    observerRef.current = observer
    observer.observe(next)
    if (rowsRef.current) observer.observe(rowsRef.current, { box: 'border-box' })
    scheduleVisibleTurnRefresh()
  }, [alignBottom, handleScroll, handleScrollEnd, scheduleVisibleTurnRefresh])
  useLayoutEffect(() => {
    following.current = pinned
  }, [pinned])
  const firstId = items[0]?.id
  useLayoutEffect(() => {
    const el = visibleScrollerRef.current
    const node = rowsRef.current?.firstElementChild
    const previous = firstRow.current
    if (!el || !(node instanceof HTMLElement)) {
      firstRow.current = null
      return
    }
    // 只在前插时按原首行的位移补偿一次。offsetTop 不含用户在请求期间的滚动，
    // 也不含尾部同时新增的文字；最后一页移除「加载更早消息」的高度一并计入。
    if (!following.current && previous && previous.node !== node && el.contains(previous.node)) {
      el.scrollTop += previous.node.offsetTop - previous.offset
      lastTop.current = el.scrollTop
      downTarget.current = null
      selectedIndex.current = null
    }
    firstRow.current = { node, offset: node.offsetTop }
    scheduleVisibleTurnRefresh()
  }, [firstId, hasOlderMessages, scheduleVisibleTurnRefresh])
  useLayoutEffect(alignBottom, [items, pinned, alignBottom])
  const handleScrollInput = (target: EventTarget, down: boolean) => {
    const el = visibleScrollerRef.current
    // 弹窗的事件也会沿 React 树冒泡；工具区和代码块内的滚动优先交给内层。
    if (!el || !(target instanceof Element) || !el.contains(target)) return
    const inner = target.closest('.msg-tools, .search-detail, pre')
    if (inner && (down ? inner.scrollTop + inner.clientHeight < inner.scrollHeight - 1 : inner.scrollTop > 0)) return
    if (!down) {
      if (el.scrollHeight > el.clientHeight) setFollowing(false)
    } else if (!following.current) {
      // 合成线程可能已滚到上一帧的底部，主线程在收到 wheel 前又提交了一段回复。
      const bottom = el.scrollHeight - el.clientHeight
      const reachedPrevious = el.scrollTop > lastTop.current && lastBottom.current > lastTop.current
        && Math.abs(lastBottom.current - el.scrollTop) <= 2
      if (bottom - el.scrollTop <= 2 || reachedPrevious) setFollowing(true)
      else downTarget.current = bottom
    }
  }
  if (items.length === 0) return null

  const assistant = (item: ChatItem, relativeIndex: number) => (
    <AssistantMessage
      key={item.id}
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
  )
  return (
    <div
      ref={handleScrollerRef}
      tabIndex={0}
      className="thread-virtual"
      onClickCapture={(event) => {
        // 手动展开工具或思考过程时保留阅读位置，让新增内容从点击处往下展开。
        const head = event.target instanceof Element && event.target.closest('.tool-group-head, .tool-head, .reasoning-toggle')
        const el = visibleScrollerRef.current
        if (!head || !el) return
        setFollowing(false)
        window.requestAnimationFrame(() => {
          if (visibleScrollerRef.current !== el || !el.contains(head) || following.current) return
          if (el.scrollHeight - el.clientHeight - el.scrollTop <= 1) setFollowing(true)
        })
      }}
      onPointerDownCapture={(event) => { dragging.current = event.pointerType === 'mouse' }}
      onPointerUpCapture={() => { dragging.current = false }}
      onPointerCancelCapture={() => { dragging.current = false }}
      onPointerLeave={() => { dragging.current = false }}
      onTouchStartCapture={(event) => { touchY.current = event.touches[0]?.clientY ?? null }}
      onTouchMoveCapture={(event) => {
        if (event.touches.length !== 1) return
        const y = event.touches[0].clientY
        if (touchY.current !== null && y !== touchY.current) handleScrollInput(event.target, y < touchY.current)
        touchY.current = y
      }}
      onKeyDownCapture={(event) => {
        // End 是明确的回底命令。上一次翻页动画的 scrollend 可能晚于这次按键到达。
        if (event.key === 'End' && !event.shiftKey && event.target === visibleScrollerRef.current) {
          event.preventDefault()
          scrollTo(items.length - 1, 'end')
        } else if (['Home', 'PageUp', 'ArrowUp'].includes(event.key) || (event.shiftKey && event.key === ' ')) {
          handleScrollInput(event.target, false)
        } else if (['End', 'PageDown', 'ArrowDown', ' '].includes(event.key)) {
          handleScrollInput(event.target, true)
        }
      }}
      onWheelCapture={(event) => {
        if (event.deltaY && !event.ctrlKey) handleScrollInput(event.target, event.deltaY > 0)
      }}
    >
      {hasOlderMessages && (
        <div className="history-load-more" aria-live="polite">
          <button type="button" disabled={loadingOlderMessages} onClick={onLoadOlder}>
            {loadingOlderMessages ? '正在加载更早消息…' : '加载更早消息'}
          </button>
        </div>
      )}
      <div className="thread-inner" ref={rowsRef}>
      {items.map((item, relativeIndex) => {
        if (item.role === 'system') return <div key={item.id} className="msg-system" data-index={relativeIndex}>{item.content}</div>
        if (item.role === 'user') return (
          <div key={item.id} className="msg-user" data-index={relativeIndex}>
            <div className="msg-user-stack">
              <MessageAttachments items={item.attachments} />
              {item.content ? <div className="msg-user-bubble">{item.content}</div> : null}
              {item.searches?.map((record) => <SearchCard key={record.id} record={record} />)}
              {item.error ? <div className="msg-error">{item.error}</div> : null}
              {item.error || item.stopped || item.continued ? (
                <span className={`turn-status ${turnStatus(item)}`}>{TURN_STATUS_LABELS[turnStatus(item)]}</span>
              ) : null}
              <div className="msg-user-actions">
                {item.createdAt ? <span className="msg-actions-time">{formatRelativeTime(item.createdAt)}</span> : null}
                <MessageTextActions text={item.content} />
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
        return assistant(item, relativeIndex)
      })}
      </div>
    </div>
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
