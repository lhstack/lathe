import { useCallback, useEffect, useRef, useState } from 'react'
import { Alert, App as AntApp, Button, Input, Modal, Spin, Tooltip, Tree, type TreeDataNode } from 'antd'
import { DeleteOutlined, FileAddOutlined, FileOutlined, FolderAddOutlined, FolderOutlined, MenuFoldOutlined, MenuUnfoldOutlined, ReloadOutlined, SaveOutlined } from '@ant-design/icons'
import { backend, type SkillPackageEntry, type SkillPackageText } from '../api/backend'
import { actionError } from '../lib/errors'

const ENTRY = 'SKILL.md'

export function CreateSkillDialog({ workDir, scope, root, onClose, onCreated }: {
  workDir: string
  scope: string
  root: string
  onClose: () => void
  onCreated: (directory: string) => void
}) {
  const { message } = AntApp.useApp()
  const [directory, setDirectory] = useState('')
  const [content, setContent] = useState('---\ndescription:\n---\n\n')
  const [busy, setBusy] = useState(false)

  const create = async () => {
    const name = directory.trim()
    if (!name || busy) return
    setBusy(true)
    try {
      await backend.createSkillPackage(workDir, scope, name, content)
      message.success('技能已创建')
      onCreated(name)
    } catch (err) {
      message.error(actionError('新建技能失败', err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal open title="新建技能" width={700} okText="创建并编辑" cancelText="取消"
      okButtonProps={{ disabled: !directory.trim() }} confirmLoading={busy} cancelButtonProps={{ disabled: busy }}
      onOk={() => void create()} onCancel={busy ? undefined : onClose}>
      <div className="skill-create-fields">
        <label>
          技能目录名称
          <Input value={directory} onChange={event => setDirectory(event.target.value)} disabled={busy}
            placeholder="例如 code-review" />
        </label>
        <code>{root}/{directory.trim() || '<目录名称>'}/{ENTRY}</code>
        <label>
          {ENTRY}
          <Input.TextArea rows={12} spellCheck={false} value={content} disabled={busy}
            onChange={event => setContent(event.target.value)} />
        </label>
        <span>目录名可用汉字、小写字母、数字、连字符和下划线。不填 name 时使用目录名；description 用来说明何时使用技能。</span>
      </div>
    </Modal>
  )
}

interface Draft extends SkillPackageText {
  value: string
}

export default function SkillPackageEditor({ workDir, scope, directory, onClose, onChanged }: {
  workDir: string
  scope: string
  directory: string
  onClose: () => void
  onChanged: () => void
}) {
  const { message, modal } = AntApp.useApp()
  const [entries, setEntries] = useState<SkillPackageEntry[]>([])
  const [selected, setSelected] = useState(ENTRY)
  const [expanded, setExpanded] = useState<string[]>([])
  const [drafts, setDrafts] = useState<Map<string, Draft>>(new Map())
  const [showTree, setShowTree] = useState(true)
  const [treeLoading, setTreeLoading] = useState(true)
  const [treeError, setTreeError] = useState('')
  const [reading, setReading] = useState(true)
  const [readError, setReadError] = useState('')
  const [busy, setBusy] = useState(false)
  const request = useRef(0)
  const draft = drafts.get(selected)
  const entry = entries.find(item => item.path === selected)
  const dirtyCount = [...drafts.values()].filter(isDirty).length

  const refreshTree = useCallback(async () => {
    setTreeLoading(true)
    setTreeError('')
    try {
      setEntries(await backend.listSkillFiles(workDir, scope, directory))
    } catch (err) {
      setTreeError(actionError('加载技能文件树失败', err))
    } finally {
      setTreeLoading(false)
    }
  }, [workDir, scope, directory])

  const read = useCallback(async (path: string) => {
    const id = ++request.current
    setReading(true)
    setReadError('')
    try {
      const file = await backend.readSkillFile(workDir, scope, directory, path)
      if (request.current === id) {
        setDrafts(previous => new Map(previous).set(path, { ...file, value: editorValue(file.content) }))
      }
    } catch (err) {
      if (request.current === id) setReadError(actionError('读取技能文件失败', err))
    } finally {
      if (request.current === id) setReading(false)
    }
  }, [workDir, scope, directory])

  useEffect(() => {
    void refreshTree()
    void read(ENTRY)
    return () => { request.current++ }
  }, [refreshTree, read])

  const select = (item: SkillPackageEntry) => {
    request.current++
    setSelected(item.path)
    setReadError('')
    setReading(false)
    if (item.kind !== 'directory' && window.matchMedia('(max-width: 600px)').matches) setShowTree(false)
    if (item.kind === 'text' && !drafts.has(item.path)) void read(item.path)
  }

  const close = () => {
    if (busy) return
    if (!dirtyCount) return onClose()
    modal.confirm({ title: '放弃未保存的修改？', content: `有 ${dirtyCount} 个文件未保存。`,
      okText: '放弃修改', okButtonProps: { danger: true }, cancelText: '继续编辑', onOk: onClose })
  }

  const save = async () => {
    if (!draft || !isDirty(draft) || busy || reading) return
    setBusy(true)
    const content = draft.content.includes('\r\n') && !draft.content.replace(/\r\n/g, '').includes('\n')
      ? draft.value.replace(/\n/g, '\r\n') : draft.value
    try {
      const revision = await backend.saveSkillFile(workDir, scope, directory, selected, content, draft.revision)
      setDrafts(previous => new Map(previous).set(selected, { content, revision, value: draft.value }))
      if (selected === ENTRY) onChanged()
      message.success(`已保存 ${selected}`)
    } catch (err) {
      message.error(actionError('保存技能文件失败', err))
    } finally {
      setBusy(false)
    }
  }

  const reload = () => {
    if (!draft || !isDirty(draft)) return void read(selected)
    modal.confirm({ title: '重新载入并放弃此文件的修改？', okText: '重新载入', cancelText: '取消',
      onOk: () => read(selected) })
  }

  const createEntry = (folder: boolean) => {
    const parent = entry?.kind === 'directory' ? entry.path : selected.split('/').slice(0, -1).join('/')
    const label = folder ? '文件夹' : '文件'
    let name = ''
    modal.confirm({
      title: `新建${label}`,
      content: <div className="skill-create-fields">
        <code>位置：{parent || directory}</code>
        <Input aria-label={`${label}名称`} placeholder={folder ? '例如 scripts' : '例如 guide.md'}
          onChange={event => { name = event.target.value.trim() }} />
      </div>,
      okText: '创建', cancelText: '取消',
      onOk: async () => {
        if (!name || /[/\\]/.test(name)) {
          message.warning(`请输入${label}名称，不要包含路径分隔符`)
          throw new Error('invalid entry name')
        }
        const path = parent ? `${parent}/${name}` : name
        setBusy(true)
        try {
          await backend.createSkillEntry(workDir, scope, directory, path, folder)
          if (parent) setExpanded(previous => [...new Set([...previous, parent])])
          select({ path, kind: folder ? 'directory' : 'text' })
          await refreshTree()
        } catch (err) {
          message.error(actionError(`新建${label}失败`, err))
          throw err
        } finally {
          setBusy(false)
        }
      },
    })
  }

  const remove = () => {
    modal.confirm({
      title: `删除「${selected}」？`,
      content: entry?.kind === 'directory' ? '只能删除空文件夹。' : '文件将被删除，此文件的未保存修改也会丢失。',
      okText: '删除', cancelText: '取消', okButtonProps: { danger: true },
      onOk: async () => {
        setBusy(true)
        try {
          await backend.deleteSkillEntry(workDir, scope, directory, selected)
          setDrafts(previous => { const next = new Map(previous); next.delete(selected); return next })
          select({ path: ENTRY, kind: 'text' })
          await refreshTree()
        } catch (err) {
          message.error(actionError('删除技能文件失败', err))
          throw err
        } finally {
          setBusy(false)
        }
      },
    })
  }

  return (
    <Modal open centered width={980} className="skill-editor-modal"
      title={
        <div className="skill-editor-modal-title">
          <span className="skill-editor-modal-title-text">编辑技能目录「{directory}」</span>
          <div className="skill-editor-modal-title-actions">
            <Tooltip title={showTree ? '收起文件列表' : '选择文件'}>
              <Button
                type="text"
                size="small"
                className="skill-editor-tree-toggle"
                icon={showTree ? <MenuFoldOutlined /> : <MenuUnfoldOutlined />}
                aria-expanded={showTree}
                aria-controls="skill-editor-tree"
                aria-label={showTree ? '收起文件列表' : '选择文件'}
                onClick={() => setShowTree(!showTree)}
              />
            </Tooltip>
            <Tooltip title="保存文件">
              <Button
                type="primary"
                size="small"
                className="skill-editor-save"
                icon={<SaveOutlined />}
                aria-label="保存文件"
                disabled={!draft || !isDirty(draft) || reading || !!readError}
                loading={busy}
                onClick={() => void save()}
              />
            </Tooltip>
          </div>
        </div>
      }
      footer={null} maskClosable={false} onCancel={close}>
      <div className="skill-editor" onKeyDown={event => {
        if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') {
          event.preventDefault()
          void save()
        }
      }}>
        <div className="skill-editor-toolbar">
          <div className="skill-editor-selection">
            <code title={selected}>{selected}</code>
            <span role="status">{dirtyCount ? `${dirtyCount} 个未保存` : ''}</span>
          </div>
        </div>
        <div className={`skill-editor-layout${showTree ? '' : ' tree-hidden'}`}>
          <aside id="skill-editor-tree" className={`skill-editor-sidebar${showTree ? ' visible' : ''}`} aria-label="技能文件列表">
            <div className="skill-editor-tree-actions">
              <Tooltip title="新建文件">
                <Button size="small" type="text" icon={<FileAddOutlined />} aria-label="新建文件" disabled={busy || treeLoading || !!treeError} onClick={() => createEntry(false)} />
              </Tooltip>
              <Tooltip title="新建文件夹">
                <Button size="small" type="text" icon={<FolderAddOutlined />} aria-label="新建文件夹" disabled={busy || treeLoading || !!treeError} onClick={() => createEntry(true)} />
              </Tooltip>
            </div>
            {treeError ? <Alert type="error" message={treeError} action={<Button onClick={() => void refreshTree()}>重试</Button>} /> :
              <Spin spinning={treeLoading}>
                <Tree blockNode showIcon virtual={false} disabled={busy} treeData={makeTree(entries, drafts)}
                  expandedKeys={expanded} selectedKeys={[selected]}
                  onExpand={keys => setExpanded(keys.map(String))}
                  onSelect={(_, { node }) => {
                    const item = entries.find(item => item.path === node.key)
                    if (item) select(item)
                  }} />
              </Spin>}
          </aside>
          <section className="skill-editor-content" aria-label="文件编辑区">
            {reading ? <Spin /> : readError ? <Alert type="warning" message={readError} /> : draft ? (
              <Input.TextArea aria-label="文件内容" spellCheck={false} value={draft.value} disabled={busy}
                onChange={event => setDrafts(new Map(drafts).set(selected, { ...draft, value: event.target.value }))} />
            ) : <div className="skill-editor-note">{entry?.kind === 'directory'
              ? '已选中文件夹，可在其中新建文件或文件夹。'
              : '此条目不支持文本编辑。仅可编辑不超过 200 KiB 的 UTF-8 普通文件；不跟随符号链接。'}</div>}
            <div className="skill-editor-footer">
              {entry?.kind === 'text' && (
                <Tooltip title="重新载入">
                  <Button type="text" aria-label="重新载入" icon={<ReloadOutlined />} disabled={busy || reading} onClick={reload} />
                </Tooltip>
              )}
              {entry && selected !== ENTRY && entry.kind !== 'unsupported' && (
                <Tooltip title="删除条目">
                  <Button type="text" danger aria-label="删除条目" icon={<DeleteOutlined />} disabled={busy || reading} onClick={remove} />
                </Tooltip>
              )}
            </div>
          </section>
        </div>
      </div>
    </Modal>
  )
}

function editorValue(content: string) {
  return content.replace(/\r\n?/g, '\n')
}

function isDirty(draft: Draft) {
  return draft.value !== editorValue(draft.content)
}

function makeTree(entries: SkillPackageEntry[], drafts: Map<string, Draft>): TreeDataNode[] {
  const nodes = new Map<string, TreeDataNode>()
  const roots: TreeDataNode[] = []
  for (const entry of entries) {
    const parts = entry.path.split('/')
    const name = parts.pop()
    const draft = drafts.get(entry.path)
    const node: TreeDataNode = {
      key: entry.path,
      title: <span title={entry.path}>{name}{draft && isDirty(draft) ? ' •' : ''}</span>,
      icon: entry.kind === 'directory' ? <FolderOutlined /> : <FileOutlined />,
      isLeaf: entry.kind !== 'directory',
      children: [],
    }
    nodes.set(entry.path, node)
    const parent = nodes.get(parts.join('/'))
    if (parent) parent.children!.push(node)
    else roots.push(node)
  }
  return roots
}
