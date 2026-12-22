import { memo, useMemo, useState } from 'react'
import { Empty, Input } from 'antd'
import { CaretDownOutlined, CaretRightOutlined, SearchOutlined } from '@ant-design/icons'
import { looksLikeDiff } from './DiffBlock'
import DiffBlock from './DiffBlock'
import type { SearchRecord } from '../api/events'
import { hideCitations } from '../lib/citations'
import { SEARCH_STATUS, SearchDetail, searchLabel, searchSummary } from './SearchCard'
import {
  formatDuration,
  isTurnInput,
  startsDisplayTurn,
  turnStarts,
  taskLabel,
  summarizeToolArguments,
  toolLabel,
  type ChatItem,
  type ToolCallView,
} from '../types/chat'

interface Props {
  items: ChatItem[]
  earlierTurns?: number
  hasOlderMessages?: boolean
  loadingOlderMessages?: boolean
  onLoadOlder?: () => void
}

/** 轨迹中的一行：一轮里的一条请求 / 一次工具调用。 */
interface TraceRow {
  key: string
  turn: number
  kind: 'request' | 'reasoning' | 'answer' | 'tool' | 'search'
  search?: SearchRecord
  /** 消息类型或工具名。 */
  title: string
  /** 工具参数摘要。 */
  subtitle: string
  status: string
  durationMs: number
  /** 展开后展示的原始载荷。 */
  detail: string
  /** 是否为 diff 形式的结果，决定是否走 DiffBlock。 */
  diff: boolean
}

const STATUS_TEXT: Record<string, string> = {
  running: '运行中',
  ok: '完成',
  denied: '已拒绝',
  error: '失败',
  interrupted: '已中断',
}

/**
 * 轨迹视图：把整段会话压成「轮次 + 请求 + 工具调用」的表格。
 *
 * 与对话视图的关系：同一个数据源（ListMessages 组装出的 ChatItem），
 * 只换一种排布——对话视图看结论，轨迹视图看过程。
 */
function TracePanel({ items, earlierTurns = 0, hasOlderMessages = false, loadingOlderMessages = false, onLoadOlder }: Props) {
  const [keyword, setKeyword] = useState('')
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})

  const rows = useMemo(() => buildRows(items, earlierTurns), [items, earlierTurns])

  const filtered = useMemo(() => {
    const needle = keyword.trim().toLowerCase()
    if (!needle) return rows
    return rows.filter(
      (row) =>
        row.title.toLowerCase().includes(needle) ||
        row.subtitle.toLowerCase().includes(needle) ||
        row.detail.toLowerCase().includes(needle),
    )
  }, [rows, keyword])

  // 最近一条回复直接展示正文，旧轮次保留摘要，手动收起后不随流式输出重开。
  const lastAnswer = useMemo(() => {
    for (let i = filtered.length - 1; i >= 0; i -= 1) {
      if (filtered[i].kind === 'answer') return filtered[i].key
    }
  }, [filtered])

  if (items.length === 0) {
    return (
      <div className="trace-pane">
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={<span style={{ fontSize: 12 }}>还没有轨迹，先发一条消息</span>}
        />
      </div>
    )
  }

  return (
    <div className="trace-pane">
      <div className="trace-toolbar">
        <span className="trace-count">
          {rows.length} 条记录{keyword ? ` · 命中 ${filtered.length}` : ''}
        </span>
        {hasOlderMessages ? (
          <button className="msg-action" type="button" disabled={loadingOlderMessages} onClick={onLoadOlder}>
            {loadingOlderMessages ? '正在加载更早消息…' : '加载更早消息'}
          </button>
        ) : null}
        <Input
          allowClear
          size="small"
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          placeholder="搜索轨迹"
          prefix={<SearchOutlined style={{ color: 'var(--text-muted)', fontSize: 12 }} />}
          style={{ width: 200 }}
        />
      </div>

      <div className="trace-scroll">
        {filtered.length === 0 ? (
          <div className="trace-empty">没有匹配的轨迹记录</div>
        ) : (
          filtered.map((row) => {
            const open = expanded[row.key] ?? (row.key === lastAnswer)
            return (
              <div key={row.key} className={`trace-row ${row.status}`} data-kind={row.kind}>
                <button
                  type="button"
                  className="trace-head"
                  aria-expanded={open}
                  onClick={() => setExpanded((prev) => ({ ...prev, [row.key]: !open }))}
                >
                  {open ? (
                    <CaretDownOutlined style={{ fontSize: 10 }} />
                  ) : (
                    <CaretRightOutlined style={{ fontSize: 10 }} />
                  )}
                  <span className="trace-turn">{row.turn > 0 ? `第 ${row.turn} 轮` : ''}</span>
                  <span className="trace-kind">
                    {row.title}
                  </span>
                  <span className="trace-subtitle">{open && row.kind === 'answer' ? '' : row.subtitle}</span>
                  {row.durationMs > 0 ? (
                    <span className="trace-duration">{formatDuration(row.durationMs)}</span>
                  ) : null}
                  {row.kind === 'tool' || row.search ? (
                    <span className={`tool-badge ${row.status}`}>
                      {row.search ? SEARCH_STATUS[row.search.status] : STATUS_TEXT[row.status] ?? row.status}
                    </span>
                  ) : null}
                </button>
                {open ? (
                  <div className="trace-detail">
                    {row.search ? (
                      <SearchDetail record={row.search} />
                    ) : row.diff ? (
                      <DiffBlock text={row.detail} />
                    ) : (
                      <pre className="trace-output">{row.detail || '（无内容）'}</pre>
                    )}
                  </div>
                ) : null}
              </div>
            )
          })
        )}
      </div>
    </div>
  )
}

export default memo(TracePanel)

/** 把对话项摊平成轨迹行：每次工具调用单独一行，与 dsh 的 Trajectory 一致。 */
function buildRows(items: ChatItem[], earlierTurns: number): TraceRow[] {
  const rows: TraceRow[] = []

  let turn = earlierTurns
  items.forEach((item) => {
    if (startsDisplayTurn(item.role)) turn += 1
    if (isTurnInput(item.role)) {
      rows.push({
        key: `${item.id}-request`,
        turn,
        kind: 'request',
        title: item.task ? taskLabel(item.task) : '用户提问',
        subtitle: firstLine(item.task?.name ?? item.content),
        status: item.task?.status ?? 'ok',
        durationMs: item.task ? item.task.finishedAt - item.task.startedAt : 0,
        detail: item.content,
        diff: false,
      })
    }
    if (item.role === 'system') {
      return
    }

    if (item.reasoning) {
      const reasoning = hideCitations(item.reasoning)
      rows.push({
        key: `${item.id}-reasoning`,
        turn,
        kind: 'reasoning',
        title: '模型思考',
        subtitle: firstLine(reasoning),
        status: 'ok',
        durationMs: 0,
        detail: reasoning,
        diff: false,
      })
    }

    item.searches?.forEach((search) => {
      rows.push({
        key: `search-${search.id}`,
        turn,
        kind: 'search',
        title: searchLabel(search),
        subtitle: searchSummary(search),
        status: search.status,
        durationMs: 0,
        detail: [
          ...(search.steps ?? []).map((step) => `${step.query ?? ''} ${step.url ?? ''}`),
          ...[...(search.pages ?? []), ...(search.citations ?? [])].map((link) => `${link.title} ${link.url}`),
          search.error,
        ].join('\n'),
        diff: false,
        search,
      })
    })
    if (isTurnInput(item.role)) return

    item.tools.forEach((tool) => {
      rows.push(toolRow(turn, item.id, tool))
    })

    if (item.content) {
      const content = hideCitations(item.content)
      rows.push({
        key: `${item.id}-answer`,
        turn,
        kind: 'answer',
        title: '模型回复',
        subtitle: firstLine(content),
        status: 'ok',
        durationMs: item.durationMs,
        detail: content,
        diff: false,
      })
    }
  })

  return rows
}

/** 单次工具调用转成一行轨迹。 */
function toolRow(turn: number, itemID: string, tool: ToolCallView): TraceRow {
  const detail = tool.error
    ? `错误：${tool.error}`
    : tool.content || '（无输出）'
  return {
    // 与 MessageList 的卡片 key 保持一致：索引在同一气泡内可能重复（多段消息合并），
    // callId 才是唯一标识。
    key: `${itemID}-tool-${tool.callId || tool.index}`,
    turn,
    kind: 'tool',
    title: tool.name,
    subtitle: summarizeToolArguments(tool.arguments) || toolLabel(tool.name),
    status: tool.status,
    durationMs: tool.durationMs,
    detail,
    diff: !tool.error && looksLikeDiff(tool.content),
  }
}

/** 取首行做摘要，避免表格被长正文撑破。 */
function firstLine(text: string): string {
  const line = text.trim().split('\n')[0] ?? ''
  return line.length > 80 ? `${line.slice(0, 80)}…` : line
}

/** 轨迹与对话共用提问锚点和分页偏移。 */
export function traceTurnAnchors(items: ChatItem[], earlierTurns = 0): { turn: number; index: number }[] {
  return turnStarts(items).map((index, i) => ({ turn: earlierTurns + i + 1, index }))
}
