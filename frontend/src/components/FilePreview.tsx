import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Button, Image, Modal, Spin } from 'antd'
import { CopyOutlined, DownloadOutlined, EditOutlined, ReloadOutlined, ZoomInOutlined } from '@ant-design/icons'
import ReactMarkdown, { type Components } from 'react-markdown'
import { renderMermaid } from './MarkdownCodeBlock'
import WebLink from './WebLink'
import remarkGfm from 'remark-gfm'
import { isStreamingMedia, previewKind } from '../lib/previewKind'
import { formatBytes } from '../types/chat'
import { backend, type BinaryContent, type FileContent, type MediaPreview } from '../api/backend'
import { actionError } from '../lib/errors'
import * as XLSX from '@e965/xlsx'
import * as mammoth from 'mammoth/mammoth.browser'
import * as pdfjs from 'pdfjs-dist'
import { highlightLines, languageForPath } from '../lib/highlight'
import WorkspaceResourceContextMenu from './WorkspaceResourceContextMenu'
import TextFileEditor, { type EditableTextFile } from './TextFileEditor'
import { previewDownload, useDownload } from './DownloadProvider'

export type WorkspacePreview = FileContent | BinaryContent | MediaPreview

const previewPre: Components['pre'] = ({ node, ...props }) => renderMermaid(node) ?? <pre {...props} />

function previewLimitMB(path: string) {
  return isStreamingMedia(path) ? 200 : 24
}

function readPreview(sessionId: string, path: string) {
  if (isStreamingMedia(path)) return backend.openMediaPreview({ scope: 'workspace', sessionId, path })
  return previewKind(path) === 'text'
    ? backend.readWorkspaceFile(sessionId, path)
    : backend.readWorkspaceBinary(sessionId, path)
}

function binaryViewKind(item: BinaryContent | MediaPreview) {
  if (item.mimeType.startsWith('image/')) return 'image'
  if (item.mimeType.startsWith('video/')) return 'video'
  if (item.mimeType.startsWith('audio/')) return 'audio'
  if (item.mimeType === 'application/pdf') return 'pdf'
  const kind = previewKind(item.path)
  return kind === 'spreadsheet' || kind === 'document' ? kind : null
}

/** 仅用于桌面正文链接。返回 null 表示应定位文件；可预览时直接复用本次读取。 */
export async function desktopLinkPreview(sessionId: string, path: string, size: number): Promise<WorkspacePreview | null> {
  // 安装包、压缩包无需试读；未知后缀和无后缀文件仍按实际内容判断。
  if (/\.(?:dmg|pkg|exe|msi|msix|deb|rpm|apk|appimage|iso|zip|rar|7z|tar|gz|tgz|xz|bz2|zst|jar)$/i.test(path)) return null
  if (previewKind(path) !== 'text' && (size === 0 || size > previewLimitMB(path) * 1024 * 1024)) return null
  const item = await readPreview(sessionId, path)
  if ('binary' in item) return item.binary ? null : item
  if ('streamUrl' in item) return item
  return item.size && !item.truncated && binaryViewKind(item) ? item : null
}

interface Props {
  initial?: WorkspacePreview
  /** 要预览的工作区相对路径；为空表示关闭。 */
  path: string | null
  /** 起始行号（来自 `[x](a.go#L22)`）；0 表示从头显示。 */
  line?: number
  sessionId: string
  onClose: () => void
}

interface ViewProps {
  initial?: WorkspacePreview
  sessionId: string
  path: string
  line?: number
  size?: number
  allowEdit?: boolean
  onSaveText?: (path: string, content: string, expectedRevision: string) => Promise<string>
}

/** 抽屉与正文链接共用预览。按路径读取，不依赖父组件的 onClose 等临时回调。 */
export const FileContentView = memo(function FileContentView(props: ViewProps) {
  const [attempt, setAttempt] = useState(0)
  return (
    <PreviewRequest
      key={JSON.stringify([props.sessionId, props.path, attempt])}
      {...props}
      retry={() => setAttempt(attempt + 1)}
    />
  )
})

function PreviewRequest({ sessionId, path, line, size, initial, allowEdit, onSaveText, retry }: ViewProps & { retry: () => void }) {
  const [loaded, setLoaded] = useState<WorkspacePreview>()
  const result = initial ?? loaded
  const [error, setError] = useState('')
  const limit = previewLimitMB(path)
  const tooLarge = previewKind(path) !== 'text' && size !== undefined && size > limit * 1024 * 1024
  useEffect(() => {
    if (initial || tooLarge) return
    let active = true
    // 连按方向键时跳过中间文件，尤其避免传输多份大图的 base64。
    const timer = window.setTimeout(async () => {
      try {
        const item = await readPreview(sessionId, path)
        if (active) setLoaded(item)
      } catch (err) {
        if (active) setError(actionError('打开预览失败', err))
      }
    }, 70)
    return () => {
      active = false
      window.clearTimeout(timer)
    }
  }, [sessionId, path, initial, tooLarge])

  if (tooLarge || (result && 'dataUrl' in result && result.truncated)) {
    return <div className="preview-unsupported">文件超过 {limit} MB 预览上限，无法完整显示。</div>
  }
  if (error) return (
    <div className="preview-unsupported" role="alert">
      <p>{error}</p>
      <Button size="small" icon={<ReloadOutlined />} onClick={retry}>重试</Button>
    </div>
  )
  if (!result) return <div className="preview-loading"><Spin /></div>
  if (!result.size && 'dataUrl' in result) return <div className="preview-unsupported">空文件</div>
  return 'dataUrl' in result || 'streamUrl' in result
    ? <WorkspaceResourceContextMenu sessionId={sessionId} path={path}><PreviewBody item={result} /></WorkspaceResourceContextMenu>
    : <WorkspaceResourceContextMenu sessionId={sessionId} path={path}><TextBody file={result} line={line} allowEdit={allowEdit} onSaveText={onSaveText} /></WorkspaceResourceContextMenu>
}

// WebView 可能在节点离开 DOM 后仍然播放。ref 在卸载时同步释放本次预览，
// 不依赖关闭动画、异步 effect 或全局查询，不干扰其它播放器。
function PreviewPlayer({ kind, src, onError }: {
  kind: 'audio' | 'video'; src: string; onError: () => void
}) {
  const current = useRef<HTMLMediaElement | null>(null)
  const attach = useCallback((element: HTMLMediaElement | null) => {
    const previous = current.current
    if (previous && previous !== element) {
      previous.pause()
      previous.removeAttribute('src')
      previous.load()
    }
    current.current = element
  }, [])
  const Player = kind
  return <Player key={src} ref={attach} className={`preview-${kind}`} src={src} preload="metadata" controls onError={onError} />
}

/** 按 MIME 选择预览元素：图片、视频、音频、PDF，其余一律给说明。 */
export function PreviewBody({ item, kind = binaryViewKind(item) }: {
  item: BinaryContent | MediaPreview
  kind?: ReturnType<typeof binaryViewKind>
}) {
  const [failed, setFailed] = useState(false)
  const [dimensions, setDimensions] = useState('')
  const [zoomed, setZoomed] = useState(false)
  const fail = () => setFailed(true)
  if (failed) return <div className="preview-unsupported">无法解码此文件，文件可能已损坏或当前系统不支持该格式。</div>
  if (kind === 'video' || kind === 'audio') {
    const src = 'streamUrl' in item ? item.streamUrl : item.dataUrl
    return <PreviewPlayer kind={kind} src={src} onError={fail} />
  }
  if ('streamUrl' in item) return <div className="preview-unsupported">不支持的音视频格式。</div>
  if (kind === 'image') {
    return (
      <div className="preview-picture">
        <div className="preview-canvas">
          <Image className="preview-image" src={item.dataUrl} alt={item.path} onError={fail}
            onLoad={({ target }) => {
              // antd 会把事件监听器挂在外层容器，实际尺寸来自原生图片。
              if (target instanceof HTMLImageElement) setDimensions(`${target.naturalWidth} × ${target.naturalHeight}`)
            }}
            preview={{ mask: false, visible: zoomed, onVisibleChange: setZoomed, zIndex: 1200 }} />
        </div>
        <div className="preview-actions">
          <span>{dimensions}</span>
          <Button type="text" size="small" icon={<ZoomInOutlined />} onClick={() => setZoomed(true)}>查看大图</Button>
        </div>
      </div>
    )
  }
  if (kind === 'pdf') {
    return <PDFView item={item} />
  }
  if (kind === 'spreadsheet') return <SpreadsheetView item={item} />
  // 不做 MIME 白名单，但无法渲染的类型必须说清楚，而不是给一块空白。
  if (kind === 'document') return <DocxView item={item} />
  return (
    <div className="preview-unsupported">
      这个类型（{item.mimeType}）无法在窗口内预览。文件大小 {formatBytes(item.size)}。
    </div>

  )
}
export function FileSystemPreviewView({
  item,
  onSaveText,
}: {
  item: import('../api/backend').FileSystemPreview | MediaPreview
  onSaveText?: (path: string, content: string, expectedRevision: string) => Promise<string>
}) {
  if ('streamUrl' in item) return <PreviewBody item={item} />
  if (item.dataUrl) {
    return <PreviewBody item={{ path: item.path, dataUrl: item.dataUrl, mimeType: item.mimeType, size: item.size, truncated: item.truncated }} />
  }
  if (item.binary) return <div className="preview-unsupported">该二进制文件暂不支持预览。</div>
  return <TextBody file={{ path: item.path, content: item.content, size: item.size, language: '', revision: item.revision, editable: item.editable, totalLines: item.totalLines, binary: false, truncated: item.truncated }} allowEdit onSaveText={onSaveText} />
}

function SpreadsheetView({ item }: { item: BinaryContent }) {
  const sheets = useMemo(() => {
    try {
      const base64 = item.dataUrl.slice(item.dataUrl.indexOf(',') + 1)
      const bytes = Uint8Array.from(atob(base64), (char) => char.charCodeAt(0))
      const workbook = XLSX.read(bytes, { type: 'array' })
      return workbook.SheetNames.map((name) => ({
        name,
        rows: XLSX.utils.sheet_to_json<unknown[]>(workbook.Sheets[name], { header: 1, defval: '' }),
      }))
    } catch {
      return []
    }
  }, [item])
  if (!sheets.length) return <div className="preview-unsupported">无法解析此表格文件。</div>
  return <div className="spreadsheet-preview">{sheets.map((sheet) => (
    <section key={sheet.name}>
      <h3>{sheet.name}</h3>
      <div className="spreadsheet-scroll"><table><tbody>{sheet.rows.map((row, index) => (
        <tr key={index}>{row.map((cell, column) => <td key={column}>{String(cell ?? '')}</td>)}</tr>
      ))}</tbody></table></div>
    </section>
  ))}</div>
}

// PDF.js 绘制到 canvas，避免 Windows WebView 的内嵌 PDF iframe 显示空白。
function PDFView({ item }: { item: BinaryContent }) {
  const host = useRef<HTMLDivElement>(null)
  const [error, setError] = useState('')
  useEffect(() => {
    let active = true
    const raw = atob(item.dataUrl.slice(item.dataUrl.indexOf(',') + 1))
    const bytes = Uint8Array.from(raw, (char) => char.charCodeAt(0))
    pdfjs.GlobalWorkerOptions.workerSrc = new URL('pdfjs-dist/build/pdf.worker.min.mjs', import.meta.url).toString()
    void pdfjs.getDocument({ data: bytes }).promise.then(async (doc) => {
      const target = host.current
      if (!active || !target) return
      target.replaceChildren()
      for (let pageNo = 1; pageNo <= doc.numPages; pageNo += 1) {
        const page = await doc.getPage(pageNo)
        if (!active) return
        const viewport = page.getViewport({ scale: Math.min(1.4, (target.clientWidth || 800) / page.getViewport({ scale: 1 }).width) })
        const canvas = document.createElement('canvas')
        canvas.className = 'pdf-page'
        canvas.width = viewport.width
        canvas.height = viewport.height
        target.append(canvas)
        await page.render({ canvas, canvasContext: canvas.getContext('2d')!, viewport }).promise
      }
    }).catch((err: unknown) => { if (active) setError(err instanceof Error ? err.message : String(err)) })
    return () => { active = false }
  }, [item])
  return error ? <div className="preview-unsupported">PDF 解析失败：{error}</div> : <div className="pdf-preview" ref={host} />
}

function DocxView({ item }: { item: BinaryContent }) {
  const [text, setText] = useState('')
  const [error, setError] = useState('')
  useEffect(() => {
    let active = true
    const raw = atob(item.dataUrl.slice(item.dataUrl.indexOf(',') + 1))
    const arrayBuffer = Uint8Array.from(raw, (char) => char.charCodeAt(0)).buffer
    void mammoth.extractRawText({ arrayBuffer }).then((result) => { if (active) setText(result.value) })
      .catch((err: unknown) => { if (active) setError(err instanceof Error ? err.message : String(err)) })
    return () => { active = false }
  }, [item])
  if (error) return <div className="preview-unsupported">文档解析失败：{error}</div>
  return text ? <pre className="docx-preview">{text}</pre> : <div className="preview-loading"><Spin /></div>
}

/** 文本预览：左侧固定行号列 + 高亮正文，并为可安全写入的文本提供编辑入口。 */
export function TextBody({
  file,
  line,
  allowEdit = false,
  onSaveText,
}: {
  file: FileContent
  line?: number
  allowEdit?: boolean
  onSaveText?: (path: string, content: string, expectedRevision: string) => Promise<string>
}) {
  const { message } = AntApp.useApp()
  const [currentFile, setCurrentFile] = useState(file)
  const [editing, setEditing] = useState<EditableTextFile | null>(null)
  const [reading, setReading] = useState(/\.(md|markdown|mdown)$/i.test(file.path) && !line)
  const scrollRef = useRef<HTMLDivElement | null>(null)
  const targetRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    setCurrentFile(file)
    setReading(/\.(md|markdown|mdown)$/i.test(file.path) && !line)
  }, [file.path, file.revision, file.content, line])

  const lines = useMemo(() => {
    if (!currentFile.content) return [] as string[]
    const rows = currentFile.content.split('\n')
    if (rows.length > 1 && rows[rows.length - 1] === '') rows.pop()
    return rows
  }, [currentFile.content])

  const language = useMemo(
    () => languageForPath(currentFile.path) || currentFile.language || '',
    [currentFile.path, currentFile.language],
  )
  const highlighted = useMemo(
    () => reading || currentFile.binary ? [] : highlightLines(currentFile.content, language),
    [currentFile.content, currentFile.binary, language, reading],
  )

  useEffect(() => {
    const container = scrollRef.current
    const target = targetRef.current
    if (!container || !target || !line || line <= 0) return
    container.scrollTop = Math.max(0, target.offsetTop - container.clientHeight / 3)
  }, [currentFile.content, line, reading])

  if (currentFile.binary) {
    return <div className="preview-unsupported">此文件不是 UTF-8 文本，暂不支持预览（{formatBytes(currentFile.size)}）。</div>
  }

  const markdown = /\.(md|markdown|mdown)$/i.test(currentFile.path)
  const canEdit = currentFile.editable && allowEdit && Boolean(onSaveText)
  const openEditor = () => setEditing({ path: currentFile.path, content: currentFile.content, revision: currentFile.revision })
  const saveEditedText = async (path: string, content: string, expectedRevision: string) => {
    if (!onSaveText) throw new Error('当前入口不允许保存此文件')
    return onSaveText(path, content, expectedRevision)
  }

  return (
    <div className="preview-text">
      {currentFile.truncated ? (
        <div className="preview-note">文件较大，只显示了前面一部分（共 {formatBytes(currentFile.size)}）。</div>
      ) : null}
      <div className="preview-actions">
        <span>{currentFile.truncated ? '已加载' : '共'} {currentFile.totalLines} 行{language ? ` · ${language}` : ''}
          {!reading && line && line > 0 ? ` · 第 ${line} 行` : ''}</span>
        {markdown && <Button size="small" type="text" onClick={() => setReading(!reading)}>{reading ? '源码' : '阅读'}</Button>}
        {canEdit && <Button size="small" type="text" icon={<EditOutlined />} aria-label="编辑文本" onClick={openEditor}>编辑</Button>}
        <Button
          className="preview-copy-btn"
          size="small"
          type="text"
          icon={<CopyOutlined />}
          title={currentFile.truncated ? '复制已加载的片段' : '复制文本'}
          aria-label={currentFile.truncated ? '复制已加载的片段' : '复制文本'}
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(currentFile.content)
              message.success(currentFile.truncated ? '已复制已加载的部分' : '已复制文本')
            } catch (err) {
              message.error(actionError('复制失败', err))
            }
          }}
        />
      </div>
      {reading ? (
        <div className="md-body preview-markdown">
          <ReactMarkdown remarkPlugins={[remarkGfm]} components={{
            pre: previewPre,
            img: ({ alt, src }) => <span>[图片：{alt || src}]</span>,
            a: WebLink,
          }}>{currentFile.content}</ReactMarkdown>
        </div>
      ) : (
        <div className="preview-code hljs" ref={scrollRef}>
          {lines.map((text, index) => {
            const number = index + 1
            const focused = line === number
            return (
              <div key={number} ref={focused ? targetRef : undefined} className={`preview-code-line${focused ? ' focused' : ''}`}>
                <span className="preview-code-no">{number}</span>
                <code className="preview-code-text" dangerouslySetInnerHTML={{ __html: highlighted[index] || (!text ? '\u00a0' : '') }} />
              </div>
            )
          })}
        </div>
      )}
      <TextFileEditor
        file={editing}
        onClose={() => setEditing(null)}
        onSave={saveEditedText}
        onSaved={(content, revision) => {
          const size = new TextEncoder().encode(content).length
          const body = content.endsWith('\n') ? content.slice(0, -1) : content
          setCurrentFile((previous) => ({
            ...previous,
            content,
            revision,
            size,
            totalLines: content ? body.split('\n').length : 0,
            truncated: false,
          }))
        }}
      />
    </div>
  )
}

/** 只共享弹窗布局，附件与工作区各自负责读取和下载。 */
export function PreviewModal({ path, onClose, onDownload, children, width = 860 }: {
  path: string | null
  onClose: () => void
  onDownload?: () => void
  children: React.ReactNode
  width?: number
}) {
  // 关闭后 Modal 可能保留上一帧子树；媒体不能留到动画结束才卸载。
  if (!path) return null
  return (
    <Modal
      open
      centered
      width={width}
      title={
        <div className="preview-modal-title">
          <span className="preview-modal-path" title={path ?? ''}>{path ?? ''}</span>
          <Button size="small" icon={<DownloadOutlined />} disabled={!onDownload} onClick={onDownload}>下载</Button>
        </div>
      }
      footer={null}
      onCancel={onClose}
      styles={{ body: { minWidth: 0, maxWidth: '100%', overflow: 'hidden' } }}
    >
      {children}
    </Modal>
  )
}

/**
 * 工作区文件预览弹层。
 *
 * 分两条读取路径，不是二选一：
 *   - 音视频走分段预览地址；图片和文档走 ReadWorkspaceBinary 拿 data URL；
 *   - 其余（源码/文本）走 ReadWorkspaceFile 拿文本。
 *
 * 为什么不用 MIME 判断选路：扩展名可靠、且文本接口对二进制只返回空内容，
 * 拿它当唯一入口会把「看一眼图片」变成一块空白。
 *
 * 必须挂在 Drawer 之外：Drawer 关闭时不会挂载子节点，
 * 放在里面会让「点击正文路径」永远打不开（真实报障）。
 */
export default function FilePreview({ path, line, sessionId, initial, onClose }: Props) {
  const requestDownload = useDownload()
  const download = () => { if (path) requestDownload(previewDownload(sessionId, path)) }
  return (
    <PreviewModal path={path} onClose={onClose} onDownload={download}>
      {path && <FileContentView
        initial={initial}
        path={path}
        line={line}
        sessionId={sessionId}
        allowEdit={!/^(?:[a-z]:[\\/]|[\\/]{1,2})/i.test(path)}
        onSaveText={(filePath, content, revision) => backend.saveWorkspaceText(sessionId, filePath, content, revision)}
      />}
    </PreviewModal>
  )
}
