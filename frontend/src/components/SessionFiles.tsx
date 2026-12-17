import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { App as AntApp, Button, Dropdown, Input, Spin, type InputRef } from 'antd'
import {
  ArrowLeftOutlined, ArrowRightOutlined, ArrowUpOutlined, RightOutlined,
  CodeOutlined, CopyOutlined, FileImageOutlined, FileOutlined, FilePdfOutlined,
  FolderOpenOutlined, FolderOutlined, FullscreenExitOutlined, FullscreenOutlined,
  HomeOutlined, LinkOutlined, ReloadOutlined, SearchOutlined, SortAscendingOutlined,
  SoundOutlined, VideoCameraOutlined,
} from '@ant-design/icons'
import { backend, type DirEntry, type DirListing } from '../api/backend'
import { actionError } from '../lib/errors'
import { previewKind } from '../lib/previewKind'
import { formatBytes, formatRelativeTime } from '../types/chat'
import { FileContentView } from './FilePreview'
import { languageForPath } from '../lib/highlight'

interface Props {
  /** 当前会话 id：浏览根目录跟着会话走，切会话必须重新加载。 */
  sessionId: string
  /** 抽屉是否打开；关闭后不保留上次的位置。 */
  open: boolean
  onReference: (path: string) => void
}

const sorts = [
  { key: 'name', label: '按名称排序' },
  { key: 'recent', label: '最近修改优先' },
  { key: 'size', label: '大文件优先' },
]
const byName = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' })

// 关闭或切换会话时卸载整个浏览器，避免把历史路径和异步读取结果带到下次打开。
export default function SessionFiles({ sessionId, open, onReference }: Props) {
  return open ? <Browser key={sessionId} sessionId={sessionId} onReference={onReference} /> : null
}

function Browser({ sessionId, onReference }: Omit<Props, 'open'>) {
  const { message } = AntApp.useApp()
  const [listing, setListing] = useState<DirListing | null>(null)
  const [{ history, cursor }, setHistory] = useState({ history: ['.'], cursor: 0 })
  const [selected, setSelected] = useState('')
  const [expanded, setExpanded] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [query, setQuery] = useState('')
  const [sort, setSort] = useState('name')
  const [revision, setRevision] = useState(0)
  const search = useRef<InputRef>(null)
  const tree = useRef<HTMLDivElement>(null)
  const crumbs = useRef<HTMLElement>(null)
  const request = useRef(0)
  const current = listing?.path ?? '.'

  const load = useCallback(async (path: string, position: number, refresh = false) => {
    const id = ++request.current
    setLoading(true)
    setError('')
    try {
      const next = await backend.browseDir(sessionId, path)
      if (id !== request.current) return
      setListing(next)
      if (refresh) {
        setRevision((value) => value + 1)
        setSelected((path) => next.entries?.some((entry) => entry.path === path && !entry.isDir) ? path : '')
        return
      }
      setHistory((prev) => position < 0
        ? { history: [...prev.history.slice(0, prev.cursor + 1), next.path], cursor: prev.cursor + 1 }
        : { ...prev, cursor: position })
      setQuery('')
      tree.current?.scrollTo(0, 0)
      if (tree.current?.contains(document.activeElement)) {
        requestAnimationFrame(() => tree.current?.querySelector<HTMLButtonElement>('.files-row')?.focus())
      }
      setSelected('')
      setExpanded(false)
    } catch (err) {
      if (id === request.current) setError(actionError('读取目录失败', err))
    } finally {
      if (id === request.current) setLoading(false)
    }
  }, [sessionId])

  useEffect(() => {
    void load('.', 0)
    return () => { request.current++ }
  }, [load])

  useEffect(() => {
    if (crumbs.current) crumbs.current.scrollLeft = crumbs.current.scrollWidth
  }, [current])

  const entries = useMemo(() => {
    const term = query.trim().toLowerCase()
    return (listing?.entries ?? []).filter((entry) => entry.name.toLowerCase().includes(term))
      .sort((a, b) => {
        if (a.isDir !== b.isDir) return a.isDir ? -1 : 1
        if (sort === 'recent' && a.modTime !== b.modTime) return b.modTime - a.modTime
        if (sort === 'size' && !a.isDir && a.size !== b.size) return b.size - a.size
        return byName.compare(a.name, b.name)
      })
  }, [listing, query, sort])
  const file = listing?.entries?.find((entry) => entry.path === selected)
  const parts = current === '.' ? [] : current.split('/')

  // 刷新时文件已被移除，不能留在没有退出按钮的展开状态。
  useEffect(() => {
    if (!file) setExpanded(false)
  }, [file])

  function openEntry(entry: DirEntry) {
    if (entry.isDir) void load(entry.path, -1)
    else setSelected(entry.path)
  }

  function moveFocus(index: number) {
    const row = tree.current?.querySelectorAll<HTMLButtonElement>('.files-row')[index]
    if (!row) return
    row.focus({ preventScroll: true })
    row.scrollIntoView({ block: 'nearest' })
    if (!entries[index].isDir) setSelected(entries[index].path)
  }

  function handleKeys(event: KeyboardEvent<HTMLDivElement>) {
    if (event.nativeEvent.isComposing || loading) return
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'f') {
      event.preventDefault()
      setExpanded(false)
      requestAnimationFrame(() => search.current?.focus({ cursor: 'all' }))
      return
    }
    if (event.key === 'Escape' && expanded) {
      event.stopPropagation()
      setExpanded(false)
      return
    }
    const target = event.target as HTMLElement
    if (target.tagName === 'INPUT') {
      if (event.key === 'Escape' && query) {
        event.stopPropagation()
        setQuery('')
      } else if (event.key === 'Enter' && entries[0]) openEntry(entries[0])
      else if (event.key === 'ArrowDown') moveFocus(0)
      return
    }
    if (!target.classList.contains('files-row')) return
    const index = Number(target.dataset.index)
    switch (event.key) {
      case 'ArrowDown': moveFocus(index + 1); break
      case 'ArrowUp': moveFocus(index - 1); break
      case 'ArrowRight': openEntry(entries[index]); break
      case 'ArrowLeft':
      case 'Backspace': if (listing?.parent) void load(listing.parent, -1); break
      default: return
    }
    event.preventDefault()
  }

  async function copyPath(path: string) {
    try {
      await navigator.clipboard.writeText(path)
      message.success('已复制相对路径')
    } catch (err) {
      message.error(actionError('复制路径失败', err))
    }
  }

  return (
    <div className="files-pane" onKeyDown={handleKeys}>
      <div className="files-head">
        <button className="icon-btn" title="后退" disabled={!cursor || loading} onClick={() => void load(history[cursor - 1], cursor - 1)}><ArrowLeftOutlined /></button>
        <button className="icon-btn" title="前进" disabled={cursor + 1 >= history.length || loading} onClick={() => void load(history[cursor + 1], cursor + 1)}><ArrowRightOutlined /></button>
        <button className="icon-btn" title="上级目录" disabled={!listing?.parent || loading} onClick={() => listing?.parent && void load(listing.parent, -1)}><ArrowUpOutlined /></button>
        <nav className="files-path" ref={crumbs} aria-label="目录路径">
          <button disabled={current === '.'} onClick={() => void load('.', -1)}><HomeOutlined /> 工作区</button>
          {parts.map((name, index) => (
            <span key={index}>
              <RightOutlined />
              <button disabled={index === parts.length - 1} title={name} onClick={() => void load(parts.slice(0, index + 1).join('/'), -1)}>{name}</button>
            </span>
          ))}
        </nav>
        <button className="icon-btn" title="刷新目录和预览" disabled={loading} onClick={() => void load(current, cursor, true)}><ReloadOutlined spin={loading} /></button>
      </div>
      {error && <div className="files-error" role="alert">{error}</div>}
      <div className={`files-body${expanded && file ? ' expanded' : ''}`}>
        <div className="files-sidebar">
          <div className="files-search">
            <Input ref={search} allowClear prefix={<SearchOutlined />} placeholder="筛选当前目录  Ctrl+F" value={query} onChange={(event) => setQuery(event.target.value)} />
            <Dropdown trigger={['click']} menu={{ items: sorts, selectable: true, selectedKeys: [sort], onClick: ({ key }) => setSort(key) }}>
              <button className="icon-btn" title={sorts.find((item) => item.key === sort)?.label}><SortAscendingOutlined /></button>
            </Dropdown>
          </div>
          <div className="files-tree" ref={tree} aria-busy={loading}>
            {!listing && loading ? <div className="files-loading"><Spin size="small" /></div> : null}
            {listing && !entries.length && <div className="files-hint">{query ? '没有匹配的文件或目录' : '目录为空'}</div>}
            {entries.map((entry, index) => (
              <button key={entry.path} className={`files-row${selected === entry.path ? ' active' : ''}`}
                data-index={index} aria-current={selected === entry.path ? 'true' : undefined}
                title={entry.path} onClick={() => openEntry(entry)}>
                <EntryIcon entry={entry} />
                <span className="files-name">
                  <span>{entry.name}</span>
                  {!entry.isDir && <small>{formatBytes(entry.size)} · {formatRelativeTime(entry.modTime)}</small>}
                </span>
                {entry.isDir && <RightOutlined />}
              </button>
            ))}
          </div>
          <div className="files-hint">{entries.length} 项{listing?.truncated ? ' · 仅列出前 500 项' : ' · ↑ ↓ 切换 · Enter 打开'}</div>
        </div>
        <div className="files-view">
          {!file ? (
            <div className="files-placeholder">
              <FolderOpenOutlined />
              <strong>选择文件预览</strong>
              <span>代码、文档、图片、音视频及 PDF</span>
            </div>
          ) : (
            <>
              <div className="files-view-head">
                <div className="files-name" title={file.path}>
                  <span>{file.name}</span>
                  <small>{formatBytes(file.size)} · {new Date(file.modTime).toLocaleString()}</small>
                </div>
                <button className="icon-btn" title="复制相对路径" onClick={() => void copyPath(file.path)}><CopyOutlined /></button>
                <Button size="small" type="text" icon={<LinkOutlined />} onClick={() => onReference(file.path)}>引用</Button>
                <button className="icon-btn" title={expanded ? '显示文件列表' : '展开预览'} onClick={() => setExpanded(!expanded)}>
                  {expanded ? <FullscreenExitOutlined /> : <FullscreenOutlined />}
                </button>
              </div>
              <FileContentView key={`${revision}:${file.path}`} sessionId={sessionId} path={file.path} size={file.size} />
            </>
          )}
        </div>
      </div>
    </div>
  )
}

function EntryIcon({ entry }: { entry: DirEntry }) {
  if (entry.isDir) return <FolderOutlined className="files-icon folder" />
  const kind = previewKind(entry.name)
  const Icon = {
    image: FileImageOutlined, video: VideoCameraOutlined, audio: SoundOutlined, pdf: FilePdfOutlined,
    text: languageForPath(entry.name) ? CodeOutlined : FileOutlined,
  }[kind]
  return <Icon className={`files-icon ${kind}`} />
}
