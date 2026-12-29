import { memo, useState, type ReactElement, type ReactNode } from 'react'
import { Button, Spin } from 'antd'
import { backend, type FileContent, type MediaPreview } from '../api/backend'
import { actionError } from '../lib/errors'
import { formatBytes, kindOf } from '../lib/images'
import { previewKind } from '../lib/previewKind'
import type { AttachmentDraft, AttachmentView } from '../types/chat'
import { attachmentDownload, useDownload } from './DownloadProvider'
import { PreviewBody, PreviewModal, TextBody } from './FilePreview'

type PreviewFile = Pick<AttachmentView, 'mimeType'> & Partial<AttachmentView>

/** 存储路径可能是 UUID.bin，判型优先用原始文件名和 MIME。 */
export function attachmentKind(item: PreviewFile) {
  return kindOf(item.mimeType) || (item.mimeType === 'application/pdf' ? 'pdf' : previewKind(item.name || item.path || ''))
}

/** 和工作区一样只预览前 200 KiB，在解码前限制长度，保留下载用的完整原件。 */
function textPreview(path: string, size: number, dataUrl: string): FileContent {
  const limit = 200 * 1024
  const start = dataUrl.indexOf(',') + 1
  const end = start + Math.ceil(limit / 3) * 4
  const bytes = Uint8Array.from(atob(dataUrl.slice(start, end)), char => char.charCodeAt(0))
  const truncated = bytes.length > limit || dataUrl.length > end
  let content = ''
  let binary = bytes.includes(0)
  if (!binary) {
    try {
      // 截断处可能只有半个 UTF-8 字符，跳过它并保留前面的完整字符。
      content = new TextDecoder('utf-8', { fatal: true }).decode(bytes.subarray(0, limit), { stream: truncated })
    } catch {
      binary = true
    }
  }
  return {
    path, size, content, binary, truncated, editable: false, language: '', revision: '',
    totalLines: content ? content.replace(/\n$/, '').split('\n').length : 0,
  }
}

interface TriggerProps {
  item: PreviewFile
  /** 队列列表只有元数据，点开时才取该条消息的详情。 */
  read?: () => Promise<string | undefined>
  className: string
  /** 只包装卡片按钮，避免预览弹窗里的右键事件冒泡到消息菜单。 */
  wrapTrigger?: (button: ReactElement) => ReactNode
  children: ReactNode
}

type PreviewState = { dataUrl?: string; media?: MediaPreview; error?: string }

/** 草稿、本地回显和历史消息共用。关闭时卸载播放器，迟到的读取结果不能重新打开弹窗。 */
export function AttachmentPreviewButton({ item, read, className, children, wrapTrigger }: TriggerProps) {
  const [preview, setPreview] = useState<PreviewState>()
  const requestDownload = useDownload()
  const name = item.name || item.mimeType || '附件'
  const label = `预览 ${name}`
  const open = async () => {
    const request: PreviewState = {}
    setPreview(request)
    try {
      const kind = attachmentKind(item)
      if (!item.dataUrl && item.path && (kind === 'audio' || kind === 'video')) {
        const media = await backend.openMediaPreview({ scope: 'attachment', path: item.path, mimeType: item.mimeType })
        setPreview(current => current === request ? { media } : current)
        return
      }
      const dataUrl = item.dataUrl || (item.path ? await backend.readAttachment(item.path, item.mimeType) : await read?.())
      if (!dataUrl || !/^data:[^,]*;base64,/i.test(dataUrl)) throw new Error('附件数据不可用')
      setPreview(current => current === request ? { dataUrl } : current)
    } catch (err) {
      const error = actionError('打开附件失败', err)
      setPreview(current => current === request ? { error } : current)
    }
  }
  const dataUrl = preview?.dataUrl
  const button = (
    <button type="button" className={`attachment-trigger ${className}`} onClick={open}
      aria-label={label} title={item.bytes ? `${label} · ${formatBytes(item.bytes)}` : label}>
      {children}
    </button>
  )
  return (
    <>
      {wrapTrigger ? wrapTrigger(button) : button}
      {preview && (
        <PreviewModal path={name} width={attachmentKind(item) === 'audio' ? 540 : 860}
          onClose={() => setPreview(undefined)}
          onDownload={dataUrl || preview.media ? () => requestDownload(attachmentDownload(item, dataUrl ?? '')) : undefined}>
          {preview.error ? (
            <div className="preview-unsupported" role="alert">
              <p>{preview.error}</p>
              <Button size="small" onClick={open}>重试</Button>
            </div>
          ) : preview.media ? (
            <PreviewBody item={preview.media} />
          ) : dataUrl ? (
            <AttachmentBody item={item} name={name} dataUrl={dataUrl} />
          ) : <div className="preview-loading"><Spin /></div>}
        </PreviewModal>
      )}
    </>
  )
}

const AttachmentBody = memo(function AttachmentBody({ item, name, dataUrl }: {
  item: PreviewFile; name: string; dataUrl: string
}) {
  const kind = attachmentKind(item)
  const size = item.bytes ?? 0
  if (kind === 'text') return <TextBody file={textPreview(name, size, dataUrl)} />
  return <PreviewBody kind={kind} item={{ path: name, size, dataUrl, mimeType: item.mimeType, truncated: false }} />
})

export function DraftAttachments({ drafts, onRemove, className = '' }: {
  drafts: AttachmentDraft[]
  onRemove: (id: string) => void
  className?: string
}) {
  if (!drafts.length) return null
  return (
    <div className={`composer-drafts ${className}`}>
      {drafts.map(file => (
        <div key={file.id} className="composer-draft">
          <AttachmentPreviewButton item={file} className="composer-draft-preview">
            {attachmentKind(file) === 'image' && file.dataUrl ? (
              <img src={file.dataUrl} alt={file.name} draggable={false} />
            ) : (
              <span className="composer-draft-name">{file.name || file.mimeType}</span>
            )}
          </AttachmentPreviewButton>
          <button type="button" className="composer-draft-remove" title="移除" onClick={() => onRemove(file.id)}>×</button>
        </div>
      ))}
    </div>
  )
}
