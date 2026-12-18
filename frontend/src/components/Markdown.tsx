import { useEffect, useState, type ReactNode } from 'react'
import { CheckOutlined, CopyOutlined } from '@ant-design/icons'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import rehypeRaw from 'rehype-raw'
import rehypeSanitize, { defaultSchema } from 'rehype-sanitize'
import MarkdownImage from './MarkdownImage'
import WorkspaceResourceContextMenu from './WorkspaceResourceContextMenu'
import { parseMarkdownTarget } from '../lib/markdownTarget'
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
function CodeBlock({ language, code }: CodeBlockProps) {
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
}

interface Props {
  content: string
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
function LocalHTMLMedia({ src, kind, sessionId }: { src: string; kind: 'audio' | 'video'; sessionId: string }) {
  const [dataUrl, setDataUrl] = useState('')
  const [failed, setFailed] = useState(false)
  // HTML <audio>/<video> 不经过 Markdown 链接组件，必须在这里也走同一套
  // file:// 与百分号编码解析，否则媒体路径会把 %20 原样交给后端。
  const target = parseMarkdownTarget(src)
  const localPath = target.kind === 'path' ? target.value : src
  useEffect(() => {
    let active = true
    void backend.readWorkspaceBinary(sessionId, localPath).then((item) => { if (active) setDataUrl(item.dataUrl) })
      .catch(() => { if (active) setFailed(true) })
    return () => { active = false }
  }, [sessionId, localPath])
  if (failed) return <span className="md-media md-media-fallback">无法加载媒体：{localPath}</span>
  if (!dataUrl) return <span className="md-media md-media-fallback">媒体加载中：{localPath}</span>
  return kind === 'audio'
    ? <audio className="preview-audio" src={dataUrl} controls />
    : <video className="preview-video" src={dataUrl} controls />
}

/** Markdown 正文渲染器，支持安全 HTML、表格、代码高亮与路径引用打开。 */
export default function Markdown({ content, sessionId, onOpenPath }: Props) {
  const htmlSchema = {
    ...defaultSchema,
    tagNames: [...(defaultSchema.tagNames ?? []), 'audio', 'video', 'source', 'track'],
    attributes: {
      ...defaultSchema.attributes,
      audio: ['controls', 'preload'],
      video: ['controls', 'preload', 'width', 'height', 'poster'],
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
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        rehypePlugins={[rehypeRaw, [rehypeSanitize, htmlSchema]]}
        urlTransform={urlTransform}
        components={{
          audio({ src, children, ...props }) {
            const address = typeof src === 'string' ? src : ''
            if (!address) return <audio controls {...props}>{children}</audio>
            if (/^https?:/i.test(address)) return <audio controls src={address} {...props}>{children}</audio>
            return <LocalHTMLMedia src={address} kind="audio" sessionId={sessionId ?? ''} />
          },
          video({ src, children, ...props }) {
            const address = typeof src === 'string' ? src : ''
            if (!address) return <video controls {...props}>{children}</video>
            if (/^https?:/i.test(address)) return <video controls src={address} {...props}>{children}</video>
            return <LocalHTMLMedia src={address} kind="video" sessionId={sessionId ?? ''} />
          },

          // 行内代码**永远**保持原样：正文里的 `internal/wire/wire.go:22:2` 这类
          // 引用靠反引号包起来，把它们变成蓝色链接会同时破坏可复制性与语义。
          // 只有真正的 `[]()` / `![]()` 语法才参与路径解析。
          code({ className, children, node }) {
            const text = String(children ?? '').replace(/\n$/, '')
            // `c++` / `objective-c` / `f#` 这类语言名带非单词字符，`\w+` 会截断。
            const match = /language-([\w+#.-]+)/.exec(className ?? '')
            const isBlock = Boolean(node?.position) && (text.includes('\n') || Boolean(match))
            if (!isBlock) {
              return <code className={className}>{children}</code>
            }
            return <CodeBlock language={match?.[1] ?? ''} code={text} />
          },
          pre({ children }) {
            return <>{children as ReactNode}</>
          },
          // 图片是工作区相对路径：浏览器无法直接解析（会拿 webview 的 base URL 去猜，
          // 必然 404），必须回读成 data URL 再渲染。
          img({ src, alt }) {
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
          // 链接分三路：外链/页内锚点交给浏览器，工作区路径交给预览弹层。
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
            if (target.kind === 'external') {
              return (
                <a href={target.value} target="_blank" rel="noreferrer noopener">
                  {label}
                </a>
              )
            }
            if (target.kind === 'anchor') {
              return <span>{label}</span>
            }
            // 本地路径：绝不能让 WebView 自己导航（那会把整个应用页面换掉，
            // 用户看到的就是「点了没反应 / 或者白屏」）。
            const openable = Boolean(onOpenPath) && Boolean(target.value)
            const link = (
              <a
                href={raw}
                className={openable ? 'md-path-link' : undefined}
                onClick={(event) => {
                  event.preventDefault()
                  if (openable && onOpenPath) onOpenPath(target.value, target.line || undefined)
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
        {content}
      </ReactMarkdown>
    </div>
  )
}
