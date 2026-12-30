import { App as AntApp, Button, Input, Modal, Space, Table, Typography } from 'antd'
import { ArrowLeftOutlined, DeleteOutlined, DownloadOutlined, FolderOutlined, ReloadOutlined, EditOutlined, ScissorOutlined, EyeOutlined, FileAddOutlined, FolderAddOutlined, FileOutlined, MoreOutlined } from '@ant-design/icons'
import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent, type MouseEvent as ReactMouseEvent } from 'react'
import type { ColumnsType } from 'antd/es/table'
import { backend, type FileSystemEntry, type FileSystemListing, type FileSystemPreview, type MediaPreview } from '../api/backend'
import { isStreamingMedia } from '../lib/previewKind'
import { FileSystemPreviewView } from '../components/FilePreview'
import TextFileEditor, { type EditableTextFile } from '../components/TextFileEditor'
import DirectoryPicker from '../components/DirectoryPicker'
import { fileSystemDownload, useDownload } from '../components/DownloadProvider'
import { actionError } from '../lib/errors'
import { formatBytes, formatRelativeTime } from '../types/chat'
import { isSameOrInsidePath } from '../lib/movePaths'

const { Text } = Typography
interface ContextMenuState { x: number; y: number; paths: string[]; entry: FileSystemEntry | null }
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

export default function FileSystemPage({ compact }: { compact: boolean }) {
  const { message, modal } = AntApp.useApp()
  const requestDownload = useDownload()
  const [listing, setListing] = useState<FileSystemListing | null>(null)
  const [pathInput, setPathInput] = useState('')
  const [selected, setSelected] = useState<string[]>([])
  const [loading, setLoading] = useState(false)
  const [preview, setPreview] = useState<FileSystemPreview | (MediaPreview & { name: string }) | null>(null)
  const previewRequest = useRef(0)
  const [editingFile, setEditingFile] = useState<EditableTextFile | null>(null)
  const [moveOpen, setMoveOpen] = useState(false)
  const [moveTargets, setMoveTargets] = useState<string[]>([])
  const [renameTarget, setRenameTarget] = useState<FileSystemEntry | null>(null)
  const [newName, setNewName] = useState('')
  const [createKind, setCreateKind] = useState<'file' | 'directory' | null>(null)
  const [createName, setCreateName] = useState('')
  const [contextMenu, setContextMenu] = useState<ContextMenuState | null>(null)
  const [draggingPaths, setDraggingPaths] = useState<string[]>([])
  const [dropTarget, setDropTarget] = useState('')

  const load = useCallback(async (path = '') => {
    setLoading(true)
    setContextMenu(null)
    try {
      const next = await backend.fileSystemList(path)
      setListing(next)
      setPathInput(next.path)
      setSelected([])
    } catch (err) {
      setListing(null)
      setSelected([])
      message.error(actionError('读取目录失败', err))
    } finally {
      setLoading(false)
    }
  }, [message])

  useEffect(() => { void load() }, [load])
  useEffect(() => {
    if (!contextMenu) return
    const close = () => setContextMenu(null)
    window.addEventListener('click', close)
    window.addEventListener('resize', close)
    return () => {
      window.removeEventListener('click', close)
      window.removeEventListener('resize', close)
    }
  }, [contextMenu])

  const closePreview = () => {
    previewRequest.current++
    setPreview(null)
  }
  useEffect(() => () => { previewRequest.current++ }, [])
  const openPreview = async (entry: FileSystemEntry) => {
    const id = ++previewRequest.current
    try {
      const next = isStreamingMedia(entry.path)
        ? { ...await backend.openMediaPreview({ scope: 'filesystem', path: entry.path }), name: entry.name }
        : await backend.fileSystemPreview(entry.path)
      if (id === previewRequest.current) setPreview(next)
    } catch (err) {
      if (id === previewRequest.current) message.error(actionError('打开预览失败', err))
    }
  }

  const beginTextEdit = async (entry: FileSystemEntry) => {
    try {
      const file = await backend.fileSystemPreview(entry.path)
      if (!file.editable || file.binary || file.truncated) {
        message.info('此文件不支持编辑（仅限 200 KiB 内的 UTF-8 文本文件）')
        return
      }
      setEditingFile({ path: file.path, content: file.content, revision: file.revision })
      setContextMenu(null)
    } catch (err) { message.error(actionError('打开编辑器失败', err)) }
  }

  const download = (paths: string[]) => {
    if (!paths.length) return
    setContextMenu(null)
    requestDownload(fileSystemDownload(paths))
  }

  const startMove = (paths: string[]) => {
    if (!paths.length) return
    setMoveTargets(paths)
    setMoveOpen(true)
    setContextMenu(null)
  }

  const move = async (destination: string, paths = moveTargets) => {
    if (!paths.length) return
    try {
      await backend.fileSystemMove(paths, destination)
      message.success(paths.length > 1 ? `移动完成（${paths.length} 项）` : '移动完成')
      setMoveOpen(false)
      setMoveTargets([])
      await load(listing?.path ?? '')
    } catch (err) { message.error(actionError('移动失败', err)) }
  }

  const beginDrag = (entry: FileSystemEntry, event: DragEvent<HTMLTableRowElement>) => {
    const paths = selected.includes(entry.path) ? selected : [entry.path]
    if (!selected.includes(entry.path)) setSelected([entry.path])
    setDraggingPaths(paths)
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('application/x-lathe-filesystem-paths', JSON.stringify(paths))
  }

  const dragOverDestination = (destination: string, event: DragEvent<HTMLElement>) => {
    if (!draggingPaths.length || loading) return
    event.preventDefault()
    event.dataTransfer.dropEffect = 'move'
    setDropTarget(destination)
  }

  const dragLeaveDestination = (destination: string, event: DragEvent<HTMLElement>) => {
    const next = event.relatedTarget
    if (!next || !event.currentTarget.contains(next as Node)) {
      setDropTarget((currentTarget) => currentTarget === destination ? '' : currentTarget)
    }
  }

  const dropDestination = (destination: string, event: DragEvent<HTMLElement>) => {
    event.preventDefault()
    const raw = event.dataTransfer.getData('application/x-lathe-filesystem-paths')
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
    void move(destination, movablePaths)
  }

  const rename = async () => {
    if (!renameTarget || !newName.trim()) return
    try {
      await backend.fileSystemRename(renameTarget.path, newName)
      message.success('重命名完成')
      setRenameTarget(null)
      setNewName('')
      await load(listing?.path ?? '')
    } catch (err) { message.error(actionError('重命名失败', err)) }
  }

  const createEntry = async () => {
    if (!createKind || !listing || !createName.trim()) return
    try {
      if (createKind === 'directory') await backend.createDirectory(listing.path, createName)
      else await backend.fileSystemCreateFile(listing.path, createName)
      message.success(createKind === 'directory' ? '文件夹已创建' : '文件已创建')
      setCreateKind(null)
      setCreateName('')
      await load(listing.path)
    } catch (err) { message.error(actionError(createKind === 'directory' ? '新建文件夹失败' : '新建文件失败', err)) }
  }

  const deleteEntries = (paths: string[]) => {
    if (!paths.length) return
    setContextMenu(null)
    const names = paths.map((path) => path.split(/[\\/]/).pop() || path)
    modal.confirm({
      title: paths.length === 1 ? `删除“${names[0]}”？` : `删除所选 ${paths.length} 项？`,
      content: '删除文件夹会同时永久删除其中的全部内容，此操作无法撤销。',
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          await backend.fileSystemDelete(paths)
          message.success(paths.length === 1 ? '已删除' : `已删除 ${paths.length} 项`)
          await load(listing?.path ?? '')
        } catch (err) {
          message.error(actionError('删除失败', err))
          throw err
        }
      },
    })
  }

  const showContextMenu = (event: ReactMouseEvent, entry: FileSystemEntry | null) => {
    event.preventDefault()
    event.stopPropagation()
    const paths = entry
      ? selected.includes(entry.path) && selected.length > 1 ? selected : [entry.path]
      : selected
    if (entry && !selected.includes(entry.path)) setSelected([entry.path])
    setContextMenu({ x: Math.min(event.clientX, window.innerWidth - 230), y: Math.min(event.clientY, window.innerHeight - 300), paths, entry })
  }

  const columns: ColumnsType<FileSystemEntry> = useMemo(() => [
    { title: '名称', dataIndex: 'name', render: (_, item) => <span className={`fs-name-cell${item.isDir ? ' is-dir' : ''}`}>
      {item.isDir ? <FolderOutlined /> : <FileOutlined />}
      <span className="fs-entry-name">
        {item.name}
        {compact && <small>{item.isDir ? '文件夹' : formatBytes(item.size)} · {formatRelativeTime(item.modTime)}</small>}
      </span>
      {item.isSymlink ? <Text type="secondary" className="fs-link-badge">链接</Text> : null}
    </span> },
    { title: '大小', hidden: compact, dataIndex: 'size', width: 125, render: (size, item) => item.isDir ? '—' : formatBytes(size) },
    { title: '种类', hidden: compact, width: 150, render: (_, item) => item.isDir ? '文件夹' : `${item.name.split('.').pop()?.toUpperCase() || '文件'} 文件` },
    { title: '修改日期', hidden: compact, dataIndex: 'modTime', width: 180, render: (time) => formatRelativeTime(time) },
    { title: '', key: 'more', width: 44, align: 'center', render: (_, item) => <Button className="fs-more" type="text" icon={<MoreOutlined />} aria-label={`${item.name} 的操作`} onClick={(event) => showContextMenu(event, item)} /> },
  ], [selected, compact])

  const rowSelection = {
    selectedRowKeys: selected,
    onChange: (keys: React.Key[]) => setSelected(keys.map(String)),
    columnWidth: 42,
  }

  const archiveSelected = selected.length > 1 || listing?.entries.some(entry => entry.path === selected[0] && entry.isDir)
  const contextActions = contextMenu?.entry ? (() => {
    const item = contextMenu.entry!
    const paths = contextMenu.paths
    return [
      ...(!item.isDir && item.editable && paths.length === 1 ? [{ label: '编辑文本', icon: <EditOutlined />, run: () => void beginTextEdit(item) }] : []),
      ...(!item.isDir && paths.length === 1 ? [{ label: '快速预览', icon: <EyeOutlined />, run: () => void openPreview(item) }] : []),
      { label: paths.length > 1 ? `移动所选项目（${paths.length}）…` : '移动到…', icon: <ScissorOutlined />, run: () => startMove(paths) },
      { label: paths.length > 1 ? '压缩并下载所选项目' : item.isDir ? '压缩并下载' : '下载', icon: <DownloadOutlined />, run: () => void download(paths) },
      ...(paths.length === 1 ? [{ label: '重命名…', icon: <EditOutlined />, run: () => { setRenameTarget(item); setNewName(item.name); setContextMenu(null) } }] : []),
      { label: paths.length > 1 ? `删除所选项目（${paths.length}）…` : item.isDir ? '删除文件夹…' : '删除文件…', icon: <DeleteOutlined />, run: () => deleteEntries(paths) },
    ]
  })() : [
    { label: '新建文件', icon: <FileAddOutlined />, run: () => { setCreateKind('file'); setCreateName(''); setContextMenu(null) } },
    { label: '新建文件夹', icon: <FolderAddOutlined />, run: () => { setCreateKind('directory'); setCreateName(''); setContextMenu(null) } },
    ...(selected.length ? [
      { label: `移动所选项目（${selected.length}）…`, icon: <ScissorOutlined />, run: () => startMove(selected) },
      { label: archiveSelected ? '压缩并下载所选项目' : '下载', icon: <DownloadOutlined />, run: () => void download(selected) },
      { label: `删除所选项目（${selected.length}）…`, icon: <DeleteOutlined />, run: () => deleteEntries(selected) },
    ] : []),
  ]

  return <main className="page-pane filesystem-pane">
    <header className="page-head filesystem-head">
      <div className="filesystem-title">
        <div className="page-title">文件</div>
        <Text type="secondary" className="page-sub">在此设备上浏览和管理文件</Text>
      </div>
      <Space>
        <Button icon={<ArrowLeftOutlined />} disabled={!listing?.parent} onClick={() => listing?.parent && void load(listing.parent)}>上级</Button>
        <Button icon={<ReloadOutlined />} onClick={() => void load(listing?.path ?? '')}>刷新</Button>
      </Space>
    </header>
    <div className={`filesystem-pathbar${listing?.path && dropTarget === listing.path ? ' is-drop-target' : ''}`}
      onDragOver={(event) => listing?.path && dragOverDestination(listing.path, event)}
      onDragLeave={(event) => listing?.path && dragLeaveDestination(listing.path, event)}
      onDrop={(event) => listing?.path && dropDestination(listing.path, event)}>
      <Input value={pathInput} onChange={(event) => setPathInput(event.target.value)} onPressEnter={() => void load(pathInput)} placeholder="输入任意绝对目录路径" />
      <Button onClick={() => void load(pathInput)}>前往</Button>
      <span className="fs-path-current" title={listing?.path}>{listing?.path ?? ''}</span>
    </div>
    <div className="filesystem-toolbar">
      <span className="fs-selection-count">{selected.length ? `已选择 ${selected.length} 项` : '项目'}</span>
      <span className="fs-toolbar-spacer" />
      <Button icon={<ScissorOutlined />} disabled={!selected.length} onClick={() => startMove(selected)}>移动</Button>
      <Button icon={<DownloadOutlined />} disabled={!selected.length} onClick={() => download(selected)}>{archiveSelected ? '压缩下载' : '下载'}</Button>
      <Button icon={<FolderAddOutlined />} onClick={() => { setCreateKind('directory'); setCreateName('') }}>新建文件夹</Button>
      <Button icon={<FileAddOutlined />} onClick={() => { setCreateKind('file'); setCreateName('') }}>新建文件</Button>
    </div>
    {listing?.truncated ? <div className="filesystem-notice">目录项目超过 1000 个，仅显示前 1000 项。</div> : null}
    <div className="filesystem-list-region" onContextMenu={(event) => {
      if ((event.target as HTMLElement).closest('tr[data-row-key]')) return
      showContextMenu(event, null)
    }}>
      <Table<FileSystemEntry>
        className={`filesystem-table${listing && !listing.entries.length ? ' is-empty' : ''}`}
        locale={{ emptyText: null }}
        rowKey="path"
        size="middle"
        loading={loading}
        tableLayout={compact ? 'fixed' : 'auto'}
        columns={columns}
        dataSource={listing?.entries ?? []}
        pagination={false}
        rowSelection={rowSelection}
        rowClassName={(item) => [
          dropTarget === item.path ? 'fs-drop-target' : '',
          draggingPaths.includes(item.path) ? 'fs-dragging' : '',
        ].filter(Boolean).join(' ')}
        onRow={(item) => ({
          draggable: !loading,
          onDragStart: (event) => beginDrag(item, event),
          onDragOver: (event) => item.isDir && dragOverDestination(item.path, event),
          onDragLeave: (event) => item.isDir && dragLeaveDestination(item.path, event),
          onDrop: (event) => item.isDir && dropDestination(item.path, event),
          onDragEnd: () => { setDraggingPaths([]); setDropTarget('') },
          onContextMenu: (event) => showContextMenu(event, item),
          onClick: (event) => {
            if ((event.target as HTMLElement).closest('.ant-table-selection-column, .fs-more')) return
            if (compact) return item.isDir ? void load(item.path) : void openPreview(item)
            setSelected((current) => {
              if (event.metaKey || event.ctrlKey) return current.includes(item.path) ? current.filter((path) => path !== item.path) : [...current, item.path]
              return current.length === 1 && current[0] === item.path ? current : [item.path]
            })
          },
          onDoubleClick: compact ? undefined : () => item.isDir ? void load(item.path) : void openPreview(item),
        })}
      />
      {!loading && listing?.entries.length === 0 ? <div className="filesystem-empty" onContextMenu={(event) => showContextMenu(event, null)}>
        <FolderOutlined /><span>此文件夹为空</span><span>{compact ? '使用上方工具栏新建文件或文件夹' : '右键可新建文件或文件夹'}</span>
      </div> : null}
    </div>
    {contextMenu ? <div className="filesystem-context-menu" style={{ left: contextMenu.x, top: contextMenu.y }} onContextMenu={(event) => event.preventDefault()}>
      {contextActions.map((action) => <button type="button" key={action.label} onClick={action.run}>{action.icon}<span>{action.label}</span></button>)}
    </div> : null}
    <DirectoryPicker
      open={moveOpen}
      initialPath={listing?.path ?? ''}
      title={`移动 ${moveTargets.length} 项到…`}
      confirmText="移动到此目录"
      disabledDirectory={path => moveTargets.some(source => isSameOrInsidePath(source, path))}
      onCancel={() => setMoveOpen(false)}
      onConfirm={move}
    />
    <Modal title="重命名" open={renameTarget !== null} onCancel={() => setRenameTarget(null)} onOk={() => void rename()} okText="重命名" cancelText="取消">
      <Input autoFocus value={newName} onChange={(event) => setNewName(event.target.value)} onPressEnter={() => void rename()} />
    </Modal>
    <Modal title={createKind === 'directory' ? '新建文件夹' : '新建文件'} open={createKind !== null} onCancel={() => setCreateKind(null)} onOk={() => void createEntry()} okText="创建" cancelText="取消">
      <Input autoFocus value={createName} onChange={(event) => setCreateName(event.target.value)} onPressEnter={() => void createEntry()} placeholder={createKind === 'directory' ? '文件夹名称' : '文件名（可包含扩展名）'} />
    </Modal>
    {preview && <Modal className="filesystem-preview-modal" title={<Space>
      <span>{preview.name}</span>
      <Button size="small" icon={<DownloadOutlined />} onClick={() => download([preview.path])}>下载</Button>
    </Space>} open footer={null} width={900} onCancel={closePreview}>
      <div className="filesystem-preview"><FileSystemPreviewView key={preview.path} item={preview} onSaveText={(path, content, revision) => backend.fileSystemSaveText(path, content, revision)} /></div>
    </Modal>}
    <TextFileEditor
      file={editingFile}
      onClose={() => setEditingFile(null)}
      onSave={(path, content, expectedRevision) => backend.fileSystemSaveText(path, content, expectedRevision)}
      onSaved={() => void load(listing?.path ?? '')}
    />
  </main>
}
