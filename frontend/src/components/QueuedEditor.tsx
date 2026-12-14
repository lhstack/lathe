import { useCallback, useEffect, useRef, useState } from 'react'
import { App as AntApp, Input, Modal, Spin } from 'antd'
import { backend } from '../api/backend'
import type { QueuedItem } from '../api/events'
import { actionError } from '../lib/errors'
import {
  checkAttachmentFile,
  kindOf,
  readAttachmentFile,
} from '../lib/images'
import type { AttachmentDraft } from '../types/chat'

interface Props {
  sessionId: string
  /** 要编辑的队列项；null 表示关窗。 */
  item: QueuedItem | null
  onClose: () => void
  /** 保存成功后通知外部刷新（队列快照由后端重推，这里只需收起弹窗）。 */
  onSaved: () => void
}

/**
 * 排队消息编辑器。
 *
 * 三个关键设计：
 *
 * 1. **附件按需取详情**：队列快照里只有元数据（不带 data URL），
 *    点开编辑时才走 `queuedMessageDetail` 拿完整内容。
 *    否则每次队列变化都要在桥上搬运几 MB 的图片。
 *
 * 2. **附件整组替换**：保存时下发的是界面上当前这一组草稿，
 *    用户删掉的图不会因为「后端没收到删除信号」而复活。
 *
 * 3. **保持排队位置**：后端按 localId 原地替换正文与附件，
 *    CreatedAt 不动，因此编辑不会把这条消息扔到队尾。
 *
 * 粘贴与选文件的行为与 composer 完全一致（同一套 `imagesFromClipboard`
 * 与 `readAttachmentFile`），避免「这里能粘、那里不能」的割裂感。
 */
export default function QueuedEditor({ sessionId, item, onClose, onSaved }: Props) {
  const [content, setContent] = useState('')
  const [drafts, setDrafts] = useState<AttachmentDraft[]>([])
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const { message } = AntApp.useApp()
  const aliveRef = useRef(true)
  const inputRef = useRef<HTMLTextAreaElement | null>(null)

  const localId = item?.localId ?? ''

  useEffect(() => {
    aliveRef.current = Boolean(item)
    if (!item) {
      setContent('')
      setDrafts([])
      setError('')
      return
    }
    if (!localId) {
      setError('这条排队消息缺少标识，无法编辑')
      return
    }

    setLoading(true)
    setError('')
    backend
      .queuedMessageDetail(sessionId, localId)
      .then((detail) => {
        if (!aliveRef.current) return
        setContent(detail.content ?? '')
        // 详情里的附件已带 data URL，直接转成草稿形态，
        // 之后「移除 / 追加」都走与 composer 同一套逻辑。
        setDrafts(
          (detail.attachments ?? []).map((file, index) => ({
            id: `queued-${localId}-${index}`,
            mimeType: file.mimeType,
            bytes: file.bytes ?? 0,
            dataUrl: file.dataUrl ?? '',
            name: file.name ?? '',
          })),
        )
      })
      .catch((err) => {
        if (!aliveRef.current) return
        // 消息可能刚被取走执行了：如实报出来，不要让人以为编辑器坏了。
        setError(actionError('读取这条排队消息失败', err))
      })
      .finally(() => {
        if (aliveRef.current) setLoading(false)
      })

    return () => {
      aliveRef.current = false
    }
  }, [item, localId, sessionId])

  /** 追加一批文件；与 composer 共用同一套校验与读取。 */
  const addFiles = useCallback(
    async (files: File[]) => {
      const accepted: AttachmentDraft[] = []
      for (const file of files) {
        const reason = checkAttachmentFile(file)
        if (reason) {
          message.warning(reason)
          continue
        }
        try {
          accepted.push(await readAttachmentFile(file))
        } catch (err) {
          message.error(actionError(`读取「${file.name}」失败`, err))
        }
      }
      if (accepted.length === 0) return
      setDrafts((prev) => [...prev, ...accepted])
    },
    [message],
  )

  const handlePaste = useCallback(
    (event: React.ClipboardEvent<HTMLTextAreaElement>) => {
      // 只接管「带图片」的粘贴：纯文本仍交给输入框自己处理。
      const files = Array.from(event.clipboardData?.files ?? []).filter((file) =>
        file.type.startsWith('image/'),
      )
      if (files.length === 0) return
      event.preventDefault()
      void addFiles(files)
    },
    [addFiles],
  )

  const removeDraft = (id: string) => {
    setDrafts((prev) => prev.filter((item) => item.id !== id))
  }

  const submit = async () => {
    if (!localId) return
    const text = content.trim()
    if (!text && drafts.length === 0) {
      setError('消息内容不能为空')
      return
    }

    setSaving(true)
    setError('')
    try {
      await backend.editQueuedMessage(
        sessionId,
        localId,
        text,
        drafts.map((item) => ({
          name: item.name,
          mimeType: item.mimeType,
          base64Data: item.dataUrl,
        })),
      )
      onSaved()
    } catch (err) {
      // 保存失败留在弹窗里：用户要改的是这条内容，关掉就得重来。
      setError(actionError('保存失败', err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal
      open={Boolean(item)}
      title="编辑排队消息"
      okText="保存"
      cancelText="取消"
      width={640}
      confirmLoading={saving}
      onCancel={onClose}
      onOk={() => void submit()}
      destroyOnClose
    >
      {loading ? (
        <div style={{ padding: 24, textAlign: 'center' }}>
          <Spin size="small" />
        </div>
      ) : (
        <div className="queued-editor">
          {error ? <div className="queued-editor-error">{error}</div> : null}
          <Input.TextArea
            ref={(node) => {
              inputRef.current = node?.resizableTextArea?.textArea ?? null
            }}
            value={content}
            onChange={(e) => setContent(e.target.value)}
            placeholder="消息内容，可粘贴图片"
            autoSize={{ minRows: 3, maxRows: 10 }}
            onPaste={handlePaste}
          />

          {drafts.length > 0 ? (
            <div className="composer-drafts queued-editor-drafts">
              {drafts.map((file) => (
                <div key={file.id} className="composer-draft">
                  {kindOf(file.mimeType) === 'image' && file.dataUrl ? (
                    <img src={file.dataUrl} alt={file.name} />
                  ) : (
                    <span className="composer-draft-name">{file.name || file.mimeType}</span>
                  )}
                  <button
                    type="button"
                    className="composer-draft-remove"
                    title="移除"
                    onClick={() => removeDraft(file.id)}
                  >
                    ×
                  </button>
                </div>
              ))}
            </div>
          ) : null}

          <div className="queued-editor-hint">
            可直接粘贴图片。保存后这条消息保持原来的排队位置。
          </div>
        </div>
      )}
    </Modal>
  )
}
