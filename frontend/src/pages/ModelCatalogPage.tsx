import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Alert, App as AntApp, Button, Checkbox, Empty, Form, Input, InputNumber, Modal, Pagination, Select, Spin, Tag, Tooltip } from 'antd'
import { DeleteOutlined, DownloadOutlined, EditOutlined, PlusOutlined, ReloadOutlined, SearchOutlined, SyncOutlined, UploadOutlined } from '@ant-design/icons'
import { backend, type ModelCapabilityPreset, type NativeToolMap, type NativeToolRule } from '../api/backend'
import { matchingTools, presetTools } from '../lib/nativeTools'
import { isWeb } from '../api/web'
import DirectoryPicker from '../components/DirectoryPicker'
import { modelCapabilityTemplateDownload, useDownload } from '../components/DownloadProvider'
import { CAPABILITY_LABELS, PROTOCOL_LABELS, REASONING_LABELS, parseCapabilities } from '../components/labels'
import { actionError } from '../lib/errors'
import './ModelCatalogPage.css'
import { GenerationPage, GenerationTabs } from './GenerationPage'

const modalities = ['text', 'image', 'audio', 'video']
const reasoningLabels: Record<string, string> = { ...REASONING_LABELS, no_think: '不思考' }
const reasoningOptions = Object.keys(reasoningLabels).filter(Boolean).map(value => ({ value, label: reasoningLabels[value] }))
const maxOutputTokens = 2_000_000

const list = (value: string) => value.split(',').filter(Boolean)
const searchable = (value: string) => value.normalize('NFKC').toLowerCase()

export default function ModelCatalogPage({ onChanged }: { onChanged: () => void }) {
  const [generation, setGeneration] = useState(false)
  const { modal, message } = AntApp.useApp()
  const requestDownload = useDownload()
  const [presets, setPresets] = useState<ModelCapabilityPreset[]>([])
  const [rules, setRules] = useState<NativeToolRule[]>([])
  const [query, setQuery] = useState('')
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(10)
  const [revision, setRevision] = useState(0)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [editing, setEditing] = useState<ModelCapabilityPreset | null>()
  const [importing, setImporting] = useState(false)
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
    Promise.all([backend.listModelCapabilityPresets(), backend.nativeToolRules()])
      .then(([data, tools]) => {
        if (active) { setPresets(data); setRules(tools) }
      })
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
  const confirmSync = () => {
    modal.confirm({
      title: '同步内置预设？', centered: true,
      content: <>
        <p>将当前应用的全部内置预设同步到模型能力库，不受搜索和勾选范围限制。</p>
        <p>相同模型 ID 的本地修改会被覆盖，缺少或已删除的内置预设会补回。其他自定义预设、已添加的供应商模型和会话不变。</p>
      </>,
      okText: '确认同步', okButtonProps: { danger: true }, cancelText: '取消', autoFocusButton: 'cancel',
      onOk: async () => {
        try {
          const { added, updated } = await backend.syncModelCapabilityPresets()
          setChecked(new Set())
          refresh()
          message.success(`同步完成：新增 ${added} 条，更新 ${updated} 条`)
        } catch (err) {
          message.error(actionError('同步内置预设失败', err))
        }
      },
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

  if (generation) return <GenerationPage catalog back={() => setGeneration(false)} />
  return (
    <section className="page-pane model-catalog" aria-labelledby="model-catalog-title">
      <header className="page-head">
        <div>
          <h1 id="model-catalog-title" className="page-title">模型能力库</h1>
          <div className="page-sub">导入时预填模型能力，选择推理级别时按预设和协议筛选。</div>
        </div>
        <div className="catalog-head-actions">
          <Button className="catalog-action" size="small" icon={<SyncOutlined />} disabled={disabled} onClick={confirmSync}>同步内置预设</Button>
          <Button className="catalog-action" size="small" icon={<ReloadOutlined />} loading={loading} onClick={refresh}>刷新</Button>
        </div>
      </header>
      <GenerationTabs catalog active={false} change={setGeneration} />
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
        </div>
        <div className="catalog-actions" role="group" aria-label="模型预设操作">
          <CatalogAction label="新增" icon={<PlusOutlined />} disabled={disabled} onClick={() => setEditing(null)} />
          <CatalogAction label="批量导入" icon={<UploadOutlined />} disabled={disabled} onClick={() => setImporting(true)} />
          <CatalogAction label="导出模板" icon={<DownloadOutlined />} onClick={() => requestDownload(modelCapabilityTemplateDownload())} />
          <CatalogAction label="批量删除" icon={<DeleteOutlined />} danger disabled={disabled || !selected.length}
            onClick={() => confirmDelete(selected)} />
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
                      {Object.entries(presetTools(preset)).map(([protocol, tools]) => (
                        <Tag key={protocol} color="blue" className="catalog-native-tag">
                          {PROTOCOL_LABELS[protocol] ?? protocol} · {tools.map(t => CAPABILITY_LABELS[t]).join('、')}
                        </Tag>
                      ))}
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
      {editing !== undefined && <PresetEditor preset={editing} rules={rules} onClose={() => setEditing(undefined)} onSaved={() => {
        setEditing(undefined)
        refresh()
      }} />}
      {importing && <PresetImport onClose={() => setImporting(false)} onImported={() => {
        setImporting(false)
        refresh()
      }} />}
    </section>
  )
}

export function CatalogAction({ label, icon, danger, disabled, onClick }: {
  label: string
  icon: ReactNode
  danger?: boolean
  disabled?: boolean
  onClick: () => void
}) {
  return <Tooltip title={label}>
    <span className="catalog-action-wrap">
      <Button className={`catalog-action${danger ? ' catalog-delete' : ''}`} size="small" aria-label={label}
        icon={icon} danger={danger} disabled={disabled} onClick={onClick}>
        <span className="catalog-action-label">{label}</span>
      </Button>
    </span>
  </Tooltip>
}

type PresetFields = Omit<ModelCapabilityPreset, 'capabilities' | 'reasoningLevels' | 'nativeTools' | 'webSearchProtocol'> & {
  modalities: string[]
  reasoning: string[]
}

const newPreset: ModelCapabilityPreset = {
  modelId: '', label: '', aliases: '', contextWindow: 64000, maxOutputTokens: 0,
  capabilities: 'text', reasoningLevels: '', webSearchProtocol: '',
}

function PresetEditor({ preset, rules, onClose, onSaved }: {
  rules: NativeToolRule[]
  preset: ModelCapabilityPreset | null
  onClose: () => void
  onSaved: () => void
}) {
  const [form] = Form.useForm<PresetFields>()
  const [saving, setSaving] = useState(false)
  const { message } = AntApp.useApp()
  const [error, setError] = useState('')
  const { capabilities, reasoningLevels: levels, ...defaults } = preset ?? newPreset
  const enteredId = Form.useWatch('modelId', form)
  const modelId = preset?.modelId ?? enteredId ?? ''
  const [tools, setTools] = useState<NativeToolMap>(() => presetTools(preset ?? newPreset))
  const options = [...new Set(rules.map(rule => rule.protocol))].map(protocol => {
    const variants = rules.filter(rule => rule.protocol === protocol)
    return {
      protocol,
      available: [...new Set(variants.flatMap(rule => rule.tools))],
      supported: matchingTools(rules, protocol, [modelId], true),
      gateway: variants.some(rule => rule.gatewayOnly),
      hint: variants.flatMap(rule => rule.models?.length
        ? [`${rule.models.join('、')}（${rule.tools.map(t => CAPABILITY_LABELS[t]).join('、')}）`] : []).join('；'),
    }
  })
  // 按真实 ID 取交集。修改 ID 时也清理已失效的勾选，切回原 ID 不自动恢复。
  const toolsFor = (id: string) => {
    const result: NativeToolMap = {}
    for (const { protocol } of options) {
      const checked = matchingTools(rules, protocol, [id], true).filter(t => tools[protocol]?.includes(t))
      if (checked.length) result[protocol] = checked
    }
    return result
  }
  const selectedTools = toolsFor(modelId)
  const save = async ({ modalities: selected, reasoning, ...fields }: PresetFields) => {
    setSaving(true)
    setError('')
    try {
      const id = preset?.modelId ?? fields.modelId
      const value = { ...fields, modelId: id,
        webSearchProtocol: '', nativeTools: toolsFor(id),
        capabilities: selected.join(','), reasoningLevels: reasoning.join(',') }
      if (preset) await backend.updateModelCapabilityPreset(value)
      else await backend.createModelCapabilityPreset(value)
      message.success(preset ? '模型预设已更新' : '模型预设已新增')
      onSaved()
    } catch (err) {
      setError(actionError(preset ? '更新模型预设失败' : '新增模型预设失败', err))
    } finally {
      setSaving(false)
    }
  }
  return (
    <Modal open centered className="catalog-preset-editor" title={preset ? '编辑模型预设' : '新增模型预设'}
      width={688} okText={preset ? '保存' : '新增'} cancelText="取消"
      confirmLoading={saving} closable={!saving} cancelButtonProps={{ disabled: saving }}
      onCancel={saving ? undefined : onClose} onOk={() => form.submit()}>
      {error && <Alert className="catalog-dialog-error" type="error" showIcon message={error} />}
      <Form form={form} layout="vertical" disabled={saving} onFinish={(fields) => void save(fields)}
        onValuesChange={(changed) => { if ('modelId' in changed) setTools(toolsFor(changed.modelId)) }}
        initialValues={{ ...defaults, modalities: parseCapabilities(capabilities), reasoning: list(levels) }}>
        <div className="catalog-field-pair">
          <Form.Item name="modelId" label="模型 ID" rules={[{ required: true, whitespace: true, message: '请输入模型 ID' }]}>
            <Input readOnly={!!preset} title={preset?.modelId} />
          </Form.Item>
          <Form.Item name="label" label="名称" rules={[{ required: true, whitespace: true, message: '请输入名称' }]}>
            <Input />
          </Form.Item>
        </div>
        <Form.Item name="aliases" label="模型 ID 别名" extra="用逗号分隔。远端模型 ID 包含任一别名时，也可匹配此预设。">
          <Input />
        </Form.Item>
        <div className="catalog-field-pair">
          <Form.Item name="contextWindow" label="上下文 tokens"
            rules={[{ required: true, type: 'integer', min: 1, message: '请输入正整数' }]}>
            <InputNumber min={1} step={1} precision={0} style={{ width: '100%' }} />
          </Form.Item>
          <Form.Item name="maxOutputTokens" label="最大输出 tokens"
            rules={[{ required: true, type: 'integer', min: 0, max: maxOutputTokens, message: '请输入有效的输出预算' }]}>
            <InputNumber min={0} max={maxOutputTokens} step={1} precision={0} style={{ width: '100%' }} />
          </Form.Item>
        </div>
        <div className="catalog-field-pair">
          <Form.Item name="modalities" label="输入模态" extra="文本必选。仅 OpenAI Responses 预填音视频。">
            <Select mode="multiple" options={modalities.map((value) => ({ value, label: CAPABILITY_LABELS[value], disabled: value === 'text' }))} />
          </Form.Item>
          <Form.Item name="reasoning" label="支持的推理档位" extra="只显示协议支持的档位，留空则跟随默认。">
            <Select mode="multiple" virtual={false} optionFilterProp="label" options={reasoningOptions} />
          </Form.Item>
        </div>
        <Form.Item label="供应商原生工具" extra="按协议预填新导入的模型，不更改已有模型。会话中默认关闭。">
          <div className="catalog-native-tools">
            {options.map(({ protocol, available, supported, hint, gateway }) => (
              <div key={protocol} role="group" aria-label={PROTOCOL_LABELS[protocol] ?? protocol}
                className={hint ? 'catalog-tool-restricted' : undefined}>
                <span>{PROTOCOL_LABELS[protocol] ?? protocol}</span>
                {available.map(tool => (
                  <Checkbox key={tool} disabled={saving || !supported.includes(tool)} checked={selectedTools[protocol]?.includes(tool) ?? false}
                    onChange={e => setTools({ ...selectedTools, [protocol]: supported.filter(t =>
                      t === tool ? e.target.checked : selectedTools[protocol]?.includes(t)) })}>
                    {CAPABILITY_LABELS[tool]}
                  </Checkbox>
                ))}
                {hint && <small>官方：{hint}。{gateway && '兼容网关可用自定义 ID，按 Flash 格式发送已选工具。'}</small>}
              </div>
            ))}
          </div>
        </Form.Item>
      </Form>
    </Modal>
  )
}

type CatalogImportSource = { kind: 'desktop'; path: string; name: string } | { kind: 'web'; file: File }

async function readBrowserCSV(file: File) {
  if (file.size > 2 * 1024 * 1024) throw new Error('CSV 文件不能超过 2 MiB')
  const bytes = await file.arrayBuffer()
  try {
    return new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch {
    throw new Error('请使用 UTF-8 编码的 CSV 文件')
  }
}

function PresetImport({ onClose, onImported }: { onClose: () => void; onImported: () => void }) {
  const [source, setSource] = useState<CatalogImportSource>()
  const [pickingFile, setPickingFile] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const { message } = AntApp.useApp()
  const submit = async () => {
    if (!source || saving || pickingFile) return
    setSaving(true)
    setError('')
    try {
      const result = source.kind === 'desktop'
        ? await backend.importModelCapabilityPresetFile(source.path)
        : await backend.importModelCapabilityPresets(await readBrowserCSV(source.file))
      message.success(`导入完成：新增 ${result.added} 条，更新 ${result.updated} 条`)
      onImported()
    } catch (err) {
      setError(actionError('导入模型预设失败', err))
    } finally {
      setSaving(false)
    }
  }
  return <>
    <Modal open centered className="catalog-import-dialog" title="批量导入模型预设" width={600} okText="开始导入" cancelText="取消"
      okButtonProps={{ disabled: !source || pickingFile }} confirmLoading={saving}
      closable={!saving && !pickingFile} keyboard={!saving && !pickingFile}
      cancelButtonProps={{ disabled: saving || pickingFile }}
      onCancel={saving || pickingFile ? undefined : onClose} onOk={() => void submit()}>
      <p>使用「导出模板」的 UTF-8 CSV，保留表头，替换或删除示例行。可保留「# 填写说明」行。最多 1000 条、2 MiB。</p>
      <p>模型 ID、名称和上下文窗口必填。按 ID 新增或整条覆盖预设（不区分大小写）。校验失败时不导入任何一条。</p>
      <details className="catalog-import-help">
        <summary>可选字段、工具与填写示例</summary>
        <p>别名、模态、推理档位各自在一个单元格内用逗号分隔。最大输出填 0 或留空跟随供应商默认值，不能超过上下文窗口或 {maxOutputTokens}。</p>
        <p>输入模态：<code>{modalities.join(',')}</code>。默认含文本，音视频仅在 OpenAI Responses 下预填。</p>
        <p>推理档位：<code>{reasoningOptions.map(o => o.value).join(',')}</code>。留空跟随默认。</p>
        <p><code>native_tools</code> 留空不预填。按协议填写 JSON：<code>{Object.keys(PROTOCOL_LABELS).join(', ')}</code> 均可选 <code>web_search</code>（联网搜索）。</p>
        <p>DeepSeek Flash 和兼容网关的自定义 ID 还可选 <code>read_url</code>（读取链接）。<code>deepseek-v4-pro</code> 仅支持搜索。多协议示例：</p>
        <code>{'{"deepseek-responses":["web_search","read_url"],"openai-responses":["web_search"]}'}</code>
        <p>手写 CSV 时，含逗号或双引号的字段用双引号包围，内部双引号写两次。旧模板的 <code>web_search_protocol</code> 仍可导入，只预填搜索。</p>
      </details>
      {isWeb ? <label className="catalog-import-file">
        <span>选择 CSV 文件</span>
        <input type="file" accept=".csv,text/csv" disabled={saving} onChange={(event) => {
          const file = event.currentTarget.files?.[0]
          if (file) setSource({ kind: 'web', file })
          setError('')
        }} />
      </label> : <div className="catalog-import-picker">
        <Button disabled={saving || pickingFile} onClick={() => setPickingFile(true)}>选择 CSV 文件</Button>
        <span aria-live="polite">{source?.kind === 'desktop' ? source.name : '未选择文件'}</span>
      </div>}
      {error && <Alert className="catalog-dialog-error" type="error" showIcon message={error} />}
    </Modal>
    {pickingFile && <DirectoryPicker open zIndex={1200} title="选择 CSV 文件" confirmText="选择此文件"
      browseFiles={backend.browseModelCapabilityCSV} onCancel={() => setPickingFile(false)} onConfirm={(path) => {
        setSource({ kind: 'desktop', path, name: path.split(/[\\/]/).pop() || path })
        setError('')
        setPickingFile(false)
      }} />}
  </>
}
