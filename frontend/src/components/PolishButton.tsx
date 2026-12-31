import { useEffect, useRef, useState } from 'react'
import { Alert, Button, Input, Modal, Tabs, Tooltip } from 'antd'
import { PaperClipOutlined, ReloadOutlined, ThunderboltOutlined } from '@ant-design/icons'
import { backend } from '../api/backend'
import { actionError, humanizeError } from '../lib/errors'
import type { AttachmentDraft } from '../types/chat'
import { DraftAttachments } from './AttachmentPreview'
import { useAttachmentInput } from './useAttachmentInput'

interface Props {
  sessionId: string | null // null 仅用于主控，禁止读取项目会话。
  modelId: string
  modelLabel: string
  codex?: boolean
  text: string
  files: AttachmentDraft[]
  reading: () => boolean
  apply: (text: string, files: AttachmentDraft[]) => void
}

// 两种绑定都只返回错误文本。仅识别后端原生输出校验失败的标记，不匹配中文文案。
const schemaInvalid = '[POLISH_SCHEMA_INVALID] '

export default function PolishButton({ sessionId, modelId, modelLabel, codex, text, files, reading, apply }: Props) {
  const [open, setOpen] = useState(false)
  const [loading, setLoading] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const [error, setError] = useState<{ message: string; canRetryWithFunction: boolean } | null>(null)
  const [extra, setExtra] = useState('')
  const [added, setAdded] = useState<AttachmentDraft[]>([])
  const [items, setItems] = useState<string[]>([])
  const [tab, setTab] = useState('0')
  const request = useRef(0)
  const chooser = useRef<HTMLInputElement>(null)
  const original = useRef({ text, files })
  const control = sessionId === null
  const { importFiles, readingAttachments, dropTarget } = useAttachmentInput(`${sessionId}:${open}`, setAdded, undefined, codex)
  useEffect(() => () => { request.current++ }, [])
  const changed = original.current.text !== text || original.current.files !== files

  async function generate(useFunction = false) {
    if (reading() || readingAttachments() || loading || (useFunction && (changed || !error?.canRetryWithFunction))) return
    const version = ++request.current
    original.current = { text, files }
    setLoading(true); setError(null); setItems([]); setOpen(true)
    try {
      const input = {
        modelId, text, extra, files: [...files, ...added].map(f => ({ name: f.name, mimeType: f.mimeType, base64Data: f.dataUrl })),
        ...(useFunction ? { useFunction: true } : {}),
      }
      const candidates = await (control ? backend.polishControlDraft(input) : backend.polishDraft(sessionId, input))
      if (request.current !== version) return
      if (!Array.isArray(candidates) || candidates.length !== 5) throw new Error('润色结果数量不正确，需要五个不同的非空版本，请重新生成')
      if (candidates.some(v => typeof v !== 'string')) throw new Error('润色结果中有版本不是字符串，请重新生成')
      if (candidates.some(v => !v.trim())) throw new Error('润色结果中有版本内容为空，请重新生成')
      if (new Set(candidates.map(v => v.trim())).size !== 5) throw new Error('润色结果中有重复版本，请重新生成或补充改写要求')
      setItems(candidates); setTab('0')
    } catch (err) {
      if (request.current !== version) return
      const reason = humanizeError(err, '')
      const nativeFailure = reason.startsWith(schemaInvalid)
      setError({
        message: actionError('生成润色建议失败', nativeFailure ? reason.slice(schemaInvalid.length) : reason),
        canRetryWithFunction: !useFunction && nativeFailure,
      })
    } finally { if (request.current === version) setLoading(false) }
  }
  function close() {
    request.current++
    setOpen(false); setConfirm(false); setLoading(false); setItems([]); setExtra(''); setAdded([]); setError(null)
  }
  function choose(clear: boolean) {
    if (changed || !items[Number(tab)]) return
    apply(items[Number(tab)], clear ? [] : files)
    close()
  }
  return <>
    <Tooltip title={control ? `润色 · 仅将草稿和附件发送给全局润色模型 ${modelLabel}` : `润色 · 将当前上下文、输入和附件发送给 ${modelLabel}`}>
      <button type="button" className="composer-icon-btn polish-button" aria-label="润色" disabled={loading || (!text.trim() && !files.length)} onClick={() => void generate()}>
        <ThunderboltOutlined /><span>润色</span>
      </button>
    </Tooltip>
    <Modal title="润色消息" width={680} open={open} onCancel={close} centered className="polish-modal"
      footer={<div className="polish-actions">
        <Button onClick={close}>取消</Button>
        <Button icon={<ReloadOutlined />} loading={loading} onClick={() => void generate()}>重新生成</Button>
        <Button type="primary" disabled={!items.length || loading || changed} onClick={() => files.length ? setConfirm(true) : choose(false)}>使用此版本</Button>
      </div>}>
      <div className="feature-hint">{modelLabel} · {control ? '只用' : '结合会话上下文、'}草稿和 {files.length} 个原附件生成，{control && '不含主控历史或录音，'}不会自动发送。</div>
      {error && <Alert type="error" message={error.message} description={error.canRetryWithFunction && !changed && <>
        <div className="feature-hint">点击重试会将{!control && '会话上下文、'}草稿、补充要求和全部附件重新发送给 {modelLabel}，不会发送到对话。</div>
        <Button size="small" onClick={() => void generate(true)}>用函数模式重试</Button>
      </>} />}
      {changed && <Alert type="warning" message="原稿已变化，请重新生成。" />}
      {loading && <div role="status" className="feature-hint">正在整理五种表达…</div>}
      {!!items.length && <Tabs activeKey={tab} onChange={setTab} tabBarGutter={12} items={items.map((value, i) => ({
        key: String(i), label: `版本 ${i + 1}`, children: <div className="polish-result" tabIndex={0}>{value}</div>,
      }))} />}
      <Input.TextArea placeholder="补充要求，例如：突出复现步骤，保留技术术语" value={extra} disabled={loading} {...dropTarget(!loading)}
        onChange={e => setExtra(e.target.value)} onPaste={e => void importFiles(e)} autoSize={{ minRows: 2, maxRows: 5 }} />
      <DraftAttachments drafts={added} onRemove={id => setAdded(prev => prev.filter(f => f.id !== id))} />
      <input hidden type="file" multiple ref={chooser} onChange={e => { void importFiles(Array.from(e.target.files ?? [])); e.target.value = '' }} />
      <Button type="text" icon={<PaperClipOutlined />} disabled={loading} onClick={() => chooser.current?.click()}>添加参考附件</Button>
      <span className="feature-hint">仅用于润色，不随消息发送</span>
    </Modal>
    <Modal open={confirm} title="清除输入框中的附件？" centered onCancel={() => setConfirm(false)} footer={[
      <Button key="keep" disabled={changed} onClick={() => choose(false)}>否，保留附件</Button>,
      <Button key="clear" type="primary" disabled={changed} onClick={() => choose(true)}>是，清除附件</Button>,
    ]}>将替换输入框中的文字，是否同时移除 {files.length} 个原附件？</Modal>
  </>
}
