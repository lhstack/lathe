import { useEffect, useState } from 'react'

/** 仅在运行中的任务行内计时，避免每秒刷新对话或状态面板。 */
export default function RunElapsed({ startedAt }: { startedAt: number }) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [])
  return <span>{Math.max(0, Math.floor((now - startedAt) / 1000))}s</span>
}
