import { type ReactElement } from 'react'
import { App as AntApp, Image } from 'antd'
import { SoundOutlined, VideoCameraOutlined } from '@ant-design/icons'
import WorkspaceImage, { useWorkspaceImage } from './WorkspaceImage'
import { imageDragProps } from '../lib/attachmentDrop'
import { imagePreviewTrigger } from '../lib/imagePreviewTrigger'
import { isExternalURL } from '../lib/markdownTarget'
import { previewKind } from '../lib/previewKind'
import WorkspaceResourceContextMenu from './WorkspaceResourceContextMenu'


/** 正文里出现的内联媒体类型。 */
type MediaKind = 'image' | 'video' | 'audio' | 'other'

interface Props {
  /** Markdown 里写的图片地址，通常是工作区相对路径。 */
  src: string
  alt?: string
  sessionId: string
  /** 视频/音频点击时交给外层弹窗（图片由 antd 预览层自己处理）。 */
  onOpen?: (path: string) => void
}

/** 正文内联缩略图尺寸，必须与 CSS 里的 `.md-media` 保持一致。 */
const THUMB_WIDTH = 240
const THUMB_HEIGHT = 160

/** 按扩展名判断内联媒体类型；无法判定时返回 other。 */
function mediaKindOf(path: string): MediaKind {
  const kind = previewKind(path)
  // 先看扩展名：外链也可能是视频/音频（`![v](https://x/a.mp4)`），
  // 一律当图片会把播放器变成一个破图。
  if (kind === 'video' || kind === 'audio' || kind === 'image') return kind
  // 外部地址常常没有扩展名（`picsum.photos/seed/x/600/400`），
  // 但它是 `![]()` 进来的，本身就是图片——不要因为猜不出类型而退回「文件」
  // （退回「文件」的后果是：点击去读本地盘，报「打开预览失败」。用户实测报障）
  if (/^https?:/i.test(path.trim())) return 'image'
  return 'other'
}

/** 文件名：用于占位块的标题与提示。 */
function baseName(path: string): string {
  const clean = path.split(/[?#]/)[0]
  const slash = Math.max(clean.lastIndexOf('/'), clean.lastIndexOf('\\'))
  return slash >= 0 ? clean.slice(slash + 1) : clean
}

/**
 * Markdown 正文里的内联媒体。
 *
 * 两条硬约束：
 *  1. **尺寸固定**：不固定时图片解码前后尺寸变化会重排，
 *     流式输出期间表现为持续跳动/闪烁；
 *  2. **点击进统一预览**：图片走 antd `<Image>` 的预览层——
 *     与用户发送的附件**完全同一个组件**，因此缩放/旋转/遮罩行为一致；
 *     视频/音频交给外层的 `FilePreview` 弹窗（不在气泡内嵌播放器）。
 *
 * 图地址是工作区相对路径时浏览器无法解析（会拿 WebView 的 base URL 去猜，
 * 必然 404），因此统一走 `readWorkspaceBinary` 回读成 data URL。
 */
export default function MarkdownImage({ src, alt, sessionId, onOpen }: Props) {
  const kind = mediaKindOf(src)
  const label = alt?.trim() || baseName(src)
  const { message } = AntApp.useApp()

  const external = isExternalURL(src)
  const image = useWorkspaceImage(sessionId, src, !external && kind === 'image')
  const resolved = external ? src : image.src
  const withResourceMenu = (node: ReactElement) => external ? node :
    <WorkspaceResourceContextMenu sessionId={sessionId} path={src}>{node}</WorkspaceResourceContextMenu>

  if (kind === 'image' && image.error) {
    return withResourceMenu(
      <button type="button" className="md-media md-media-fallback" title={image.error} onClick={image.retry}>
        图片无法显示：{src} · 重试
      </button>,
    )
  }

  if (kind !== 'image') {
    // 视频/音频/未知类型：固定尺寸占位块，点击交给预览弹窗。
    const text = kind === 'video' ? '视频' : kind === 'audio' ? '音频' : '文件'
    const icon = kind === 'video' ? <VideoCameraOutlined /> : kind === 'audio' ? <SoundOutlined /> : null
    const chip = (
      <button
        type="button"
        className="md-media md-media-chip"
        onClick={() => {
          if (isExternalURL(src)) {
            void message.info('网络地址的媒体无法在本地预览，可在浏览器中打开')
            return
          }
          onOpen?.(src)
        }}
        disabled={!onOpen && !isExternalURL(src)}
        title={onOpen ? `打开 ${label}` : label}
      >
        <span className="md-media-icon">{icon}</span>
        <span className="md-media-name">{label}</span>
        <span className="md-media-meta">{text}</span>
      </button>
    )
    return withResourceMenu(chip)
  }

  if (!resolved) {
    return withResourceMenu(
      <span className="md-media md-media-fallback">
        <span className="md-media-name">{label}</span>
        <span className="md-media-meta">载入中…</span>
      </span>,
    )
  }
  return (
    <div className="md-media md-media-image-frame" {...imageDragProps(baseName(src), resolved)}>
      {external ? <Image className="md-media-image" src={resolved} alt={alt ?? src}
        {...imagePreviewTrigger}
        draggable={resolved.startsWith('data:') ? false : undefined}
        width={THUMB_WIDTH} height={THUMB_HEIGHT} style={{ objectFit: 'contain' }} preview={{ mask: '预览' }} /> :
        <WorkspaceImage sessionId={sessionId} path={src} src={resolved} mode="markdown" alt={alt ?? src}
          visible={image.visible} onVisibleChange={image.onVisibleChange} onError={image.onError} />}
    </div>
  )
}
