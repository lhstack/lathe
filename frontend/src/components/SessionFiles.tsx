import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent, type KeyboardEvent, type MouseEvent } from 'react'
import { App as AntApp, Button, Dropdown, Input, Modal, Spin, type InputRef } from 'antd'
import {
  ArrowLeftOutlined, ArrowRightOutlined, ArrowUpOutlined, RightOutlined,
  CodeOutlined, CopyOutlined, DeleteOutlined, DownloadOutlined, EditOutlined, FileAddOutlined, FileExcelOutlined, FileImageOutlined, FileOutlined, FilePdfOutlined, FileWordOutlined, FolderAddOutlined,
  FolderOpenOutlined, FolderOutlined, FullscreenExitOutlined, FullscreenOutlined,
  HomeOutlined, LinkOutlined, MoreOutlined, ReloadOutlined, SearchOutlined, SortAscendingOutlined,
  SoundOutlined, VideoCameraOutlined,
} from '@ant-design/icons'
import { backend, type DirEntry, type DirListing, type DirTree } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'
import { previewKind } from '../lib/previewKind'
import { formatBytes, formatRelativeTime } from '../types/chat'
import { FileContentView } from './FilePreview'
import TextFileEditor, { type EditableTextFile } from './TextFileEditor'
import DirectoryPicker from './DirectoryPicker'
import { isSameOrInsidePath } from '../lib/movePaths'
import { useDownload, workspaceDownload } from './DownloadProvider'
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
const createActions = [
  { key: 'create-directory', icon: <FolderAddOutlined />, label: '新建文件夹' },
  { key: 'create-file', icon: <FileAddOutlined />, label: '新建文件' },
] as const
type Operation = 'rename' | (typeof createActions)[number]['key']

const byName = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'base' })
function normalizePath(path: string) {
  const normalized = path.split(String.fromCharCode(92)).join('/')
  let end = normalized.length
  while (end > 1 && normalized[end - 1] === '/') end -= 1
  return normalized.slice(0, end)
}

function isRedundantDrop(source: string, destination: string) {
  const normalizedSource = normalizePath(source)
  const normalizedDestination = normalizePath(destination)
  const slash = normalizedSource.lastIndexOf('/')
  const parent = slash < 0 ? '.' : normalizedSource.slice(0, slash) || '/'
  return normalizedSource === normalizedDestination || parent === normalizedDestination
}

// 关闭或切换会话时卸载整个浏览器，避免把历史路径和异步读取结果带到下次打开。
export default function SessionFiles({ sessionId, open, onReference }: Props) {
  return open ? <Browser key={sessionId} sessionId={sessionId} onReference={onReference} /> : null
}

function Browser({ sessionId, onReference }: Omit<Props, 'open'>) {
  const { message, modal } = AntApp.useApp()
  const requestDownload = useDownload()
  const [listing, setListing] = useState<DirListing | null>(null)
  const [{ history, cursor }, setHistory] = useState({ history: ['.'], cursor: 0 })
  const [selected, setSelected] = useState('')
  const [selectedPaths, setSelectedPaths] = useState<string[]>([])
  const [operation, setOperation] = useState<Operation | null>(null)
  const [operationValue, setOperationValue] = useState('')
  const [moveOpen, setMoveOpen] = useState(false)
  const [moveTargets, setMoveTargets] = useState<string[]>([])
  const [working, setWorking] = useState(false)
  const [draggingPaths, setDraggingPaths] = useState<string[]>([])
  const [dropTarget, setDropTarget] = useState('')
  const [expanded, setExpanded] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [query, setQuery] = useState('')
  const [sort, setSort] = useState('name')
  const [revision, setRevision] = useState(0)
  const [editingFile, setEditingFile] = useState<EditableTextFile | null>(null)
  const search = useRef<InputRef>(null)
  const operationInput = useRef<InputRef>(null)
  const tree = useRef<HTMLDivElement>(null)
  const crumbs = useRef<HTMLElement>(null)
  const request = useRef(0)
  const current = listing?.path ?? '.'
  const canCreate = !!listing && !loading && !working
  const creating = operation === 'create-directory' || operation === 'create-file'
  const canSubmit = creating ? canCreate && !!operationValue.trim() : !working && selectedPaths.length > 0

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
        setSelectedPaths((paths) => paths.filter((selectedPath) => next.entries?.some((entry) => entry.path === selectedPath)))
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
      setSelectedPaths([])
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
  const browseWorkspaceDirectories = useCallback(async (path: string): Promise<DirTree> => {
    const next = await backend.browseDir(sessionId, path || '.')
    return {
      path: next.path,
      parent: next.parent,
      dirs: (next.entries ?? []).filter((entry) => entry.isDir).map((entry) => ({ name: entry.name, path: entry.path })),
      truncated: next.truncated,
    }
  }, [sessionId])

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
    // Modal 经 Portal 渲染，确认新建时的 Enter 不应同时打开列表第一项。
    if (event.nativeEvent.isComposing || loading || operation || editingFile) return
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
    if (target === search.current?.input) {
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

  function selectEntry(entry: DirEntry, event: MouseEvent<HTMLButtonElement>) {
    if (event.ctrlKey || event.metaKey || event.shiftKey) {
      event.preventDefault()
      setSelectedPaths((prev) => {
        if (event.shiftKey && selectedPaths.length && listing) {
          const anchor = entries.findIndex((row) => row.path === selectedPaths[selectedPaths.length - 1])
          const end = entries.findIndex((row) => row.path === entry.path)
          if (anchor >= 0 && end >= 0) return entries.slice(Math.min(anchor, end), Math.max(anchor, end) + 1).map((row) => row.path)
        }
        return prev.includes(entry.path) ? prev.filter((path) => path !== entry.path) : [...prev, entry.path]
      })
      if (!entry.isDir) setSelected(entry.path)
      return
    }
    setSelectedPaths([entry.path])
    openEntry(entry)
  }

  async function beginTextEdit(path: string) {
    try {
      const file = await backend.readWorkspaceFile(sessionId, path)
      if (!file.editable || file.binary || file.truncated) {
        message.info('此文件不支持编辑（仅限 200 KiB 内的 UTF-8 文本文件）')
        return
      }
      setSelected(path)
      setSelectedPaths([path])
      setEditingFile({ path: file.path, content: file.content, revision: file.revision })
    } catch (err) {
      message.error(actionError('打开编辑器失败', err))
    }
  }

  async function revealEntry(path: string) {
    try {
      await backend.revealWorkspaceEntry(sessionId, path)
    } catch (err) {
      message.error(actionError('打开所在目录失败', err))
    }
  }

  function beginOperation(kind: Operation) {
    if (kind === 'rename') {
      if (!selectedPaths.length) return
      setOperationValue(selectedPaths[0].split('/').pop() ?? '')
    } else {
      if (!canCreate) return
      setOperationValue('')
    }
    setOperation(kind)
  }

  function beginMove(paths = selectedPaths) {
    if (!paths.length || working) return
    setMoveTargets([...paths])
    setMoveOpen(true)
  }

  async function moveEntries(paths: string[], destination: string) {
    if (!paths.length || working) return
    setWorking(true)
    try {
      await backend.moveWorkspace(sessionId, paths, destination)
      setMoveOpen(false)
      setMoveTargets([])
      setSelectedPaths([])
      await load(current, cursor, true)
      message.success(paths.length > 1 ? `已移动 ${paths.length} 项` : '已移动')
    } finally {
      setWorking(false)
    }
  }

  function beginDrag(entry: DirEntry, event: DragEvent<HTMLButtonElement>) {
    if (working) {
      event.preventDefault()
      return
    }
    const paths = selectedPaths.includes(entry.path) ? selectedPaths : [entry.path]
    if (!selectedPaths.includes(entry.path)) {
      setSelectedPaths(paths)
      setSelected(entry.isDir ? '' : entry.path)
    }
    setDraggingPaths(paths)
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('application/x-lathe-workspace-paths', JSON.stringify(paths))
  }

  function dragOverDestination(destination: string, event: DragEvent<HTMLElement>) {
    if (working || !draggingPaths.length) return
    event.preventDefault()
    event.dataTransfer.dropEffect = 'move'
    setDropTarget(destination)
  }

  function dragLeaveDestination(destination: string, event: DragEvent<HTMLElement>) {
    const next = event.relatedTarget
    if (!next || !event.currentTarget.contains(next as Node)) {
      setDropTarget((currentTarget) => currentTarget === destination ? '' : currentTarget)
    }
  }

  function dropDestination(destination: string, event: DragEvent<HTMLElement>) {
    event.preventDefault()
    const raw = event.dataTransfer.getData('application/x-lathe-workspace-paths')
    let paths = draggingPaths
    if (raw) {
      try {
        const parsed = JSON.parse(raw)
        if (Array.isArray(parsed)) paths = parsed.filter((path): path is string => typeof path === 'string')
      } catch { /* 只使用内存中的拖拽选择。 */ }
    }
    setDropTarget('')
    setDraggingPaths([])
    const movablePaths = paths.filter((path) => !isRedundantDrop(path, destination))
    if (!movablePaths.length) return
    void moveEntries(movablePaths, destination).catch((err) => message.error(actionError('移动失败', err)))
  }

  function applyDropToEntry(entry: DirEntry, event: DragEvent<HTMLButtonElement>) {
    if (!entry.isDir) return
    dropDestination(entry.path, event)
  }

  async function applyOperation() {
    if (!operation || !canSubmit) return
    setWorking(true)
    try {
      if (operation === 'rename') await backend.renameWorkspace(sessionId, selectedPaths[0], operationValue)
      else if (operation === 'create-file') await backend.createWorkspaceFile(sessionId, current, operationValue)
      else await backend.createWorkspaceDirectory(sessionId, current, operationValue)
      const successText = operation === 'rename' ? '已重命名' : operation === 'create-file' ? '已创建文件' : '已创建文件夹'
      message.success(successText)
      setOperation(null)
      setSelectedPaths([])
      if (creating) setQuery('')
      await load(current, cursor, true)
    } catch (err) {
      const title = operation === 'rename' ? '重命名失败' : operation === 'create-file' ? '新建文件失败' : '新建文件夹失败'
      message.error(actionError(title, err))
    } finally {
      setWorking(false)
    }
  }

  function deleteSelection() {
    if (!selectedPaths.length) return
    modal.confirm({
      title: `删除所选 ${selectedPaths.length} 项？`,
      content: '文件或目录及其内容将被永久删除，无法恢复。',
      okText: '删除', okButtonProps: { danger: true }, cancelText: '取消',
      onOk: async () => {
        try {
          await backend.deleteWorkspace(sessionId, selectedPaths)
          setSelectedPaths([])
          setSelected('')
          setExpanded(false)
          await load(current, cursor, true)
          message.success('已删除')
        } catch (err) { message.error(actionError('删除失败', err)) }
      },
    })
  }

  return (
    <div className="files-pane" onKeyDown={handleKeys}>
      <div className="files-head">
        <button className="icon-btn" title="后退" disabled={!cursor || loading} onClick={() => void load(history[cursor - 1], cursor - 1)}><ArrowLeftOutlined /></button>
        <button className="icon-btn" title="前进" disabled={cursor + 1 >= history.length || loading} onClick={() => void load(history[cursor + 1], cursor + 1)}><ArrowRightOutlined /></button>
        <button className="icon-btn" title="上级目录" disabled={!listing?.parent || loading} onClick={() => listing?.parent && void load(listing.parent, -1)}><ArrowUpOutlined /></button>
        <div className="files-create" role="group" aria-label="在当前目录新建">
          {createActions.map(({ key, icon, label }) => (
            <button key={key} type="button" className="icon-btn" title={label} aria-label={label}
              disabled={!canCreate} onClick={() => beginOperation(key)}>{icon}</button>
          ))}
        </div>
        <nav className={`files-path${dropTarget === current ? ' drop-target' : ''}`} ref={crumbs} aria-label="目录路径"
          onDragOver={(event) => dragOverDestination(current, event)}
          onDragLeave={(event) => dragLeaveDestination(current, event)}
          onDrop={(event) => dropDestination(current, event)}>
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
          <Dropdown trigger={['contextMenu']} disabled={!canCreate} menu={{
            items: createActions.map(item => ({ ...item, onClick: () => beginOperation(item.key) })),
          }}>
          <div className="files-tree" ref={tree} aria-busy={loading} onContextMenu={(event) => {
            if ((event.target as HTMLElement).closest('.files-row')) {
              event.stopPropagation()
              return
            }
            event.preventDefault()
          }}>

            {!listing && loading ? <div className="files-loading"><Spin size="small" /></div> : null}
            {listing && !entries.length && <div className="files-hint">{query ? '没有匹配的文件或目录' : '目录为空'}</div>}
            {entries.map((entry, index) => {
              const downloadPaths = selectedPaths.includes(entry.path) ? selectedPaths : [entry.path]
              const downloadLabel = !isWeb && (downloadPaths.length > 1 || entry.isDir)
                ? `压缩并下载${downloadPaths.length > 1 ? ` ${downloadPaths.length} 项` : ''}`
                : `下载${downloadPaths.length > 1 ? ` ${downloadPaths.length} 项` : ''}`
              const actionPaths = selectedPaths.includes(entry.path) ? selectedPaths : [entry.path]
              const runAction = (key: string) => {
                if (key === 'reveal' && !isWeb) void revealEntry(entry.path)
                if (key === 'move') beginMove(actionPaths)
                if (key === 'rename') beginOperation('rename')
                if (key === 'download') requestDownload(workspaceDownload(sessionId, downloadPaths))
                if (key === 'edit') void beginTextEdit(entry.path)
                if (key === 'delete') deleteSelection()
              }
              const menu = {
                items: [
                  ...(!isWeb ? [{ key: 'reveal', icon: <FolderOpenOutlined />, label: '在系统中打开所在目录' }] : []),
                  { key: 'move', icon: <FolderOutlined />, label: `移动${selectedPaths.length > 1 ? ` ${selectedPaths.length} 项` : ''}` },
                  { key: 'rename', icon: <EditOutlined />, label: '重命名', disabled: selectedPaths.length > 1 },
                  { key: 'download', icon: <DownloadOutlined />, label: downloadLabel },
                  ...(entry.editable ? [{ key: 'edit', icon: <EditOutlined />, label: '编辑文本' }] : []),
                  { key: 'delete', icon: <DeleteOutlined />, label: `删除${selectedPaths.length > 1 ? ` ${selectedPaths.length} 项` : ''}`, danger: true },
                ],
                onClick: ({ key }: { key: string }) => runAction(key),
              }
              return <Dropdown key={entry.path} trigger={['contextMenu']} menu={menu}>
                <button
                  draggable={!working}
                  className={`files-row${selected === entry.path ? ' active' : ''}${selectedPaths.includes(entry.path) ? ' multi-selected' : ''}${draggingPaths.includes(entry.path) ? ' dragging' : ''}${dropTarget === entry.path ? ' drop-target' : ''}`}
                  data-index={index} aria-current={selected === entry.path ? 'true' : undefined}
                  title={`${entry.path} · 可拖拽移动，右键或更多操作`}
                  onDragStart={(event) => beginDrag(entry, event)}
                  onDragOver={(event) => entry.isDir && dragOverDestination(entry.path, event)}
                  onDragLeave={(event) => entry.isDir && dragLeaveDestination(entry.path, event)}
                  onDrop={(event) => applyDropToEntry(entry, event)}
                  onDragEnd={() => { setDraggingPaths([]); setDropTarget('') }}
                  onContextMenu={() => {
                    if (!selectedPaths.includes(entry.path)) {
                      setSelectedPaths([entry.path])
                      setSelected(entry.isDir ? '' : entry.path)
                    }
                  }} onClick={(event) => selectEntry(entry, event)}>
                  <EntryIcon entry={entry} />
                  <span className="files-name">
                    <span>{entry.name}</span>
                    {!entry.isDir && <small>{formatBytes(entry.size)} · {formatRelativeTime(entry.modTime)}</small>}
                  </span>
                  {entry.isDir && <RightOutlined />}
                  <Dropdown trigger={['click']} menu={menu}>
                    <span className="files-more" role="button" tabIndex={0} aria-label={`${entry.name} 的操作`}
                      onPointerDown={(event) => {
                        event.stopPropagation()
                        if (!selectedPaths.includes(entry.path)) {
                          setSelectedPaths([entry.path])
                          setSelected(entry.isDir ? '' : entry.path)
                        }
                      }}
                      onClick={(event) => event.stopPropagation()}
                      onKeyDown={(event) => {
                        if (event.key === 'Enter' || event.key === ' ') {
                          event.preventDefault()
                          event.stopPropagation()
                        }
                      }}>
                      <MoreOutlined />
                    </span>
                  </Dropdown>
                </button>
              </Dropdown>
            })}
          </div>
          </Dropdown>
          <div className="files-hint">{selectedPaths.length ? `已选 ${selectedPaths.length} 项 · Ctrl/Shift+单击多选 · ` : ''}{entries.length} 项{listing?.truncated ? ' · 仅列出前 500 项' : ' · ↑ ↓ 切换 · 右键或更多操作'}</div>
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
              <FileContentView
                key={`${revision}:${file.path}`}
                sessionId={sessionId}
                path={file.path}
                size={file.size}
                allowEdit
                onSaveText={(path, content, expectedRevision) => backend.saveWorkspaceText(sessionId, path, content, expectedRevision)}
              />
            </>
          )}
        </div>
      </div>
      <TextFileEditor
        file={editingFile}
        onClose={() => setEditingFile(null)}
        onSave={(path, content, expectedRevision) => backend.saveWorkspaceText(sessionId, path, content, expectedRevision)}
        onSaved={() => void load(current, cursor, true)}
      />
      <Modal
        open={Boolean(operation)}
        title={operation === 'rename' ? '重命名' : operation === 'create-file' ? '新建文件' : operation === 'create-directory' ? '新建文件夹' : ''}
        okText={operation === 'rename' ? '重命名' : '创建'}
        cancelText="取消"
        confirmLoading={working}
        okButtonProps={{ disabled: !canSubmit }}
        afterOpenChange={(visible) => { if (visible) operationInput.current?.focus() }}
        onCancel={() => setOperation(null)}
        onOk={() => void applyOperation()}
      >
        <p>{operation === 'rename' ? '输入新的文件名或目录名：' : operation === 'create-file' ? '在当前目录创建一个空文件：' : '在当前目录创建文件夹：'}</p>
        <Input ref={operationInput} value={operationValue} onChange={(event) => setOperationValue(event.target.value)}
          onPressEnter={(event) => { if (!event.nativeEvent.isComposing) void applyOperation() }} />
      </Modal>
      <DirectoryPicker
        open={moveOpen}
        mode="workspace"
        initialPath={current}
        title={`移动 ${moveTargets.length} 项到…`}
        hint="只能选择当前会话工作区内的文件夹；源目录自身及子目录会置灰，但可以打开"
        confirmText="移动到此目录"
        browseDirectories={browseWorkspaceDirectories}
        disabledDirectory={path => moveTargets.some(source => isSameOrInsidePath(source, path))}
        onCancel={() => setMoveOpen(false)}
        onConfirm={(path) => moveEntries(moveTargets, path)}
        confirmErrorTitle="移动失败"
      />
    </div>
  )
}

function EntryIcon({ entry }: { entry: DirEntry }) {
  if (entry.isDir) return <FolderOutlined className="files-icon folder" />
  const kind = previewKind(entry.name)
  const Icon = {
    image: FileImageOutlined, video: VideoCameraOutlined, audio: SoundOutlined, pdf: FilePdfOutlined, spreadsheet: FileExcelOutlined, document: FileWordOutlined,
    text: languageForPath(entry.name) ? CodeOutlined : FileOutlined,
  }[kind]
  return <Icon className={`files-icon ${kind}`} />
}
