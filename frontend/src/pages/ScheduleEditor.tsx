import { useEffect, useState, type ReactNode } from 'react'
import { Alert, App, Button, Checkbox, Input, InputNumber, Modal, Select, Switch } from 'antd'
import { backend, type PromptOption, type ProviderView, type Session } from '../api/backend'
import DirectoryPicker from '../components/DirectoryPicker'
import { actionError } from '../lib/errors'
import { availableNativeTools } from '../lib/nativeTools'
import type { ScheduledTask, ScheduleDefinition, ScheduleOption, ScheduleTrigger } from '../types/schedule'

type Props = {
  providers: ProviderView[]; sessions: Session[]; initial: ScheduledTask
  onTest: (run: string) => void; close: () => void; saved: () => void
}
const modeOptions = [
  { value: 'once', label: '单次' }, { value: 'interval', label: '固定间隔' }, { value: 'daily', label: '每天' },
  { value: 'weekly', label: '每周' }, { value: 'monthly', label: '每月' }, { value: 'cron', label: 'Cron' },
]
const conditions = [
  { value: 'never', label: '仅记录，不投递' }, { value: 'success', label: '成功时' }, { value: 'failure', label: '失败或超时时' },
  { value: 'always', label: '成功或失败时' }, { value: 'nonempty', label: '成功且内容非空' }, { value: 'changed', label: '首次成功或结果有变化' },
]
export const bashWarning = '此任务可用 bash 以当前系统用户身份无人值守执行命令，不启用沙箱、不逐次审批，可读写或删除文件、启动程序和联网。工作目录不是访问边界。'
const clearedPermissions = { tools: [] as string[], bashAuthorized: false, webSearch: false }
const isLegacy = (id: string) => ['read', 'glob', 'grep'].includes(id)

export function copySchedule(t: ScheduledTask): ScheduledTask {
  return { ...t, id: '', revision: 0, nextAt: 0, enabled: false, name: `${t.name} 副本`,
    config: { ...t.config, bashAuthorized: false, tools: t.config.tools.filter(id => id !== 'bash' && !isLegacy(id)) } }
}

export function emptySchedule(): ScheduledTask {
  return { id: '', name: '', type: 'llm', enabled: false, revision: 0, nextAt: 0, config: {
    description: '', workDir: '', timeoutSeconds: 300, interpreter: '', script: '', env: {},
    providerId: '', modelId: '', reasoning: '', instruction: '', requirement: '', agent: false, maxIterations: 10, ...clearedPermissions,
    trigger: { kind: 'daily', at: 0, seconds: 3600, time: '09:00', days: [], cron: '0 9 * * 1-5', timezone: Intl.DateTimeFormat().resolvedOptions().timeZone, catchUp: false, startAt: 0, endAt: 0 },
    condition: 'never', targets: [], template: '', controlModelId: '',
  } }
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return <div className="sch-field"><span>{label}</span>{children}</div>
}

function parseEnv(text: string): Record<string, string> {
  if (!text.trim()) return {}
  let value: unknown
  try { value = JSON.parse(text) } catch { throw new Error('环境变量不是有效的 JSON 对象') }
  if (!value || typeof value !== 'object' || Array.isArray(value) || Object.values(value).some(v => typeof v !== 'string')) {
    throw new Error('环境变量必须是键和值都是字符串的 JSON 对象')
  }
  return value as Record<string, string>
}

export default function ScheduleEditor({ providers, sessions, initial, onTest, close, saved }: Props) {
  const { message, modal } = App.useApp()
  const [task, setTask] = useState(initial)
  const c = task.config
  const [env, setEnv] = useState(JSON.stringify(c.env ?? {}, null, 2))
  const [choosing, setChoosing] = useState(false)
  const [busy, setBusy] = useState(false)
  const [interpreters, setInterpreters] = useState<(ScheduleOption & { path: string })[]>([])
  const [prompts, setPrompts] = useState<PromptOption[]>([])
  const [extensions, setExtensions] = useState<ScheduleOption[]>([])
  const [loadingGroup, setLoadingGroup] = useState<'skill' | 'mcp'>()
  const probing = loadingGroup !== undefined
  const provider = providers.find(p => p.id === c.providerId)
  const models = provider?.models ?? []
  const model = models.find(m => m.id === c.modelId)
  const script = task.type === 'script'
  const canSearch = availableNativeTools(model).includes('web_search')
  const bash = c.tools.includes('bash') && c.bashAuthorized
  const legacy = c.tools.filter(isLegacy)
  const destinations = [{ value: 'control', label: '主控' }, ...sessions.map(s => ({ value: s.id, label: `${s.title || '未命名会话'} · ${s.workDir || s.id}` }))]
  const patch = (change: Partial<ScheduleDefinition>) => setTask(prev => ({ ...prev, config: { ...prev.config, ...change } }))
  const setDir = (workDir: string) => {
    patch({ workDir, tools: [], bashAuthorized: false })
    setExtensions([])
  }
  function resetTools(change: Partial<ScheduleDefinition>) {
    setExtensions([])
    patch({ ...clearedPermissions, ...change })
  }
  function toggleBash(checked: boolean) {
    const tools = c.tools.filter(id => id !== 'bash')
    if (!checked) { patch({ tools, bashAuthorized: false }); return }
    modal.confirm({ title: '授权此任务使用 bash？', content: bashWarning, okText: '确认授权', cancelText: '取消',
      okButtonProps: { danger: true }, onOk: () => patch({ tools: [...tools, 'bash'], bashAuthorized: true }) })
  }
  function extensionField(prefix: 'skill:' | 'mcp:', label: string) {
    const matches = (id: string) => id.startsWith(prefix)
    const options = extensions.filter(o => matches(o.id)).map(o => ({ value: o.id, label: o.label }))
    const value = c.tools.filter(matches)
    for (const id of value) {
      if (!options.some(o => o.value === id)) {
        const parts = id.split(':')
        const scope = parts[1] === 'project' ? '项目' : parts[1] === 'global' ? '全局' : '旧版，请重选'
        options.push({ value: id, label: `${scope} · ${parts[parts.length - 1]}` })
      }
    }
    return <Field label={label}><Select aria-label={label} mode="multiple" optionFilterProp="label" value={value}
      disabled={!model || probing} options={options} placeholder="未选择，不注册" allowClear
      onChange={(ids: string[]) => patch({ tools: [...c.tools.filter(id => !matches(id)), ...ids] })} /></Field>
  }
  useEffect(() => {
    let stale = false
    if (script) {
      backend.scheduleInterpreters().then(rows => { if (!stale) setInterpreters(rows) }).catch(e => { if (!stale) message.error(actionError('读取解释器失败', e)) })
    } else {
      backend.promptOptions().then(rows => { if (!stale) setPrompts(rows) }).catch(e => { if (!stale) message.error(actionError('读取提示词库失败', e)) })
    }
    return () => { stale = true }
  }, [script, message])
  async function probe(kind: 'skill' | 'mcp') {
    setLoadingGroup(kind)
    setExtensions(old => old.filter(o => !o.id.startsWith(`${kind}:`)))
    try {
      const options = await backend.scheduleToolOptions(c.workDir, c.providerId, c.modelId, kind)
      setExtensions(old => [...old, ...options])
      if (!options.length) message.info(kind === 'skill' ? '当前范围没有启用的技能' : '当前范围没有启用的 MCP 工具')
    }
    catch (e) { message.error(actionError('读取可用工具失败', e)) }
    finally { setLoadingGroup(undefined) }
  }
  async function loadPrompt(id: string) {
    setBusy(true)
    try { patch({ instruction: (await backend.getPrompt(id)).content }) }
    catch (e) { message.error(actionError('加载提示词失败', e)) }
    finally { setBusy(false) }
  }
  function submit(test: boolean) {
    let config = { ...c }
    try {
      if (!task.name.trim()) throw new Error('请输入任务名称')
      if (script) {
        config = { ...config, env: parseEnv(env), agent: false, ...clearedPermissions, instruction: '', requirement: '', providerId: '', modelId: '', reasoning: '' }
      } else {
        if (!model) throw new Error('请选择有效的供应商和执行模型')
        if (c.agent && c.webSearch && !canSearch) throw new Error('当前模型不支持原生搜索，请取消选择或切换模型')
        config = { ...config, env: null, script: '', interpreter: '', workDir: c.agent ? c.workDir : '', ...(c.agent ? {} : clearedPermissions) }
      }
      if (c.condition === 'never') config = { ...config, targets: [], template: '', controlModelId: '' }
      if (!config.targets.some(t => t.id === 'control')) config.controlModelId = ''
    } catch (e) { message.error(actionError('检查输入失败', e)); return }
    const execute = async () => {
      setBusy(true)
      try {
        if (test) onTest(await backend.testSchedule({ ...task, config }))
        else { await backend.saveSchedule({ ...task, config }); saved() }
      } catch (e) { message.error(actionError(test ? '测试执行失败' : '保存任务失败', e)) }
      finally { setBusy(false) }
    }
    const risk = config.bashAuthorized ? bashWarning : ''
    if (!test && !task.enabled && !risk) { void execute(); return }
    modal.confirm({ title: test ? '测试执行当前配置？' : task.enabled ? '保存并启用任务？' : '保存命令授权？',
      okText: test ? '确认执行' : task.enabled ? '确认启用' : '确认保存', cancelText: '取消', onOk: execute,
      okButtonProps: { danger: !!risk },
      content: `${risk}${script ? '脚本将在后端机器真实执行，能读写本机文件并启动程序。' : '模型请求可能产生费用，选中的 MCP 工具可能修改外部数据。'}${test ? '测试不投递结果，不影响下次调度。' : '请核对调度频率、权限与投递目标。'}` })
  }
  return <Modal open width={860} title={task.id ? '编辑定时任务' : '新建定时任务'} className="sch-modal" onCancel={close} closable={!busy} maskClosable={false}
    footer={<div className="sch-editor-footer">
      <Checkbox checked={task.enabled} onChange={e => setTask({ ...task, enabled: e.target.checked })}>保存后启用</Checkbox>
      <div className="sch-actions">
        <Button aria-label="取消" disabled={busy} onClick={close}>取消</Button>
        <Button disabled={busy} onClick={() => submit(true)}>测试执行</Button>
        <Button aria-label="保存" type="primary" loading={busy} onClick={() => submit(false)}>保存</Button>
      </div>
    </div>}>
    <div className="sch-scroll sch-form">
      <div className="sch-pair">
        <Field label="任务名称"><Input aria-label="任务名称" value={task.name} maxLength={100} onChange={e => setTask({ ...task, name: e.target.value })} placeholder="例如：每日项目简报" /></Field>
        <Field label="任务类型"><Select aria-label="任务类型" value={task.type} disabled={probing} options={[{ value: 'llm', label: 'LLM · 模型' }, { value: 'script', label: 'Script · 脚本' }]} onChange={type => {
          setExtensions([])
          setTask({ ...task, type, config: { ...c, ...clearedPermissions, workDir: '', agent: false } })
        }} /></Field>
      </div>
      <Field label="任务说明（可选）"><Input aria-label="任务说明" value={c.description} onChange={e => patch({ description: e.target.value })} /></Field>
      <h3>执行内容</h3>
      {script ? <>
        <Field label="脚本解释器"><Select aria-label="脚本解释器" placeholder="选择后端可用的解释器" value={c.interpreter || undefined} onChange={interpreter => patch({ interpreter })} options={interpreters.map(i => ({ value: i.id, label: `${i.label} · ${i.path}` }))} /></Field>
        <Field label="脚本"><Input.TextArea aria-label="脚本内容" className="sch-code" rows={7} spellCheck={false} value={c.script} onChange={e => patch({ script: e.target.value })} placeholder="直接输入多行脚本，不需要再套一层 shell 命令" /></Field>
        <div className="sch-muted">可读取环境变量 LATHE_TASK_ID、LATHE_TASK_NAME、LATHE_RUN_ID、LATHE_SCHEDULED_AT（毫秒）。stdout / stderr 各保留 256 KiB。</div>
        <Field label="环境变量（JSON，值为字符串）"><Input.TextArea aria-label="环境变量" className="sch-code" rows={3} value={env} onChange={e => setEnv(e.target.value)} placeholder={'{"REPORT_MODE":"brief"}'} /></Field>
        <div className="sch-muted">变量明文保存在任务配置中，不放入日志快照。请不要将凭据写入脚本或输出。</div>
      </> : <>
        <div className="sch-pair">
          <Field label="供应商"><Select aria-label="供应商" showSearch optionFilterProp="label" disabled={probing} placeholder="选择供应商" value={c.providerId || undefined} options={providers.map(p => ({ value: p.id, label: p.name }))} onChange={providerId => resetTools({ providerId, modelId: '', reasoning: '' })} /></Field>
          <Field label="执行模型"><Select aria-label="执行模型" disabled={probing} showSearch optionFilterProp="label" placeholder="选择模型" value={c.modelId || undefined} onChange={modelId => resetTools({ modelId, reasoning: '' })} options={models.map(m => ({ value: m.id, label: m.label || m.name }))} /></Field>
          <Field label="推理档位"><Select aria-label="推理档位" value={c.reasoning} onChange={reasoning => patch({ reasoning })} options={[{ label: '跟随模型默认', value: '' }, ...(model?.reasoningLevels ?? []).map(value => ({ value, label: value }))]} /></Field>
          <Field label="执行方式"><Select aria-label="执行方式" disabled={probing} value={c.agent ? 'agent' : 'model'} onChange={v => resetTools({ agent: v === 'agent' })} options={[{ value: 'model', label: '纯模型 · 不挂工具' }, { value: 'agent', label: 'Agent · 指定工具' }]} /></Field>
        </div>
        {provider?.protocol === 'codex-cli' && <div className="sch-muted">仅此任务使用无沙箱临时线程，不开放 CLI 自带的命令、文件或扩展工具。客户端无法确认配置时将停止执行。</div>}
        <Field label="系统提示词"><Select aria-label="从提示词库选择" showSearch optionFilterProp="label" placeholder="从提示词库复制到下方" value={undefined} onChange={loadPrompt} options={prompts.map(p => ({ value: p.id, label: p.name }))} disabled={busy} />
          <Input.TextArea aria-label="系统提示词" value={c.instruction} rows={3} onChange={e => patch({ instruction: e.target.value })} /></Field>
        <Field label="执行需求"><Input.TextArea aria-label="执行需求" value={c.requirement} rows={4} onChange={e => patch({ requirement: e.target.value })} placeholder="说明要完成的任务及期望输出格式" /></Field>
        <div className="sch-muted">{'可用 {{task_name}}、{{task_id}}、{{run_id}}、{{date}}、{{time}}、{{datetime}}、{{scheduled_at}}、{{last_success_result}}（首次为空）。'}</div>
      </>}
      {(script || c.agent) && <Field label={script ? '工作目录' : '工作目录（可选）'}><div className="sch-dir">
        <Input aria-label="工作目录" placeholder={script ? '后端机器的绝对路径' : '留空使用默认起始目录，仅加载全局扩展'} value={c.workDir} disabled={probing} onChange={e => setDir(e.target.value)} />
        <Button onClick={() => setChoosing(true)} disabled={probing}>选择目录</Button>
      </div></Field>}
      {!script && c.agent && <>
        <div className="sch-muted">留空时，bash 从 Lathe 默认工作目录启动，扩展只用全局配置。指定目录时，项目 .lathe 配置优先于全局；命令中的 cd 不改变扩展来源。更换目录会清除 bash 和扩展选择。</div>
        <h3>工具与联网</h3>
        <div className="sch-line">
          <Checkbox checked={bash} disabled={!model && !bash} onChange={e => toggleBash(e.target.checked)}>bash · 无人值守执行命令</Checkbox>
          <Checkbox checked={c.webSearch} disabled={!c.webSearch && !canSearch} onChange={e => patch({ webSearch: e.target.checked })}>原生联网搜索</Checkbox>
        </div>
        {bash && <Alert type="warning" message={bashWarning} />}
        <div className="sch-muted">{model && !canSearch && '当前模型未开启或不支持原生搜索。'}联网开关仅控制模型原生搜索，不限制已授权的 bash 或 MCP 自行联网。切换供应商、模型或执行方式会清除工具和联网选择。</div>
        {!!legacy.length && <Alert type="info" message={`保留旧版只读授权：${legacy.join('、')}。不会自动授权 bash。`}
          action={<Button size="small" onClick={() => patch({ tools: c.tools.filter(id => !isLegacy(id)) })}>移除旧授权</Button>} />}
        <div className="sch-line">
          <Button size="small" loading={loadingGroup === 'mcp'} disabled={!model || probing} onClick={() => probe('mcp')}>连接 MCP</Button>
          <Button size="small" loading={loadingGroup === 'skill'} disabled={!model || probing} onClick={() => probe('skill')}>读取技能</Button>
          <span className="sch-muted">连接可能启动已配置的服务，所选 MCP 工具可能修改外部数据。</span></div>
        <div className="sch-pair">{extensionField('mcp:', 'MCP 工具')}{extensionField('skill:', '技能')}</div>
        <div className="sch-muted">仅为选中的技能提供 read_skill，且只能读取技能正文。</div>
      </>}
      <div className="sch-pair">
        <Field label="超时（秒）"><InputNumber aria-label="执行超时" min={1} max={21600} precision={0} value={c.timeoutSeconds} onChange={v => patch({ timeoutSeconds: v ?? 0 })} /></Field>
        {!script && c.agent && <Field label="最大轮数"><InputNumber aria-label="最大轮数" min={1} max={100} precision={0} value={c.maxIterations} onChange={v => patch({ maxIterations: v ?? 0 })} /></Field>}
      </div>
      <h3>调度规则</h3>
      <TriggerFields trigger={c.trigger} change={trigger => patch({ trigger })} />
      <h3>结果投递</h3>
      <Field label="投递条件"><Select aria-label="投递条件" value={c.condition} onChange={condition => patch({ condition })} options={conditions} /></Field>
      {c.condition !== 'never' && <>
        <Field label="投递目标（最多 20 个）"><Select aria-label="投递目标" mode="multiple" optionFilterProp="label" value={c.targets.map(t => t.id)} options={destinations} onChange={(ids: string[]) => patch({ targets: ids.map(id => c.targets.find(t => t.id === id) ?? { id, template: '' }) })} /></Field>
        {c.targets.some(t => t.id === 'control') && <Field label="主控空闲时使用的模型"><Select aria-label="主控模型" showSearch optionFilterProp="label" value={c.controlModelId || undefined} onChange={controlModelId => patch({ controlModelId })} options={providers.flatMap(p => (p.models ?? []).map(m => ({ value: m.id, label: `${p.name} / ${m.label || m.name}` })))} /></Field>}
        <Field label="通用模板"><Input.TextArea aria-label="通用模板" rows={2} placeholder="留空时成功投递结果，失败投递错误信息" value={c.template} onChange={e => patch({ template: e.target.value })} /></Field>
        <div className="sch-muted">{'可用 {{result}}、{{error}}、{{status}}、{{duration}}、{{task_name}}、{{run_id}}、{{datetime}}'}{script ? '、{{stdout}}、{{stderr}}、{{exit_code}}' : '、{{model}}'}。正文上限 8000 字。</div>
        {c.targets.map(t => {
          const label = destinations.find(d => d.value === t.id)?.label ?? t.id
          return <Field key={t.id} label={`${label} · 独立模板`}><Input.TextArea aria-label={`${label} 独立模板`} rows={2} value={t.template} placeholder="留空沿用通用模板" onChange={e => patch({ targets: c.targets.map(item => item === t ? { ...item, template: e.target.value } : item) })} /></Field>
        })}
        <Alert type="info" message="仅投递到所选目标。空闲时发起新轮，忙时追加到当前轮，不排队、不打断工具，也不代替审批或回答。接收方沿用自己的模型和权限，不继承任务授权。" />
      </>}
    </div>
    {choosing && <DirectoryPicker open title="选择任务工作目录" initialPath={c.workDir} onCancel={() => setChoosing(false)} onConfirm={dir => { setDir(dir); setChoosing(false) }} />}
  </Modal>
}

function localDate(n: number) {
  if (!n) return ''
  const d = new Date(n)
  return new Date(n - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
}
function TriggerFields({ trigger: t, change }: { trigger: ScheduleTrigger; change: (t: ScheduleTrigger) => void }) {
  const [preview, setPreview] = useState<number[]>([])
  const [error, setError] = useState('')
  const patch = (updates: Partial<ScheduleTrigger>) => change({ ...t, ...updates })
  useEffect(() => {
    let stale = false
    setError(''); setPreview([])
    const timer = window.setTimeout(() => {
      backend.schedulePreview(t).then(times => { if (!stale) setPreview(times) })
        .catch(e => { if (!stale) setError(actionError('无法预览执行时间', e)) })
    }, 350)
    return () => { stale = true; window.clearTimeout(timer) }
  }, [t])
  const dateField = (key: 'at' | 'startAt' | 'endAt', label: string) => <Field label={label}>
    <Input type="datetime-local" aria-label={label} value={localDate(t[key])} onChange={e => patch({ [key]: e.target.value ? new Date(e.target.value).getTime() : 0 })} />
  </Field>
  const days = t.kind === 'weekly' ? [...'日一二三四五六'].map((d, i) => ({ value: i, label: `周${d}` })) : Array.from({ length: 31 }, (_, i) => ({ value: i + 1, label: `${i + 1} 日` }))
  return <>
    <div className="sch-pair">
      <Field label="调度方式"><Select aria-label="调度方式" value={t.kind} onChange={kind => patch({ kind, days: [] })} options={modeOptions} /></Field>
      <Field label="时区（IANA）"><Input aria-label="时区" value={t.timezone} placeholder="留空使用后端时区" onChange={e => patch({ timezone: e.target.value })} /></Field>
      {t.kind === 'once' ? dateField('at', '执行时间（设备时间）') : t.kind === 'interval' ?
        <Field label="间隔秒数"><InputNumber aria-label="间隔秒数" min={1} max={31536000} precision={0} value={t.seconds} onChange={v => patch({ seconds: v ?? 0 })} /></Field> : t.kind === 'cron' ?
        <Field label="Cron（分 时 日 月 星期，0 为星期日）"><Input aria-label="Cron" value={t.cron} onChange={e => patch({ cron: e.target.value })} /></Field> :
        <Field label="执行时刻（指定时区）"><Input type="time" aria-label="执行时刻" value={t.time} onChange={e => patch({ time: e.target.value })} /></Field>}
      {(t.kind === 'weekly' || t.kind === 'monthly') && <Field label="执行日"><Select aria-label="执行日" mode="multiple" value={t.days} options={days} onChange={days => patch({ days })} /></Field>}
    </div>
    <div className="sch-pair">{dateField('startAt', '生效时间（设备时间，可选）')}{dateField('endAt', '截止时间（设备时间，可选）')}</div>
    <div className="sch-line"><Switch aria-label="错过后补执行一次" checked={t.catchUp} onChange={catchUp => patch({ catchUp })} />错过后补执行一次</div>
    <div className="sch-muted">延迟达到 1 分钟视为错过，关闭补执行时跳过。过期或上次运行未结束时跳过。</div>
    <div className="sch-preview"><b>未来 5 次 · 设备时间</b>
      {error ? <Alert type="warning" message={error} /> : <div className="sch-line">{preview.length ? preview.map(n => <span key={n}>{new Date(n).toLocaleString('zh-CN', { hour12: false })}</span>) : '暂无未来执行时间'}</div>}
    </div>
  </>
}
