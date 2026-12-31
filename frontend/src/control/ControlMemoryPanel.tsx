import { useCallback, useEffect, useState } from 'react'
import { App, Button, Drawer, Empty, Input, Select, Space, Switch, Tag, Typography } from 'antd'
import { backend, type ControlMemory } from '../api/backend'
import { actionError } from '../lib/errors'

const types = { preference: '偏好', fact: '事实', procedure: '流程', episode: '经历' }
const blank: ControlMemory = { id: '', topic: '', scope: 'personal', kind: 'preference', content: '', pinned: false, source: 0, updated: 0 }

export default function ControlMemoryPanel({ close }: { close: () => void }) {
  const { message } = App.useApp()
  const [items, setItems] = useState<ControlMemory[]>([])
  const [draft, edit] = useState<ControlMemory>()
  const [query, search] = useState('')
  const [busy, setBusy] = useState(false)
  const [source, setSource] = useState<{id: string; text: string}>()
  async function showSource(id: string) {
    if (source?.id === id) { setSource(undefined); return }
    setBusy(true)
    try { setSource({ id, text: await backend.controlMemorySource(id) }) }
    catch (err) { message.error(actionError('读取记忆来源失败', err)) }
    finally { setBusy(false) }
  }
  const load = useCallback(async () => {
    setBusy(true)
    try { setItems(await backend.controlMemories()) }
    catch (err) { message.error(actionError('读取记忆失败', err)) }
    finally { setBusy(false) }
  }, [message])
  useEffect(() => { void load() }, [load])
  async function save(item: ControlMemory, forget = false) {
    setBusy(true)
    try {
      await backend.changeControlMemory(item, forget)
      setSource(undefined)
      edit(undefined)
      await load()
    } catch (err) { message.error(actionError('更新记忆失败', err)) }
    finally { setBusy(false) }
  }
  const matches = items.filter(m => [m.topic, m.content, m.scope].join(' ').toLowerCase().includes(query.trim().toLowerCase()))
  return <Drawer open title="长期记忆" onClose={close} width="min(460px, 100vw)"
    extra={<Button type="primary" disabled={busy || !!draft} onClick={() => edit(blank)}>添加记忆</Button>}>
    <Typography.Paragraph type="secondary">记忆在这台设备上保存，相关内容会随提问发送给所选模型。忘记不会删除原始对话。</Typography.Paragraph>
    {draft ? <Space direction="vertical" style={{ width: '100%' }}>
      <Input aria-label="主题" placeholder="主题，例如：默认回复语言" maxLength={100}
        value={draft.topic} onChange={e => edit({ ...draft, topic: e.target.value })} />
      <Select aria-label="类别" value={draft.kind} options={Object.entries(types).map(([value, label]) => ({ value, label }))}
        onChange={kind => edit({ ...draft, kind })} />
      <Input.TextArea aria-label="记忆内容" autoSize={{ minRows: 4, maxRows: 12 }} maxLength={1024}
        value={draft.content} onChange={e => edit({ ...draft, content: e.target.value })} />
      <Switch checked={draft.pinned} onChange={pinned => edit({ ...draft, pinned })} /> 固定这条记忆
      <Space>
        <Button type="primary" aria-label="保存" loading={busy} disabled={!draft.topic.trim() || !draft.content.trim()} onClick={() => void save(draft)}>保存</Button>
        <Button disabled={busy} onClick={() => edit(undefined)}>取消</Button>
      </Space>
    </Space> : <>
      <Input.Search aria-label="搜索记忆" placeholder="搜索主题、正文或范围" allowClear value={query} onChange={e => search(e.target.value)} />
      {!matches.length && !busy && <Empty description={query ? '没有匹配的记忆' : '试着告诉主控「记住我的偏好」'} />}
      {matches.map(m => <section key={m.id} style={{ paddingBlock: 16, borderBottom: '1px solid #8883', overflowWrap: 'anywhere' }}>
        <Tag color={m.pinned ? 'blue' : undefined}>{m.pinned && '固定 · '}{types[m.kind]}</Tag><strong>{m.topic}</strong>
        <p style={{ whiteSpace: 'pre-wrap' }}>{m.content}</p>
        <Typography.Text type="secondary">{m.scope === 'personal' ? '个人' : m.scope} · {m.source ? `来自主控 #${m.source}` : '手动维护'} · {new Date(m.updated).toLocaleDateString()}</Typography.Text>
        {!!m.source && <Button type="link" size="small" disabled={busy} onClick={() => void showSource(m.id)}>{source?.id === m.id ? '收起来源' : '查看原话'}</Button>}
        {source?.id === m.id && <blockquote style={{ whiteSpace: 'pre-wrap' }}>{source.text}</blockquote>}
        <div>
          <Button size="small" aria-label="编辑" type="link" disabled={busy} onClick={() => edit(m)}>编辑</Button>
          <Button size="small" aria-label={m.pinned ? '取消固定' : '固定'} type="link" disabled={busy} onClick={() => void save({ ...m, pinned: !m.pinned })}>{m.pinned ? '取消固定' : '固定'}</Button>
          <Button size="small" aria-label="忘记" type="link" danger disabled={busy} onClick={() => void save(m, true)}>忘记</Button>
        </div>
      </section>)}
    </>}
  </Drawer>
}
