import { useEffect, useState } from 'react'
import { App, Button, Input, Modal, Select } from 'antd'
import { backend, type ControlSnapshot, type ControlTask, type ProviderView, type Session, type RuntimeInfo } from '../api/backend'
import { ToolsDialog, useSessionPreferences } from '../components/SessionExtras'
import { actionError } from '../lib/errors'
import { actions, modelOptions, type Panel } from './actions'
import type { InteractionTarget } from './ControlInteraction'

export function taskName(task: ControlTask) {
  return `${task.kind === 'command' ? '后台命令' : '子代理'} · ${task.id}`
}

interface Props {
  microphone?: React.ReactNode
  panel: Panel
  sessions: Session[]
  providers: ProviderView[]
  snapshot: ControlSnapshot | undefined
  activity: ReadonlyMap<string, string>
  error: string
  close: () => void
  select: (id: string) => void
  review: (item: InteractionTarget) => void
  stop: (task: ControlTask) => void
  remove: (session: Session) => void
  changed: () => void
  record: (text: string) => void
  initialCommand: string
  initialSession?: string
  requestCommand: (id: string, text: string) => void
}

export default function ControlPanel({ microphone, panel, sessions, providers, snapshot, activity, error, close, select, review, stop, remove, changed, record, initialCommand, initialSession, requestCommand }: Props) {
  const { message } = App.useApp()
  const [id, setId] = useState<string | undefined>(initialSession)
  const [model, setModel] = useState<string>()
  const [command, setCommand] = useState(initialCommand)
  const [busy, setBusy] = useState(false)
  const [tools, setTools] = useState<RuntimeInfo>()
  const target = sessions.find(s => s.id === id)
  const choice = !['approvals', 'questions', 'stop', 'status'].includes(panel)
  const models = modelOptions(providers)
  const next = models.find(m => m.value === model)
  const current = models.find(m => m.value === target?.modelId)
  const preferences = useSessionPreferences(id, tools?.preferences, changed)

  useEffect(() => {
    if (!id || panel !== 'tools') return
    let live = true
    backend.runtimeInfo(id).then(info => {
      if (!live) return
      if (info.preferences && info.systemTools) setTools(info)
      else message.warning('会话工具配置不可用，请重新选择')
    }, e => { if (live) message.error(actionError('读取会话工具失败', e)) })
    return () => { live = false }
  }, [id, panel, message])

  if (panel === 'tools' && target && tools?.preferences && tools.systemTools) {
    return <ToolsDialog names={tools.systemTools} initial={tools.preferences.disabledTools ?? []}
      target={`${target.title} · ${target.id}`} busy={preferences.pending} cancel={close}
      save={async disabledTools => {
        if (await preferences.save({ disabledTools })) {
          record('已保存会话工具配置')
          close()
        }
      }}>{microphone}</ToolsDialog>
  }

  async function apply() {
    if (!target || busy) return
    if (panel === 'sessions') { select(target.id); return }
    if (panel === 'delete') { close(); remove(target); return }
    if (panel === 'command') {
      if (!target.running && command.trim()) requestCommand(target.id, command.trim())
      return
    }
    if (panel !== 'model' || !next || target.running) return
    setBusy(true)
    try {
      await backend.setSessionModel(target.id, next.providerId, next.value, '')
      changed()
      record('已切换会话模型')
      message.success('会话模型已更新')
      close()
    } catch (e) { message.error(actionError('切换会话模型失败', e)) }
    finally { setBusy(false) }
  }

  const activeSessions = sessions.filter(s => activity.has(s.id))
  const name = (sid: string) => sessions.find(s => s.id === sid)?.title || sid
  const disabled = !target || (panel === 'model' && (!next || target.running || current?.value === next.value))
    || (panel === 'delete' && target.running) || (panel === 'command' && (target.running || !command.trim()))
  return <Modal title={actions[panel]} open centered onCancel={busy ? undefined : close} closable={!busy}
    footer={choice && panel !== 'tools' ? undefined : null} confirmLoading={busy}
    okButtonProps={{ disabled, danger: panel === 'delete' }} cancelButtonProps={{ disabled: busy }}
    okText={panel === 'command' ? '送交会话审批' : panel === 'model' ? '确认切换' : panel === 'delete' ? '查看删除影响' : '打开会话'} cancelText="取消" onOk={() => void apply()}>
    <div className="control-dialog">
      {microphone}
      {choice ? <>
        <Select showSearch optionFilterProp="label" aria-label="目标会话" placeholder="请选择目标会话" value={id} disabled={busy}
          options={sessions.map(s => ({ label: `${s.title} · ${s.workDir} · ${s.id}`, value: s.id }))}
          optionRender={panel === 'sessions' ? ({ data }) => <>{data.label}<div><small>{activity.get(data.value)}</small></div></> : undefined}
          onChange={value => { setTools(undefined); setId(value); setModel(undefined) }} />
        {target && <span>{target.title} · {target.workDir} · {target.id}</span>}
        {panel === 'sessions' && target && activity.has(target.id) && <small>{activity.get(target.id)}</small>}
        {id && !target && <span role="alert">目标会话已失效，请重新选择。</span>}
        {target?.running && ['model', 'delete', 'command'].includes(panel) && <span>该会话运行中，请等待结束。</span>}
        {panel === 'command' && <>
          <Input.TextArea aria-label="待审批命令" placeholder="输入后台命令" rows={3} value={command} onChange={e => setCommand(e.target.value)} />
          <p>将在目标会话按实际工作目录和 Shell 逐次请求审批。允许后以本机用户权限运行，可能修改文件或访问网络。命令会写入审批审计，请勿输入密钥。不会发送给模型。</p>
        </>}
        {panel === 'model' && <>
          <Select showSearch optionFilterProp="label" aria-label="目标模型" placeholder="选择新模型" value={model} options={models} disabled={busy} onChange={setModel} />
          {target && <p>当前：{current?.label || '未配置'}。从下一轮起改用{next?.label || '所选模型'}及其默认推理档位。会话上下文会发送给该供应商。</p>}
        </>}
      </> : <>
        {panel === 'status' && <><b>活跃会话 · {activeSessions.length}</b>
          {activeSessions.map(s => <Button key={s.id} onClick={() => select(s.id)}>{s.title} · {s.id} · {activity.get(s.id)}</Button>)}
        </>}
        {error || (!snapshot ? '正在读取状态…' : <>
          {(panel === 'stop' || panel === 'status') && <><b>后台任务 · {snapshot.tasks.length}</b>
            {snapshot.tasks.map(task => <Button key={`${task.sessionId}:${task.kind}:${task.id}`} onClick={() => stop(task)}>
              {name(task.sessionId)} · {taskName(task)} · 请求停止
            </Button>)}
          </>}
          {(panel === 'questions' || panel === 'status') && <><b>待回答 · {snapshot.asks.length}</b>
            {snapshot.asks.map(a => <Button key={a.requestId} onClick={() => review({ ...a, kind: 'ask' })}>
              {name(a.sessionId)} · 查看并回答
            </Button>)}
          </>}
          {(panel === 'approvals' || panel === 'status') && <><b>待审批 · {snapshot.approvals.length}</b>
            {snapshot.approvals.map(a => <Button key={a.requestId} onClick={() => review({ ...a, kind: 'approval' })}>
              {name(a.sessionId)} · {a.toolName} · 查看并审批
            </Button>)}
          </>}
        </>)}
      </>}
    </div>
  </Modal>
}
