import { isValidElement, memo, useEffect, useRef, useState, type ReactNode } from 'react'
import { createContext, useContext, useMemo } from 'react'
import { Equation, mathMarkdown } from './MathText'
import { CheckOutlined, CopyOutlined } from '@ant-design/icons'
import ReactMarkdown, { type Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import rehypeRaw from 'rehype-raw'
import rehypeSanitize, { defaultSchema } from 'rehype-sanitize'
import MarkdownImage from './MarkdownImage'
import WebLink from './WebLink'
import WorkspaceResourceContextMenu from './WorkspaceResourceContextMenu'
import { normalizeLinkTargets, parseMarkdownTarget } from '../lib/markdownTarget'
import { renderCitations } from '../lib/citations'
import type { SearchRecord } from '../api/events'
import { highlightToHtml } from '../lib/highlight'
import { backend } from '../api/backend'

interface CodeBlockProps {
  language: string
  code: string
}

/** 子节点是否为空（`[]()` 这种空方括号写法会渲染成空节点）。 */
function hasVisibleText(children: ReactNode): boolean {
  if (children === null || children === undefined || children === false) return false
  if (typeof children === 'string') return children.trim() !== ''
  if (Array.isArray(children)) return children.some(hasVisibleText)
  return true
}

/** 代码块：语言标签 + 高亮 + 复制。 */
const CodeBlock = memo(function CodeBlock({ language, code }: CodeBlockProps) {
  const [copied, setCopied] = useState(false)
  const label = language || 'text'
  // 高亮统一走 lib/highlight：整包语言，标记写 `Go` / `language-go` 都能认。
  const highlighted = highlightToHtml(code, language)

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(code)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1500)
    } catch {
      // 剪贴板不可用时保持原状，不伪造成功。
      setCopied(false)
    }
  }

  return (
    <div className="code-block">
      <div className="code-block-head">
        <span>{label}</span>
        <button type="button" onClick={handleCopy}>
          {copied ? <CheckOutlined /> : <CopyOutlined />} {copied ? '已复制' : '复制'}
        </button>
      </div>
      <pre>
        <code
          className={`hljs language-${label}`}
          // 高亮结果是本地的 highlight.js 输出，来源为模型文本。
          dangerouslySetInnerHTML={{ __html: highlighted }}
        />
      </pre>
    </div>
  )
})

const Equations = createContext<ReturnType<typeof mathMarkdown>['formulas']>(new Map())

// react-markdown 会把渲染函数当作组件类型。退出跟随或流式追加时若重建 pre/code，
// WebKit 会在旧代码块被移除的瞬间截短外层 scrollTop，导致上滚一次跳过整块代码。
const codeRenderers: Components = {
  pre({ children }) {
    return <>{children}</>
  },
  // 行内代码保持原样，只有真正的链接语法才参与路径解析。
  code({ className, children, node }) {
    const text = String(children ?? '').replace(/\n$/, '')
    const equation = useContext(Equations).get(text)
    if (equation) return <Equation value={equation} />
    // `c++` / `objective-c` / `f#` 这类语言名带非单词字符，`\w+` 会截断。
    const match = /language-([\w+#.-]+)/.exec(className ?? '')
    const isBlock = Boolean(node?.position) && (text.includes('\n') || Boolean(match))
    if (!isBlock) return <code className={className}>{children}</code>
    return <CodeBlock language={match?.[1] ?? ''} code={text} />
  },
}

interface Props {
  content: string
  /** 主控没有工作区，不解析内嵌 HTML 或加载模型指定的媒体。 */
  textOnly?: boolean
  searches?: SearchRecord[]
  /** 会话 id：路径引用与图片都要靠它读取工作区文件。 */
  sessionId?: string
  /** 点击正文里的路径引用时触发；未提供时路径只是普通文本。 */
  onOpenPath?: (path: string, line?: number) => void
}

/**
 * URL 过滤器：放过本地路径，拦住真正的危险协议。
 *
 * react-markdown 默认的 `defaultUrlTransform` 会把 `D:/a/b.png` 清空：
 * 它按「第一个冒号前的东西」判协议，于是盘符 `D` 被当成未知协议，
 * 结果是**盘符绝对路径全变成空字符串**（图片不显示、链接点不开）。
 * 这里自己判：允许 http(s)/data/blob/file 与一切没有危险协议的本地路径。
 */
function urlTransform(url: string): string {
  const value = url.trim()
  if (!value) return ''
  // 拦住可执行/可注入协议（大小写不敏感）。
  if (/^(javascript|vbscript):/i.test(value)) return ''
  // 其余一律放行：file:/// 与盘符路径需要保留原样，
  // 后续由 parseMarkdownTarget 决定是交给浏览器还是预览弹层。
  return value
}
interface MediaSource {
  src: string
  type?: string
}

function mediaSourcesFrom(children: ReactNode): MediaSource[] {
  if (Array.isArray(children)) return children.flatMap(mediaSourcesFrom)
  if (!isValidElement<{ src?: unknown; type?: unknown; children?: ReactNode }>(children)) return []
  if (children.type === 'source') {
    const src = typeof children.props.src === 'string' ? children.props.src : ''
    if (!src) return []
    return [{ src, type: typeof children.props.type === 'string' ? children.props.type : undefined }]
  }
  return mediaSourcesFrom(children.props.children)
}

function mediaSourcesFromNode(value: unknown): MediaSource[] {
  if (!value || typeof value !== 'object') return []
  const node = value as { tagName?: unknown; properties?: Record<string, unknown>; children?: unknown[] }
  if (node.tagName === 'source') {
    const src = typeof node.properties?.src === 'string' ? node.properties.src : ''
    if (!src) return []
    return [{ src, type: typeof node.properties?.type === 'string' ? node.properties.type : undefined }]
  }
  return Array.isArray(node.children) ? node.children.flatMap(mediaSourcesFromNode) : []
}

function mediaSources(children: ReactNode, node: unknown): MediaSource[] {
  const rendered = mediaSourcesFrom(children)
  if (rendered.length) return rendered
  return mediaSourcesFromNode(node)
}

interface HTMLMediaProps {
  autoPlay?: boolean
  controls?: boolean
  loop?: boolean
  muted?: boolean
  preload?: string
}

interface HTMLVideoProps extends HTMLMediaProps {
  height?: number | string
  poster?: string
  playsInline?: boolean
  width?: number | string
}

function validPreload(value?: string): HTMLMediaProps['preload'] {
  return value === 'none' || value === 'metadata' || value === 'auto' ? value : undefined
}

function mediaDimension(value?: number | string): number | undefined {
  if (value === undefined || value === '') return undefined
  const dimension = typeof value === 'number' ? value : Number(value)
  return Number.isFinite(dimension) && dimension > 0 ? dimension : undefined
}

function LocalHTMLMedia({
  src,
  sources,
  kind,
  sessionId,
  autoPlay,
  controls = true,
  loop,
  muted,
  preload,
  height,
  poster,
  playsInline,
  width,
}: { src?: string; sources: MediaSource[]; kind: 'audio' | 'video'; sessionId: string } & HTMLVideoProps) {
  const [resolvedSources, setResolvedSources] = useState<MediaSource[]>([])
  const [failed, setFailed] = useState('')
  const mediaRef = useRef<HTMLMediaElement | null>(null)
  const targets = src ? [{ src }] : sources
  useEffect(() => {
    let active = true
    setResolvedSources([])
    setFailed('')
    if (targets.length === 0) return () => { active = false }
    void Promise.all(targets.map(async (source) => {
      const target = parseMarkdownTarget(source.src)
      if (target.kind === 'external') return source
      const localPath = target.kind === 'path' ? target.value : source.src
      const binary = await backend.readWorkspaceBinary(sessionId, localPath)
      if (binary.truncated) throw new Error(`媒体文件超过 24 MiB 预览上限：${localPath}`)
      return { ...source, src: binary.dataUrl, type: source.type || binary.mimeType }
    })).then((resolved) => {
      if (active) setResolvedSources(resolved)
    }).catch((err: unknown) => {
      if (!active) return
      setFailed(err instanceof Error ? err.message : String(err))
    })
    return () => { active = false }
  }, [sessionId, targets.map((item) => `${item.src}\u0000${item.type ?? ''}`).join('\u0001')])

  useEffect(() => {
    if (resolvedSources.length) mediaRef.current?.load()
  }, [resolvedSources])

  if (failed) return <span className="md-media md-media-fallback">无法加载媒体：{failed}</span>
  if (!resolvedSources.length) return <span className="md-media md-media-fallback">媒体加载中：{targets.map((item) => item.src).join('、')}</span>
  const sourcesContent = resolvedSources.map((source) => <source key={source.src} src={source.src} type={source.type} />)
  return kind === 'audio'
    ? <audio ref={(element) => { mediaRef.current = element }} className="preview-audio" autoPlay={autoPlay} controls={controls} loop={loop} muted={muted} preload={preload} onError={() => setFailed('浏览器无法解码此音频格式')}>{sourcesContent}</audio>
    : <video ref={(element) => { mediaRef.current = element }} className="preview-video" autoPlay={autoPlay} controls={controls} height={height} loop={loop} muted={muted} playsInline={playsInline} poster={poster} preload={preload} width={width} onError={() => setFailed('浏览器无法解码此视频格式')}>{sourcesContent}</video>
}


/** Markdown 正文渲染器，支持安全 HTML、表格、代码高亮与路径引用打开。 */
function Markdown({ content, searches, sessionId, onOpenPath, textOnly }: Props) {
  const math = useMemo(() => mathMarkdown(content), [content])
  const htmlSchema = {
    ...defaultSchema,
    tagNames: [...(defaultSchema.tagNames ?? []), 'audio', 'video', 'source', 'track'],
    attributes: {
      ...defaultSchema.attributes,
      audio: ['src', 'controls', 'preload', 'autoPlay', 'loop', 'muted'],
      video: ['src', 'controls', 'preload', 'autoPlay', 'loop', 'muted', 'playsInline', 'width', 'height', 'poster'],
      source: ['src', 'type'],
      track: ['src', 'kind', 'srclang', 'label', 'default'],
    },
    protocols: {
      ...defaultSchema.protocols,
      // rehype-sanitize 默认会清掉 file:/// 链接的 href，结果是文本看起来像链接，
      // 但组件拿不到地址，点击自然不会触发预览。file 只作为只读预览入口，
      // 最终路径仍由后端的 resolvePreview 校验并限制为普通文件。
      href: [...(defaultSchema.protocols?.href ?? []), 'file'],
      src: [...(defaultSchema.protocols?.src ?? []), 'file'],
    }
  }
  return (
    <div className="md-body">
      <Equations.Provider value={math.formulas}>
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        skipHtml={textOnly}
        rehypePlugins={textOnly ? [[renderCitations, searches]] : [rehypeRaw, normalizeLinkTargets, [renderCitations, searches], [rehypeSanitize, htmlSchema]]}
        urlTransform={urlTransform}
        components={{
          ...codeRenderers,
          audio({ src, children, node, autoPlay, controls, loop, muted, preload }) {
            const address = typeof src === 'string' ? src : ''
            const sources = mediaSources(children, node)
            const mediaProps: HTMLMediaProps = { autoPlay, controls: controls ?? true, loop, muted, preload: validPreload(preload) }
            if (!address && sources.length === 0) return <audio {...mediaProps} />
            const directIsExternal = /^https?:/i.test(address)
            if (directIsExternal) return <audio {...mediaProps} src={address} />
            if (address || sources.some((source) => !/^https?:/i.test(source.src))) {
              return <LocalHTMLMedia {...mediaProps} src={address || undefined} sources={sources} kind="audio" sessionId={sessionId ?? ''} />
            }
            return <audio {...mediaProps}>{sources.map((source) => <source key={source.src} src={source.src} type={source.type} />)}</audio>
          },
          video({ src, children, node, autoPlay, controls, height, loop, muted, playsInline, poster, preload, width }) {
            const address = typeof src === 'string' ? src : ''
            const sources = mediaSources(children, node)
            const mediaProps: HTMLVideoProps = { autoPlay, controls: controls ?? true, height: mediaDimension(height), loop, muted, playsInline, poster, preload: validPreload(preload), width: mediaDimension(width) }
            if (!address && sources.length === 0) return <video {...mediaProps} />
            const directIsExternal = /^https?:/i.test(address)
            if (directIsExternal) return <video {...mediaProps} src={address} />
            if (address || sources.some((source) => !/^https?:/i.test(source.src))) {
              return <LocalHTMLMedia {...mediaProps} src={address || undefined} sources={sources} kind="video" sessionId={sessionId ?? ''} />
            }
            return <video {...mediaProps}>{sources.map((source) => <source key={source.src} src={source.src} type={source.type} />)}</video>
          },
          // 图片是工作区相对路径：浏览器无法直接解析（会拿 webview 的 base URL 去猜，
          // 必然 404），必须回读成 data URL 再渲染。
          img({ src, alt }) {
            if (textOnly) return <span>{alt || '［图片］'}</span>
            const address = typeof src === 'string' ? src : ''
            if (!address) return null
            // 外链、file:/// 与盘符路径统一走解析器：解析器负责剥前缀 / 拆行号。
            const target = parseMarkdownTarget(address)
            if (target.kind === 'external') {
              // 外链也走同一个预览层，**不**开浏览器窗口：
              // 正文里的图片点击就应当就地放大，而不是把用户拽出应用。
              // 无会话上下文时（例如只读轨迹）外链直接从 src 渲染。
              return (
                <MarkdownImage
                  src={target.value}
                  alt={alt}
                  sessionId={sessionId ?? ''}
                  onOpen={onOpenPath ? (path) => onOpenPath(path) : undefined}
                />
              )
            }
            if (!sessionId || !target.value) {
              return <span className="md-media md-media-fallback">图片无法显示：{address}</span>
            }
            return (
              <MarkdownImage
                src={target.value}
                alt={alt}
                sessionId={sessionId}
                onOpen={onOpenPath ? (path) => onOpenPath(path) : undefined}
              />
            )
          },
          // 网页交给系统浏览器或新标签页，工作区路径留在应用内预览。
          a({ href, children }) {
            const raw = typeof href === 'string' ? href : ''
            const target = parseMarkdownTarget(raw)
            // `[文本](地址)` 的方括号为空时，渲染结果是**看不见的**：
            // 正文里就剩一个孤零零的「链接：」而链接本身消失（用户实测报障）。
            // 链接必须有可点区域，这里回落成地址本身作为标签；
            // 连地址都是空的（`[]()`）就没有任何可展示内容，直接不给节点。
            const hasLabel = hasVisibleText(children)
            const fallbackLabel = target.value || raw
            if (!hasLabel && !fallbackLabel) return null
            const label = hasLabel ? children : fallbackLabel
            if (target.kind === 'external') return <WebLink href={target.value}>{label}</WebLink>
            if (target.kind === 'anchor' || !target.value || !onOpenPath || /^(mailto|tel|irc|ircs|xmpp):/i.test(raw)) {
              return <span>{label}</span>
            }
            // 本地引用由会话选择预览或在系统中定位，不能导航 WebView。
            const link = (
              <a
                href={raw}
                className="md-path-link"
                onAuxClick={(event) => event.preventDefault()}
                onClick={(event) => {
                  event.preventDefault()
                  onOpenPath(target.value, target.line || undefined)
                }}
              >
                {label}
              </a>
            )
            return sessionId
              ? <WorkspaceResourceContextMenu sessionId={sessionId} path={target.value}>{link}</WorkspaceResourceContextMenu>
              : link
          },
        }}
      >
        {math.text}
      </ReactMarkdown>
      </Equations.Provider>
    </div>
  )
}

export default memo(Markdown)
