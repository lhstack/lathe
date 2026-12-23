import { useCallback, useEffect, useRef, useState } from 'react'
import { App as AntApp, Select, Tooltip } from 'antd'
import { backend, type PromptOption, type Session } from '../api/backend'
import { actionError } from '../lib/errors'

interface Props {
  session: Session
  onChanged: () => void
}

/** 只取名称与 ID；正文在实际发起对话时由后端读取。 */
export default function SessionPromptPicker({ session, onChanged }: Props) {
  const { message } = AntApp.useApp()
  const [options, setOptions] = useState<PromptOption[]>([])
  const [value, setValue] = useState(session.promptId ?? '')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const request = useRef(0)
  const load = useCallback(async () => {
    const id = ++request.current
    try {
      const list = await backend.promptOptions()
      if (request.current !== id) return
      setOptions(list)
      setError('')
    } catch (err) {
      if (request.current === id) setError(actionError('加载提示词失败', err))
    }
  }, [])

  useEffect(() => {
    void load()
    return () => { request.current++ }
  }, [load])
  useEffect(() => { setValue(session.promptId ?? '') }, [session.promptId])

  const select = async (id: string) => {
    if (saving || id === value) return
    setSaving(true)
    setValue(id)
    try {
      await backend.setSessionPrompt(session.id, id)
      onChanged()
    } catch (err) {
      setValue(value)
      message.error(actionError('保存会话提示词失败', err))
      void load()
    } finally {
      setSaving(false)
    }
  }

  return <div className="context-kv session-prompt">
    <Tooltip title="下一轮生效。内置指令之后、AGENTS.md 之前注入。本会话可单独选择。">
      <span>提示词</span>
    </Tooltip>
    <Tooltip title={error || undefined}>
      <Select<string>
        size="small" aria-label="会话提示词" showSearch optionFilterProp="label"
        value={options.some(item => item.id === value) ? value : ''}
        disabled={saving} loading={saving} status={error ? 'error' : undefined}
        onOpenChange={open => { if (open) void load() }}
        onChange={id => void select(id)}
        options={[
          { value: '', label: '不使用提示词' },
          ...options.map(item => ({ value: item.id, label: item.name, title: item.name })),
        ]}
        notFoundContent="没有匹配的提示词"
      />
    </Tooltip>
  </div>
}
