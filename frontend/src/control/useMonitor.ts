import { createElement, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { App, Button, notification } from 'antd'
import { EVENT_APPROVAL, EVENT_APPROVAL_CLOSED, EVENT_ASK, EVENT_COMMAND, EVENT_CONTROL_HISTORY_CHANGED, EVENT_DONE, EVENT_QUEUED, EVENT_SUBAGENT, EVENT_TOOL, onEvent,
  type DonePayload, type SubagentPayload, type ToolPayload } from '../api/events'
import { backend, type BackgroundTaskView, type ControlSnapshot, type ControlTask, type Session } from '../api/backend'
import { actionError } from '../lib/errors'
import type { InteractionTarget } from './ControlInteraction'

const ledger = 'lathe.control.completed.v1'
const historyLimit = 512

export function taskKey({ kind, sessionId, id, startedAt }: ControlTask) {
  return JSON.stringify([kind, sessionId, id, startedAt])
}

// 只记终态的标识，不记标题、正文、命令、参数或任务结果。刷新后重复送达也不播报。
function readLedger(): Set<string> {
  const keys = JSON.parse(sessionStorage.getItem(ledger) ?? '[]')
  if (!Array.isArray(keys) || keys.some(key => typeof key !== 'string')) throw new Error('通知记录格式无效')
  return new Set(keys.slice(-historyLimit))
}

function sessionActivity(sessions: Session[], snapshot?: ControlSnapshot) {
  const counts = new Map<string, Map<string, number>>()
  function add(id: string, label: string, count = 1) {
    const row = counts.get(id) ?? new Map<string, number>()
    row.set(label, (row.get(label) ?? 0) + count)
    counts.set(id, row)
  }
  for (const item of snapshot?.approvals ?? []) add(item.sessionId, '待审批')
  for (const item of snapshot?.asks ?? []) add(item.sessionId, '待回答')
  for (const id in snapshot?.queuedBySession) add(id, '排队', snapshot.queuedBySession[id])
  for (const task of snapshot?.tasks ?? []) add(task.sessionId, task.kind === 'command' ? '后台命令' : '子代理')
  const activity = new Map<string, string>()
  for (const session of sessions) {
    const labels = session.running ? ['运行中'] : []
    counts.get(session.id)?.forEach((count, label) => labels.push(`${label} ${count}`))
    if (labels.length) activity.set(session.id, labels.join(' · '))
  }
  return activity
}

// 快照决定事项是否仍可处理。事件仅使快照失效，重复投递不弹第二次。
function usePendingNotices(active: boolean, snapshot: ControlSnapshot | undefined, sessions: Session[], review: (item: InteractionTarget) => void, record: (text: string) => void) {
  // 通知容器仅随主控页面挂载，离开时整个卸载，不操作全局通知队列。
  const [notices, holder] = notification.useNotification({ stack: false, maxCount: 4 })
  const current = useRef({ sessions, review })
  const pending = useRef(new Set<string>())
  useLayoutEffect(() => { current.current = { sessions, review } }, [sessions, review])
  useEffect(() => {
    if (!active || !snapshot) return
    const keys = new Set<string>()
    function show(target: InteractionTarget) {
      const { kind, sessionId, requestId } = target
      const key = JSON.stringify([kind, sessionId, requestId])
      keys.add(key)
      if (pending.current.has(key)) return
      const label = kind === 'approval' ? '收到审批请求' : '有问题待回答'
      record(label)
      const handleClick = () => {
        notices.destroy(key)
        if (pending.current.has(key)) current.current.review(target)
      }
      const title = current.current.sessions.find(s => s.id === sessionId)?.title
      notices.open({ key, message: title ? `${label} · ${title}` : label, duration: 7, placement: 'bottomLeft',
        description: createElement(Button, { type: 'link', onClick: handleClick }, kind === 'approval' ? '查看并审批 →' : '查看并回答 →') })
    }
    snapshot.approvals.forEach(item => show({ ...item, kind: 'approval' }))
    snapshot.asks.forEach(item => show({ ...item, kind: 'ask' }))
    for (const key of pending.current) if (!keys.has(key)) notices.destroy(key)
    pending.current = keys
  }, [active, snapshot, notices, record])
  return active && snapshot ? holder : null
}

export function useMonitor(active: boolean, sessions: Session[], review: (item: InteractionTarget) => void, notify: (text: string) => void) {
  const { message } = App.useApp()
  const [recent, setRecent] = useState<string[]>([])
  const visible = useRef(active)
  const [snapshot, setSnapshot] = useState<ControlSnapshot>()
  const [error, setError] = useState('')
  const request = useRef(0)
  const activity = useMemo(() => sessionActivity(sessions, snapshot), [sessions, snapshot])
  const [outcomes, setOutcomes] = useState<Map<string, string>>(new Map())
  const record = useCallback((text: string) => {
    const time = new Date().toLocaleTimeString('zh-CN', { hour12: false })
    setRecent(items => [`${time}  ${text}`, ...items].slice(0, 12))
  }, [])
  const noticeHolder = usePendingNotices(active, snapshot, sessions, review, record)
  const refresh = useCallback(async () => {
    if (!visible.current) return
    const version = ++request.current
    try {
      const next = await backend.controlStatus()
      if (request.current !== version) return
      setSnapshot(next)
      setError('')
      return next
    } catch (e) {
      if (request.current !== version) return
      setSnapshot(undefined)
      setError(actionError('读取运行状态失败', e))
    }
  }, [])

  useLayoutEffect(() => {
    visible.current = active
    if (active) void refresh()
    else setSnapshot(undefined)
    return () => { visible.current = false; ++request.current }
  }, [active, refresh])
  useEffect(() => {
    let seen = new Set<string>()
    let persistent = true
    function storageFailed() {
      persistent = false
      message.warning('无法保存通知去重记录，仅本次打开期间去重')
    }
    try { seen = readLedger() } catch { storageFailed() }
    function first(key: string) {
      if (seen.has(key)) return false
      seen.add(key)
      if (seen.size > historyLimit) seen.delete(seen.values().next().value!)
      if (persistent) {
        try { sessionStorage.setItem(ledger, JSON.stringify([...seen])) } catch { storageFailed() }
      }
      return true
    }
    // 只在开始/结束边界刷新，不为每个输出片段重新查询所有会话。
    const running = new Set<string>()
    let timer: number | undefined
    function invalidate() {
      if (!visible.current || timer !== undefined) return
      timer = window.setTimeout(() => {
        timer = undefined
        void refresh()
      }, 80)
    }
    function task(kind: 'command' | 'subagent', item: BackgroundTaskView | SubagentPayload) {
      const key = JSON.stringify([kind, item.sessionId, item.id])
      if (!item.sessionId || !item.id || seen.has(key)) return
      if ('removed' in item && item.removed) {
        running.delete(key)
        first(key)
        invalidate()
        return
      }
      if (item.status === 'running') {
        if (!running.has(key)) invalidate()
        running.add(key)
        return
      }
      running.delete(key)
      invalidate()
      if (!first(key)) return
      const success = item.status === 'success' && (kind === 'subagent' || ('exitCode' in item && item.exitCode === 0))
      const final = success ? '已完成' : item.status === 'stopped' ? '已停止' : '失败'
      setOutcomes(prev => {
        const next = new Map(prev).set(taskKey({ kind, ...item }), final)
        if (next.size > historyLimit) next.delete(next.keys().next().value!)
        return next
      })
      const name = kind === 'command' ? '后台命令任务' : '子代理任务'
      // 子代理结果关联到历史消息的快照不是一次新的完成。
      if ('messageId' in item && item.messageId) return
      record(name + final)
    }
    function done(p: DonePayload) {
      invalidate()
      if (!p.sessionId || p.taskTurn || (!p.messageId && !p.userSeq)) return
      const id = p.messageId || `turn:${p.userSeq}:${p.queueRevision}`
      if (!first(JSON.stringify(['chat', p.sessionId, id]))) return
      // 命令、子代理和排队交接不代表会话结束。停止或失败时可能没有助手消息。
      const failed = p.error || p.compactionError
      if (!p.stopped && !failed && (p.more || !p.messageId)) return
      const outcome = p.stopped ? '会话已停止' : failed ? '会话处理失败' : '会话回复完成'
      record(outcome)
      if (!p.more) notify(outcome)
    }
    // agent:task 只回执落库，不订阅；只用运行终态通知。历史快照也不经过此路径。
    const off = [
      onEvent<DonePayload>(EVENT_DONE, done),
      onEvent<BackgroundTaskView>(EVENT_COMMAND, p => task('command', p)),
      onEvent<SubagentPayload>(EVENT_SUBAGENT, p => task('subagent', p)),
      onEvent(EVENT_CONTROL_HISTORY_CHANGED, invalidate),
      onEvent(EVENT_QUEUED, invalidate),
      onEvent(EVENT_ASK, invalidate),
      onEvent(EVENT_APPROVAL, invalidate),
      onEvent(EVENT_APPROVAL_CLOSED, invalidate),
      // 普通工具的审批由 agent:tool 终态收尾，没有独立的 approval-closed。
      onEvent<ToolPayload>(EVENT_TOOL, p => { if (p.status !== 'running') invalidate() }),
    ]
    return () => { off.forEach(stop => stop()); window.clearTimeout(timer) }
  }, [message, notify, record, refresh])
  return { snapshot, error, refresh, recent, record, outcomes, activity, noticeHolder }
}
