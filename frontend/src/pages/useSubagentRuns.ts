import { useCallback, useEffect, useRef, useState } from 'react'
import { EVENT_SUBAGENT, onEvent, type SubagentPayload, type SubagentRun } from '../api/events'
import { subagentActivity, type SubagentLink } from '../types/chat'

/** 对话和调试分别按会话 ID 挂载。事件与查询共用版本判定，不混用两类快照。 */
export function useSubagentRuns(sessionId: string, eventName = EVENT_SUBAGENT) {
  const revisions = useRef(new Map<string, number>())
  const [runs, setRuns] = useState(new Map<string, SubagentRun>())
  const [links, setLinks] = useState<SubagentLink[]>([])
  const receive = useCallback((next: SubagentPayload) => {
    if (next.sessionId !== sessionId || (revisions.current.get(next.id) ?? 0) >= next.revision) return
    // 删除标记只保留版本，不保留提示词或正文，防止晚到的旧查询复活卡片。
    revisions.current.set(next.id, next.revision)
    setRuns((current) => {
      const updated = new Map(current)
      if (next.removed) updated.delete(next.id)
      else updated.set(next.id, next)
      return updated
    })
    setLinks((current) => {
      const previous = current.find(link => link.id === next.id)
      if (next.removed || next.status !== 'running') return previous ? current.filter(link => link.id !== next.id) : current
      const activity = subagentActivity(next)
      if (previous?.activity === activity && previous.startedAt === next.startedAt &&
          previous.name === next.name && previous.prompt === next.prompt) return current
      const link = { id: next.id, sessionId, name: next.name, prompt: next.prompt, startedAt: next.startedAt, activity }
      if (!previous) return [...current, link]
      return current.map((item) => item.id === next.id ? link : item)
    })
  }, [sessionId])

  useEffect(() => onEvent<SubagentPayload>(eventName, receive), [eventName, receive])
  return { runs, links, receive }
}
