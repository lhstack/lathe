import { useEffect, useState } from 'react'
import { App, Button, Input, Modal, Select, Switch, Tag, Tooltip } from 'antd'
import { BarChartOutlined, DeleteOutlined, DownOutlined, PlusOutlined, UpOutlined } from '@ant-design/icons'
import { backend, type ContextBreakdown, type ProviderView, type RuleFile, type RuntimeInfo, type SessionPreferences } from '../api/backend'
import { EVENT_USAGE, EVENT_DONE, onEvent } from '../api/events'
import { actionError } from '../lib/errors'
import { toolLabel } from '../types/chat'
import CompactPath from './CompactPath'
import DirectoryPicker from './DirectoryPicker'
import SystemPromptPreview from './SystemPromptPreview'
import GenerationPicker from './GenerationPicker'
import './SessionExtras.css'

export function PolishModelPicker({ providers, value, global = false, disabled = false, save }: {
  providers: ProviderView[]; value: string; global?: boolean; disabled?: boolean; save: (id: string) => Promise<void>
}) {
  const [saving, setSaving] = useState(false)
  const { message } = App.useApp()
  const options = providers.flatMap(p => (p.models ?? []).map(m => ({ value: m.id, label: `${p.name} / ${m.label || m.name}` })))
  return <Select className="polish-select" size={global ? 'middle' : 'small'} aria-label={global ? '全局润色模型' : '会话润色模型'}
    showSearch optionFilterProp="label" loading={saving} disabled={disabled || saving} value={value} options={[
      { value: '', label: global ? '不启用润色' : '跟随全局设置' },
      ...(value && !options.some(o => o.value === value) ? [{ value, label: '模型不可用，请重选', disabled: true }] : []), ...options,
    ]} onChange={async id => {
      setSaving(true)
      try { await save(id) } catch (e) { message.error(actionError('保存润色模型失败', e)) }
      finally { setSaving(false) }
    }} />
}

// 时间卡片和扩展设置保存的是同一份偏好。刷新返回前沿用成功写入的版本，不跨会话复用。
export function useSessionPreferences(id: string | undefined, initial: SessionPreferences | undefined, onChanged: () => void) {
  const { message } = App.useApp()
  const [saved, setSaved] = useState<{ id: string; source: SessionPreferences; value: SessionPreferences }>()
  const prefs = saved && saved.id === id && saved.source === initial ? saved.value : initial
  const [pending, setPending] = useState(false)
  async function save(change: Partial<SessionPreferences>) {
    if (!id || !initial || !prefs || pending) return false
    const next = { ...prefs, ...change }
    setPending(true)
    try {
      await backend.saveSessionPreferences(id, next)
      setSaved({ id, source: initial, value: next })
      onChanged()
      return true
    } catch (err) {
      message.error(actionError('保存会话配置失败', err))
      return false
    } finally { setPending(false) }
  }
  return { prefs, pending, save }
}

type ExtrasProps = { id: string; providers: ProviderView[]; info: RuntimeInfo; preferences: ReturnType<typeof useSessionPreferences>; nativeCodex: boolean }
export function SessionExtras({ id, providers, info, preferences, nativeCodex }: ExtrasProps) {
  const [panel, setPanel] = useState<'rules' | 'tools' | null>(null)
  const { prefs, pending } = preferences
  if (!prefs) return null
  async function save(change: Partial<SessionPreferences>) {
    if (await preferences.save(change)) setPanel(null)
  }
  const names = info.systemTools ?? []
  const disabled = prefs.disabledTools ?? []
  return <fieldset className="session-extras" disabled={pending}>
    <div className="context-kv"><span>润色模型</span>
      <PolishModelPicker providers={providers} value={prefs.polishModelId} disabled={pending} save={polishModelId => save({ polishModelId })} />
    </div>
    <div className="context-kv"><span>生成模型</span><GenerationPicker sessionId={id} /></div>
    <div className="context-kv"><span>AGENTS.md</span>
      <Button type="link" size="small" onClick={() => setPanel('rules')}>提示词文件 · {prefs.rules.filter(f => f.enabled).length}/{prefs.rules.length}</Button>
    </div>
    {nativeCodex ? <div className="context-hint">Codex 负责前台工具、技能发现和上下文压缩。MCP 与后台任务由 Lathe 管理。</div> : <>
    <div className="context-kv"><Tooltip title="关闭后模型只收到一条按需查找技能的指令。"><span>注入技能清单</span></Tooltip>
      <Switch aria-label="注入技能清单" size="small" checked={!prefs.skillsOnDemand} disabled={pending} onChange={v => void save({ skillsOnDemand: !v })} />
    </div>
    <div className="context-kv"><span>系统工具</span><Button type="link" size="small" onClick={() => setPanel('tools')}>工具管理 · {names.filter(name => !disabled.includes(name)).length}/{names.length}</Button></div>
    </>}
    {panel === 'rules' && <RulesDialog id={id} info={info} initial={prefs.rules} busy={pending} cancel={() => setPanel(null)} save={rules => save({ rules })} />}
    {!nativeCodex && panel === 'tools' && <ToolsDialog names={names} initial={disabled} busy={pending} cancel={() => setPanel(null)} save={disabledTools => save({ disabledTools })} />}
  </fieldset>
}

type DialogProps<T> = { initial: T[]; busy: boolean; cancel: () => void; save: (v: T[]) => Promise<void> }
function RulesDialog({ id, info, initial, busy, cancel, save }: DialogProps<RuleFile> & { id: string; info: RuntimeInfo }) {
  const [rules, setRules] = useState(initial)
  const [status, setStatus] = useState(info.ruleFiles)
  const [picker, setPicker] = useState(false)
  const { message } = App.useApp()
  useEffect(() => {
    let live = true
    backend.runtimeInfo(id).then(r => { if (live) setStatus(r.ruleFiles) }, e => { if (live) message.error(actionError('刷新文件状态失败', e)) })
    return () => { live = false }
  }, [id, message])
  function move(i: number, direction: number) {
    const next = [...rules]
    next.splice(i + direction, 0, ...next.splice(i, 1))
    setRules(next)
  }
  function add(paths: string[]) {
    const unique = paths.filter(path => !rules.some(rule => rule.path === path))
    if (!unique.length) throw new Error('所选文件已在列表中')
    setRules([...rules, ...unique.map(path => ({ kind: 'custom' as const, path, enabled: true }))]); setPicker(false)
  }
  return <Modal title="提示词文件" open centered width={660} onCancel={busy ? undefined : cancel} cancelButtonProps={{ disabled: busy }} closable={!busy} confirmLoading={busy} onOk={() => void save(rules)} okText="保存" cancelText="取消" className="feature-dialog">
    <fieldset className="session-extras" disabled={busy}>
    <p className="feature-hint">仅本会话生效。按下列顺序追加到系统提示词，下一轮重新读取；缺失文件跳过。自选文件可来自任意目录，内容会发送给模型，请勿选择敏感文件。</p>
    <div className="feature-scroll">{rules.map((rule, i) => {
      const current = status?.find(r => r.kind === rule.kind && r.path === rule.path)
      const label = rule.kind === 'global' ? '全局' : rule.kind === 'project' ? '项目' : '自选'
      return <div key={`${rule.kind}:${rule.path}`} className="rule-row">
          <div className="rule-meta"><strong>{i + 1}. {label}</strong>
            {!current ? <Tag>待校验</Tag> : <Tag title={current.error} color={current.error || !current.exists ? 'red' : 'green'}>{current.error ? '异常' : current.exists ? '存在' : '不存在'}</Tag>}
          </div>
        <div className="rule-actions">
        <Switch size="small" aria-label={`启用${label} ${rule.path}`} checked={rule.enabled} onChange={enabled => setRules(rules.map((r, n) => n === i ? { ...r, enabled } : r))} />
        <Button type="text" aria-label="上移" icon={<UpOutlined />} disabled={!i} onClick={() => move(i, -1)} />
        <Button type="text" aria-label="下移" icon={<DownOutlined />} disabled={i === rules.length - 1} onClick={() => move(i, 1)} />
        {rule.kind === 'custom' && <Button danger type="text" aria-label="移除文件" icon={<DeleteOutlined />} onClick={() => setRules(rules.filter((_, n) => n !== i))} />}
        </div>
        <div className="rule-path"><CompactPath value={rule.path || '未设置目录'} /></div>
        {current?.error && <div className="msg-error">{current.error}</div>}
      </div>
    })}</div>
    <Button icon={<PlusOutlined />} onClick={() => setPicker(true)}>选择文件</Button>
    </fieldset>
    {picker && <DirectoryPicker open title="添加提示词文件" confirmText="添加" hint="可跨目录多选 UTF-8 文本文件，单个不超过 2 MiB。Web 版浏览的是服务所在设备。"
      initialPath={info.workDir} browseFiles={backend.browseRuleFiles} onCancel={() => setPicker(false)} onConfirm={p => add([p])} onConfirmFiles={add} />}
  </Modal>
}

export function ToolsDialog({ names, initial, busy, cancel, save, target, children }: DialogProps<string> & { names: string[]; target?: string; children?: React.ReactNode }) {
  const [blocked, setBlocked] = useState(new Set(initial))
  const [query, setQuery] = useState('')
  const [batch, setBatch] = useState(false)
  const enabledCount = names.filter(name => !blocked.has(name)).length
  const shown = names.filter(n => `${n} ${toolLabel(n)}`.toLowerCase().includes(query.trim().toLowerCase()))
  const shownEnabled = shown.filter(name => !blocked.has(name)).length
  function toggle(keys: string[], enabled: boolean, bulk = false) {
    setBatch(bulk)
    const next = new Set(blocked)
    for (const k of keys) { if (enabled) next.delete(k); else next.add(k) }
    setBlocked(next)
  }
  return <Modal title="系统工具管理" open centered className="feature-dialog" onOk={() => void save([...blocked])} confirmLoading={busy} onCancel={busy ? undefined : cancel} cancelButtonProps={{ disabled: busy }} closable={!busy} okText="保存" cancelText="取消">
    {children}
    <fieldset className="session-extras" disabled={busy}>
    {target && <p>仅修改会话「{target}」的系统工具。</p>}
    <p className="feature-hint">下一轮起关闭的工具不再注册。启用仍受模型能力、附件、子代理和审批条件限制；MCP 服务工具和联网另行配置。</p>
    <Input.Search placeholder="搜索名称或工具 ID" value={query} onChange={e => setQuery(e.target.value)} allowClear />
    <div className="tool-batch"><span>已开启 {enabledCount}/{names.length}</span>
      <label>{query.trim() ? `匹配 ${shownEnabled}/${shown.length}` : '全部'}
        <Switch size="small" aria-label={query.trim() ? '匹配项工具启停' : '全部工具启停'} disabled={busy || !shown.length}
          checked={shownEnabled > 0 && shownEnabled === shown.length} onChange={value => toggle(shown, value, true)} />
      </label>
    </div>
    <div className={`feature-scroll system-tool-list${batch ? ' bulk-update' : ''}`}>{shown.map(n => <div className="system-tool-row" key={n}>
      <div>{toolLabel(n)}<small>{n}</small></div><Switch aria-label={n} checked={!blocked.has(n)} onChange={enabled => toggle([n], enabled)} size="small" />
    </div>)}{!shown.length && '没有匹配的工具'}</div>
    </fieldset>
  </Modal>
}

const tokenLabels = { system: '系统提示词', tools: '工具定义', calls: '工具调用与参数', results: '工具返回', user: '用户消息', assistant: '模型回复', reasoning: '推理内容', images: '图片', audio: '音频', video: '视频', other: '其他' }
const snapshotLabels = { input: '请求输入，未含本次回复', reported: '模型实报', estimated: '上下文估算', mixed: '输入实报、回复估算', summary: '压缩后摘要估算' }

export function TokenDetails({ id, used }: { id: string; used: number }) {
  const [data, setData] = useState<ContextBreakdown>()
  const [open, setOpen] = useState(false)
  const { message } = App.useApp()
  useEffect(() => {
    if (!open) return
    // 只在请求边界刷新，流式片段只更新实时值。过期响应不能覆盖新快照或重新打开弹窗。
    let revision = 0
    async function load() {
      const current = ++revision
      try {
        const result = await backend.contextBreakdown(id)
        if (current === revision) setData(result)
      } catch (err) {
        if (current !== revision) return
        message.error(actionError('读取占用详情失败', err))
        setOpen(false)
        setData(undefined)
      }
    }
    const refresh = (event: { sessionId: string }) => { if (event.sessionId === id) void load() }
    const offUsage = onEvent(EVENT_USAGE, refresh)
    const offDone = onEvent(EVENT_DONE, refresh)
    void load()
    return () => { revision++; offUsage(); offDone() }
  }, [id, open, message])
  const keys = Object.keys(tokenLabels) as (keyof typeof tokenLabels)[]
  const total = data ? keys.reduce((n, key) => n + data[key], 0) : 0
  const difference = data?.snapshotUsed == null ? undefined : data.snapshotUsed - total
  return <><Button aria-label="上下文占用详情" type="text" size="small" loading={open && !data} icon={<BarChartOutlined />} onClick={() => setOpen(true)} />
    {open && data && <Modal title="上下文占用详情" className="feature-dialog token-dialog" open centered onCancel={() => { setOpen(false); setData(undefined) }} footer={null}>
      <strong>当前占用 {used.toLocaleString()} tokens</strong>
      <p className="feature-hint">当前占用用于判断压缩时机，生成中会变化。分项按本地规则估算，媒体按占位计，不等同于模型分词结果。</p>
      {data.capturedAt ? <div className="feature-hint">
        {new Date(data.capturedAt).toLocaleString()} · {data.source ? snapshotLabels[data.source] : '旧快照，未记录对应总量'}
        {data.snapshotUsed != null && <div>快照占用 {data.snapshotUsed.toLocaleString()} tokens</div>}
      </div> : <div className="feature-hint">暂无快照，仅估算可回放历史，不含工具定义与注入媒体。</div>}
      {keys.map(k => <div className="token-part" key={k}>
        <span className="token-part-label">{tokenLabels[k]}{k === 'system' && <SystemPromptPreview id={id} breakdown={data} />}</span>
        <div><i style={{ width: `${total ? data[k] / total * 100 : 0}%` }} /></div>
        <span>{data[k].toLocaleString()}</span>
      </div>)}
      <div className="feature-hint">分项合计约 {total.toLocaleString()} tokens
        {difference != null && <div>快照占用 − 分项合计：{difference.toLocaleString(undefined, { signDisplay: 'exceptZero' })} tokens</div>}
      </div>
    </Modal>}
  </>
}
