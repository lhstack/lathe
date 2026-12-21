import { useEffect, useState } from 'react'
import { App as AntApp } from 'antd'
import { ClockCircleOutlined, ReloadOutlined, StopOutlined } from '@ant-design/icons'
import { backend } from '../api/backend'
import type { PersistentReasoning } from '../api/events'
import { actionError } from '../lib/errors'

const DAY_SECONDS = 24 * 60 * 60
const STATUS = {
  running: '推理中', tools: '等待工具', finishing: '收尾中', stopping: '停止中',
  completed: '已完成', stopped: '已停止', failed: '失败', expired: '已到期',
}
const RENEWAL = {
  queued: '已申请续期，等待下一次工具结果。',
  submitted: '续期已提交，等待服务端确认。',
  confirmed: '服务端已确认续期。',
  unconfirmed: '未收到续期确认，仍显示上次的截止时间。',
  unused: '本轮已结束，未提交续期。',
}

function countdown(seconds: number) {
  return [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
    .map(n => String(n).padStart(2, '0')).join(':')
}

/** 只在卡片打开时刷新显示。即使本机算出剩余 0 秒，也不停止工具、不改变服务端状态。 */
export default function PersistentReasoningCard({ clock }: { clock?: PersistentReasoning }) {
  const { message } = AntApp.useApp()
  const [now, setNow] = useState(Date.now)
  const [requesting, setRequesting] = useState(false)
  const [stopping, setStopping] = useState(false)
  const active = clock?.status === 'running' || clock?.status === 'tools'
  const deadline = Date.parse(clock?.deadline ?? '')
  const known = Number.isFinite(deadline)
  const pending = clock?.renewal === 'queued' || clock?.renewal === 'submitted'
  const remaining = active && known ? Math.max(0, Math.ceil((deadline - now) / 1000)) : null
  const status = !clock ? '待开始' : clock.status === 'running' && !known ? '等待时钟' : STATUS[clock.status]
  const hint = clock?.renewal ? RENEWAL[clock.renewal]
    : !clock ? '每轮最长 24 小时，包含等待工具的时间。'
    : !active ? null
    : !known ? '正在等待服务端返回截止时间。'
    : remaining === 0 ? '已到截止时间，等待服务端响应。'
    : '续期随工具结果提交，以服务端确认为准。'

  useEffect(() => {
    if (!active || !known) return
    setNow(Date.now())
    const tick = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(tick)
  }, [active, known, deadline])

  async function renew() {
    if (!clock?.deadline || !active || pending || requesting) return
    setRequesting(true)
    try {
      await backend.renewPersistentReasoning(clock.sessionId, clock.runId, clock.deadline)
    } catch (err) {
      message.error(actionError('申请续期失败', err))
    } finally {
      setRequesting(false)
    }
  }

  async function stop() {
    if (!clock || !active || stopping) return
    setStopping(true)
    try {
      await backend.stopPersistentReasoning(clock.sessionId, clock.runId)
    } catch (err) {
      message.error(actionError('停止推理失败', err))
      setStopping(false)
    }
  }

  return (
    <section className="reasoning-clock" aria-label="持续推理">
      <div className="reasoning-clock-head">
        <ClockCircleOutlined /> 持续推理
        <span role="status" className={`reasoning-clock-status ${clock?.status ?? 'idle'}`}>{status}</span>
      </div>
      {active && <>
        <div className="reasoning-clock-time">
          剩余时间 <strong role="timer">{remaining === null ? '--:--:--' : countdown(remaining)}</strong>
        </div>
        <div className="reasoning-clock-track" role="progressbar" aria-label="剩余时间"
          aria-valuemin={0} aria-valuemax={DAY_SECONDS} aria-valuenow={remaining === null ? undefined : Math.min(remaining, DAY_SECONDS)}
          aria-valuetext={remaining === null ? '等待服务端截止时间' : countdown(remaining)}>
          {remaining !== null && <span style={{ width: `${Math.min(1, remaining / DAY_SECONDS) * 100}%` }} />}
        </div>
      </>}
      {known && <div className="reasoning-clock-deadline">
        服务端截止
        <time dateTime={clock?.deadline} title={`本地时间：${new Date(deadline).toLocaleString()}`}>
          {new Date(deadline).toISOString().slice(0, 19).replace('T', ' ')} UTC
        </time>
      </div>}
      {hint && <div className="reasoning-clock-hint" aria-live="polite">{hint}</div>}
      {active && <div className="reasoning-clock-actions">
        <button type="button" disabled={!known || pending || requesting || stopping} onClick={renew}>
          <ReloadOutlined spin={requesting} />续期 24 小时
        </button>
        <button type="button" disabled={stopping} onClick={stop}><StopOutlined />停止推理</button>
      </div>}
    </section>
  )
}
