import { forwardRef, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { FileOutlined, FolderOutlined, RightOutlined } from '@ant-design/icons'
import { backend, type DirEntry, type DirListing } from '../api/backend'
import { actionError } from '../lib/errors'

/** 斜杠命令：触发词到操作的映射。 */
export interface SlashCommand {
  name: string
  label: string
  hint: string
  group: '切换' | '动作'
}

export const SLASH_COMMANDS: SlashCommand[] = [
  { name: 'model', label: '模型', hint: '打开模型弹层，直接切模型', group: '切换' },
  { name: 'mode', label: '审批模式', hint: '打开模型弹层，直接切审批档位', group: '切换' },
  { name: 'reasoning', label: '推理级别', hint: '打开模型弹层，直接切推理强度', group: '切换' },
  { name: 'compact', label: '压缩历史', hint: '把此前对话摘要成一条，释放上下文', group: '动作' },
  { name: 'new', label: '新建对话', hint: '先选工作目录，再建会话', group: '动作' },
  { name: 'export', label: '导出', hint: '把本会话导出为 Markdown', group: '动作' },
  { name: 'regenerate', label: '重新生成', hint: '重做最后一轮回答', group: '动作' },
  { name: 'settings', label: '设置', hint: '打开设置页', group: '动作' },
  { name: 'search', label: '命令面板', hint: '打开命令面板（等同 Ctrl+K）', group: '动作' },
]

export interface CompletionState {
  kind: 'slash' | 'file'
  keyword: string
  start: number
}

/** 只认行首或空白后的触发词。已经选中的目录名可能包含空格或 @。 */
export function detectCompletion(text: string, caret: number, previous?: CompletionState | null): CompletionState | null {
  const upto = text.slice(0, caret)
  if (previous?.kind === 'file') {
    const prefix = previous.keyword.slice(0, previous.keyword.lastIndexOf('/') + 1)
    const keyword = upto.slice(previous.start + 1)
    if (upto[previous.start] === '@' && keyword.startsWith(prefix) && !/\s/.test(keyword.slice(prefix.length))) {
      return { ...previous, keyword }
    }
  }
  const match = /(?:^|\s)([@/])(\S*)$/.exec(upto)
  if (!match) return null
  const [, token, keyword] = match
  return { kind: token === '/' ? 'slash' : 'file', keyword, start: caret - keyword.length - 1 }
}

export function completionRange(state: CompletionState): [number, number] {
  return [state.start, state.start + 1 + state.keyword.length]
}

type FileOption = Pick<DirEntry, 'name' | 'path' | 'isDir'>
type PathIndex = Awaited<ReturnType<typeof backend.workspaceFilePaths>>

interface Props {
  state: CompletionState
  sessionId: string
  onPickSlash: (command: SlashCommand) => void
  onPickFile: (entry: FileOption) => void
  onClose: () => void
}

export interface CompletionHandle {
  handleKey: (key: string) => boolean
}

/** 只接收当前输入框转发的按键，不在 window 上拦截其他输入框的回车。 */
const ComposerCompletion = forwardRef<CompletionHandle, Props>(function ComposerCompletion(
  { state, sessionId, onPickSlash, onPickFile, onClose }, ref,
) {
  const files = state.kind === 'file'
  const keyword = state.keyword
  const prefix = files ? keyword.slice(0, keyword.lastIndexOf('/') + 1) : ''
  const needle = keyword.slice(prefix.length).toLowerCase()
  const { options, loading, error, truncated } = useFileOptions(sessionId, files, prefix, needle)
  const commands = files ? [] : SLASH_COMMANDS.filter(
    (command) => command.name.includes(needle) || command.label.includes(keyword),
  )
  const slashGroups = (['切换', '动作'] as const).map((group) => ({
    group,
    items: commands.map((command, index) => ({ command, index })).filter(({ command }) => command.group === group),
  })).filter((section) => section.items.length > 0)
  const total = files ? options.length : commands.length
  const [active, setActive] = useState(0)
  const list = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => setActive(0), [state.kind, keyword])
  useLayoutEffect(() => {
    const box = list.current
    const row = box?.querySelector<HTMLElement>('.active')
    if (!box || !row) return
    const top = row.offsetTop
    if (top < box.scrollTop) box.scrollTop = top
    else if (top + row.offsetHeight > box.scrollTop + box.clientHeight) {
      box.scrollTop = top + row.offsetHeight - box.clientHeight
    }
  }, [active, total, keyword])

  useImperativeHandle(ref, () => ({
    handleKey(key) {
      if (!files && !total) return false
      if (key === 'Escape') {
        onClose()
        return true
      }
      if (key === 'ArrowDown' || key === 'ArrowUp') {
        if (total) setActive((prev) => (prev + (key === 'ArrowDown' ? 1 : -1) + total) % total)
        return true
      }
      if (key !== 'Enter' && !(files && key === 'Tab')) return false
      // 加载中、空目录、无匹配和错误都不能让回车落到发送逻辑。
      if (files && options[active]) onPickFile(options[active])
      if (!files && commands[active]) onPickSlash(commands[active])
      return true
    },
  }))

  if (!files && !total) return null
  const itemProps = (index: number) => ({
    type: 'button' as const,
    tabIndex: -1,
    className: `composer-cmd-item${index === active ? ' active' : ''}`,
    onMouseMove: () => setActive(index),
  })
  return (
    <div className={`composer-cmd${files ? ' composer-files' : ''}`} onMouseDown={(e) => e.preventDefault()}>
      <div className="composer-cmd-head">
        {files ? '工作区文件' : '命令'}
        {prefix && <span className="composer-cmd-hint" title={prefix}>{prefix}</span>}
        {loading && <span role="status">加载中…</span>}
      </div>
      <div className="composer-cmd-list" ref={list}>
        {files ? options.map((entry, index) => {
          const parent = entry.path.slice(0, -entry.name.length)
          return (
            <button key={entry.path} {...itemProps(index)} title={entry.path} onClick={() => onPickFile(entry)}>
              {entry.isDir ? <FolderOutlined className="composer-folder" /> : <FileOutlined />}
              <span className="composer-file-name">{entry.name}</span>
              {entry.isDir ? <RightOutlined className="composer-enter-dir" /> : parent !== prefix && (
                <span className="composer-file-parent">{parent}</span>
              )}
            </button>
          )
        }) : slashGroups.map((section) => (
          <div key={section.group} className="composer-cmd-section">
            <div className="composer-cmd-section-head">{section.group}</div>
            {section.items.map(({ command, index }) => (
              <button key={command.name} {...itemProps(index)} onClick={() => onPickSlash(command)}>
                <span className="composer-cmd-icon">/{command.name}</span>
                <span className="composer-cmd-label">{command.label}</span>
                <span className="composer-cmd-hint">{command.hint}</span>
              </button>
            ))}
          </div>
        ))}
        {error && <div className="composer-cmd-error" role="alert">{error}</div>}
        {files && !loading && !total && !error && (
          <div className="composer-files-note">{needle ? '未找到匹配项' : '当前目录为空'}</div>
        )}
        {truncated && <div className="composer-files-note">仅列出部分路径，可输入子目录继续查找</div>}
      </div>
      {files && <div className="composer-files-keys">↑↓ 选择　Enter / Tab 确认　Esc 关闭</div>}
    </div>
  )
})

export default ComposerCompletion

/** 目录只在路径改变时读取。输入文件名时再按需获取一次工作区路径，关闭补全即释放。 */
function useFileOptions(sessionId: string, files: boolean, prefix: string, needle: string) {
  const [directory, setDirectory] = useState<{ prefix: string; listing?: DirListing; error?: string }>()
  const [index, setIndex] = useState<{ result?: PathIndex; error?: string }>()
  useEffect(() => {
    if (!files) return
    let cancelled = false
    void backend.browseDir(sessionId, prefix.slice(0, -1)).then((listing) => {
      if (!cancelled) setDirectory({ prefix, listing })
    }).catch((err: unknown) => {
      if (!cancelled) setDirectory({ prefix, error: actionError('读取目录失败', err) })
    })
    return () => { cancelled = true }
  }, [sessionId, files, prefix])

  const search = files && !prefix && Boolean(needle)
  const [started, setStarted] = useState(false)
  useEffect(() => {
    if (!search || started) return
    const timer = window.setTimeout(() => setStarted(true), 160)
    return () => window.clearTimeout(timer)
  }, [search, needle, started])
  useEffect(() => {
    if (!started) return
    let cancelled = false
    void backend.workspaceFilePaths(sessionId).then((result) => {
      if (!cancelled) setIndex({ result })
    }).catch((err: unknown) => {
      if (!cancelled) setIndex({ error: actionError('搜索工作区失败', err) })
    })
    return () => { cancelled = true }
  }, [sessionId, started])

  const current = directory?.prefix === prefix ? directory : undefined
  const paths = search ? index?.result : undefined
  const options = useMemo(() => matchFiles(current?.listing?.entries ?? [], needle, paths?.paths),
    [current, needle, paths])
  return {
    options,
    loading: files && (!current || (search && !index)),
    error: current?.error || (search && index?.error),
    truncated: current?.listing?.truncated || paths?.truncated,
  }
}

/** 当前目录优先；跨目录按文件名匹配，保留父路径以区分重名文件。 */
function matchFiles(entries: FileOption[], needle: string, paths?: string[]): FileOption[] {
  const local = entries.filter((entry) => entry.name.toLowerCase().includes(needle))
  if (!needle || !paths) return local
  const seen = new Set(local.map((entry) => entry.path))
  const matches: FileOption[] = []
  for (const path of paths) {
    const name = path.slice(path.lastIndexOf('/') + 1)
    if (name.toLowerCase().includes(needle) && !seen.has(path)) {
      matches.push({ name, path, isDir: false })
      if (matches.length === 12) break
    }
  }
  return [...local, ...matches]
}
