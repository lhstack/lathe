import { useEffect, useMemo, useState, type ReactElement } from 'react'
import { App as AntApp, Image } from 'antd'
import { SoundOutlined, VideoCameraOutlined } from '@ant-design/icons'
import { backend } from '../api/backend'
import { imageDragProps } from '../lib/attachmentDrop'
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

/**
 * 已回读图片的缓存，键是「会话 id + 路径」。
 *
 * 必须有它：流式输出期间正文每 16ms 重渲染一次，Markdown 重新解析会让
 * 图片节点反复卸载重挂，每次重挂都重新走一遍 ReadWorkspaceBinary——
 * 图片于是不断从「有」变成「载入中」再变回来，滚动时尤其明显。
 * 缓存只活在页面内存里，刷新即失效，不影响「文件改了要看新内容」。
 */
const dataURLCache = new Map<string, string>()
/** 失败结果也缓存：同一个不存在的路径不必每次滚动都重试一遍。 */
const failureCache = new Map<string, string>()

/** 上限：一张 24 MiB 的图 base64 后有 32 MiB，不能无限攒。 */
const maxCachedImages = 40

/** cacheKey 组合会话与路径：不同会话的同名路径是不同文件。 */
function cacheKey(sessionId: string, src: string): string {
  return `${sessionId}\u0000${src}`
}

/** remember 写入缓存，超出上限时丢弃最早的一条。 */
function remember(cache: Map<string, string>, key: string, value: string): void {
  cache.set(key, value)
  if (cache.size > maxCachedImages) {
    const oldest = cache.keys().next()
    if (!oldest.done) cache.delete(oldest.value)
  }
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
  const key = cacheKey(sessionId, src)
  const kind = mediaKindOf(src)
  const label = alt?.trim() || baseName(src)
  const { message } = AntApp.useApp()

  const withResourceMenu = (node: ReactElement) => /^(https?:|data:|blob:)/i.test(src.trim())
    ? node
        : <WorkspaceResourceContextMenu sessionId={sessionId} path={src} imageDataUrl={kind === 'image' ? resolved : undefined}>{node}</WorkspaceResourceContextMenu>

  const [resolved, setResolved] = useState(() => {
    if (isExternalURL(src)) return src
    return dataURLCache.get(key) ?? ''
  })
  const [failed, setFailed] = useState(() => failureCache.get(key) ?? '')

  useEffect(() => {
    // 只有图片需要回读；视频/音频在正文里只放占位块。
    if (kind !== 'image') return
    // 外链与 data URL 直接可用，不必回读。
    if (isExternalURL(src)) {
      setResolved(src)
      setFailed('')
      return
    }
    // 命中缓存直接渲染，不发请求、也不闪「载入中」。
    const cached = dataURLCache.get(key)
    if (cached) {
      setResolved(cached)
      setFailed('')
      return
    }
    const known = failureCache.get(key)
    if (known) {
      setFailed(known)
      return
    }

    let cancelled = false
    setResolved('')
    setFailed('')
    backend
      .readWorkspaceBinary(sessionId, src)
      .then((item) => {
        if (item.truncated) throw new Error('图片超出内联预览上限，请下载查看')
        remember(dataURLCache, key, item.dataUrl)
        if (!cancelled) setResolved(item.dataUrl)
      })
      .catch((err: unknown) => {
        const text = err instanceof Error ? err.message : String(err)
        remember(failureCache, key, text)
        if (cancelled) return
        // 错误文案直接展示在图位里：破图图标说不清是路径错还是文件没了。
        setFailed(text)
      })
    return () => {
      cancelled = true
    }
  }, [key, kind, sessionId, src])

  // antd 的预览层是按图片列表组织的，这里只放一张；
  // src 变化时重建，否则预览层会留在旧图上。
  const previewItems = useMemo(() => [resolved], [resolved])

  if (kind === 'image' && failed) {
    return withResourceMenu(
      <span className="md-media md-media-fallback" title={failed}>
        图片无法显示：{src}
      </span>,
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
  const image = (
    <div className="md-media md-media-image-frame" {...imageDragProps(baseName(src), resolved)}>
      <Image
        className="md-media-image"
        draggable={resolved.startsWith('data:') ? false : undefined}
        src={previewItems[0]}
        alt={alt ?? src}
        width={THUMB_WIDTH}
        height={THUMB_HEIGHT}
        style={{ objectFit: 'contain' }}
        // 缩略图与大图预览层分别包裹，预览层渲染在 Portal 内。
        preview={{
          mask: '预览',
          src: previewItems[0],
          imageRender: (previewImage) => withResourceMenu(previewImage as ReactElement),
        }}
      />
    </div>
  )
  return withResourceMenu(image)
}