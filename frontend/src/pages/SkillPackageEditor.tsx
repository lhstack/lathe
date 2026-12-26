import { useCallback, useEffect, useRef, useState } from 'react'
import { Alert, App as AntApp, Button, Input, Modal, Spin, Tooltip } from 'antd'
import { ArrowUpOutlined, DeleteOutlined, FileAddOutlined, FileOutlined, FolderAddOutlined, FolderOutlined, ReloadOutlined, SaveOutlined } from '@ant-design/icons'
import CompactPath from '../components/CompactPath'
import { backend, type SkillPackageEntry, type SkillPackageText } from '../api/backend'
import { actionError } from '../lib/errors'

const ENTRY = 'SKILL.md'
const NEW_SKILL = '---\ndescription:\n---\n\n'

export function CreateSkillDialog({ workDir, scope, root, onClose, onCreated }: {
  workDir: string
  scope: string
  root: string
  onClose: () => void
  onCreated: (directory: string) => void
}) {
  const { message, modal } = AntApp.useApp()
  const [directory, setDirectory] = useState('')
  const [content, setContent] = useState(NEW_SKILL)
  const [busy, setBusy] = useState(false)
  const dirty = !!directory || content !== NEW_SKILL
  useUnsavedWarning(dirty)
  const close = () => {
    if (busy) return
    if (!dirty) return onClose()
    modal.confirm({ title: '放弃新建技能？', content: '尚未创建技能，关闭后将丢失已输入的内容。',
      okText: '放弃修改', cancelText: '继续编辑', okButtonProps: { danger: true }, onOk: onClose })
  }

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
    <Modal open centered maskClosable={false} title="新建技能" width={700} okText="创建并编辑" cancelText="取消"
      okButtonProps={{ disabled: !directory.trim() }} confirmLoading={busy} cancelButtonProps={{ disabled: busy }}
      onOk={() => void create()} onCancel={close}>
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
  const [parent, setParent] = useState('')
  const [selected, setSelected] = useState('')
  const [drafts, setDrafts] = useState<Map<string, Draft>>(new Map())
  const [treeLoading, setTreeLoading] = useState(true)
  const [treeError, setTreeError] = useState('')
  const [reading, setReading] = useState(false)
  const [readError, setReadError] = useState('')
  const [busy, setBusy] = useState(false)
  const request = useRef(0)
  const draft = drafts.get(selected)
  const children = entries.filter(item => parentPath(item.path) === parent)
    .sort((a, b) => Number(b.kind === 'directory') - Number(a.kind === 'directory') || a.path.localeCompare(b.path))
  const dirtyCount = [...drafts.values()].filter(isDirty).length
  useUnsavedWarning(dirtyCount > 0)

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
    return () => { request.current++ }
  }, [refreshTree])

  const select = (item: SkillPackageEntry) => {
    if (item.kind === 'directory') return setParent(item.path)
    request.current++
    setSelected(item.path)
    setReadError('')
    setReading(false)
    if (item.kind === 'text' && !drafts.has(item.path)) void read(item.path)
  }

  const closeFile = () => {
    if (busy) return
    request.current++
    setSelected('')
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
    const label = folder ? '文件夹' : '文件'
    let name = ''
    modal.confirm({
      title: `新建${label}`,
      content: <div className="skill-create-fields">
        <CompactPath label="位置" value={parent ? `${directory}/${parent}` : directory} />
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

  const remove = (entry: SkillPackageEntry) => {
    const { path } = entry
    modal.confirm({
      title: `删除「${path}」？`,
      content: entry.kind === 'directory' ? '只能删除空文件夹。' : '文件将被删除，此文件的未保存修改也会丢失。',
      okText: '删除', cancelText: '取消', okButtonProps: { danger: true },
      onOk: async () => {
        setBusy(true)
        try {
          await backend.deleteSkillEntry(workDir, scope, directory, path)
          setDrafts(previous => { const next = new Map(previous); next.delete(path); return next })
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

  return <>
    <Modal open centered width={700} className="skill-editor-modal" maskClosable={false} onCancel={close}
      title={<div className="skill-editor-modal-title-text" title={directory}>编辑技能目录「{directory}」</div>} footer={null}>
      <section aria-label="技能文件列表" className="skill-editor">
        <div className="skill-editor-toolbar">
          <Button aria-label="返回上级目录" title="返回上级目录" icon={<ArrowUpOutlined />} disabled={!parent || busy || treeLoading}
            onClick={() => setParent(parentPath(parent))} />
          <CompactPath value={parent ? `${directory}/${parent}` : directory} />
          <Button aria-label="新建文件" title="新建文件" icon={<FileAddOutlined />} disabled={busy || treeLoading || !!treeError} onClick={() => createEntry(false)} />
          <Button aria-label="新建文件夹" title="新建文件夹" icon={<FolderAddOutlined />} disabled={busy || treeLoading || !!treeError} onClick={() => createEntry(true)} />
        </div>
        <div className="skill-folder-list" key={parent}>
          {treeError ? <Alert type="error" message={treeError} action={<Button onClick={() => void refreshTree()}>重试</Button>} />
            : treeLoading ? <Spin /> : children.length === 0 ? <div className="skill-editor-note">空文件夹</div>
            : children.map(item => {
              const file = drafts.get(item.path)
              const name = item.path.slice(parent ? parent.length + 1 : 0)
              return <div key={item.path} className="skill-folder-row">
                <button type="button" title={name} disabled={busy} onClick={() => select(item)}>
                  {item.kind === 'directory' ? <FolderOutlined /> : <FileOutlined />}
                  <span>{name}</span>{file && isDirty(file) && <small>未保存</small>}
                </button>
                {item.path !== ENTRY && item.kind !== 'unsupported' && <Button danger type="text" aria-label={`删除条目 ${name}`}
                  icon={<DeleteOutlined />} disabled={busy} onClick={() => remove(item)} />}
              </div>
            })}
        </div>
        <span role="status">{dirtyCount ? `${dirtyCount} 个未保存` : `${children.length} 个条目`}</span>
      </section>
    </Modal>
    {selected && <Modal open centered width={920} className="skill-editor-modal skill-file-modal" maskClosable={false}
      title={<div className="skill-editor-modal-title-text" title={selected}>编辑文件「{selected.split('/').pop()}」</div>}
      footer={null} onCancel={closeFile}>
      <div className="skill-editor" onKeyDown={event => {
        if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') {
          event.preventDefault()
          void save()
        }
      }}>
        <div className="skill-editor-toolbar">
          <Button aria-label="返回文件列表" onClick={closeFile} disabled={busy}>返回</Button>
          <div className="skill-editor-selection">
            <CompactPath value={selected} />
            <span role="status">{dirtyCount ? `${dirtyCount} 个未保存` : ''}</span>
          </div>
          <Button type="primary" className="skill-editor-save" icon={<SaveOutlined />} aria-label="保存文件"
            disabled={!draft || !isDirty(draft) || reading || !!readError} loading={busy} onClick={() => void save()}>保存</Button>
        </div>
        <div className="skill-editor-layout">
          <section className="skill-editor-content" aria-label="文件编辑区">
            {reading ? <Spin /> : readError ? <Alert type="warning" message={readError} /> : draft ? (
              <Input.TextArea aria-label="文件内容" spellCheck={false} value={draft.value} disabled={busy}
                onChange={event => setDrafts(new Map(drafts).set(selected, { ...draft, value: event.target.value }))} />
            ) : <div className="skill-editor-note">仅可编辑不超过 200 KiB 的 UTF-8 普通文件；不跟随符号链接。</div>}
            <div className="skill-editor-footer">
              {draft && <span>{isDirty(draft) ? '当前文件未保存' : '当前文件无修改'}</span>}
              {entries.some(item => item.path === selected && item.kind === 'text') && (
                <Tooltip title="重新载入">
                  <Button type="text" aria-label="重新载入" icon={<ReloadOutlined />} disabled={busy || reading} onClick={reload} />
                </Tooltip>
              )}
            </div>
          </section>
        </div>
      </div>
    </Modal>}
  </>
}

function useUnsavedWarning(dirty: boolean) {
  useEffect(() => {
    if (!dirty) return
    const warn = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = true
    }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty])
}

function editorValue(content: string) {
  return content.replace(/\r\n?/g, '\n')
}

function isDirty(draft: Draft) {
  return draft.value !== editorValue(draft.content)
}

function parentPath(path: string) {
  const lastSlash = path.lastIndexOf('/')
  return lastSlash < 0 ? '' : path.slice(0, lastSlash)
}
