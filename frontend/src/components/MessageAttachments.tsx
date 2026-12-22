// 消息附件的展示：图片缩略图与右键菜单，其他附件点击后按需预览。
//
// 二进制不随消息列表返回：列表只给文件名、MIME、大小与路径，
// 图片按需向后端读 data URL 做缩略图；视频/音频只显示文件信息，
// 不在气泡里内嵌播放器（避免一条消息撑开整个对话列）。
//
// 「拿走图片」这件事有两条入口，两者必须语义一致：
//   - 缩略图上右键：直接弹菜单，不等打开预览；
//   - 大图预览里右键 + 底部工具栏：看图时就想存下来是更自然的动作。
// 两处共用 AttachmentContextMenu 导出的同一份菜单与动作，避免只改一侧。

import { Children, cloneElement, useEffect, useMemo, useState } from 'react'
import { App as AntApp, Dropdown, Image } from 'antd'
import { FileImageOutlined, FileSearchOutlined, PlayCircleOutlined } from '@ant-design/icons'
import { backend } from '../api/backend'
import { actionError } from '../lib/errors'
import { formatBytes } from '../lib/images'
import { AttachmentPreviewButton, attachmentKind } from './AttachmentPreview'
import { useDownload } from './DownloadProvider'
import type { AttachmentView } from '../types/chat'
import AttachmentContextMenu, {
  attachmentMenuItems,
  runAttachmentAction,
  type AttachmentActionKey,
} from './AttachmentContextMenu'

interface Props {
  items: AttachmentView[]
  /** 右键菜单或复制失败时的提示；未提供时只跳过反馈。 */
  onError?: (message: string) => void
}

/** 图片缩略图：已有 dataUrl 直接用，否则按路径回读一次。 */
function Thumb({ item, onError }: { item: AttachmentView; onError?: (message: string) => void }) {
  const [src, setSrc] = useState(item.dataUrl ?? '')
  const [failed, setFailed] = useState(false)
  // 预览层的当前缩放/旋转由 antd 自己管，这里只需要知道「当前是不是这张图」。
  const [previewOpen, setPreviewOpen] = useState(false)
  const { message } = AntApp.useApp()
  const requestDownload = useDownload()

  useEffect(() => {
    if (item.dataUrl) {
      setSrc(item.dataUrl)
      setFailed(false)
      return
    }
    if (!item.path) {
      setFailed(true)
      return
    }
    let cancelled = false
    backend
      .readAttachment(item.path, item.mimeType)
      .then((value) => {
        if (!cancelled) setSrc(value)
      })
      .catch(() => {
        // 文件被清理或路径异常：明确显示占位，不冒充图片。
        if (!cancelled) setFailed(true)
      })
    return () => {
      cancelled = true
    }
  }, [item.dataUrl, item.path, item.mimeType])

  /** 统一的错误出口：优先交给调用方，没有调用方时自己提示。 */
  const reportError = (text: string) => {
    if (onError) {
      onError(text)
      return
    }
    message.error(actionError('操作失败', new Error(text)))
  }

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
              runAttachmentAction('copy-image', item, src, reportError, requestDownload)
            }}
            onKeyDown={(event) => {
              if (event.key === 'Enter' || event.key === ' ') {
                event.preventDefault()
                runAttachmentAction('copy-image', item, src, reportError, requestDownload)
              }
            }}
          >
            <FileImageOutlined />
          </div>,
        ],
      ),
    }),
    // src 变化时要重建：动作闭包拿的是当前这张图的 data URL。
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [item, src, onError, requestDownload],
  )

  if (failed) {
    return <div className="msg-attachment broken">不可读</div>
  }
  if (!src) {
    return <div className="msg-attachment loading">载入中…</div>
  }

  // 原节点持有缩放、旋转、拖动事件和图片 ref。右键菜单只包裹它，不能换成新的 img。
  const renderPreview = (image: React.ReactElement) => (
    <Dropdown
      trigger={['contextMenu']}
      menu={{
        items: attachmentMenuItems(src),
        onClick: ({ key, domEvent }) => {
          // 遮罩本身有「点一下关闭」的行为，右键动作不应顺带关掉预览。
          domEvent.stopPropagation()
          runAttachmentAction(key as AttachmentActionKey, item, src, reportError, requestDownload)
        },
      }}
    >
      <span
        style={{ display: 'contents' }}
        onContextMenu={(event) => event.stopPropagation()}
      >
        {image}
      </span>
    </Dropdown>
  )

  return (
    <AttachmentContextMenu item={item} dataUrl={src} onError={reportError}>
      <Image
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
  )
}

/** 一个附件：图片给缩略图，其余模态给文件名与大小。 */
function Item({
  item,
  onError,
}: {
  item: AttachmentView
  onError?: (message: string) => void
}) {
  const kind = attachmentKind(item)
  const label = item.name || item.mimeType
  if (kind === 'image') {
    return (
      <div className="msg-attachment-item">
        <Thumb item={item} onError={onError} />
        <span className="msg-attachment-caption">
          {label} · {formatBytes(item.bytes)}
        </span>
      </div>
    )
  }
  return (
    <AttachmentPreviewButton className="msg-attachment-item" item={item}>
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
export default function MessageAttachments({ items, onError }: Props) {
  if (items.length === 0) return null
  return (
    <div className="msg-attachments">
      {items.map((item) => (
        <Item key={item.id} item={item} onError={onError} />
      ))}
    </div>
  )
}
