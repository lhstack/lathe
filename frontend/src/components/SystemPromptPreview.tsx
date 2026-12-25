import { useState } from 'react'
import { EyeOutlined } from '@ant-design/icons'
import { Alert, Button, Modal, Radio, Spin, Switch } from 'antd'
import { backend, type ContextBreakdown, type SystemPromptView } from '../api/backend'
import { actionError, humanizeError } from '../lib/errors'

interface PreviewState {
  breakdown: ContextBreakdown
  view?: SystemPromptView
  error?: string
}

// 仅在用户点击后加载。对照点击时的那份明细，不能把随后到达的另一请求标作本次请求。
export default function SystemPromptPreview({ id, breakdown }: { id: string; breakdown: ContextBreakdown }) {
  const [preview, setPreview] = useState<PreviewState>()
  async function load() {
    const pending = { breakdown }
    setPreview(pending)
    try {
      const view = await backend.systemPromptPreview(id)
      setPreview(current => current === pending ? { breakdown, view } : current)
    } catch (err) {
      const error = actionError('读取系统提示词失败', err)
      setPreview(current => current === pending ? { breakdown, error } : current)
    }
  }
  return <>
    <Button aria-label="查看系统提示词" title="查看系统提示词" type="text" size="small" icon={<EyeOutlined />} onClick={() => void load()} />
    {preview && <Modal title="系统提示词详情" className="feature-dialog system-prompt-dialog" open centered width={760} footer={null} onCancel={() => setPreview(undefined)}>
      {preview.error ? <Alert type="error" message={preview.error} action={<Button size="small" onClick={() => void load()}>重试</Button>} />
        : preview.view ? <PromptContents view={preview.view} breakdown={preview.breakdown} /> : <Spin aria-label="读取提示词中" />}
    </Modal>}
  </>
}

function PromptContents({ view, breakdown }: { view: SystemPromptView; breakdown: ContextBreakdown }) {
  const [request, setRequest] = useState(false)
  const [full, setFull] = useState(false)
  const snapshot = breakdown.promptSnapshotId && breakdown.promptSnapshotId === view.snapshotId ? view.snapshot : undefined
  const parts = request ? snapshot : view.current
  const summary = breakdown.source === 'summary'
  return <>
      <div className="system-prompt-controls">
        {snapshot ? <Radio.Group size="small" value={request ? 'request' : 'current'} onChange={e => setRequest(e.target.value === 'request')}>
          <Radio.Button value="current">当前配置</Radio.Button>
          <Radio.Button value="request">本次请求</Radio.Button>
        </Radio.Group> : <strong>当前配置</strong>}
        <label>完整原文 <Switch size="small" aria-label="完整原文" checked={full} onChange={setFull} disabled={!parts?.length} /></label>
      </div>
      <p className="feature-hint">{request
        ? `${new Date(breakdown.capturedAt).toLocaleString()} · 与占用明细对应的系统消息（协议转换前）。`
        : '按当前会话的普通发送配置和最新文件组装，按注入顺序列出。'}
        {!snapshot && (summary ? ' 此次占用来自压缩摘要，并非下方提示词。' : ' 没有与该明细匹配的请求原文，当前配置不代表历史请求。')}
      </p>
      {!request && view.currentError && <Alert type="error" message={humanizeError(view.currentError)} />}
      {!request && view.warnings?.map((warning, i) => <Alert key={i} type="warning" message={humanizeError(warning)} />)}
      {parts && <div key={request ? 'request' : 'current'} className="system-prompt-parts">
        {full ? <pre>{parts.map((part, i) => (i ? part.separator : '') + part.text).join('')}</pre>
          : parts.map((part, i) => <details key={i} open={i === 0}>
            <summary>{part.label}</summary>
            {part.path && <div className="system-prompt-path">{part.path}</div>}
            <pre>{part.text}</pre>
          </details>)}
      </div>}
  </>
}
