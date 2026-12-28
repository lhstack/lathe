import { useEffect, useLayoutEffect, useRef, useState, type ComponentRef } from 'react'
import { Button, Modal } from 'antd'
import { backend, type ControlApproval, type ControlSnapshot, type Session } from '../api/backend'
import type { ApprovalPayload, AskPayload } from '../api/events'
import AskDrawer from '../components/AskDrawer'
import InlineApproval from '../components/InlineApproval'
import { actionError } from '../lib/errors'

export type InteractionTarget =
  | ({ kind: 'ask' } & ControlSnapshot['asks'][number])
  | ({ kind: 'approval'; requireOnce?: boolean } & ControlApproval)

type Detail = { kind: 'ask'; request: AskPayload } | { kind: 'approval'; request: ApprovalPayload }

interface Props {
  microphone?: React.ReactNode
  target: InteractionTarget
  session?: Session
  snapshot?: ControlSnapshot
  close: () => void
  select: (id: string) => void
  refresh: () => void
  record: (text: string) => void
}

// 主控快照只用于定位，详情只在本弹窗内存活，不能进入主控消息或播报。
export default function ControlInteraction({ microphone, target, session, snapshot, close, select, refresh, record }: Props) {
  const [detail, setDetail] = useState<Detail>()
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  const [expired, setExpired] = useState(false)
  const [saving, setSaving] = useState(false)
  const submitting = useRef(false)
  const closeButton = useRef<ComponentRef<typeof Button>>(null)
  const live = useRef(false)
  const approval = target.kind === 'approval'
  const listed = (approval ? snapshot?.approvals : snapshot?.asks)?.some(item => matches(target, item))
  const available = !!session && !!listed && !expired

  useLayoutEffect(() => {
    live.current = available
    return () => { live.current = false }
  }, [available])

  // 提交按钮会随待办失效而卸载，把焦点留在弹窗内，Esc 仍可关闭。
  useEffect(() => {
    if (!available && !saving) closeButton.current?.focus()
  }, [available, saving])

  useEffect(() => {
    if (!available) return
    let current = true
    setDetail(undefined)
    setError('')
    void readDetail(target).then(value => {
      if (!current) return
      if (value) setDetail(value)
      else { setExpired(true); refresh() }
    }, e => { if (current) setError(actionError('读取待办详情失败', e)) })
    return () => { current = false }
  }, [available, target, attempt, refresh])

  async function submit(resolve: () => Promise<void>) {
    if (!live.current || submitting.current || !detail) return
    submitting.current = true
    setSaving(true)
    setError('')
    try {
      // 其他窗口可能已经处理，不能把先前看到的决定套用到新的问题或工具参数上。
      const latest = await readDetail(target)
      if (!live.current) return
      if (!latest || JSON.stringify(latest) !== JSON.stringify(detail)) {
        setExpired(true)
        return
      }
      await resolve()
      record(approval ? '已提交审批决定' : '已提交回答')
      close()
    } catch (e) {
      if (live.current) setError(actionError(approval ? '提交审批失败' : '提交回答失败', e))
    } finally {
      submitting.current = false
      setSaving(false)
      refresh()
    }
  }

  return <Modal open centered width={620} zIndex={2100} title={approval ? '处理审批' : '回答问题'}
    closable={!saving} maskClosable={false} keyboard={!saving} onCancel={saving ? undefined : close}
    footer={<>
      <Button disabled={!session || saving} onClick={() => select(target.sessionId)}>进入所属会话</Button>
      <Button ref={closeButton} disabled={saving} onClick={close}>关闭</Button>
    </>}>
    <div className="control-dialog cc-interaction">
      {microphone}
      <div><strong>{session?.title || '未命名会话'}</strong> · {target.sessionId}
        {session && <div>工作目录：{session.workDir || '未指定'}</div>}
      </div>
      {saving && <span role="status">正在提交…</span>}
      {!snapshot ? <div role="alert">无法确认待办状态。<Button onClick={refresh} disabled={saving}>刷新状态</Button></div>
        : !available ? <span role="alert">此待办已结束或内容已变化，请关闭后重新查看。</span>
        : <>
          {error && <div role="alert">{error} {!detail && <Button onClick={() => setAttempt(n => n + 1)}>重新读取</Button>}</div>}
          {!detail && !error && <span role="status">正在读取待办详情…</span>}
          {detail && <fieldset disabled={saving}>
            {detail.kind === 'ask'
              ? <AskDrawer asks={[detail.request]} onAnswer={(request, answer) => submit(() => backend.resolveAsk(request.requestId, answer))} />
              : <InlineApproval request={detail.request} onDecide={(approved, always, reason) =>
                  void submit(() => backend.resolveApproval(detail.request.requestId, approved, always, reason))} />}
          </fieldset>}
        </>}
    </div>
  </Modal>
}

async function readDetail(target: InteractionTarget): Promise<Detail | undefined> {
  const pending = await backend.pendingInteractions(target.sessionId)
  if (pending.sessionId !== target.sessionId) return
  if (target.kind === 'ask') {
    const request = pending.asks.find(item => matches(target, item))
    if (request?.question) return { kind: 'ask', request }
    return
  }
  const request = pending.approvals.find(item => matches(target, item))
  if (!request || !request.toolName || request.toolName !== target.toolName || (target.requireOnce && !request.once)) return
  if (!request.policy || typeof request.arguments !== 'string') throw new Error('审批参数不完整，无法安全确认。')
  return { kind: 'approval', request }
}

function matches(target: InteractionTarget, item: { sessionId: string; requestId: string }) {
  return !!target.requestId && target.sessionId === item.sessionId && target.requestId === item.requestId
}
