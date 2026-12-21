import { useEffect, useMemo, useRef, useState } from 'react'
import { Alert, App as AntApp, Button, Checkbox, Empty, Form, Input, InputNumber, Modal, Pagination, Select, Spin, Tag } from 'antd'
import { DeleteOutlined, EditOutlined, ReloadOutlined, SearchOutlined } from '@ant-design/icons'
import { backend, type ModelCapabilityPreset } from '../api/backend'
import { CAPABILITY_LABELS, PROTOCOL_LABELS, REASONING_LABELS, parseCapabilities } from '../components/labels'
import { actionError } from '../lib/errors'
import './ModelCatalogPage.css'

const modalities = ['text', 'image', 'audio', 'video']
const reasoningLabels: Record<string, string> = { ...REASONING_LABELS, no_think: '不思考' }
const reasoningOptions = Object.keys(reasoningLabels).filter(Boolean).map(value => ({ value, label: reasoningLabels[value] }))
const maxOutputTokens = 2_000_000
const webSearchOptions = [
  { value: '', label: '不自动启用' },
  { value: 'openai-responses', label: PROTOCOL_LABELS['openai-responses'] },
  { value: 'anthropic', label: PROTOCOL_LABELS.anthropic },
]

const list = (value: string) => value.split(',').filter(Boolean)
const searchable = (value: string) => value.normalize('NFKC').toLowerCase()

export default function ModelCatalogPage({ onChanged }: { onChanged: () => void }) {
  const { modal, message } = AntApp.useApp()
  const [presets, setPresets] = useState<ModelCapabilityPreset[]>([])
  const [query, setQuery] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [revision, setRevision] = useState(0)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [editing, setEditing] = useState<ModelCapabilityPreset>()
  const [checked, setChecked] = useState(() => new Set<string>())
  const content = useRef<HTMLDivElement>(null)

  const refresh = () => {
    setLoading(true)
    setError('')
    setRevision((n) => n + 1)
    onChanged()
  }
  useEffect(() => {
    let active = true
    backend.listModelCapabilityPresets()
      .then((data) => { if (active) setPresets(data) })
      .catch((err) => { if (active) setError(actionError('加载模型能力库失败', err)) })
      .finally(() => { if (active) setLoading(false) })
    return () => { active = false }
  }, [revision])

  const filtered = useMemo(() => {
    const terms = searchable(query).trim().split(/\s+/).filter(Boolean)
    return presets.filter((p) => {
      const search = searchable([p.label, p.modelId, p.aliases].join(' '))
      return terms.every((term) => search.includes(term))
    })
  }, [presets, query])
  const current = Math.min(page, Math.max(1, Math.ceil(filtered.length / pageSize)))
  const shown = filtered.slice((current - 1) * pageSize, current * pageSize)
  useEffect(() => { if (content.current) content.current.scrollTop = 0 }, [query, current, pageSize])

  // 跨页、跨搜索保留勾选，但只提交最新列表中仍存在的 ID。全选只作用于当前页。
  const selected = presets.filter((p) => checked.has(p.modelId))
  const checkedHere = shown.filter((p) => checked.has(p.modelId)).length
  const offPage = selected.length - checkedHere
  const disabled = loading || !!error
  const choose = (items: ModelCapabilityPreset[], value: boolean) => {
    setChecked((previous) => {
      const next = new Set(previous)
      for (const { modelId } of items) {
        if (value) next.add(modelId)
        else next.delete(modelId)
      }
      return next
    })
  }
  const confirmDelete = (targets: ModelCapabilityPreset[]) => {
    const ids = new Set(targets.map((p) => p.modelId))
    modal.confirm({
      title: `删除 ${targets.length} 条模型预设？`,
      content: (
        <>
          <div className="model-delete-list catalog-delete-list">
            {targets.map((p) => <div key={p.modelId}>{p.label} <code>{p.modelId}</code></div>)}
          </div>
          删除不可撤销，不会删除已有模型和会话。可选推理档位将按剩余预设重新匹配。
        </>
      ),
      okText: '确认删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      autoFocusButton: 'cancel',
      onOk: async () => {
        try {
          await backend.deleteModelCapabilityPresets([...ids])
          setPresets((previous) => previous.filter((p) => !ids.has(p.modelId)))
          choose(targets, false)
          onChanged()
          message.success(`已删除 ${targets.length} 条模型预设`)
        } catch (err) {
          message.error(actionError('删除模型预设失败', err))
        }
      },
    })
  }

  return (
    <section className="page-pane model-catalog" aria-labelledby="model-catalog-title">
      <header className="page-head">
        <div>
          <h1 id="model-catalog-title" className="page-title">模型能力库</h1>
          <div className="page-sub">导入时预填模型能力，选择推理级别时按预设和协议筛选。</div>
        </div>
        <Button className="catalog-action" size="small" icon={<ReloadOutlined />} loading={loading} onClick={refresh}>刷新</Button>
      </header>
      <div className="model-catalog-toolbar">
        <Checkbox className="catalog-page-check" disabled={disabled || !shown.length}
          checked={checkedHere > 0 && checkedHere === shown.length}
          indeterminate={checkedHere > 0 && checkedHere < shown.length}
          onChange={(e) => choose(shown, e.target.checked)}>全选本页</Checkbox>
        <div className="catalog-search">
          <Input allowClear prefix={<SearchOutlined />} aria-label="搜索模型能力库"
            placeholder="搜索名称、模型 ID 或别名"
            value={query} onChange={(e) => { setQuery(e.target.value); setPage(1) }} />
          <span aria-live="polite">共 {filtered.length} 条</span>
        </div>
        <div className="catalog-selection">
          <span aria-live="polite">已选 {selected.length} 条{offPage > 0 && <small>其中 {offPage} 条不在本页</small>}</span>
          {selected.length > 0 && (
            <Button size="small" type="text" onClick={() => setChecked(new Set())}>清空选择</Button>
          )}
          <Button className="catalog-action catalog-delete" size="small" danger icon={<DeleteOutlined />}
            disabled={disabled || !selected.length} onClick={() => confirmDelete(selected)}>批量删除</Button>
        </div>
      </div>
      <div className="model-catalog-content" ref={content}>
        {error && <Alert type="error" showIcon message={error} />}
        <Spin spinning={loading}>
          {shown.length > 0 ? (
            <div role="list" aria-label="模型预设">
              {shown.map((preset) => (
                <article key={preset.modelId} role="listitem" className={`model-preset${checked.has(preset.modelId) ? ' selected' : ''}`}>
                  <Checkbox className="model-preset-check" aria-label={`选择 ${preset.label}`} disabled={disabled}
                    checked={checked.has(preset.modelId)} onChange={(e) => choose([preset], e.target.checked)} />
                  <div className="model-preset-name">
                    <strong>{preset.label}</strong>
                    <code>{preset.modelId}</code>
                    {preset.aliases && <small>别名：{list(preset.aliases).join('、')}</small>}
                  </div>
                  <dl className="model-preset-tokens">
                    <div><dt>上下文</dt><dd>{preset.contextWindow.toLocaleString()}</dd></div>
                    <div><dt>最大输出</dt><dd>{preset.maxOutputTokens ? preset.maxOutputTokens.toLocaleString() : '供应商默认'}</dd></div>
                  </dl>
                  <div className="model-preset-capabilities">
                    <div className="model-preset-tags">
                      {parseCapabilities(preset.capabilities).map((c) => <Tag key={c}>{CAPABILITY_LABELS[c] ?? c}</Tag>)}
                      {preset.webSearchProtocol && <Tag color="blue" title={PROTOCOL_LABELS[preset.webSearchProtocol]}>联网搜索</Tag>}
                    </div>
                    <small>推理档位：{list(preset.reasoningLevels).map(level => reasoningLabels[level] ?? level).join(' / ') || '仅跟随默认'}</small>
                  </div>
                  <div className="model-preset-actions">
                    <Button className="catalog-action catalog-edit" size="small" icon={<EditOutlined />} aria-label={`编辑 ${preset.label}`}
                      disabled={disabled} onClick={() => setEditing(preset)}>编辑</Button>
                    <Button className="catalog-action catalog-delete" size="small" danger icon={<DeleteOutlined />} aria-label={`删除 ${preset.label}`}
                      disabled={disabled} onClick={() => confirmDelete([preset])}>删除</Button>
                  </div>
                </article>
              ))}
            </div>
          ) : !loading && !error && <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={presets.length ? '没有匹配的模型' : '暂无模型预设'} />}
        </Spin>
      </div>
      <footer className="model-catalog-pagination" aria-label="模型能力库分页">
        <Pagination size="small" current={current} pageSize={pageSize} total={filtered.length}
          showSizeChanger pageSizeOptions={[10, 20, 50]} onChange={(next, size) => {
            setPage(size === pageSize ? next : 1)
            setPageSize(size)
          }} />
      </footer>
      {editing && <PresetEditor preset={editing} onClose={() => setEditing(undefined)} onSaved={() => {
        setEditing(undefined)
        refresh()
      }} />}
    </section>
  )
}

type PresetFields = Omit<ModelCapabilityPreset, 'modelId' | 'capabilities' | 'reasoningLevels'> & {
  modalities: string[]
  reasoning: string[]
}

function PresetEditor({ preset, onClose, onSaved }: {
  preset: ModelCapabilityPreset
  onClose: () => void
  onSaved: () => void
}) {
  const [form] = Form.useForm<PresetFields>()
  const [saving, setSaving] = useState(false)
  const { message } = AntApp.useApp()
  const { modelId, capabilities, reasoningLevels: levels, ...defaults } = preset
  const save = async ({ modalities: selected, reasoning, ...fields }: PresetFields) => {
    setSaving(true)
    try {
      await backend.updateModelCapabilityPreset({
        ...fields, modelId, capabilities: selected.join(','), reasoningLevels: reasoning.join(','),
      })
      message.success('模型预设已更新')
      onSaved()
    } catch (err) {
      message.error(actionError('更新模型预设失败', err))
    } finally {
      setSaving(false)
    }
  }
  return (
    <Modal open title="编辑模型预设" width={560} okText="保存" cancelText="取消"
      confirmLoading={saving} cancelButtonProps={{ disabled: saving }}
      onCancel={saving ? undefined : onClose} onOk={() => form.submit()}>
      <div className="model-catalog-edit-id">模型 ID：<code>{modelId}</code></div>
      <Form form={form} layout="vertical" disabled={saving} onFinish={(fields) => void save(fields)}
        initialValues={{ ...defaults, modalities: parseCapabilities(capabilities), reasoning: list(levels) }}>
        <Form.Item name="label" label="名称" rules={[{ required: true, whitespace: true, message: '请输入名称' }]}>
          <Input />
        </Form.Item>
        <Form.Item name="aliases" label="模型 ID 别名" extra="用逗号分隔。远端模型 ID 包含其中一个别名时，也可用此预设。">
          <Input />
        </Form.Item>
        <div className="model-catalog-edit-tokens">
          <Form.Item name="contextWindow" label="上下文 tokens"
            rules={[{ required: true, type: 'integer', min: 1, message: '请输入正整数' }]}>
            <InputNumber min={1} step={1} precision={0} style={{ width: '100%' }} />
          </Form.Item>
          <Form.Item name="maxOutputTokens" label="最大输出 tokens"
            rules={[{ required: true, type: 'integer', min: 0, max: maxOutputTokens, message: '请输入有效的输出预算' }]}>
            <InputNumber min={0} max={maxOutputTokens} step={1} precision={0} style={{ width: '100%' }} />
          </Form.Item>
        </div>
        <Form.Item name="modalities" label="输入模态" extra="文本始终启用。音频和视频目前只在 Responses 协议下自动预填。">
          <Select mode="multiple" options={modalities.map((value) => ({ value, label: CAPABILITY_LABELS[value], disabled: value === 'text' }))} />
        </Form.Item>
        <Form.Item name="reasoning" label="支持的推理档位" extra="选择推理级别时只列出协议也支持的档位。留空则只能跟随默认，不影响模型导入。">
          <Select mode="multiple" virtual={false} optionFilterProp="label" options={reasoningOptions} />
        </Form.Item>
        <Form.Item name="webSearchProtocol" label="联网搜索协议">
          <Select options={webSearchOptions} />
        </Form.Item>
      </Form>
    </Modal>
  )
}
