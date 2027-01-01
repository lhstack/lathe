import { Fragment, memo, useCallback, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { App as AntApp, Modal, Tooltip } from 'antd'
import {
  CaretDownOutlined,
  CaretRightOutlined,
  CheckOutlined,
  CopyOutlined,
  CodeOutlined,
  DislikeFilled,
  DislikeOutlined,
  ForkOutlined,
  DeleteOutlined,
  LikeFilled,
  LikeOutlined,
  LoadingOutlined,
  RedoOutlined,
  RobotOutlined,
} from '@ant-design/icons'
import { wheelScroll } from '../lib/wheelScroll'
import { hideCitations } from '../lib/citations'
import Markdown from './Markdown'
import { MathText } from './MathText'
import SearchCard, { SEARCH_STATUS, searchLabel } from './SearchCard'
import MessageAttachments from './MessageAttachments'
import RunElapsed from './RunElapsed'
import ToolCard from './ToolCard'
import GeneratedFiles from './GeneratedFiles'
import type { CommandCard, SubagentRun, TaskNotice } from '../api/events'
import type { Commands } from '../pages/useCommands'
import { actionError, humanizeError } from '../lib/errors'
import {
  formatDuration,
  formatRelativeTime,
  formatTokens,
  isTurnInput,
  startsDisplayTurn,
  subagentActivity,
  taskLabel,
  toolCallView,
  TURN_STATUS_LABELS,
  turnStatus,
  type ChatItem,
  type MessageFeedback,
  type SteeringInput,
  type ToolCallView,
  type ToolStatus,
} from '../types/chat'

/** 消息专属控件跟随气泡，列表统一负责排版、分页和滚动。 */
export type MessageListItem = ChatItem & { extra?: ReactNode }

interface Props {
  items: MessageListItem[]
  className?: string
  role?: 'log'
  textOnly?: boolean
  /** 无项目会话的记录也可以读取已发送的附件，不能据此访问工作区。 */
  attachmentScope?: string
  commands?: Commands
  pendingTasks?: TaskNotice[]
  subagents?: ReadonlyMap<string, SubagentRun>
  subagentFocus?: { id: string }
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
  onCancelTool?: (tool: ToolCallView) => Promise<boolean>
  onStopCodexTurn?: (turnId: string, callId: string) => void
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
const innerScrollSelector = '.msg-tools, .tool-body, .diff-block, .search-detail, .reasoning-body, .subagent-transcript, .subagent-detail > .msg-error, pre'

function* innerScrollers(target: Element, thread: HTMLElement) {
  let node = target.closest<HTMLElement>(innerScrollSelector)
  while (node && thread.contains(node)) {
    yield node
    node = node.parentElement?.closest<HTMLElement>(innerScrollSelector) ?? null
  }
}

function restoreTogglePosition(head: HTMLButtonElement, top: number, thread: HTMLElement, reading: boolean) {
  // 内层只处理自身可见范围。跟随时对话外层只能由置底逻辑定位。
  const boxes = [...innerScrollers(head, thread)]
  if (reading) boxes.push(thread)
  if (!boxes.length) return
  // 工具标题与取消按钮同在一行，其他标题的下一项就是详情。
  const row = head.closest('.tool-head-row') ?? head
  const body = head.getAttribute('aria-expanded') === 'true' ? row.nextElementSibling : null
  const detail = body?.getBoundingClientRect()
  // 列表按实际首行（含边框）计算，不能把默认展开的错误详情也算进来。
  const card = body?.matches('.msg-tools') ? body.firstElementChild : null
  const title = card?.querySelector('.tool-head-row, .tool-group-head, .msg-task-head')
  const lineHeight = card instanceof HTMLElement && title
    ? title.getBoundingClientRect().height + (card.offsetHeight - card.clientHeight)
    : 32
  const firstLine = detail ? Math.min(detail.bottom, detail.top + lineHeight) - head.getBoundingClientRect().top : 0
  // 先在工具组/子代理内露出详情首行；外层只补仍被裁掉的部分。
  for (const box of boxes) {
    if (box.scrollHeight <= box.clientHeight) continue
    const bottom = box.getBoundingClientRect().top + box.clientTop + box.clientHeight
    if (firstLine > 0) top = Math.min(top, bottom - firstLine)
    const shift = head.getBoundingClientRect().top - top
    if (Math.abs(shift) > 0.5) box.scrollTop += firstLine > 0 && shift > 0 ? Math.ceil(shift) : shift
  }
}

export function AssistantActivity({ reasoning, searches, tools = [], onCancelTool, onStopCodexTurn }: {
  reasoning?: string
  searches?: ChatItem['searches']
  tools?: ToolCallView[]
  onCancelTool?: Props['onCancelTool']
  onStopCodexTurn?: Props['onStopCodexTurn']
}) {
  return <>
    {reasoning ? <Reasoning text={reasoning} /> : null}
    <SearchGroup records={searches} onStopCodexTurn={onStopCodexTurn} />
    {tools.length > 0 ? <ToolGroup item={{ tools }} onCancelTool={onCancelTool} onStopCodexTurn={onStopCodexTurn} /> : null}
  </>
}

function Reasoning({ text }: { text: string }) {
  const [open, setOpen] = useState(false)
  const lines = text.split('\n').length
  return (
    <div className="reasoning">
      <button type="button" className="reasoning-toggle" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        {open ? (
          <CaretDownOutlined style={{ fontSize: 10 }} />
        ) : (
          <CaretRightOutlined style={{ fontSize: 10 }} />
        )}
        思考过程{lines > 1 ? ` · ${lines} 行` : ''}
      </button>
      {open ? <div className="reasoning-body">{hideCitations(text)}</div> : null}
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
// 执行接力不一定进入新的展示轮；只有下一条普通提问才会换号。
function statusText(item: ChatItem, continuesWithTask: boolean) {
  const status = turnStatus(item)
  return status === 'continued' && continuesWithTask ? '已接续后台任务' : TURN_STATUS_LABELS[status]
}

function AssistantActions({
  item,
  continuesWithTask,
  turn,
  branchSeq,
  isLastTurn,
  onRegenerate,
  onFeedback,
  onBranch,
  onDelete,
}: {
  item: ChatItem
  continuesWithTask: boolean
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
          {item.pending ? '执行中' : statusText(item, continuesWithTask)}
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
 * 工具调用组：把同一助手片段的工具卡收进一个可折叠区块。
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
  onStopCodexTurn,
}: {
  item: Pick<ChatItem, 'tools'>
  onCancelTool?: Props['onCancelTool']
  onStopCodexTurn?: Props['onStopCodexTurn']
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
        aria-expanded={open}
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
              {last.status === 'running' && last.codex?.action === 'cancelling' ? '正在取消' : TOOL_STATUS_TEXT[last.status]}
            </span>
          </span>
        )}
      </button>
      {open ? (
        <div className="msg-tools">
          {item.tools.map((tool) => (
            <ToolCard
              key={tool.callId ? `call-${tool.callId}` : `index-${tool.index}`}
              tool={tool}
              onCancel={onCancelTool}
              onStopCodexTurn={onStopCodexTurn}
            />
          ))}
        </div>
      ) : null}
    </div>
  )
}

function ActivityHeader({ label, summary, open, onToggle }: {
  label: string
  summary: string
  open: boolean
  onToggle: () => void
}) {
  return (
    <button type="button" className="activity-group-head" aria-expanded={open} onClick={onToggle} title={`${label} · ${summary}`}>
      {open ? <CaretDownOutlined /> : <CaretRightOutlined />}
      <span className="tool-group-title">{label}</span>
      <span className="activity-summary">{summary}</span>
    </button>
  )
}

function SearchGroup({ records, onStopCodexTurn }: {
  records: ChatItem['searches']
  onStopCodexTurn?: Props['onStopCodexTurn']
}) {
  if (!records?.length) return null
  // 按首次出现的顺序展示两类操作。旧版合并记录无法反推调用次数，保留原卡片。
  const groups = new Map<string, typeof records>()
  for (const record of records) {
    const label = searchLabel(record)
    const group = groups.get(label)
    if (group) group.push(record)
    else groups.set(label, [record])
  }
  return <>{Array.from(groups, ([label, items]) => (
    <SearchCards key={label} label={label} records={items} onStopCodexTurn={onStopCodexTurn} />
  ))}</>
}

function SearchCards({ label, records, onStopCodexTurn }: {
  label: string
  records: NonNullable<ChatItem['searches']>
  onStopCodexTurn?: Props['onStopCodexTurn']
}) {
  const [open, setOpen] = useState(false)
  if (records.length === 1) return <SearchCard key={records[0].id} record={records[0]} onStopCodexTurn={onStopCodexTurn} />
  const citations = records.reduce((sum, record) => sum + (record.citations?.length ?? 0), 0)
  const summary: string[] = []
  if (citations) summary.push(`${citations} 条引用`)
  if (records.every(record => record.status === 'ok')) summary.push('全部完成')
  else {
    for (const status of ['running', 'error', 'interrupted', 'retried', 'ok'] as const) {
      const count = records.filter(record => record.status === status).length
      if (count) summary.push(`${count} 次${SEARCH_STATUS[status]}`)
    }
  }
  return (
    <div className="tool-group search-group">
      <ActivityHeader label={`${records.length} 次${label}`} summary={summary.join(' · ')} open={open} onToggle={() => setOpen(!open)} />
      {open && <div className="msg-tools activity-items">
        {records.map(record => <SearchCard key={record.id} record={record} onStopCodexTurn={onStopCodexTurn} />)}
      </div>}
    </div>
  )
}

type ReplySegment = Pick<ChatItem, 'content' | 'reasoning' | 'tools' | 'searches'> & {
  input?: SteeringInput
  cards?: TaskCard[]
}

// 分段只影响展示：工具以首次出现的位置切片，晚到的结果仍由同一 callId 回填。
function replySegments(item: ChatItem, inputs?: SteeringInput[], cards?: TaskCard[]): ReplySegment[] {
  if (!inputs?.length) return [{ content: item.content, reasoning: item.reasoning, tools: item.tools, searches: item.searches, cards }]
  const segments: ReplySegment[] = [undefined, ...inputs].map((input, i) => {
    const start = input?.before
    const end = inputs[i]?.before
    return {
      input,
      content: item.content.slice(start?.content, end?.content),
      reasoning: item.reasoning.slice(start?.reasoning, end?.reasoning),
      tools: item.tools.slice(start?.tools, end?.tools),
    }
  })
  // 搜索统一落在最后一行助手消息上。按发起时的段号还原，旧事件沿用本地分界。
  item.searches?.forEach((record, index) => {
    const part = record.segment ?? inputs.findIndex(input => index < input.before.searches)
    const segment = segments[part] ?? segments[inputs.length]
    segment.searches ??= []
    segment.searches.push(record)
  })
  for (const card of cards ?? []) {
    // 启动时间与引导落库时间来自同一后端。不能按任务完成或投递时间移动卡片。
    const part = inputs.findIndex(input => card.task.startedAt <= input.createdAt)
    const segment = segments[part] ?? segments[inputs.length]
    segment.cards ??= []
    segment.cards.push(card)
  }
  return segments
}

function hasActivity(part: ReplySegment) {
  return Boolean(part.content || part.reasoning || part.tools.length || part.searches?.length || part.cards?.length)
}

const AssistantMessage = memo(function AssistantMessage(props: {
  item: MessageListItem
  textOnly?: boolean
  steering?: SteeringInput[]
  taskCards?: TaskCard[]
  renderTasks?: (cards: TaskCard[]) => ReactNode
  continuesWithTask: boolean
  index: number
  turn: number
  branchSeq: number
  isLastTurn: boolean
  onRegenerate?: Props['onRegenerate']
  onFeedback?: Props['onFeedback']
  onBranch?: Props['onBranch']
  onDelete?: Props['onDelete']
  onCancelTool?: Props['onCancelTool']
  onStopCodexTurn?: Props['onStopCodexTurn']
  onOpenPath?: Props['onOpenPath']
  sessionId?: string
}) {
  const { item, index, turn, branchSeq, isLastTurn, onRegenerate, onFeedback, onBranch, onDelete, onCancelTool, onOpenPath, sessionId } = props
  const toolDuration = totalToolDuration(item)
  const segments = replySegments(item, props.steering, props.taskCards)
  // 首次回复之前或连续两条引导之间没有输出时，不插空的助手标题。
  const first = segments.find(hasActivity) ?? segments[0]
  const header = (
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
  )

  return (
    <div className="msg-assistant" data-turn={turn} data-index={index}>
      {segments.map(part => (
        <Fragment key={part.input?.id ?? 'initial'}>
          {part.input && <SteeringBubble sessionId={sessionId} input={part.input} />}
          {part === first ? header : hasActivity(part) ? (
            <div className="msg-role-line"><span className="msg-role">助手</span></div>
          ) : null}
          <AssistantActivity reasoning={part.reasoning} searches={part.searches} tools={part.tools}
            onCancelTool={onCancelTool} onStopCodexTurn={props.onStopCodexTurn} />
          {sessionId && part.tools.length > 0 && <GeneratedFiles sessionId={sessionId} tools={part.tools} onOpenPath={onOpenPath} />}
          {part.cards && props.renderTasks?.(part.cards)}
          {part.content ? <Markdown content={part.content} textOnly={props.textOnly} searches={part.searches} sessionId={sessionId} onOpenPath={onOpenPath} /> : null}
        </Fragment>
      ))}

      {item.extra}
      {item.pending ? <span className="caret" /> : null}

      {item.error ? <div className="msg-error" role="alert">{item.error}</div> : null}

      {!item.pending ? (
        <AssistantActions
          item={item}
          continuesWithTask={props.continuesWithTask}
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

/** 只渲染子代理自己的对话内容，不嵌套主会话的导航、消息操作和取消按钮。 */
export function SubagentTranscript({ run, sessionId, onOpenPath }: {
  run: SubagentRun
  sessionId?: string
  onOpenPath?: Props['onOpenPath']
}) {
  const body = useRef<HTMLDivElement>(null)
  const follow = useRef(true)
  const tools = useMemo(() => run.tools?.map(toolCallView) ?? [], [run.tools])
  useLayoutEffect(() => {
    const el = body.current
    if (el && follow.current) el.scrollTop = el.scrollHeight
  }, [run])
  return (
    <div className="subagent-transcript" ref={body} onScroll={(event) => {
      const el = event.currentTarget
      follow.current = el.scrollHeight - el.clientHeight - el.scrollTop <= 2
    }} onClickCapture={(event) => {
      if (event.target instanceof Element && event.target.closest('.tool-group-head, .tool-head, .reasoning-toggle')) follow.current = false
    }}>
      {run.prompt ? <div className="subagent-prompt"><div className="msg-user-bubble">{run.prompt}</div></div> : null}
      <div className="msg-role-line"><span className="msg-role"><RobotOutlined /> {run.name}</span></div>
      {run.reasoning ? <Reasoning text={run.reasoning} /> : null}
      {run.omittedTools ? <span>已省略更早的 {run.omittedTools} 次工具调用</span> : null}
      {tools.length ? <ToolGroup item={{ tools }} /> : null}
      {run.content ? <Markdown content={run.content} sessionId={sessionId} onOpenPath={onOpenPath} /> : null}
      {run.status === 'running' && !run.content && !tools.length && !run.retry ? <span>等待子代理输出…</span> : null}
    </div>
  )
}

/** 同一个任务从执行到落库共用同一张卡。仅有历史通知时，原始结果仍按纯文本展示。 */
function TaskMessage({ task, run, item, output, index, onDelete, sessionId, onOpenPath, focus, onLocate, commands, waiting }: {
  task: TaskCard['task']
  commands?: Commands
  waiting?: boolean
  run?: SubagentRun
  item?: ChatItem
  output?: string
  index?: number
  onDelete?: Props['onDelete']
  sessionId?: string
  onOpenPath?: Props['onOpenPath']
  focus?: Props['subagentFocus']
  onLocate: (card: HTMLElement) => void
}) {
  const [open, setOpen] = useState(false)
  const card = useRef<HTMLElement>(null)
  const located = useRef<Props['subagentFocus']>(undefined)
  useLayoutEffect(() => {
    if (!focus || focus === located.current || !card.current) return
    // 先展开再定位，避免按折叠行的旧高度滚动，结果只看得到卡头。
    if (!open) return setOpen(true)
    located.current = focus
    onLocate(card.current)
  }, [focus, open, onLocate])
  const running = task.status === 'running'
  const pending = waiting && !running
  const command = 'kind' in task && task.kind === 'command'
  const expandable = Boolean(item || run || output !== undefined)
  const detail = run && running ? subagentActivity(run) : ''
  const duration = task.finishedAt ? formatDuration(task.finishedAt - task.startedAt) : ''
  return (
    <section ref={card} className={`msg-task ${task.status}`} data-index={index} data-task-id={task.id}
      aria-label={command ? '后台任务通知' : '子代理任务'}>
      <button className="msg-task-head" type="button" disabled={!expandable} aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="msg-task-status">
          {command ? <CodeOutlined /> : running ? <LoadingOutlined /> : <RobotOutlined />}
          {taskLabel(task)}
        </span>
        <span className="msg-task-name" title={run?.prompt || task.name}>{task.name}</span>
        {running && detail ? <span className="subagent-activity">{detail}</span> : null}
        {pending ? <span>等待处理</span> : null}
        {command && !running && task.exitCode != null && task.status !== 'stopped' ? <span>退出码 {task.exitCode}</span> : null}
        {running ? <RunElapsed startedAt={task.startedAt} /> : duration ? <span>{duration}</span> : null}
        {expandable ? (open ? <CaretDownOutlined /> : <CaretRightOutlined />) : null}
      </button>
      {open && expandable ? (
        <div className={`msg-task-detail${run ? ' subagent-detail' : ''}`}>
          {run ? <SubagentTranscript run={run} sessionId={sessionId} onOpenPath={onOpenPath} /> : (
            <><div>{task.name}</div><pre>{(item?.content ?? output) || '（无输出）'}</pre></>
          )}
          {run?.error ? <div className="msg-error">{humanizeError(run.error, '子代理执行失败')}</div> : null}
          <div className="msg-task-meta">
            {command && running && commands ? <button type="button" className="msg-action danger"
              disabled={commands.stopping.has(task.id)} onClick={() => void commands.stop(task.id)}>
              {commands.stopping.has(task.id) ? '正在取消' : '取消后台命令'}
            </button> : null}
            <span>任务 ID：{task.id}</span>
            {task.finishedAt ? <time>{new Date(task.finishedAt).toLocaleString('zh-CN')}</time> : null}
            <MessageTextActions text={item?.content ?? output ?? run?.content ?? ''} />
            {item && onDelete ? <button type="button" className="msg-action danger" title="删除通知与这一轮回复" onClick={() => onDelete(item)}><DeleteOutlined /></button> : null}
          </div>
        </div>
      ) : null}
      <SearchGroup records={item?.searches} />
      {item && item.tools.length > 0 && <ToolGroup item={item} />}
      {item?.error ? <div className="msg-error">处理通知失败：{item.error}</div> : null}
      {item?.stopped ? <div className="msg-task-meta">已停止处理通知</div> : null}
    </section>
  )
}

function UserContent({ item, sessionId = '' }: { sessionId?: string; item: Pick<ChatItem, 'attachments' | 'content' | 'scheduleSources'> }) {
  return <>
    {item.scheduleSources?.map(src => <Tooltip key={src.deliveryId} trigger="click" title={<>
      任务 ID：{src.taskId}<br />执行 ID：{src.runId}<br />投递 ID：{src.deliveryId}
    </>}>
      <button type="button" className="msg-schedule-source" aria-label={`查看定时任务来源：${src.name}`}>定时任务 · {src.name}</button>
    </Tooltip>)}
    <MessageAttachments sessionId={sessionId} items={item.attachments} />
    {item.content ? <div className="msg-user-bubble"><MathText text={item.content} /></div> : null}
  </>
}

// 逐字输出只更新末尾的助手消息，不为每个历史提问重绘附件、搜索组和操作栏。
const UserMessage = memo(function UserMessage({ item, index, time, continuesWithTask, onDelete, sessionId = '' }: {
  sessionId?: string
  item: MessageListItem
  index: number
  time: string
  continuesWithTask: boolean
  onDelete?: Props['onDelete']
}) {
  return (
    <div className="msg-user" data-index={index}>
      <div className="msg-user-stack">
        <UserContent sessionId={sessionId} item={item} />
        {item.extra}
        <SearchGroup records={item.searches} />
        {item.tools.length > 0 && <ToolGroup item={item} />}
        {item.error ? <div className="msg-error" role="alert">{item.error}</div> : null}
        {item.error || item.stopped || item.continued ? (
          <span className={`turn-status ${turnStatus(item)}`}>{statusText(item, continuesWithTask)}</span>
        ) : null}
        <div className="msg-user-actions">
          {time ? <span className="msg-actions-time">{time}</span> : null}
          <MessageTextActions text={item.content} />
          {onDelete ? (
            <Tooltip title={item.seq > 0 ? '删除这一轮（提问与全部回复）' : '这条消息还没落库'}>
              <button type="button" className="msg-action danger" disabled={item.seq <= 0} onClick={() => onDelete(item)}><DeleteOutlined /></button>
            </Tooltip>
          ) : null}
        </div>
      </div>
    </div>
  )
})

function SteeringBubble({ input, sessionId }: { input: SteeringInput; sessionId?: string }) {
  return (
    <div className="msg-user msg-steering">
      <div className="msg-user-stack">
        <UserContent sessionId={sessionId} item={input} />
      </div>
    </div>
  )
}

type ReadingAnchor = { node: Element; offset: number }
type ThreadPosition = { mode: 'bottom' } | { mode: 'reading'; anchor: ReadingAnchor | null }

// 历史按轮分页。已加载的消息始终按实际高度排版，滚动途中不替换占位或补偿行高。
function MessageList({
  items, className, role, textOnly, attachmentScope, commands, pendingTasks, subagents, subagentFocus, onRegenerate, onFeedback, onBranch, onDelete, onCancelTool, onOpenPath, sessionId,
  onStopCodexTurn,
  onScrollReady, onCurrentTurnChange, onAtBottomChange, pinned = true, earlierTurns = 0,
  hasOlderMessages = false, loadingOlderMessages = false, onLoadOlder,
}: Props) {
  const rowsRef = useRef<HTMLDivElement>(null)
  const visibleScrollerRef = useRef<HTMLElement | null>(null)
  const visibleTurnFrameRef = useRef<number | null>(null)
  // 只有用户滚动、显式定位或父级的置底指令能切换模式，布局改变不能替读者做决定。
  const position = useRef<ThreadPosition>(pinned ? { mode: 'bottom' } : { mode: 'reading', anchor: null })
  const [toggle, setToggle] = useState<{ head: HTMLButtonElement; top: number } | null>(null)
  const wheelRef = useRef<ReturnType<typeof wheelScroll> | null>(null)
  const lastTop = useRef(0)
  const lastBottom = useRef(0)
  // 下滚时记录这一手势要到达的底部；派发 scroll 前，下一段正文可能已经提交。
  const downTarget = useRef<number | null>(null)
  const downGestureAt = useRef(0)
  const dragging = useRef(false)
  const touchY = useRef<number | null>(null)
  // 靠近末尾时多轮可能共用同一个最大 scrollTop，点击的轮次应优先于上一轮露出的尾部。
  const selectedIndex = useRef<number | null>(null)
  const rememberPosition = useCallback((el: HTMLElement) => {
    lastTop.current = el.scrollTop
    lastBottom.current = el.scrollHeight - el.clientHeight
    if (position.current.mode === 'reading') position.current.anchor = readingAnchor(el, rowsRef.current)
  }, [])
  const setFollowing = useCallback((next: boolean, notify = true) => {
    downTarget.current = null
    if (next === (position.current.mode === 'bottom')) return
    position.current = next ? { mode: 'bottom' } : { mode: 'reading', anchor: null }
    const el = visibleScrollerRef.current
    if (el && !next) rememberPosition(el)
    if (notify) onAtBottomChange?.(next)
  }, [onAtBottomChange, rememberPosition])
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
      const target = turnAnchor(rowsRef.current, selected)
      if (target && target.getBoundingClientRect().bottom > viewportTop) {
        onCurrentTurnChangeRef.current?.(turnByIndexRef.current[selected])
        return
      }
    }
    selectedIndex.current = null
    const row = firstVisibleChild(rowsRef.current, viewportTop)
    if (!row || row.getBoundingClientRect().top >= viewportBottom) return
    // 内嵌通知不占独立行，DOM 行号不再等于原始消息下标。
    const index = row.getAttribute('data-index')
    if (index === null) return
    const turn = turnByIndexRef.current[Number(index)]
    if (turn > 0) onCurrentTurnChangeRef.current?.(turn)
  }, [])
  // React 提交和异步重排共用一个入口。比较内容坐标，滚轮和尾部追加都不会被算成上方增量。
  const reconcilePosition = useCallback(() => {
    const el = visibleScrollerRef.current
    if (!el?.clientHeight) return
    const max = el.scrollHeight - el.clientHeight
    // 滚动条拖拽可能先于 scroll 事件生效。不要把真实上滚当成一次正文增长。
    if (dragging.current && el.scrollTop < Math.min(lastTop.current, max)) {
      setFollowing(false)
      rememberPosition(el)
      return
    }
    const current = position.current
    if (current.mode === 'bottom') {
      if (max - el.scrollTop > 1) el.scrollTop = max
      lastTop.current = el.scrollTop
      lastBottom.current = max
      return
    }
    // 浏览器可能已滚动但尚未派发 scroll。为下滚手势保留当时的目标。
    if (el.scrollTop === lastTop.current) lastBottom.current = max
    const anchor = current.anchor
    if (!anchor || !el.contains(anchor.node)) {
      current.anchor = readingAnchor(el, rowsRef.current)
      return
    }
    const delta = contentOffset(el, anchor.node) - anchor.offset
    if (Math.abs(delta) < 0.5) return
    // 高度缩短时浏览器可能已把 scrollTop 限制在新的底部，不再重复扣掉这段距离。
    const before = el.scrollTop === max ? Math.max(lastTop.current, max) : el.scrollTop
    el.scrollTop = before + delta
    const moved = el.scrollTop - before
    if (downTarget.current !== null) downTarget.current += moved
    // 留下亚像素余量，连续小幅重排也不会累积误差。到达物理边界时重新取点。
    if (Math.abs(moved - delta) > 1) current.anchor = readingAnchor(el, rowsRef.current)
    else anchor.offset += moved
    lastTop.current = el.scrollTop
    lastBottom.current = max
  }, [rememberPosition, setFollowing])
  const scheduleVisibleTurnRefresh = useCallback(() => {
    if (visibleTurnFrameRef.current !== null) return
    visibleTurnFrameRef.current = window.requestAnimationFrame(() => {
      visibleTurnFrameRef.current = null
      reconcilePosition()
      refreshVisibleTurn()
    })
  }, [reconcilePosition, refreshVisibleTurn])
  const handleScroll = useCallback(() => {
    const el = visibleScrollerRef.current
    if (!el) return
    const top = el.scrollTop
    const max = el.scrollHeight - el.clientHeight
    const downGesture = downTarget.current !== null && (performance.now() - downGestureAt.current <= 200 || wheelRef.current?.active())
    if (dragging.current && top < Math.min(lastTop.current, max)) setFollowing(false)
    else if (top > lastTop.current && (downGesture || dragging.current)) {
      // 到达手势开始时的底部即可；布局缩短或接近底部本身不能恢复跟随。
      const target = downGesture ? downTarget.current! : max
      if (top >= target - 0.5) setFollowing(true)
    }
    if (top !== lastTop.current) rememberPosition(el)
    scheduleVisibleTurnRefresh()
  }, [rememberPosition, scheduleVisibleTurnRefresh, setFollowing])
  const scrollTo = useCallback((index: number, align: 'start' | 'end' = 'start') => {
    const el = visibleScrollerRef.current
    if (!el || index < 0) return
    wheelRef.current?.cancel()
    selectedIndex.current = align === 'start' ? index : null
    setFollowing(align === 'end')
    if (align === 'end') {
      reconcilePosition()
      return
    }
    const target = turnAnchor(rowsRef.current, index)
    if (!target) return
    el.scrollTop = Math.floor(el.scrollTop + target.getBoundingClientRect().top - el.getBoundingClientRect().top - el.clientTop)
    rememberPosition(el)
    scheduleVisibleTurnRefresh()
  }, [reconcilePosition, rememberPosition, scheduleVisibleTurnRefresh, setFollowing])
  useLayoutEffect(() => { onScrollReady?.(scrollTo) }, [onScrollReady, scrollTo])
  const observerRef = useRef<ResizeObserver | null>(null)
  const handleScrollInput = useCallback((target: EventTarget, down: boolean) => {
    const el = visibleScrollerRef.current
    // 弹窗的事件也会沿 React 树冒泡；工具区和代码块内的滚动优先交给内层。
    if (!el || !(target instanceof Element) || !el.contains(target)) return false
    // 滚动会经过多个嵌套容器；只有整条路径到达边界且允许交接时，才滚动聊天区。
    for (const inner of innerScrollers(target, el)) {
      const max = inner.scrollHeight - inner.clientHeight
      if (max <= 0 || !/^(auto|scroll)$/.test(getComputedStyle(inner).overflowY)) continue
      if (down ? inner.scrollTop < max - 1 : inner.scrollTop > 0) return false
      if (getComputedStyle(inner).overscrollBehaviorY !== 'auto') return false
    }
    if (!down) {
      if (position.current.mode === 'reading' || el.scrollHeight > el.clientHeight) setFollowing(false)
    } else if (position.current.mode === 'reading') {
      // 合成线程可能已滚到上一帧的底部，主线程在收到 wheel 前又提交了一段回复。
      const bottom = el.scrollHeight - el.clientHeight
      const reachedPrevious = el.scrollTop > lastTop.current && lastBottom.current > lastTop.current
        && Math.abs(lastBottom.current - el.scrollTop) <= 0.5
      if (bottom - el.scrollTop <= 0.5 || reachedPrevious) setFollowing(true)
      else {
        downTarget.current = bottom
        downGestureAt.current = performance.now()
      }
    }
    return true
  }, [setFollowing])
  const handleScrollEnd = useCallback(() => {
    if (!wheelRef.current?.active()) downTarget.current = null
  }, [])
  const handleScrollerRef = useCallback((next: HTMLDivElement | null) => {
    if (visibleScrollerRef.current === next) return
    wheelRef.current?.dispose()
    wheelRef.current = null
    visibleScrollerRef.current?.removeEventListener('scroll', handleScroll)
    visibleScrollerRef.current?.removeEventListener('scrollend', handleScrollEnd)
    observerRef.current?.disconnect()
    if (visibleTurnFrameRef.current !== null) window.cancelAnimationFrame(visibleTurnFrameRef.current)
    visibleTurnFrameRef.current = null
    visibleScrollerRef.current = next
    dragging.current = false
    downTarget.current = null
    if (position.current.mode === 'reading') position.current.anchor = null
    if (!next) return
    wheelRef.current = wheelScroll(next, handleScrollInput)
    rememberPosition(next)
    next.addEventListener('scrollend', handleScrollEnd)
    next.addEventListener('scroll', handleScroll, { passive: true })
    const observer = new ResizeObserver(() => {
      reconcilePosition()
      scheduleVisibleTurnRefresh()
    })
    observerRef.current = observer
    observer.observe(next)
    if (rowsRef.current) observer.observe(rowsRef.current, { box: 'border-box' })
    scheduleVisibleTurnRefresh()
  }, [reconcilePosition, rememberPosition, handleScroll, handleScrollInput, handleScrollEnd, scheduleVisibleTurnRefresh])
  useLayoutEffect(() => {
    if (pinned !== (position.current.mode === 'bottom')) setFollowing(pinned, false)
  }, [pinned, setFollowing])
  const firstId = items[0]?.id
  useLayoutEffect(() => {
    selectedIndex.current = null
    scheduleVisibleTurnRefresh()
  }, [firstId, hasOlderMessages, scheduleVisibleTurnRefresh])
  const locateTask = useCallback((card: HTMLElement) => {
    const el = visibleScrollerRef.current
    if (!el) return
    selectedIndex.current = null
    setFollowing(false)
    wheelRef.current?.cancel()
    const group = card.closest<HTMLElement>('.task-group .activity-items')
    if (group) group.scrollTop += card.getBoundingClientRect().top - group.getBoundingClientRect().top - group.clientTop
    el.scrollTop += card.getBoundingClientRect().top - el.getBoundingClientRect().top - el.clientTop - 12
    rememberPosition(el)
    scheduleVisibleTurnRefresh()
  }, [rememberPosition, scheduleVisibleTurnRefresh, setFollowing])
  // 展开不切换模式。阅读中让主动点击的标题优先，随后从新位置继续阅读。
  useLayoutEffect(() => {
    const el = visibleScrollerRef.current
    if (toggle) {
      setToggle(null)
      if (el?.contains(toggle.head)) {
        const reading = position.current.mode === 'reading'
        restoreTogglePosition(toggle.head, toggle.top, el, reading)
        if (reading) rememberPosition(el)
        scheduleVisibleTurnRefresh()
      }
    }
    reconcilePosition()
  }, [items, commands?.tasks, pendingTasks, subagents, pinned, hasOlderMessages, toggle, rememberPosition, reconcilePosition, scheduleVisibleTurnRefresh])
  if (items.length === 0) return null

  const { replyKeys, byAssistant, standalone, tail } = groupTaskCards(items, pendingTasks, subagents, commands)
  const taskRow = ({ task, item, output, index, waiting }: TaskCard, visible = true) => (
    <TaskMessage commands={commands} waiting={waiting} key={`task-${task.id}`} task={task} run={subagents?.get(task.id)} item={item} output={output} index={index}
      sessionId={sessionId} onOpenPath={onOpenPath} onDelete={onDelete} onLocate={locateTask}
      focus={visible && subagentFocus?.id === task.id ? subagentFocus : undefined} />
  )
  const steering = new Map(items.filter(item => item.steering?.length).map(item => [item.seq, item.steering]))
  const answered = new Set(items.filter(item => item.role === 'assistant').map(item => item.turnUserSeq))
  const assistant = (item: MessageListItem, relativeIndex: number) => (
    <AssistantMessage
      key={replyKeys.get(relativeIndex) ?? item.id}
      item={item}
      textOnly={textOnly}
      steering={steering.get(item.turnUserSeq ?? 0)}
      taskCards={byAssistant.get(relativeIndex)}
      renderTasks={byAssistant.has(relativeIndex) ? cards => <TaskGroup cards={cards} focus={subagentFocus} renderCard={taskRow} /> : undefined}
      index={relativeIndex}
      turn={turnByIndex[relativeIndex]}
      continuesWithTask={items[relativeIndex + 1]?.role === 'task'}
      branchSeq={branchSeq[relativeIndex]}
      isLastTurn={lastTurnIndex >= 0 && relativeIndex > lastTurnIndex}
      onRegenerate={onRegenerate}
      onFeedback={onFeedback}
      onOpenPath={onOpenPath}
      sessionId={sessionId}
      onBranch={onBranch}
      onDelete={onDelete}
      onCancelTool={onCancelTool}
      onStopCodexTurn={onStopCodexTurn}
    />
  )
  return (
    <div
      ref={handleScrollerRef}
      tabIndex={0}
      role={role}
      className={className ? `thread-virtual ${className}` : 'thread-virtual'}
      onClick={(event) => {
        if (!(event.target instanceof Element)) return
        const head = event.target.closest<HTMLButtonElement>('.tool-group-head, .activity-group-head, .tool-head, .reasoning-toggle, .msg-task-head')
        if (!head || head.disabled || !event.currentTarget.contains(head)) return
        setToggle({ head, top: head.getBoundingClientRect().top })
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
        if (event.key === ' ' && event.target instanceof Element && event.target.closest('button, [role="button"]')) return
        if (event.key === 'End' && !event.shiftKey && event.target === visibleScrollerRef.current) {
          event.preventDefault()
          scrollTo(items.length - 1, 'end')
        } else if (['Home', 'PageUp', 'ArrowUp'].includes(event.key) || (event.shiftKey && event.key === ' ')) {
          handleScrollInput(event.target, false)
        } else if (['End', 'PageDown', 'ArrowDown', ' '].includes(event.key)) {
          handleScrollInput(event.target, true)
        }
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
      {items.flatMap((item, relativeIndex) => {
        if (item.role === 'system') return <div key={item.id} className="msg-system" data-index={relativeIndex}>{item.content}</div>
        if (item.role === 'assistant') return assistant(item, relativeIndex)
        const card = standalone.get(relativeIndex)
        const input = item.task ? (card ? taskRow(card) : null) : (
          <UserMessage sessionId={attachmentScope ?? sessionId} key={item.id} item={item} index={relativeIndex} time={formatRelativeTime(item.createdAt)}
            continuesWithTask={items[relativeIndex + 1]?.role === 'task'} onDelete={onDelete} />
        )
        // 任务从末尾转成轮首时仍须是同一层、同一个 key，不能用额外的父节点包裹。
        if (answered.has(item.seq) || !item.steering?.length) return input
        return [input, ...item.steering.map(guide => <SteeringBubble sessionId={sessionId} key={guide.id} input={guide} />)]
      }).concat(tail.map(card => taskRow(card)))}
      </div>
    </div>
  )
}

export default memo(MessageList)

// 滚动时只二分已排版的行和正文块，不遍历整段历史。工具等内层滚动区作为整体定位。
function firstVisibleChild(parent: Element | null, top: number): Element | null {
  if (!parent) return null
  const children = parent.children
  let low = 0, high = children.length
  while (low < high) {
    const mid = (low + high) >>> 1
    if (children[mid].getBoundingClientRect().bottom <= top) low = mid + 1
    else high = mid
  }
  return children.item(low)
}

function readingAnchor(el: HTMLElement, rows: HTMLElement | null): ReadingAnchor | null {
  if (!el.clientHeight) return null
  const top = el.getBoundingClientRect().top + el.clientTop
  const row = firstVisibleChild(rows, top)
  if (!row) return null
  let node = row
  if (row.classList.contains('msg-assistant')) {
    const section = firstVisibleChild(row, top)
    if (section) node = section
    if (node.classList.contains('md-body')) node = firstVisibleChild(node, top) ?? node
  }
  return { node, offset: contentOffset(el, node) }
}

function contentOffset(el: HTMLElement, node: Element) {
  return el.scrollTop + node.getBoundingClientRect().top - el.getBoundingClientRect().top - el.clientTop
}

// 同一展示轮可能有多段回复，导航只定位用户提问，不能用重复的回复编号定位。
function turnAnchor(rows: HTMLElement | null, index: number) {
  return rows?.querySelector<HTMLElement>(`:scope > [data-index="${index}"]`)
}

type TaskCard = { task: TaskNotice | SubagentRun | CommandCard; waiting?: boolean; item?: ChatItem; output?: string; index?: number; owner?: string }

function TaskGroup({ cards, focus, renderCard }: {
  cards?: TaskCard[]
  focus?: Props['subagentFocus']
  renderCard: (card: TaskCard, visible: boolean) => ReactNode
}) {
  const [open, setOpen] = useState(false)
  const target = focus && cards?.some(card => card.task.id === focus.id) ? focus : undefined
  useLayoutEffect(() => {
    if (target) setOpen(true)
  }, [target])
  if (!cards?.length) return null
  const grouped = cards.length > 1
  const visible = !grouped || open
  // 保留同一层的卡片节点。先显示组再把定位请求交给卡片，避免用隐藏时的坐标滚动。
  return (
    <div className={grouped ? 'tool-group task-group' : undefined}>
      {grouped && <ActivityHeader label={`${cards.length} 个后台任务`} summary={taskGroupSummary(cards)}
        open={open} onToggle={() => setOpen(!open)} />}
      <div className={grouped ? 'msg-tools activity-items' : undefined} hidden={!visible}>
        {cards.map(card => renderCard(card, visible))}
      </div>
    </div>
  )
}

function taskGroupSummary(cards: TaskCard[]) {
  const counts = { running: 0, success: 0, failed: 0, stopped: 0 }
  let retrying: SubagentRun | undefined
  for (const { task } of cards) {
    counts[task.status]++
    if (!('kind' in task) && task.status === 'running' && task.retry) retrying = task
  }
  if (counts.success === cards.length) return '全部完成'
  const parts: string[] = []
  if (counts.failed) parts.push(`${counts.failed} 个失败`)
  if (counts.stopped) parts.push(`${counts.stopped} 个已停止`)
  if (counts.success) parts.push(`${counts.success} 个完成`)
  if (counts.running && (!retrying || counts.running > 1)) parts.push(`${counts.running} 个运行中`)
  if (retrying) parts.push(`${retrying.name} 第 ${retrying.retry} 次重试`)
  return parts.join(' · ')
}

function groupTaskCards(items: ChatItem[], pending: Props['pendingTasks'], runs: Props['subagents'], commands: Props['commands']) {
  const inputIds = new Map<number, string>()
  const replyKeys = new Map<number, string>()
  const toolGroups = new Map<string, number>()
  const receivers = new Map<string, number>()
  const cards = new Map<string, TaskCard>()
  // 同一任务的状态以落库回执、等待通知、实时快照的顺序为准。
  runs?.forEach((run) => {
    if (!run.messageId) cards.set(run.id, { task: run })
  })
  const origins = new Set(items.filter(item => isTurnInput(item.role)).map(item => item.id))
  for (const snap of commands?.tasks ?? []) {
    if (!origins.has(snap.originId)) continue
    cards.set(snap.id, { task: { ...snap, name: snap.command, kind: 'command' }, output: snap.output })
  }
  for (const task of pending ?? []) cards.set(task.id, { task, waiting: true, output: cards.get(task.id)?.output })
  items.forEach((item, index) => {
    if (item.task) cards.set(item.task.id, { task: item.task, item, index })
    for (const result of item.taskResults ?? []) {
      cards.set(result.task.id, { task: result.task, output: result.content, owner: item.id })
    }
    if (isTurnInput(item.role) && item.seq > 0) inputIds.set(item.seq, item.id)
    if (item.role !== 'assistant' || !item.turnUserSeq) return
    const origin = inputIds.get(item.turnUserSeq)
    if (!origin) return
    // 同一轮流式占位换成正式消息 ID 时，保持已展开的任务和工具节点。
    receivers.set(origin, index)
    replyKeys.set(index, `reply-${origin}`)
    if (item.tools.length) toolGroups.set(origin, index)
  })

  // 来源轮未加载时，轮内结果仍有明确的接收轮，不能按相邻卡片推断。
  const byAssistant = new Map<number, TaskCard[]>()
  const standalone = new Map<number, TaskCard>()
  const tail: TaskCard[] = []
  for (const card of cards.values()) {
    const origin = card.task.originId
    const group = (origin ? toolGroups.get(origin) : undefined) ?? (card.owner ? receivers.get(card.owner) : undefined)
    if (group === undefined) {
      // 旧记录、已删除或尚未分页加载的来源都不能按相邻轮次猜测。
      if (card.index === undefined) tail.push(card)
      else standalone.set(card.index, card)
      continue
    }
    const groupCards = byAssistant.get(group) ?? []
    groupCards.push(card)
    byAssistant.set(group, groupCards)
  }
  // 并行任务完成顺序可能与启动顺序相反，交接时不应交换卡片。
  for (const group of byAssistant.values()) {
    group.sort((a, b) => a.task.startedAt - b.task.startedAt || a.task.id.localeCompare(b.task.id))
  }
  return { replyKeys, byAssistant, standalone, tail }
}
/** 从后往前记录本轮最后一条已落库消息，避免每个气泡重复扫描历史。 */
function indexTurns(items: ChatItem[], earlierTurns: number) {
	const branchSeq: number[] = new Array(items.length)
	const turnByIndex: number[] = new Array(items.length)
	let turn = earlierTurns
	for (let i = 0; i < items.length; i += 1) {
		if (startsDisplayTurn(items[i].role)) turn += 1
		turnByIndex[i] = turn
	}
	// 分支和重做仍按执行分段，不能把同号的后台回复视为同一段。
	let lastTurnIndex = -1
	let seq = 0
	for (let i = items.length - 1; i >= 0; i -= 1) {
		const item = items[i]
		if (isTurnInput(item.role)) {
			if (lastTurnIndex < 0) lastTurnIndex = i
			seq = 0
			continue
		}
		if (seq === 0 && item.seq > 0) seq = item.seq
		branchSeq[i] = seq
	}
	return { branchSeq, lastTurnIndex, turnByIndex }
}
