// 消息附件共用右键菜单：图片展示缩略图，其他附件点击后按需预览。
//
// 二进制不随消息列表返回：列表只给文件名、MIME、大小与路径，
// 图片按需向后端读 data URL 做缩略图；视频/音频只显示文件信息，
// 不在气泡里内嵌播放器（避免一条消息撑开整个对话列）。

import { Children, cloneElement, useCallback, useEffect, useMemo, useState } from 'react'
import { App as AntApp, Image } from 'antd'
import { FileImageOutlined, FileSearchOutlined, PlayCircleOutlined } from '@ant-design/icons'
import { attachmentImage } from '../lib/chatImages'
import { imageDragProps } from '../lib/attachmentDrop'
import { imagePreviewTrigger } from '../lib/imagePreviewTrigger'
import { actionError } from '../lib/errors'
import { formatBytes } from '../lib/images'
import { AttachmentPreviewButton, attachmentKind } from './AttachmentPreview'
import { useDownload } from './DownloadProvider'
import type { AttachmentView } from '../types/chat'
import AttachmentContextMenu, { runAttachmentAction } from './AttachmentContextMenu'

interface Props {
  /** 本地草稿自带 dataUrl，只有回读已落盘的历史附件才需要会话标识。 */
  sessionId?: string
  items: AttachmentView[]
  /** 未指定时由附件列表统一提示操作错误。 */
  onError?: (message: string) => void
}

type ItemProps = { sessionId?: string; item: AttachmentView; onError: (message: string) => void }

/** 图片缩略图：已有 dataUrl 直接用，否则按路径回读一次。 */
function Thumb({ item, onError, sessionId }: ItemProps) {
  const image = useMemo(() => attachmentImage(sessionId, item), [sessionId, item])
  const [src, setSrc] = useState(image.cached ?? '')
  const [attempt, setAttempt] = useState(0)
  const [failed, setFailed] = useState(false)
  // 预览层的当前缩放/旋转由 antd 自己管，这里只需要知道「当前是不是这张图」。
  const [previewOpen, setPreviewOpen] = useState(false)
  const requestDownload = useDownload()

  useEffect(() => {
    let cancelled = false
    setFailed(false)
    image.read().then(value => {
      if (!cancelled) setSrc(value)
    }).catch(() => { if (!cancelled) setFailed(true) })
    return () => { cancelled = true }
  }, [image, attempt])

  // 预览层复用同一套动作；工具栏按钮与右键菜单点的是同一个函数。
  const previewToolbar = useMemo(
    () => ({
      // 把复制入口追加到 antd 自己的 operations 行内，复用同一组尺寸与悬停样式。
      toolbarRender: (originalNode: React.ReactElement) => cloneElement(
        originalNode,
        {},
        [
          ...Children.toArray(originalNode.props.children),
          <div
            key="copy-image"
            className="ant-image-preview-operations-operation preview-copy-operation"
            role="button"
            tabIndex={0}
            title="复制图片到剪贴板"
            aria-label="复制图片到剪贴板"
            onClick={(event) => {
              event.stopPropagation()
              runAttachmentAction('copy-image', item, src, onError, requestDownload)
            }}
            onKeyDown={(event) => {
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault()
                runAttachmentAction('copy-image', item, src, onError, requestDownload)
              }
            }}
          >
            <FileImageOutlined />
          </div>,
        ],
      ),
    }),
    // src 变化时要重建：动作闭包拿的是当前这张图的 data URL。
    [item, src, onError, requestDownload],
  )

  if (failed) {
    return <button type="button" className="msg-attachment broken" onClick={() => setAttempt(n => n + 1)}>不可读 · 重试</button>
  }
  if (!src) {
    return <div className="msg-attachment loading">载入中…</div>
  }

  // 原节点持有缩放、旋转、拖动事件和图片 ref。右键菜单只包裹它，不能换成新的 img。
  const renderPreview = (image: React.ReactElement) => (
    <AttachmentContextMenu item={item} imageDataUrl={src} onError={onError}>
      <span
        style={{ display: 'contents' }}
        onContextMenu={(event) => event.stopPropagation()}
      >
        {image}
      </span>
    </AttachmentContextMenu>
  )

  return (
    <div {...imageDragProps(item.name, src)}>
      <AttachmentContextMenu item={item} imageDataUrl={src} onError={onError}>
        <Image
          {...imagePreviewTrigger}
          draggable={false}
          onError={() => { image.invalidate(); setSrc(''); setFailed(true) }}
          className="msg-attachment"
          src={src}
          alt={item.name || item.mimeType}
          width={128}
          height={128}
          style={{ objectFit: 'cover' }}
          // 大图只在预览层里放大，避免撑破消息列。
          preview={{
            mask: '查看大图',
            toolbarRender: previewToolbar.toolbarRender,
            imageRender: renderPreview,
            onVisibleChange: (visible) => setPreviewOpen(visible),
            visible: previewOpen,
          }}
        />
      </AttachmentContextMenu>
    </div>
  )
}

/** 一个附件：图片给缩略图，其余模态给文件名与大小。 */
function Item({ item, onError, sessionId }: ItemProps) {
  const kind = attachmentKind(item)
  const label = item.name || item.mimeType
  if (kind === 'image') {
    return (
      <div className="msg-attachment-item">
        <Thumb sessionId={sessionId} item={item} onError={onError} />
        <span className="msg-attachment-caption">
          {label} · {formatBytes(item.bytes)}
        </span>
      </div>
    )
  }
  return (
    <AttachmentPreviewButton
      className="msg-attachment-item"
      item={item}
      wrapTrigger={button => (
        <AttachmentContextMenu item={item} onError={onError}>{button}</AttachmentContextMenu>
      )}
    >
      <span className="msg-attachment file">
        {kind === 'video' || kind === 'audio' ? <PlayCircleOutlined /> : <FileSearchOutlined />}
        {kind === 'video' ? '视频' : kind === 'audio' ? '音频' : '文件'}
      </span>
      <span className="msg-attachment-caption">
        {label} · {formatBytes(item.bytes)}
      </span>
    </AttachmentPreviewButton>
  )
}

/** 附件列表；没有附件时渲染 null，调用方不必判断。 */
export default function MessageAttachments({ items, onError, sessionId }: Props) {
  const { message } = AntApp.useApp()
  const reportError = useCallback((text: string) => {
    if (onError) return onError(text)
    message.error(actionError('操作失败', text))
  }, [message, onError])
  if (items.length === 0) return null
  return (
    <div className="msg-attachments">
      {items.map((item) => (
        <Item key={JSON.stringify([sessionId, item.id, item.path])} sessionId={sessionId} item={item} onError={reportError} />
      ))}
    </div>
  )
}
