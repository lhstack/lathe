import { useEffect, useMemo, useState } from 'react'
import { backend, type DirEntry } from '../api/backend'
import { actionError } from '../lib/errors'

/** 斜杠命令：触发词到操作的映射。 */
export interface SlashCommand {
  /** 输入时的触发词，不含斜杠。 */
  name: string
  label: string
  hint: string
  /** 命令分组：切换类与动作类分开呈现。 */
  group: '切换' | '动作'
}

/** 内置命令表，与 dsh 的 `/` 菜单对齐。 */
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

/** 文件补全候选项上限，避免大目录把弹层撑爆。 */
const MAX_FILE_OPTIONS = 12

/** 补全状态：由输入框内容派生，不做额外同步。 */
export interface CompletionState {
  /** 当前触发方式。 */
  kind: 'slash' | 'file'
  /** 已输入的关键词（不含触发符）。 */
  keyword: string
  /** 触发符在文本中的下标，用于替换。 */
  start: number
}

/**
 * 从输入文本推断补全状态。
 *
 * 只识别「触发符前面是行首或空白」的情况：`a/b` 这种路径片段不该弹菜单。
 */
export function detectCompletion(text: string, caret: number): CompletionState | null {
  const upto = text.slice(0, caret)
  for (const token of ['/', '@'] as const) {
    const start = upto.lastIndexOf(token)
    if (start < 0) continue
    const before = start === 0 ? '' : upto[start - 1]
    if (before && !/\s/.test(before)) continue
    const keyword = upto.slice(start + 1)
    // 关键词里出现空白说明命令已经输入完，不再补全。
    if (/\s/.test(keyword)) continue
    return { kind: token === '/' ? 'slash' : 'file', keyword, start }
  }
  return null
}

interface Props {
  state: CompletionState
  /** 当前会话 id：`@` 补全的根目录与工具沙箱保持一致。 */
  sessionId: string
  onPickSlash: (command: SlashCommand) => void
  onPickFile: (entry: DirEntry) => void
  onClose: () => void
}

/** 补全弹层：斜杠命令按分组列出，`@` 走工作区目录浏览。 */
export default function ComposerCompletion({
  state,
  sessionId,
  onPickSlash,
  onPickFile,
  onClose,
}: Props) {
  const [entries, setEntries] = useState<DirEntry[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [active, setActive] = useState(0)

  // `@` 补全需要向工作区要目录内容；失败时把错误显示出来，不静默留空。
  useEffect(() => {
    if (state.kind !== 'file') {
      setEntries([])
      setError('')
      return
    }
    let cancelled = false
    setLoading(true)
    // 关键词里的最后一段是文件名前缀，前面的部分是目录。
    const slash = state.keyword.lastIndexOf('/')
    const dir = slash >= 0 ? state.keyword.slice(0, slash) : ''
    void backend
      .browseDir(sessionId, dir)
      .then((listing) => {
        if (cancelled) return
        setEntries(listing.entries ?? [])
        setError('')
      })
      .catch((err: unknown) => {
        if (cancelled) return
        setEntries([])
        setError(actionError('读取目录失败', err))
      })
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [state.kind, state.keyword, sessionId])

  const slashMatches = useMemo(() => {
    if (state.kind !== 'slash') return []
    const needle = state.keyword.toLowerCase()
    return SLASH_COMMANDS.filter(
      (command) =>
        command.name.includes(needle) || command.label.includes(state.keyword),
    )
  }, [state.kind, state.keyword])

  const fileMatches = useMemo(() => {
    if (state.kind !== 'file') return []
    const needle = state.keyword.slice(state.keyword.lastIndexOf('/') + 1).toLowerCase()
    return entries
      .filter((entry) => entry.name.toLowerCase().includes(needle))
      .slice(0, MAX_FILE_OPTIONS)
  }, [state.kind, state.keyword, entries])

  const total = state.kind === 'slash' ? slashMatches.length : fileMatches.length

  // 命令按分组呈现；选中下标必须跨分组连续，否则方向键会跳错项。
  const slashGroups = useMemo(() => {
    const groups: {
      group: SlashCommand['group']
      items: { command: SlashCommand; index: number }[]
    }[] = []
    slashMatches.forEach((command, index) => {
      const tail = groups[groups.length - 1]
      if (tail && tail.group === command.group) {
        tail.items.push({ command, index })
        return
      }
      groups.push({ group: command.group, items: [{ command, index }] })
    })
    return groups
  }, [slashMatches])

  // 关键词变化后把选中项归零，否则会停在已经不存在的位置。
  useEffect(() => {
    setActive(0)
  }, [state.kind, state.keyword])

  // 方向键与回车在输入框里处理，这里只负责把选中项暴露给外部。
  useEffect(() => {
    const handler = (event: KeyboardEvent) => {
      if (total === 0) return
      if (event.key === 'ArrowDown') {
        event.preventDefault()
        setActive((prev) => (prev + 1) % total)
      } else if (event.key === 'ArrowUp') {
        event.preventDefault()
        setActive((prev) => (prev - 1 + total) % total)
      } else if (event.key === 'Escape') {
        event.preventDefault()
        onClose()
      }
    }
    window.addEventListener('keydown', handler, true)
    return () => window.removeEventListener('keydown', handler, true)
  }, [total, onClose])

  const pickActive = () => {
    if (state.kind === 'slash') {
      const command = slashMatches[active]
      if (command) onPickSlash(command)
      return
    }
    const entry = fileMatches[active]
    if (entry) onPickFile(entry)
  }

  // 把 click/enter 交给父组件：父组件持有输入框与光标位置。
  useEffect(() => {
    const handler = (event: KeyboardEvent) => {
      if (event.key !== 'Enter' || event.shiftKey) return
      if (total === 0) return
      event.preventDefault()
      event.stopPropagation()
      pickActive()
    }
    window.addEventListener('keydown', handler, true)
    return () => window.removeEventListener('keydown', handler, true)
  })

  if (state.kind === 'slash' && slashMatches.length === 0) {
    return null
  }

  return (
    <div className="composer-cmd">
      <div className="composer-cmd-head">
        {state.kind === 'slash' ? '命令' : '工作区文件'}
        {loading ? <span className="composer-cmd-hint">加载中…</span> : null}
      </div>
      {error ? <div className="composer-cmd-error">{error}</div> : null}
      {state.kind === 'slash'
        ? slashGroups.map((section) => (
            <div key={section.group} className="composer-cmd-section">
              <div className="composer-cmd-section-head">{section.group}</div>
              {section.items.map(({ command, index }) => (
                <button
                  key={command.name}
                  type="button"
                  className={`composer-cmd-item${index === active ? ' active' : ''}`}
                  onMouseEnter={() => setActive(index)}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => onPickSlash(command)}
                >
                  <span className="composer-cmd-icon">/{command.name}</span>
                  <span className="composer-cmd-label">{command.label}</span>
                  <span className="composer-cmd-hint">{command.hint}</span>
                </button>
              ))}
            </div>
          ))
        : fileMatches.map((entry, index) => (
            <button
              key={entry.path}
              type="button"
              className={`composer-cmd-item${index === active ? ' active' : ''}`}
              onMouseEnter={() => setActive(index)}
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => onPickFile(entry)}
            >
              <span className="composer-cmd-icon">{entry.isDir ? '/' : '·'}</span>
              <span className="composer-cmd-label">{entry.name}</span>
              <span className="composer-cmd-hint">{entry.isDir ? '目录' : entry.path}</span>
            </button>
          ))}
      {state.kind === 'file' && !loading && fileMatches.length === 0 && !error ? (
        <div className="composer-cmd-error">当前目录没有匹配的文件</div>
      ) : null}
    </div>
  )
}

/** 供父组件在选中补全项后裁掉已输入的触发词与关键词。 */
export function completionRange(state: CompletionState): [number, number] {
  return [state.start, state.start + 1 + state.keyword.length]
}
