import { memo, useCallback, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { Button, Checkbox, Dropdown, Input, Modal, Tag, Tooltip } from 'antd'
import { DeleteOutlined, EditOutlined, InfoCircleOutlined, MoreOutlined, SearchOutlined } from '@ant-design/icons'
import type { ProviderModel } from '../api/backend'
import { CAPABILITY_HINTS, CAPABILITY_LABELS, isCLI, REASONING_LABELS } from '../components/labels'
import { displayedModelCapabilities } from '../lib/nativeTools'

interface ModelActions {
  protocol: string
  onDetail: (model: ProviderModel) => void
  onEdit: (model: ProviderModel) => void
  onDelete: (models: ProviderModel | ProviderModel[]) => void
}

export function outputBudgetHint(protocol: string, tokens = 0): string {
  if (isCLI(protocol)) return '输出预算由客户端管理。切回 HTTP 协议后，原来的输出预算仍然有效。'
  if (tokens > 0) return `${tokens.toLocaleString()} tokens，覆盖思考、正文与工具参数`
  if (protocol === 'anthropic') return '填 0 时默认使用 32768 tokens，输出预算不超过模型上下文窗口。'
  if (protocol === 'gemini') return '填 0 时默认使用 32768 tokens。'
  return '填 0 时使用供应商默认值。'
}

/** 每个展开的供应商独立管理筛选和勾选，收起后不遗留待删除项。 */
export function ProviderModelTable({ models, ...actions }: ModelActions & { models: ProviderModel[] }) {
  const tableRef = useRef<HTMLDivElement>(null)
  const selection = useModelSelection(models)
  const { visible, selected, checked, choose } = selection

  // 从长列表中途搜索时，让第一条结果回到工具栏下方，只滚动当前管理页。
  useLayoutEffect(() => {
    const table = tableRef.current
    const body = table?.closest<HTMLElement>('.providers-body')
    if (!table || !body) return
    const offset = table.getBoundingClientRect().top - body.getBoundingClientRect().top
    if (offset < 0) body.scrollTop += offset
  }, [selection.query])

  return (
    <div ref={tableRef} className="model-table">
      <ModelSelectionBar selection={selection}>
        <Button
          size="small"
          className="model-batch-delete"
          danger
          icon={<DeleteOutlined />}
          disabled={!selected.length}
          onClick={() => actions.onDelete(selected)}
        >
          批量删除
        </Button>
      </ModelSelectionBar>
      <div className="model-row model-head">
        <span>名称</span>
        <span>显示名</span>
        <span>上下文</span>
        <span>输出</span>
        <span>推理</span>
        <span>{actions.protocol === 'codex-cli' ? '原生工具' : '模态'}</span>
        <span className="model-actions-head">操作</span>
      </div>
      {visible.length === 0 && <div className="model-empty">没有匹配的模型</div>}
      {visible.map((model) => (
        <ModelRow
          key={model.id}
          model={model}
          checked={checked.has(model.id)}
          choose={choose}
          {...actions}
        />
      ))}
    </div>
  )
}

// 勾选单行时不重新渲染其他行的标签、提示和操作按钮。
const ModelRow = memo(function ModelRow({ model, checked, choose, protocol, onDetail, onEdit, onDelete }: ModelActions & {
  model: ProviderModel
  checked: boolean
  choose: (models: ModelChoice[], checked: boolean) => void
}) {
  const codex = protocol === 'codex-cli'
  const capabilities = displayedModelCapabilities(model, protocol)
  const capabilityTitle = capabilities
    .map((item) => `${CAPABILITY_LABELS[item] ?? item}：${CAPABILITY_HINTS[item] ?? ''}`)
    .join('\n') || (codex ? '未启用' : '未声明')
  const output = isCLI(protocol) ? '由客户端管理' : model.maxOutputTokens > 0 ? model.maxOutputTokens.toLocaleString() : '默认'
  return (
    <div className={`model-row${checked ? ' selected' : ''}`}>
      <Checkbox
        className="model-choice"
        checked={checked}
        onChange={(e) => choose([model], e.target.checked)}
      >
        <code className="model-name" title={model.name}>{model.name}</code>
      </Checkbox>
      <span className={`model-label${!model.label || model.label === model.name ? ' same-name' : ''}`} title={model.label || model.name}>{model.label || model.name}</span>
      <span className="model-ctx"><span className="model-field-label">上下文</span>{model.contextWindow > 0 ? model.contextWindow.toLocaleString() : '—'}</span>
      <span className="model-out" title={outputBudgetHint(protocol, model.maxOutputTokens)}>
        <span className="model-field-label">输出</span>{output}
      </span>
      <span className="model-reasoning">
        <span className="model-field-label">推理</span>
        {model.reasoning ? (
          <Tag bordered={false} style={{ fontSize: 10, marginInlineEnd: 0 }}>
            {REASONING_LABELS[model.reasoning] ?? model.reasoning}
          </Tag>
        ) : '—'}
      </span>
      <span className="model-caps" title={capabilityTitle}>
        <span className="model-field-label">{codex ? '原生工具' : '模态'}</span>
        {capabilities.filter((item) => item !== 'text').map((item) => CAPABILITY_LABELS[item] ?? item).join('·') || (codex ? '未启用' : '文本')}
      </span>
      <span className="model-actions">
        <span className="model-actions-inline providers-wide-only">
          <Tooltip title="详情">
            <Button size="small" type="text" icon={<InfoCircleOutlined />} aria-label="模型详情" onClick={() => onDetail(model)} />
          </Tooltip>
          <Tooltip title="编辑">
            <Button size="small" type="text" icon={<EditOutlined />} aria-label="编辑模型" onClick={() => onEdit(model)} />
          </Tooltip>
          <Tooltip title="删除">
            <Button size="small" type="text" danger icon={<DeleteOutlined />} aria-label="删除模型" onClick={() => onDelete(model)} />
          </Tooltip>
        </span>
        <span className="providers-compact-only">
          <Dropdown trigger={['click']} menu={{ items: [
            { key: 'detail', label: '模型详情', icon: <InfoCircleOutlined />, onClick: () => onDetail(model) },
            { key: 'edit', label: '编辑模型', icon: <EditOutlined />, onClick: () => onEdit(model) },
            { key: 'delete', label: '删除模型', icon: <DeleteOutlined />, danger: true, onClick: () => onDelete(model) },
          ] }}>
            <Button type="text" className="provider-touch-menu" icon={<MoreOutlined />} aria-label={`${model.name} 操作`} />
          </Dropdown>
        </span>
      </span>
    </div>
  )
})

export function RemoteModelModal({ providerName, models, cli, busy, onCancel, onImport }: {
  cli: boolean
  providerName: string
  models: ModelChoice[]
  busy: boolean
  onCancel: () => void
  onImport: (names: string[]) => void
}) {
  const listRef = useRef<HTMLDivElement>(null)
  const selection = useModelSelection(models, true)
  const { visible, selected, checked, choose } = selection
  useLayoutEffect(() => {
    if (listRef.current) listRef.current.scrollTop = 0
  }, [selection.query])

  return (
    <Modal
      open
      className="remote-model-modal"
      title={`导入「${providerName}」的模型`}
      width={560}
      okText={`导入 ${selected.length} 个`}
      okButtonProps={{ disabled: !selected.length }}
      confirmLoading={busy}
      cancelText="取消"
      cancelButtonProps={{ disabled: busy }}
      onCancel={busy ? undefined : onCancel}
      onOk={() => onImport(selected.map((m) => m.name))}
    >
      <div className="remote-model-summary">
        {cli ? `共 ${models.length} 个候选模型。列表不代表当前账号有权使用全部模型。` : `远端共返回 ${models.length} 个模型。`}
        已在本地的模型不会重复导入。
        匹配「模型能力库」的模型会自动填入预设参数。
      </div>
      <ModelSelectionBar selection={selection} remote disabled={busy} />
      <div ref={listRef} className="remote-model-list">
        {visible.length === 0 && <div className="model-empty">没有匹配的模型</div>}
        {visible.map((model) => (
          <Checkbox
            key={model.id}
            checked={model.disabled || checked.has(model.id)}
            disabled={model.disabled || busy}
            onChange={(e) => choose([model], e.target.checked)}
          >
            <span className="remote-model-name">{model.name}</span>
            {model.disabled && (
              <Tag bordered={false} style={{ fontSize: 10, marginInlineStart: 6 }}>已在本地</Tag>
            )}
          </Checkbox>
        ))}
      </div>
    </Modal>
  )
}

export interface ModelChoice {
  id: string
  name: string
  label?: string
  disabled?: boolean
}

function useModelSelection<T extends ModelChoice>(models: T[], initiallyAll = false) {
  const [query, setQuery] = useState('')
  const [checked, setChecked] = useState(() =>
    new Set(initiallyAll ? models.filter((m) => !m.disabled).map((m) => m.id) : []),
  )
  const keyword = query.trim().toLowerCase()
  const visible = keyword
    ? models.filter((m) => m.name.toLowerCase().includes(keyword) || m.label?.toLowerCase().includes(keyword))
    : models
  // 从完整的最新列表取交集：跨搜索保留勾选，刷新后已删除的模型不再计数或提交。
  const selected = models.filter((m) => !m.disabled && checked.has(m.id))
  const choose = useCallback((items: ModelChoice[], value: boolean) => {
    setChecked((previous) => {
      const next = new Set(previous)
      for (const item of items) {
        if (value) next.add(item.id)
        else next.delete(item.id)
      }
      return next
    })
  }, [])
  return { query, setQuery, visible, selected, checked, choose }
}

function ModelSelectionBar({ selection, remote = false, disabled = false, children }: {
  selection: ReturnType<typeof useModelSelection>
  remote?: boolean
  children?: ReactNode
  disabled?: boolean
}) {
  const { query, setQuery, visible, selected, checked, choose } = selection
  const selectable = visible.filter((m) => !m.disabled)
  const count = selectable.filter((m) => checked.has(m.id)).length
  const hidden = selected.length - count
  return (
    <div className="model-selection-bar">
      <Checkbox
        checked={count > 0 && count === selectable.length}
        indeterminate={count > 0 && count < selectable.length}
        disabled={disabled || !selectable.length}
        onChange={(e) => choose(selectable, e.target.checked)}
      >
        {query.trim() ? '全选结果' : '全选'}
      </Checkbox>
      <Button size="small" className="model-clear-selection" type="text" disabled={disabled || !selected.length} onClick={() => choose(selected, false)}>
        全不选
      </Button>
      <Input
        size="small"
        className="model-search"
        prefix={<SearchOutlined />}
        allowClear
        disabled={disabled}
        aria-label={remote ? '搜索远端模型' : '搜索本地模型'}
        placeholder={remote ? '搜索远端模型' : '搜索模型 ID 或显示名'}
        value={query}
        onChange={(e) => setQuery(e.target.value)}
      />
      <span className="model-selection-count" aria-live="polite">
        {query.trim() && `匹配 ${visible.length} 个 · `}已选 {selected.length} 个
        {hidden > 0 && `（含 ${hidden} 个未显示）`}
      </span>
      {children}
    </div>
  )
}
