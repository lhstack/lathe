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

function countdown(seconds: number) {
  return [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
    .map(n => String(n).padStart(2, '0')).join(':')
}

type Props = {
  clock?: PersistentReasoning
}

/** 只刷新显示。刷新预算由运行中的主回合负责，不以浏览器时钟驱动请求或停止。 */
export default function PersistentReasoningCard({ clock }: Props) {
  const { message } = AntApp.useApp()
  const [now, setNow] = useState(Date.now)
  const [requesting, setRequesting] = useState(false)
  const [stopping, setStopping] = useState(false)
  const active = clock?.status === 'running' || clock?.status === 'tools'
  const deadline = Date.parse(clock?.deadline ?? '')
  const known = Number.isFinite(deadline)
  const remaining = active && known ? Math.max(0, Math.ceil((deadline - now) / 1000)) : null
  const status = !clock ? '待开始' : STATUS[clock.status]
  const hint = !clock ? '本地预算 24 小时，自动启用读时和等待工具。'
    : !active ? null
    : remaining === 0 ? '下次请求前将自动刷新本地预算。'
    : '每满 12 小时，在下次模型请求前刷新为 24 小时。'

  useEffect(() => {
    if (!active || !known) return
    setNow(Date.now())
    const tick = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(tick)
  }, [active, known, deadline])

  async function renew() {
    if (!clock?.deadline || !active || requesting) return
    setRequesting(true)
    try {
      await backend.renewPersistentReasoning(clock.sessionId, clock.runId, clock.deadline)
    } catch (err) {
      message.error(actionError('刷新预算失败', err))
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
          aria-valuetext={remaining === null ? '本地预算不可用' : countdown(remaining)}>
          {remaining !== null && <span style={{ width: `${Math.min(1, remaining / DAY_SECONDS) * 100}%` }} />}
        </div>
      </>}
      {known && <div className="reasoning-clock-deadline">
        本地预算截止
        <time dateTime={clock?.deadline} title={`本地时间：${new Date(deadline).toLocaleString()}`}>
          {new Date(deadline).toISOString().slice(0, 19).replace('T', ' ')} UTC
        </time>
      </div>}
      {hint && <div className="reasoning-clock-hint" aria-live="polite">{hint}</div>}
      {active && <div className="reasoning-clock-actions">
        <button type="button" disabled={!known || requesting || stopping} onClick={renew}>
          <ReloadOutlined spin={requesting} />刷新 24 小时
        </button>
        <button type="button" disabled={stopping} onClick={stop}><StopOutlined />停止推理</button>
      </div>}
    </section>
  )
}
