import { useEffect, useRef, useState } from 'react'
import { backend, type ControlProgress } from '../api/backend'
import { actionError } from '../lib/errors'

// 不走全局事件连接。始终只有一个在途读取；退出主控视图不等于取消本轮。
export function useControlProgress(id?: string) {
  const latest = useRef<{ id: string; progress: ControlProgress }>()
  const [snapshot, setSnapshot] = useState<{ id: string; progress?: ControlProgress; issue?: string }>()
  useEffect(() => {
    if (!id) {
      latest.current = undefined
      setSnapshot(undefined)
      return
    }
    let closed = false
    let revision = 0
    let delay = 200
    let timer: number
    const poll = async () => {
      try {
        const progress = await backend.controlProgress(id, revision)
        if (closed) return
        if (progress && progress.revision > revision) {
          delay = 200
          revision = progress.revision
          latest.current = { id, progress }
          setSnapshot(latest.current)
        } else {
          // 持久化推理可能在等待时钟，不持续按生成速率请求空快照。
          delay = Math.min(1500, delay + 150)
          setSnapshot(prev => prev?.id === id && prev.issue ? { ...prev, issue: undefined } : prev)
        }
        timer = window.setTimeout(poll, delay)
      } catch (err) {
        if (closed) return
        setSnapshot(prev => ({ id, progress: prev?.id === id ? prev.progress : undefined, issue: actionError('读取主控进度失败，正在重试', err) }))
        timer = window.setTimeout(poll, 1500)
      }
    }
    timer = window.setTimeout(poll, 100)
    return () => { closed = true; window.clearTimeout(timer) }
  }, [id])
  return { live: snapshot?.id === id ? snapshot : undefined, latest }
}

// 请求连接断开时没有终态快照。保留已收到的步骤，不能把陈旧的运行状态留在历史中。
export function interruptProgress(progress?: ControlProgress): ControlProgress | undefined {
  if (!progress) return undefined
  return {
    ...progress,
    ask: undefined,
    tools: progress.tools?.map(tool => tool.status === 'running' ? { ...tool, status: 'interrupted' } : tool),
    searches: progress.searches?.map(search => search.status === 'running' ? { ...search, status: 'interrupted' } : search),
  }
}
