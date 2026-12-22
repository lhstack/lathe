import { useState } from 'react'
import { Popover, Switch, Tooltip } from 'antd'
import { GlobalOutlined } from '@ant-design/icons'
import type { NativeTool } from '../api/backend'
import { CAPABILITY_LABELS } from './labels'

interface Props {
  available: NativeTool[]
  enabled: NativeTool[]
  saving: boolean
  running: boolean
  nativeOnly: boolean
  deepSeek: boolean
  reasoning: string
  onChange: (tools: NativeTool[]) => void
}

const descriptions = { web_search: '查找网页和最新资料', read_url: '阅读消息中指定的网页' }

export default function NativeToolsButton({ available, enabled, saving, running, nativeOnly, deepSeek, reasoning, onChange }: Props) {
  const [open, setOpen] = useState(false)
  if (!available.length) return null
  const nextTurn = running ? '更改仅影响下一轮，引导沿用本轮设置。' : ''
  const local = nativeOnly ? '开启后本轮不使用本地工具。' : ''
  const notice = deepSeek ? '由供应商按需执行。' : '由模型按需调用，可能额外计费。'
  const active = enabled.length > 0
  if (available.length === 1) {
    const label = CAPABILITY_LABELS[available[0]]
    return <Tooltip title={`${active ? '关闭' : '开启'}${label}。${nextTurn}${local}${notice}`}>
      <button type="button" className="composer-icon-btn" aria-label={label} aria-pressed={active}
        disabled={saving} onClick={() => onChange(active ? [] : available)}>
        <GlobalOutlined />
      </button>
    </Tooltip>
  }
  const both = enabled.includes('web_search') && enabled.includes('read_url')
  const menu = <div className="native-tools-menu" role="group" aria-label="联网工具设置"
    onKeyDown={e => { if (e.key === 'Escape') setOpen(false) }}>
    <strong>联网工具 · 已开启 {enabled.length} 项</strong>
    {available.map(tool => (
      <div className="native-tools-row" key={tool}>
        <span>{CAPABILITY_LABELS[tool]}<small>{descriptions[tool]}</small></span>
        <Switch aria-label={CAPABILITY_LABELS[tool]} disabled={saving} checked={enabled.includes(tool)}
          onChange={checked => onChange(available.filter(item => item === tool ? checked : enabled.includes(item)))} />
      </div>
    ))}
    {deepSeek && both && reasoning !== 'none' && <p className="native-tools-tip">
      {reasoning ? '当前组合会使用深度搜索。' : '若启用推理，两项同时开启会使用深度搜索。'}只想读取指定链接时，可关闭「联网搜索」。
    </p>}
    <small>{nextTurn}{local}{notice}</small>
  </div>
  return <Popover trigger="click" placement="top" open={open} onOpenChange={setOpen} content={menu}>
    <button type="button" className="composer-icon-btn native-tools-btn" aria-label={`联网工具，已开启 ${enabled.length} 项`}
      aria-expanded={open} aria-pressed={active} onKeyDown={e => { if (e.key === 'Escape') setOpen(false) }}>
      <GlobalOutlined />{active && <span aria-hidden="true">{enabled.length}</span>}
    </button>
  </Popover>
}
