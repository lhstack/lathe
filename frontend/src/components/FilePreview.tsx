import { memo, useEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Button, Image, Modal, Spin } from 'antd'
import { CopyOutlined, DownloadOutlined, EditOutlined, ReloadOutlined, ZoomInOutlined } from '@ant-design/icons'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { previewKind } from '../lib/previewKind'
import { formatBytes } from '../types/chat'
import { backend, type BinaryContent, type FileContent } from '../api/backend'
import { actionError } from '../lib/errors'
import * as XLSX from '@e965/xlsx'
import * as mammoth from 'mammoth/mammoth.browser'
import * as pdfjs from 'pdfjs-dist'
import { highlightLines, languageForPath } from '../lib/highlight'
import WorkspaceResourceContextMenu from './WorkspaceResourceContextMenu'
import TextFileEditor, { type EditableTextFile } from './TextFileEditor'

interface Props {
  /** 要预览的工作区相对路径；为空表示关闭。 */
  path: string | null
  /** 起始行号（来自 `[x](a.go#L22)`）；0 表示从头显示。 */
  line?: number
  sessionId: string
  onClose: () => void
}

interface ViewProps {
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

function PreviewRequest({ sessionId, path, line, size, allowEdit, onSaveText, retry }: ViewProps & { retry: () => void }) {
  const [result, setResult] = useState<BinaryContent | FileContent>()
  const [error, setError] = useState('')
  const media = previewKind(path) !== 'text'
  const tooLarge = media && size !== undefined && size > 24 * 1024 * 1024
  useEffect(() => {
    if (tooLarge) return
    let active = true
    // 连按方向键时跳过中间文件，尤其避免传输多份大图的 base64。
    const timer = window.setTimeout(async () => {
      try {
        const item = media ? await backend.readWorkspaceBinary(sessionId, path)
          : await backend.readWorkspaceFile(sessionId, path)
        if (active) setResult(item)
      } catch (err) {
        if (active) setError(actionError('打开预览失败', err))
      }
    }, 70)
    return () => {
      active = false
      window.clearTimeout(timer)
    }
  }, [sessionId, path, media, tooLarge])

  if (tooLarge || (result && 'dataUrl' in result && result.truncated)) {
    return <div className="preview-unsupported">文件超过 24 MB 预览上限，无法完整显示。</div>
  }
  if (error) return (
    <div className="preview-unsupported" role="alert">
      <p>{error}</p>
      <Button size="small" icon={<ReloadOutlined />} onClick={retry}>重试</Button>
    </div>
  )
  if (!result) return <div className="preview-loading"><Spin /></div>
  if (!result.size && 'dataUrl' in result) return <div className="preview-unsupported">空文件</div>
  return 'dataUrl' in result
    ? <WorkspaceResourceContextMenu sessionId={sessionId} path={path}><PreviewBody item={result} /></WorkspaceResourceContextMenu>
    : <WorkspaceResourceContextMenu sessionId={sessionId} path={path}><TextBody file={result} line={line} allowEdit={allowEdit} onSaveText={onSaveText} /></WorkspaceResourceContextMenu>
}

/** 按 MIME 选择预览元素：图片、视频、音频、PDF，其余一律给说明。 */
function PreviewBody({ item }: { item: BinaryContent }) {
  const [failed, setFailed] = useState(false)
  const [dimensions, setDimensions] = useState('')
  const [zoomed, setZoomed] = useState(false)
  const fail = () => setFailed(true)
  if (failed) return <div className="preview-unsupported">无法解码此文件，文件可能已损坏或当前系统不支持该格式。</div>
  if (item.mimeType.startsWith('image/')) {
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
  if (item.mimeType.startsWith('video/')) {
    return <video className="preview-video" src={item.dataUrl} controls onError={fail} />
  }
  if (item.mimeType.startsWith('audio/')) {
    return <audio className="preview-audio" src={item.dataUrl} controls onError={fail} />
  }
  if (item.mimeType === 'application/pdf') {
    return <PDFView item={item} />
  }
  if (previewKind(item.path) === 'spreadsheet') return <SpreadsheetView item={item} />
  // 不做 MIME 白名单，但无法渲染的类型必须说清楚，而不是给一块空白。
  if (previewKind(item.path) === 'document') return <DocxView item={item} />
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
  item: import('../api/backend').FileSystemPreview
  onSaveText?: (path: string, content: string, expectedRevision: string) => Promise<string>
}) {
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
function TextBody({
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
            img: ({ alt, src }) => <span>[图片：{alt || src}]</span>,
            a: ({ children, href }) => <span title={href}>{children || href}</span>,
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

/**
 * 工作区文件预览弹层。
 *
 * 分两条读取路径，不是二选一：
 *   - 媒体类（图片/视频/音频/PDF）走 ReadWorkspaceBinary 拿 data URL；
 *   - 其余（源码/文本）走 ReadWorkspaceFile 拿文本。
 *
 * 为什么不用 MIME 判断选路：扩展名可靠、且文本接口对二进制只返回空内容，
 * 拿它当唯一入口会把「看一眼图片」变成一块空白。
 *
 * 必须挂在 Drawer 之外：Drawer 关闭时不会挂载子节点，
 * 放在里面会让「点击正文路径」永远打不开（真实报障）。
 */
export default function FilePreview({ path, line, sessionId, onClose }: Props) {
  const { message } = AntApp.useApp()
  const download = async () => {
    if (!path) return
    try {
      const binary = previewKind(path) !== 'text'
      const item = binary ? await backend.readWorkspaceBinary(sessionId, path) : await backend.readWorkspaceFile(sessionId, path)
      const blob = binary && 'dataUrl' in item
        ? await (await fetch(item.dataUrl)).blob()
        : new Blob([('content' in item ? item.content : '')], { type: 'application/octet-stream' })
      const url = URL.createObjectURL(blob)
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = path.split(/[\\/]/).pop() || 'download'
      anchor.click()
      window.setTimeout(() => URL.revokeObjectURL(url), 1000)
    } catch (err) { message.error(actionError('下载失败', err)) }
  }
  return (
    <Modal
      open={Boolean(path)}
      width={860}
      title={
        <div className="preview-modal-title">
          <span className="preview-modal-path" title={path ?? ''}>{path ?? ''}</span>
          <Button size="small" icon={<DownloadOutlined />} onClick={() => void download()}>下载</Button>
        </div>
      }
      footer={null}
      onCancel={onClose}
      styles={{ body: { minWidth: 0, maxWidth: '100%', overflow: 'hidden' } }}
    >
      {path && <FileContentView
        path={path}
        line={line}
        sessionId={sessionId}
        allowEdit={!/^(?:[a-z]:[\\/]|[\\/]{1,2})/i.test(path)}
        onSaveText={(filePath, content, revision) => backend.saveWorkspaceText(sessionId, filePath, content, revision)}
      />}
    </Modal>
  )
}
