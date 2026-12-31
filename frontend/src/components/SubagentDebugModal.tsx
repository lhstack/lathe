import { useEffect, useRef, useState } from 'react'
import { Alert, App, Button, Input, Modal, Select, Space, Tag, Tooltip } from 'antd'
import { ClearOutlined, DeleteOutlined, PaperClipOutlined, PlayCircleOutlined, StopOutlined } from '@ant-design/icons'
import { backend, type SubAgentView } from '../api/backend'
import { EVENT_SUBAGENT_DEBUG } from '../api/events'
import { actionError, humanizeError } from '../lib/errors'
import { useSubagentRuns } from '../pages/useSubagentRuns'
import { subagentActivity, TASK_STATUS_LABELS, type AttachmentDraft } from '../types/chat'
import { DraftAttachments } from './AttachmentPreview'
import { SubagentTranscript } from './MessageList'
import { useAttachmentInput } from './useAttachmentInput'

interface Props {
  sessionId: string
  target: SubAgentView
  codex: boolean
  onClose: () => void
}

export default function SubagentDebugModal({ sessionId, target, codex, onClose }: Props) {
  const { modal } = App.useApp()
  const { runs, receive } = useSubagentRuns(sessionId, EVENT_SUBAGENT_DEBUG)
  const [prompt, setPrompt] = useState('')
  const [files, setFiles] = useState<AttachmentDraft[]>([])
  const chooser = useRef<HTMLInputElement>(null)
  const { importFiles, readingAttachments, dropTarget } = useAttachmentInput(sessionId, setFiles, undefined, codex)
  const [selectedId, setSelectedId] = useState<string>()
  const [loading, setLoading] = useState(true)
  const [starting, setStarting] = useState(false)
  const [stopping, setStopping] = useState('')
  const [deleting, setDeleting] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    let active = true
    void backend.subagentDebugRuns(sessionId).then(items => {
      if (active) items.forEach(receive)
    }).catch(err => {
      if (active) setError(actionError('读取调试记录失败，请重新打开窗口', err))
    }).finally(() => { if (active) setLoading(false) })
    return () => { active = false }
  }, [sessionId, receive])

  const sessionRuns = [...runs.values()]
  const history = sessionRuns.filter(run => run.agentId === target.id).sort((a, b) => b.startedAt - a.startedAt)
  const running = history.find(item => item.status === 'running')
  const otherRunning = sessionRuns.find(run => run.agentId !== target.id && run.status === 'running')
  const current = running ?? history.find(item => item.id === selectedId) ?? history[0]
  const finished = history.filter(item => item.status !== 'running')
  const updating = loading || starting || deleting
  const busy = updating || Boolean(running || otherRunning)
  const canStart = !busy && (prompt.trim() || files.length)

  async function start() {
    if (!canStart || readingAttachments()) return
    setStarting(true)
    setError('')
    try {
      const view = await backend.startSubagentDebug(sessionId, {
        agentId: target.id, prompt, files: files.map(f => ({ name: f.name, mimeType: f.mimeType, base64Data: f.dataUrl })),
      })
      receive(view)
      setSelectedId(view.id)
      setFiles([])
    } catch (err) {
      setError(actionError('启动子代理调试失败', err))
    } finally {
      setStarting(false)
    }
  }

  async function stop(id: string) {
    setStopping(id)
    setError('')
    try {
      await backend.stopSubagentDebug(sessionId, id)
    } catch (err) {
      setStopping('')
      setError(actionError('取消调试失败', err))
    }
  }

  function confirmDelete(clear: boolean) {
    // 固定确认时的范围，等待确认期间结束的任务不在本次清空之列。
    const ids = clear ? finished.map(item => item.id) : [current.id]
    const action = clear ? '清空' : '删除'
    modal.confirm({
      title: clear ? `清空「${target.name}」的调试历史？` : '删除这条调试记录？',
      content: clear ? `仅删除本会话中该子代理已结束的 ${ids.length} 条调试记录，不会停止正在运行的调试。此操作不可撤销。`
        : `仅删除本会话中「${target.name}」于 ${new Date(current.startedAt).toLocaleString()} 启动的调试记录，不影响聊天记录。此操作不可撤销。`,
      okText: `确认${action}`, cancelText: '取消', okButtonProps: { danger: true },
      onOk: async () => {
        setDeleting(true)
        setError('')
        try {
          const removed = await backend.deleteSubagentDebugRuns(sessionId, target.id, ids)
          removed.forEach(receive)
        } catch (err) {
          setError(actionError(`${action}调试记录失败`, err))
        } finally {
          setDeleting(false)
        }
      },
    })
  }

  return <Modal title="调试子代理" className="subagent-debug-modal" open centered width={720} onCancel={onClose}
    footer={<>
      <Button onClick={onClose}>关闭</Button>
      {running ? <Button danger icon={<StopOutlined />} loading={stopping === running.id}
        onClick={() => void stop(running.id)}>取消调试</Button>
        : <Button type="primary" icon={<PlayCircleOutlined />} disabled={!canStart} loading={starting}
          onClick={() => void start()}>开始调试</Button>}
    </>}>
    <strong aria-label="调试目标">{target.name} · {target.allowBash ? 'Bash 遵循会话审批' : '只读'}</strong>
    {otherRunning && <Alert type="info" message={`本会话正在调试「${otherRunning.name}」，请等待结束或在对应条目中取消。`} />}
    <Input.TextArea aria-label="调试任务" value={prompt} disabled={busy} {...dropTarget(!busy)} placeholder="输入交给子代理的任务，可粘贴附件"
      autoSize={{ minRows: 2, maxRows: 6 }} onChange={e => setPrompt(e.target.value)} onPaste={e => void importFiles(e)} />
    <DraftAttachments drafts={files} onRemove={id => setFiles(prev => prev.filter(f => f.id !== id))} />
    <input type="file" hidden multiple ref={chooser} disabled={busy}
      onChange={e => { void importFiles(Array.from(e.target.files ?? [])); e.target.value = '' }} />
    <div><Button size="small" icon={<PaperClipOutlined />} disabled={busy} onClick={() => chooser.current?.click()}>添加附件</Button></div>
    <div className="feature-hint">调试会实际调用模型和工具，不写入聊天记录。附件在工作区临时存放，调试结束后清理，媒体按模型能力读取。关闭窗口不会停止调试；如需审批，请关闭窗口后在原会话处理。</div>
    {error && <Alert type="error" message={error} />}
    {current && <div className="subagent-debug-history">
      {history.length > 1 ? <Select aria-label="调试记录" value={current.id} disabled={updating || Boolean(running)} onChange={setSelectedId}
        options={history.map(item => ({ value: item.id, label: `${new Date(item.startedAt).toLocaleString()} · ${item.name} · ${TASK_STATUS_LABELS[item.status]}` }))} />
        : <span>调试记录 · {new Date(current.startedAt).toLocaleString()}</span>}
      {finished.length > 0 && <Space size={4}>
        {!running && <Tooltip title="删除记录"><Button size="small" type="text" danger icon={<DeleteOutlined />} disabled={updating}
          aria-label="删除记录" onClick={() => confirmDelete(false)} /></Tooltip>}
        <Tooltip title="清空历史"><Button size="small" type="text" danger icon={<ClearOutlined />} disabled={updating}
          aria-label="清空历史" onClick={() => confirmDelete(true)} /></Tooltip>
      </Space>}
    </div>}
    {current && <section className="subagent-detail" aria-label="调试输出">
      <div role="status"><Tag>{TASK_STATUS_LABELS[current.status]}</Tag>{running && subagentActivity(running)}</div>
      <SubagentTranscript key={current.id} run={current} sessionId={sessionId} />
      {current.error && <div role="alert" className="msg-error">{humanizeError(current.error)}</div>}
    </section>}
  </Modal>
}
