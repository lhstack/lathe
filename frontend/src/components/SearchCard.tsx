import { memo, useState } from 'react'
import { CaretDownOutlined, CaretRightOutlined, GlobalOutlined } from '@ant-design/icons'
import type { SearchLink, SearchRecord } from '../api/events'
import { humanizeError } from '../lib/errors'
import WebLink from './WebLink'

export const SEARCH_STATUS = {
  running: '进行中', ok: '完成', error: '失败', interrupted: '已中断', retried: '请求已重试',
}

export function searchLabel(record: SearchRecord) {
  if (record.id.startsWith('codex:')) return 'Codex 原生联网搜索'
  const steps = record.steps ?? []
  if (!steps.some(step => step.kind === 'read_link')) return '联网搜索'
  return steps.some(step => step.kind !== 'read_link') ? '搜索与读取链接' : '读取链接'
}

export function searchSummary(record: SearchRecord) {
  const steps = record.steps ?? []
  const first = steps[0]
  const parts = [first?.query || first?.url]
  if (steps.length > 1) parts.push(`${steps.length} 个步骤`)
  if (record.pages?.length) parts.push(`${record.pages.length} 个候选页`)
  if (record.citations?.length) parts.push(`${record.citations.length} 条引用`)
  return parts.filter(Boolean).join(' · ')
}

function Sources({ label, links }: { label: string; links?: SearchLink[] }) {
  if (!links?.length) return null
  return (
    <section>
      <strong>{label} · {links.length}</strong>
      <ol>
        {links.map(({ url, title }) => (
          <li key={url}>
            <WebLink href={url}>{title}<span className="search-address">{url}</span></WebLink>
          </li>
        ))}
      </ol>
    </section>
  )
}

export function SearchDetail({ record }: { record: SearchRecord }) {
  const steps = record.steps ?? []
  return (
    <div className="search-detail">
      {steps.length > 0 && (
        <ol className="search-steps">
          {steps.map(({ kind, query, url }, i) => (
            <li key={i}>
              <strong>{{ search: '搜索', open_page: '打开页面', find_in_page: '页内查找', read_link: '读取链接' }[kind]}</strong>
              {query && <span>{query}</span>}
              {url && <WebLink href={url}>{url}</WebLink>}
            </li>
          ))}
        </ol>
      )}
      {steps.length === 0 && (
        <span>{record.status === 'running' ? '正在等待供应商返回联网详情…' : '供应商未返回搜索词'}</span>
      )}
      <Sources label="候选页面" links={record.pages} />
      <Sources label="引用来源" links={record.citations} />
      {record.id.startsWith('codex:') && record.status === 'ok' && !record.pages?.length && !record.citations?.length && (
        <span>Codex 已结束这次调用，未提供可核对的来源。请以实际返回的搜索结果为准。</span>
      )}
      {record.error && <div className="msg-error">{humanizeError(record.error, '联网工具调用失败')}</div>}
    </div>
  )
}

export default memo(function SearchCard({ record, onStopCodexTurn }: {
  record: SearchRecord
  onStopCodexTurn?: (turnId: string, callId: string) => void
}) {
  const control = record.codex
  const [open, setOpen] = useState(false)
  return (
    <div className="search-card">
      <div className="tool-head-row">
        <button type="button" className="tool-group-head" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? <CaretDownOutlined /> : <CaretRightOutlined />}
          <GlobalOutlined />
          <span className="tool-group-title">{searchLabel(record)}</span>
          <span className="search-summary">{searchSummary(record)}</span>
          <span className={`tool-badge ${record.status}`}>
            {record.status === 'running' && record.steps?.some(s => s.kind === 'search') ? '搜索中'
              : record.status === 'ok' && record.id.startsWith('codex:') ? '调用结束' : SEARCH_STATUS[record.status]}
          </span>
        </button>
        {record.status === 'running' && record.id.startsWith('codex:') && control?.action === 'stopTurn' && onStopCodexTurn && (
          <button type="button" className="tool-stop-turn" title="Codex 原生联网搜索不能单独取消，需确认停止整个回合"
            onClick={() => onStopCodexTurn(control.turnId, record.id)}>停止本轮</button>
        )}
      </div>
      {open && <SearchDetail record={record} />}
    </div>
  )
})
