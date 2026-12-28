import { useEffect, useState } from 'react'
import { Alert, App, Button, Checkbox, Empty, Input, InputNumber, Modal, Select, Space, Spin, Tag } from 'antd'
import { DownOutlined, PlusOutlined, ReloadOutlined, RightOutlined } from '@ant-design/icons'
import { backend, type GenerationCaps, type GenerationKind, type GenerationModel, type GenerationProvider, type GenerationView } from '../api/backend'
import { toolLabel } from '../types/chat'
import { actionError } from '../lib/errors'
import { kindLabel, kinds } from '../components/GenerationPicker'
import { GenerationCatalog, GenerationImport } from './GenerationManagement'

const endpoints = [
  ['OpenAI Images', 'https://api.openai.com/v1'],
  ['Gemini Image / Omni', 'https://generativelanguage.googleapis.com/v1beta'],
  ['MiniMax Speech', 'https://api.minimax.io/v1'],
  ['ElevenLabs Sound', 'https://api.elevenlabs.io/v1'],
]

export function GenerationTabs({ catalog, active, change }: { catalog?: boolean; active: boolean; change: (value: boolean) => void }) {
  return <div role="tablist" className="gen-tabs" aria-label={catalog ? '能力库类型' : '供应商类型'}>
    {[false, true].map(gen => <button type="button" role="tab" key={String(gen)} aria-selected={active === gen}
      onClick={() => { if (active !== gen) change(gen) }}>{gen ? '生成' : '对话'}{catalog ? '模型' : '供应商'}</button>)}
  </div>
}

type Editing = { provider: GenerationProvider } | { model: GenerationModel }
const builtin = (model: GenerationModel) => model.id.startsWith('builtin:')
const emptyProvider: GenerationProvider = { id: '', name: '', baseURL: '', hasAPIKey: false, protocols: [], listAPIs: [] }

export function GenerationPage({ catalog = false, back }: { catalog?: boolean; back: () => void }) {
  const { message, modal } = App.useApp()
  const [data, setData] = useState<GenerationView>()
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  const [query, setQuery] = useState('')
  const [kind, setKind] = useState<GenerationKind | ''>('')
  const [editing, setEditing] = useState<Editing>()
  const [saving, setSaving] = useState(false)
  const [loading, setLoading] = useState(true)
  const [collapsed, setCollapsed] = useState(new Set<string>())
  function toggleProvider(id: string) {
    setCollapsed(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }
  useEffect(() => {
    let live = true
    backend.generationSettings('').then(v => { if (live) setData(v) }).catch(err => {
      if (live) setError(actionError('加载生成配置失败', err))
    }).finally(() => { if (live) setLoading(false) })
    return () => { live = false }
  }, [revision])
  function refresh() { setError(''); setLoading(true); setRevision(n => n + 1) }
  async function save(fn: () => Promise<void>) {
    setSaving(true)
    try { await fn(); setEditing(undefined); refresh(); message.success('已保存') }
    catch (err) { message.error(actionError('保存失败', err)) }
    finally { setSaving(false) }
  }
  function remove(id: string, name: string, provider = false) {
    modal.confirm({ title: `删除「${name}」？`, okText: '删除', okButtonProps: { danger: true },
      content: `${provider ? '同时删除其下全部生成模型。' : ''}涉及的配置将显示失效，不会自动切换其他模型。已生成文件不受影响。`,
      onOk: async () => {
        try { await backend.deleteGenerationEntry(id, provider); refresh() }
        catch (err) { message.error(actionError('删除失败', err)) }
      },
    })
  }
  function templates(providerId: string, list: GenerationModel[]) {
    const provider = data?.providers.find(p => p.id === providerId)
    return providerId ? list.filter(m => provider?.protocols.includes(m.protocol)) : list
  }
  function addModel(providerId: string, template?: GenerationModel) {
    if (!data) return
    const available = (m: GenerationModel) => !kind || m.kind === kind
    const preset = template ?? templates(providerId, data.presets).find(available)
    const base = preset ?? templates(providerId, data.limits).find(available)
    if (!base) { message.warning('此地址不支持当前类别的生成协议'); return }
    const fillID = providerId && preset
    setEditing({ model: { ...base, id: '', providerId, aliases: '', name: fillID ? base.name : '', label: fillID ? base.label : '' } })
  }
  const search = query.trim().toLowerCase()
  function matches(m: GenerationModel, provider = '') {
    return (!kind || m.kind === kind) && `${provider} ${m.name} ${m.label} ${m.protocol} ${m.aliases ?? ''}`.toLowerCase().includes(search)
  }
  function row(m: GenerationModel, deletePreset?: () => void) {
    const c = m.caps
    return <div className="gen-row" key={m.id}>
      <div><strong>{m.label || m.name}</strong> <Tag>{kindLabel[m.kind]}</Tag>{builtin(m) && <small>内置</small>}
        <div className="gen-hint">{m.name} · {m.protocol}</div>{m.aliases && <div className="gen-hint">别名：{m.aliases}</div>}</div>
      <div><div>{c.tools.map(toolLabel).join(' · ')}</div><div className="gen-hint">
        {[c.references > 0 && `参考图 ≤ ${c.references}`, c.count > 1 && `单次 ≤ ${c.count} 张`, c.mask && '蒙版', c.keyframes && '首尾帧',
          c.formats?.map(f => f.toUpperCase()).join(' / '), c.resolutions?.join(' / '), c.duration > 0 && `最长 ${c.duration} 秒`, c.voices?.length && `${c.voices.length} 个音色`, c.async && '异步'].filter(Boolean).join(' · ')}
      </div></div>
      <Space size={0} wrap>
        <Button type="link" aria-label={`编辑 ${m.label || m.name}`} size="small" onClick={() => setEditing({ model: m })}>编辑</Button>
        {catalog && <Button size="small" type="link" onClick={() => addModel('', m)}>复制</Button>}
        <Button size="small" type="link" aria-label={`删除 ${m.label || m.name}`} danger onClick={deletePreset ?? (() => remove(m.id, m.label || m.name))}>删除</Button>
      </Space>
    </div>
  }
  const groups = data?.providers.map(p => ({ p, expanded: !collapsed.has(p.id), models: data.models.filter(m => m.providerId === p.id && matches(m, p.name)) }))
    .filter(({ p, models }) => models.length || (!kind && p.name.toLowerCase().includes(search)))
  return <section className="page-pane gen-page">
    <header className="page-head"><div><h1 className="page-title">{catalog ? '模型能力库' : '供应商'}</h1>
      <div className="page-sub">{catalog ? '按模型 ID 和别名匹配，编辑或删除预设不影响已添加的模型。' : '获取远端模型后按能力库匹配导入，也可手动添加。模型在设置或会话状态中启用。'}</div></div></header>
    <GenerationTabs catalog={catalog} active change={back} />
    <div className="gen-bar">
      <Input aria-label="搜索生成模型" placeholder={catalog ? '搜索模型 ID、名称或别名' : '搜索供应商、模型 ID 或名称'} allowClear value={query} onChange={e => setQuery(e.target.value)} />
      <Select aria-label="生成类型" value={kind} onChange={setKind} options={[{ label: '全部类型', value: '' }, ...kinds.map(k => ({ value: k, label: kindLabel[k] }))]} />
      <Button aria-label="刷新生成配置" loading={loading} icon={<ReloadOutlined />} onClick={refresh} />
      <Button type="primary" disabled={!data || loading || !!error} icon={<PlusOutlined />} onClick={() => catalog ? addModel('') : setEditing({ provider: emptyProvider })}>
        {catalog ? '新建生成预设' : '新建生成供应商'}
      </Button>
    </div>
    {error ? <Alert type="error" message={error} /> : !data ? <Spin /> : catalog ?
      <GenerationCatalog presets={data.presets} filtered={data.presets.filter(m => matches(m))} filterKey={`${kind}:${search}`}
        loading={loading} refresh={refresh} row={row} /> :
      <div className="gen-list" aria-busy={loading}>
        {groups?.length ? groups.map(({ p, expanded, models }) => <section className="gen-provider" key={p.id}>
          <div className="gen-line"><button type="button" className="gen-provider-name" aria-expanded={expanded} onClick={() => toggleProvider(p.id)}>
            {expanded ? <DownOutlined /> : <RightOutlined />}
            <span><strong>{p.name}</strong> <Tag>{p.hasAPIKey ? '已配置密钥' : '无密钥'}</Tag><span className="gen-hint">{models.length} 个模型</span>
              <span className="gen-hint gen-endpoint">{p.baseURL}</span></span></button>
            <div className="gen-actions"><GenerationImport key={p.baseURL} provider={p} data={data} refresh={refresh} />
              <Button size="small" onClick={() => addModel(p.id)}>手动添加</Button>
              <Button size="small" type="text" onClick={() => setEditing({ provider: p })}>编辑</Button>
              <Button size="small" type="text" danger onClick={() => remove(p.id, p.name, true)}>删除</Button></div>
          </div>
          {expanded && (models.length ? models.map(m => row(m)) : <p className="gen-hint">{p.listAPIs.length ? '暂无模型。获取远端模型后勾选导入，或手动添加。' : '该供应商暂无可用的列表接口，请手动添加。'}</p>)}
        </section>) : <Empty description="暂无匹配的生成供应商" />}
      </div>}
    {editing && data && ('provider' in editing ? <ProviderDialog initial={editing.provider} saving={saving} cancel={() => setEditing(undefined)} save={save} /> :
      <ModelDialog initial={editing.model} presets={templates(editing.model.providerId, data.presets)} limits={templates(editing.model.providerId, data.limits)} saving={saving} cancel={() => setEditing(undefined)} save={save} />)}
  </section>
}

type DialogProps = { saving: boolean; cancel: () => void; save: (fn: () => Promise<void>) => Promise<void> }
function ProviderDialog({ initial, saving, cancel, save }: DialogProps & { initial: GenerationProvider }) {
  const [name, setName] = useState(initial.name)
  const [base, setBase] = useState(initial.baseURL)
  const [key, setKey] = useState('')
  const [clear, setClear] = useState(false)
  return <Modal open centered className="gen-modal" title={initial.id ? '编辑生成供应商' : '新建生成供应商'} onCancel={cancel} okText="保存"
    confirmLoading={saving} okButtonProps={{ disabled: !name.trim() || !base.trim() }}
    onOk={() => save(() => backend.saveGenerationProvider(initial.id, name, base, key, clear))}>
    <div className="gen-fields">
      <label>供应商名称<Input aria-label="生成供应商名称" value={name} onChange={e => setName(e.target.value)} /></label>
      <label>API 根地址（含版本）<Input aria-label="生成 API 根地址" value={base} onChange={e => setBase(e.target.value)} /></label>
      {base.trim() && <div className="gen-hint">OpenAI 兼容 / Gemini 列表地址：{base.trim().replace(/\/+$/, '')}/models（不自动添加版本号）</div>}
      <Space wrap size={4}>{endpoints.map(([label, url]) => <Button key={url} size="small" onClick={() => { setBase(url); if (!name) setName(label) }}>{label}</Button>)}</Space>
      <label>API Key<Input.Password aria-label="生成 API Key" autoComplete="new-password" value={key} disabled={clear}
        placeholder={initial.hasAPIKey ? '留空保留现有密钥；变更地址须重新填写' : '仅本机 HTTP 服务可留空'} onChange={e => setKey(e.target.value)} /></label>
      {initial.hasAPIKey && <Checkbox checked={clear} onChange={e => { setClear(e.target.checked); setKey('') }}>清除现有密钥</Checkbox>}
      <div className="gen-hint">仅填写可信地址。添加模型时选择对应协议，系统会按协议拼接请求路径。</div>
    </div>
  </Modal>
}

const lists = { sizes: '尺寸（宽x高，可输入）', quality: '质量', formats: '输出格式', backgrounds: '背景', ratios: '宽高比', resolutions: '分辨率', voices: '音色 ID（可输入）' }
const flags = { mask: '局部蒙版', keyframes: '首尾帧插值', speed: '语速 0.5–2', pitch: '音调 -12–12', loop: '循环', influence: '提示词影响度', async: '异步任务（远端保留）' }
function isExtraObject(raw?: string) {
  if (!raw?.trim()) return true
  try {
    const value: unknown = JSON.parse(raw)
    return value !== null && typeof value === 'object' && !Array.isArray(value)
  } catch { return false }
}

function ModelDialog({ initial, presets, limits, saving, cancel, save }: DialogProps & { initial: GenerationModel; presets: GenerationModel[]; limits: GenerationModel[] }) {
  const [model, setModel] = useState(initial)
  const [template, setTemplate] = useState(presets.find(p => p.name === initial.name && p.protocol === initial.protocol)?.id)
  const fixedID = builtin(model) || !!(model.id && model.providerId)
  const c = model.caps
  const base = limits.find(p => p.protocol === model.protocol && p.name.toLowerCase() === model.name.trim().toLowerCase()) ?? limits.find(p => p.protocol === model.protocol)
  const max = base?.caps
  const editingImage = c.tools.includes('edit_image')
  const imageExtras = model.kind === 'image' ? [
    { key: 'generateExtra', label: '图片生成扩展参数', active: c.tools.includes('generate_image') },
    { key: 'editExtra', label: '图片编辑扩展参数', active: editingImage },
  ] as const : []
  const invalid = imageExtras.some(({ key }) => !isExtraObject(c[key]))
  function update(change: Partial<GenerationCaps>) { setModel({ ...model, caps: { ...c, ...change } }) }
  if (!max) return <Modal open title="协议不可用" onCancel={cancel} footer={null}>请重新选择模型预设。</Modal>
  return <Modal open centered width={640} className="gen-modal" title={model.providerId ? '生成模型能力' : model.id ? '编辑生成预设' : '新增生成预设'}
    onCancel={cancel} confirmLoading={saving} okText="保存" okButtonProps={{ disabled: !model.name.trim() || !c.tools.length || invalid }}
    onOk={() => save(() => backend.saveGenerationModel(model))}>
    <div className="gen-fields">
      {!model.id && presets.length > 0 && <label>从预设填充<Select aria-label="生成预设" showSearch optionFilterProp="label" value={template}
        options={presets.map(p => ({ value: p.id, label: `${kindLabel[p.kind]} · ${p.label || p.name} (${p.name})` }))}
        onChange={id => {
          const p = presets.find(v => v.id === id)!
          setTemplate(id)
          setModel({ ...p, aliases: '', id: '', providerId: model.providerId, name: model.providerId ? p.name : model.name, label: model.providerId ? p.label : model.label })
        }} /></label>}
      {model.id ? <div><Tag>{kindLabel[model.kind]}</Tag>{model.protocol}</div> :
        <label>生成协议<Select aria-label="生成协议" value={model.protocol}
          options={Array.from(new Set(limits.map(m => m.protocol)), protocol => ({ value: protocol, label: protocol }))}
          onChange={protocol => {
            const limit = limits.find(m => m.protocol === protocol)!
            setTemplate(undefined)
            setModel({ ...limit, id: '', name: '', label: '', providerId: model.providerId })
          }} /></label>}
      <label>远端模型 ID<Input aria-label="生成模型 ID" disabled={fixedID} value={model.name} onChange={e => setModel({ ...model, name: e.target.value })} /></label>
      <label>显示名<Input aria-label="生成显示名" value={model.label} onChange={e => setModel({ ...model, label: e.target.value })} /></label>
      {!model.providerId && <label>模型别名<Input aria-label="生成模型别名" placeholder="多个别名用逗号分隔" value={model.aliases ?? ''} onChange={e => setModel({ ...model, aliases: e.target.value })} /></label>}
      <Checkbox.Group options={max.tools.map(value => ({ value, label: toolLabel(value) }))} value={c.tools} onChange={tools => {
        const change: Partial<GenerationCaps> = { tools }
        if (model.kind === 'image') {
          change.references = tools.includes('edit_image') ? c.references || 1 : 0
          if (!change.references) change.mask = false
          // 隐藏输入框前只丢弃无法保存的草稿，避免隐藏错误一直阻止保存。
          if (!tools.includes('edit_image') && !isExtraObject(c.editExtra)) change.editExtra = ''
          if (!tools.includes('generate_image') && !isExtraObject(c.generateExtra)) change.generateExtra = ''
        }
        if (!tools.includes('generate_video')) change.keyframes = false
        update(change)
      }} />
      <div className="gen-grid">
        {max.references > 0 && (editingImage || model.kind === 'video') && <label>参考图上限<InputNumber aria-label="参考图上限" min={editingImage ? 1 : 0} max={max.references} precision={0} value={c.references} onChange={v => update({ references: v ?? 0, keyframes: (v ?? 0) >= 2 && c.keyframes })} /></label>}
        {max.count > 0 && <label>单次生成上限<InputNumber aria-label="单次生成上限" min={1} max={max.count} precision={0} value={c.count} onChange={v => update({ count: v ?? 1 })} /></label>}
        {max.duration > 0 && <label>最长时长（秒）<InputNumber aria-label="最长时长" min={model.kind === 'video' ? 3 : 1} max={max.duration} precision={0} value={c.duration} onChange={v => update({ duration: v ?? 0 })} /></label>}
      </div>
      {(Object.keys(lists) as (keyof typeof lists)[]).map(key => max[key]?.length ? <label key={key}>{lists[key]}
        <Select aria-label={lists[key]} mode={key === 'voices' || key === 'sizes' ? 'tags' : 'multiple'} value={c[key] ?? []}
          options={max[key]?.map(value => ({ value, label: key === 'formats' && model.kind === 'image' ? value.toUpperCase() : value }))} onChange={values => update({ [key]: values })} />
      </label> : null)}
      <Space wrap>{(Object.keys(flags) as (keyof typeof flags)[]).map(key => max[key] && (key !== 'mask' || editingImage) && (key !== 'keyframes' || c.references >= 2 && c.tools.includes('generate_video')) &&
        <Checkbox key={key} checked={c[key]} onChange={e => update({ [key]: e.target.checked })}>{flags[key]}</Checkbox>)}</Space>
      {imageExtras.map(({ key, label, active }) => active && <label key={key}>{label}（JSON，可选）
        <Input.TextArea aria-label={label} autoSize={{ minRows: 2, maxRows: 6 }} spellCheck={false}
          placeholder={'{"watermark": false, "seed": 123}'} value={c[key] ?? ''} onChange={e => update({ [key]: e.target.value })}
          status={isExtraObject(c[key]) ? undefined : 'error'} />
        {!isExtraObject(c[key]) && <span role="alert">请输入合法的 JSON 对象</span>}
      </label>)}
      {imageExtras.some(item => item.active) && <div className="gen-hint">扩展参数只补充请求中缺少的字段，同名字段以原请求为准。</div>}
    {c.formats?.includes('svg') && <div className="gen-hint">SVG 每次输出一张静态矢量图，编辑输入仍为 PNG、JPEG 或 WebP。请确认供应商已开通 SVG 权限。</div>}
      <div className="gen-hint">只声明真实可用的能力。清空可选项后工具不会传该参数。{model.kind === 'video' && '视频编辑需 MP4（最长 15 秒），首尾帧插值最长 10 秒。'}{model.protocol === 'openai-images' && '自定义尺寸须为 16 的倍数，单边不超过 3840，比例 1:3 至 3:1，总像素 655360 至 8294400。'}</div>
    </div>
  </Modal>
}
