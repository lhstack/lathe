import { useEffect, useRef, useState } from 'react'
import { App } from 'antd'
import { backend, type BackgroundTaskView } from '../api/backend'
import { EVENT_COMMAND, onEvent } from '../api/events'
import { actionError } from '../lib/errors'

export interface Commands {
  tasks: BackgroundTaskView[]
  stopping: ReadonlySet<string>
  refresh: () => void
  stop: (id: string) => Promise<void>
}

// 两个面板共享一个订阅。先监听再读存量，不能用迟到的列表覆盖事件。
export function useCommands(sessionId: string): Commands {
  const { message } = App.useApp()
  const [tasks, setTasks] = useState<BackgroundTaskView[]>([])
  const [stopping, setStopping] = useState<ReadonlySet<string>>(new Set())
  const requests = useRef(new Set<string>())
  const reload = useRef<(() => void) | null>(null)
  useEffect(() => {
    let active = true
    const pending = new Set<string>()
    requests.current = pending
    setStopping(new Set())
    setTasks([])
    if (!sessionId) return
    const current = new Map<string, BackgroundTaskView>()
    const receive = (batch: BackgroundTaskView[]) => {
      if (!active) return
      for (const task of batch) {
        if (task.sessionId !== sessionId) continue
        const old = current.get(task.id)
        if (old && (old.status !== 'running' || old.revision >= task.revision)) continue
        current.set(task.id, task)
        if (task.status !== 'running' && pending.delete(task.id)) setStopping(new Set(pending))
      }
      const list = [...current.values()].sort((a, b) => a.startedAt - b.startedAt)
      // 与进程管理器保持相同的历史上限，不淘汰运行中的任务。
      for (const task of list) {
        if (current.size <= 32) break
        if (task.status !== 'running') current.delete(task.id)
      }
      setTasks(list.filter(task => current.has(task.id)))
    }
    const off = onEvent<BackgroundTaskView>(EVENT_COMMAND, task => {
      if (task.sessionId === sessionId) receive([task])
    })
    reload.current = () => {
      void backend.backgroundTasks(sessionId).then(receive).catch(err => {
        if (active) message.error(actionError('读取后台命令失败', err))
      })
    }
    reload.current()
    return () => { active = false; reload.current = null; off() }
  }, [sessionId, message])

  const stop = async (id: string) => {
    const pending = requests.current
    if (pending.has(id)) return
    pending.add(id)
    setStopping(new Set(pending))
    try {
      await backend.stopBackgroundTask(sessionId, id)
    } catch (err) {
      if (pending !== requests.current) return
      pending.delete(id)
      setStopping(new Set(pending))
      message.error(actionError('停止后台命令失败', err))
    }
  }
  return { tasks: tasks[0]?.sessionId === sessionId ? tasks : [], stopping, stop, refresh: () => reload.current?.() }
}
