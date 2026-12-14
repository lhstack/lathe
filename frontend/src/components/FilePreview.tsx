import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Modal, Spin } from 'antd'
import { backend, type BinaryContent, type FileContent } from '../api/backend'
import { actionError } from '../lib/errors'
import { highlightLines, languageForPath } from '../lib/highlight'

interface Props {
  /** 要预览的工作区相对路径；为空表示关闭。 */
  path: string | null
  /** 起始行号（来自 `[x](a.go#L22)`）；0 表示从头显示。 */
  line?: number
  sessionId: string
  onClose: () => void
}

/** 按扩展名判断是不是该走二进制预览（媒体类）。 */
function looksLikeMedia(path: string): boolean {
  // 先去掉 query / fragment：`a.png#L1` 也算图片。
  const clean = path.split(/[?#]/)[0]
  return /\.(png|jpe?g|gif|webp|bmp|svg|avif|ico|mp4|webm|mov|mkv|avi|mp3|wav|ogg|m4a|flac|aac|pdf)$/i.test(
    clean,
  )
}

/** 把字节数格式化成人类可读文本。 */
function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

/** 按 MIME 选择预览元素：图片、视频、音频、PDF，其余一律给说明。 */
function PreviewBody({ item }: { item: BinaryContent }) {
  if (item.mimeType.startsWith('image/')) {
    return <img className="preview-image" src={item.dataUrl} alt={item.path} />
  }
  if (item.mimeType.startsWith('video/')) {
    return <video className="preview-video" src={item.dataUrl} controls />
  }
  if (item.mimeType.startsWith('audio/')) {
    return <audio className="preview-audio" src={item.dataUrl} controls />
  }
  if (item.mimeType === 'application/pdf') {
    return <iframe className="preview-frame" src={item.dataUrl} title={item.path} />
  }
  // 不做 MIME 白名单，但无法渲染的类型必须说清楚，而不是给一块空白。
  return (
    <div className="preview-unsupported">
      这个类型（{item.mimeType}）无法在窗口内预览。文件大小 {formatBytes(item.size)}。
    </div>
  )
}

/** 文本预览：左侧固定行号列 + 高亮正文，目标行高亮。 */
function TextBody({ file, line }: { file: FileContent; line?: number }) {
  const scrollRef = useRef<HTMLDivElement | null>(null)
  const targetRef = useRef<HTMLDivElement | null>(null)

  // 行数来自后端统计（`totalLines`），但行内容以实际切片为准：
  // 后端按「末尾换行不额外算一行」计数，与行号列观感一致。
  const lines = useMemo(() => {
    if (!file.content) return [] as string[]
    const rows = file.content.split('\n')
    // 文件以换行结尾时 split 会多出一个空串，行号列不该为它单列一行。
    if (rows.length > 1 && rows[rows.length - 1] === '') rows.pop()
    return rows
  }, [file.content])

  // 语言优先按路径推断：后端的 `language` 只覆盖十来个常见扩展名，
  // 这里用整包 highlight.js 的映射表，覆盖范围大得多；两个都没有时
  // 交给自动探测（`highlightLines` 内部处理）。
  const language = useMemo(
    () => languageForPath(file.path) || file.language || '',
    [file.path, file.language],
  )

  // 逐行高亮：行号列要求每行是独立元素，不能整块 innerHTML。
  const highlighted = useMemo(
    () => highlightLines(file.content, language),
    [file.content, language],
  )

  // 跳转到指定行：直接滚目标行元素，不做行高估算。
  // 估算在长行折行时会偏，这里用真实 DOM 定位。
  useEffect(() => {
    const container = scrollRef.current
    const target = targetRef.current
    if (!container || !target || !line || line <= 0) return
    // 让目标行大致落在可视区上部三分之一处，保留上文语境。
    container.scrollTop = Math.max(0, target.offsetTop - container.clientHeight / 3)
  }, [file.content, line])

  if (file.binary) {
    return (
      <div className="preview-unsupported">
        这是一个二进制文件（{formatBytes(file.size)}），无法以文本方式显示。
      </div>
    )
  }

  return (
    <div className="preview-text">
      {file.truncated ? (
        <div className="preview-note">
          文件较大，只显示了前面一部分（共 {formatBytes(file.size)}）。
        </div>
      ) : null}
      <div className="preview-note">
        共 {file.totalLines || lines.length} 行
        {language ? ` · ${language}` : ''}
        {line && line > 0 ? ` · 已跳转到第 ${line} 行` : ''}
      </div>
      <div className="preview-code hljs" ref={scrollRef}>
        {lines.map((text, index) => {
          const number = index + 1
          const focused = Boolean(line && line === number)
          // `text` 只用于判断空行；内容本身由 highlighted[index] 渲染。
          const empty = !text
          return (
            <div
              key={number}
              ref={focused ? targetRef : undefined}
              className={`preview-code-line${focused ? ' focused' : ''}`}
            >
              <span className="preview-code-no">{number}</span>
              <code
                className="preview-code-text"
                // 高亮结果是本地 highlight.js 输出，源码来自工作区文件。
                dangerouslySetInnerHTML={{ __html: highlighted[index] || (empty ? '\u00a0' : '') }}
              />
            </div>
          )
        })}
      </div>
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
  const [binary, setBinary] = useState<BinaryContent | null>(null)
  const [text, setText] = useState<FileContent | null>(null)
  const [loading, setLoading] = useState(false)
  const { message } = AntApp.useApp()

  const load = useCallback(
    async (target: string) => {
      setLoading(true)
      setBinary(null)
      setText(null)
      try {
        if (looksLikeMedia(target)) {
          const result = await backend.readWorkspaceBinary(sessionId, target)
          setBinary(result)
          if (result.truncated) {
            message.warning('文件超过预览上限，只读取了前面一部分，可能无法正常显示')
          }
          return
        }
        const file = await backend.readWorkspaceFile(sessionId, target)
        setText(file)
      } catch (err) {
        message.error(actionError('打开预览失败', err))
        onClose()
      } finally {
        setLoading(false)
      }
    },
    [message, onClose, sessionId],
  )

  useEffect(() => {
    if (!path) {
      setBinary(null)
      setText(null)
      return
    }
    void load(path)
  }, [path, load])

  return (
    <Modal
      open={Boolean(path)}
      title={path ?? ''}
      width={860}
      footer={null}
      onCancel={onClose}
      destroyOnClose
    >
      {loading ? (
        <div className="preview-loading">
          <Spin />
        </div>
      ) : binary ? (
        <PreviewBody item={binary} />
      ) : text ? (
        <TextBody file={text} line={line} />
      ) : null}
    </Modal>
  )
}
