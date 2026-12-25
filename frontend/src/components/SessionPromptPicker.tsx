import { useCallback, useEffect, useRef, useState } from 'react'
import { App as AntApp, Popover, Select, Tooltip } from 'antd'
import { backend, type PromptOption, type Session } from '../api/backend'
import { actionError, humanizeError } from '../lib/errors'

interface Props {
  session: Session
  onChanged: () => void
}

function PromptPreview({ id }: { id: string }) {
  const [text, setText] = useState('正在读取提示词…')
  useEffect(() => {
    let live = true
    backend.getPrompt(id).then(prompt => { if (live) setText(prompt.content) },
      err => { if (live) setText(`读取提示词失败：${humanizeError(err)}`) })
    return () => { live = false }
  }, [id])
  return <div className="session-prompt-preview">{text}</div>
}

/** 仅悬停时读取所选提示词，切换时不复用旧正文。 */
export default function SessionPromptPicker({ session, onChanged }: Props) {
  const { message } = AntApp.useApp()
  const [options, setOptions] = useState<PromptOption[]>([])
  const [value, setValue] = useState(session.promptId ?? '')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const [selectOpen, setSelectOpen] = useState(false)
  const [preview, setPreview] = useState(false)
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

  const selected = options.find(item => item.id === value)
  return <Popover placement="left" destroyOnHidden title={selected?.name}
    content={selected ? <PromptPreview key={selected.id} id={selected.id} /> : '下一轮生效。内置指令之后、AGENTS.md 之前注入。本会话可单独选择。'}
    trigger={['hover', 'focus']} open={!selectOpen && preview} onOpenChange={open => setPreview(!selectOpen && open)}>
    <div className="context-kv session-prompt">
    <span tabIndex={0}>提示词</span>
    <Tooltip title={error || undefined}>
      <Select<string>
        size="small" aria-label="会话提示词" showSearch optionFilterProp="label"
        value={selected?.id ?? ''}
        disabled={saving} loading={saving} status={error ? 'error' : undefined}
        onOpenChange={open => { setSelectOpen(open); setPreview(false); if (open) void load() }}
        onChange={id => void select(id)}
        options={[
          { value: '', label: '不使用提示词' },
          ...options.map(item => ({ value: item.id, label: item.name, title: item.name })),
        ]}
        notFoundContent="没有匹配的提示词"
      />
    </Tooltip>
    </div>
  </Popover>
}
