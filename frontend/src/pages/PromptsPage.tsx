import { useEffect, useMemo, useRef, useState } from 'react'
import { Alert, App as AntApp, Button, Checkbox, Empty, Input, Modal, Pagination, Spin } from 'antd'
import { CopyOutlined, DeleteOutlined, DownloadOutlined, EditOutlined, EyeOutlined, PlusOutlined, ReloadOutlined, SearchOutlined, UploadOutlined } from '@ant-design/icons'
import { backend, type Prompt, type PromptPreview, type PromptPreviewPage } from '../api/backend'
import { isWeb } from '../api/web'
import DirectoryPicker from '../components/DirectoryPicker'
import { promptDownload, useDownload } from '../components/DownloadProvider'
import { actionError } from '../lib/errors'
import { CatalogAction } from './ModelCatalogPage'
import './PromptsPage.css'

const emptyPrompt: Prompt = { id: '', name: '', content: '', createdAt: 0, updatedAt: 0 }
const emptyPage: PromptPreviewPage = { items: [], total: 0 }
type PromptTarget = { id: string; mode: 'view' | 'edit' }
const date = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short', hour12: false })

export default function PromptsPage({ onChanged }: { onChanged: () => void }) {
  const { message, modal } = AntApp.useApp()
  const download = useDownload()
  const content = useRef<HTMLDivElement>(null)
  const [query, setQuery] = useState('')
  const [keyword, setKeyword] = useState('')
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(10)
  const [revision, setRevision] = useState(0)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [{ items, total }, setResult] = useState(emptyPage)
  const [selected, setSelected] = useState(new Set<string>())
  const [target, setTarget] = useState<PromptTarget>()
  const [importing, setImporting] = useState(false)

  useEffect(() => {
    if (query.trim() === keyword) return
    const timer = window.setTimeout(() => {
      setKeyword(query.trim())
      setPage(1)
    }, 220)
    return () => window.clearTimeout(timer)
  }, [query, keyword])

  useEffect(() => {
    if (content.current) content.current.scrollTop = 0
  }, [keyword, page, size])

  useEffect(() => {
    let cancelled = false
    setLoading(true)
    setError('')
    void backend.listPromptPreviews(keyword, page, size).then(result => {
      if (cancelled) return
      const last = Math.max(1, Math.ceil(result.total / size))
      if (page > last) {
        setPage(last)
        return
      }
      setResult(result)
    }).catch(err => {
      if (cancelled) return
      setResult(emptyPage)
      setError(actionError('查询提示词失败', err))
    }).finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [keyword, page, size, revision])

  const refresh = () => setRevision(n => n + 1)
  const saved = () => {
    setTarget(undefined)
    setImporting(false)
    if (!target?.id) {
      setPage(1)
      setKeyword('')
      setQuery('')
      if (content.current) content.current.scrollTop = 0
    }
    refresh()
    onChanged()
  }
  const choose = (rows: PromptPreview[], checked: boolean) => {
    const next = new Set(selected)
    for (const { id } of rows) {
      if (checked) next.add(id)
      else next.delete(id)
    }
    if (next.size > 1000) {
      message.warning('每次最多选择 1000 条，请分批操作')
      return
    }
    setSelected(next)
  }
  const here = items.filter(item => selected.has(item.id)).length
  const elsewhere = selected.size - here
  const remove = (ids: string[], name?: string) => {
    modal.confirm({
      title: name ? `删除提示词「${name}」？` : `删除选中的 ${ids.length} 条提示词？`,
      content: `${!name && elsewhere ? `其中 ${elsewhere} 条不在本页。` : ''}引用这些提示词的会话将取消选择。此操作无法撤销。`,
      okText: '删除', cancelText: '取消', okButtonProps: { danger: true },
      onOk: async () => {
        try {
          await backend.deletePrompts(ids)
          setSelected(prev => {
            const next = new Set(prev)
            ids.forEach(id => next.delete(id))
            return next
          })
          message.success(`已删除 ${ids.length} 条提示词`)
          refresh()
          onChanged()
        } catch (err) {
          message.error(actionError('删除提示词失败', err))
          throw err
        }
      },
    })
  }

  return <section className="page-pane model-catalog prompts-page" aria-labelledby="prompts-title">
    <header className="page-head">
      <div>
        <h1 id="prompts-title" className="page-title">提示词管理</h1>
        <div className="page-sub">在会话状态栏单选提示词，优先于工作区 AGENTS.md。编辑后从下一轮生效。</div>
      </div>
      <Button className="catalog-action" size="small" icon={<ReloadOutlined />} loading={loading}
        onClick={() => { setSelected(new Set()); refresh() }}>刷新</Button>
    </header>
    <div className="model-catalog-toolbar">
      <Checkbox className="catalog-page-check" disabled={loading || !items.length}
        checked={here > 0 && here === items.length} indeterminate={here > 0 && here < items.length}
        onChange={e => choose(items, e.target.checked)}>全选本页</Checkbox>
      <div className="catalog-search">
        <Input allowClear prefix={<SearchOutlined />} aria-label="搜索提示词" placeholder="搜索名称或内容"
          value={query} onChange={e => setQuery(e.target.value)} />
        <span aria-live="polite">共 {total} 条</span>
      </div>
      <div className="catalog-selection">
        <span aria-live="polite">已选 {selected.size} 条{elsewhere > 0 && <small>其中 {elsewhere} 条不在本页</small>}</span>
        {selected.size > 0 && <Button type="text" size="small" onClick={() => setSelected(new Set())}>清空选择</Button>}
      </div>
      <div className="catalog-actions" role="group" aria-label="提示词操作">
        <CatalogAction label="新增" icon={<PlusOutlined />} onClick={() => setTarget({ id: '', mode: 'edit' })} />
        <CatalogAction label="批量导入" icon={<UploadOutlined />} onClick={() => setImporting(true)} />
        <CatalogAction label="批量导出" icon={<DownloadOutlined />} disabled={loading || !selected.size}
          onClick={() => download(promptDownload([...selected]))} />
        <CatalogAction label="批量删除" icon={<DeleteOutlined />} danger disabled={loading || !selected.size}
          onClick={() => remove([...selected])} />
      </div>
    </div>
    <div className="model-catalog-content" ref={content}>
      {error && <Alert type="error" showIcon message={error} />}
      <Spin spinning={loading}>
        {items.length ? <div role="list" aria-label="提示词列表">
          {items.map(item => <article key={item.id} role="listitem" className={`model-preset prompt-row${selected.has(item.id) ? ' selected' : ''}`}>
            <Checkbox className="model-preset-check" aria-label={`选择 ${item.name}`} checked={selected.has(item.id)}
              onChange={e => choose([item], e.target.checked)} />
            <button type="button" className="prompt-summary" aria-label={`查看全文 ${item.name}`} aria-haspopup="dialog"
              onClick={() => setTarget({ id: item.id, mode: 'view' })}>
              <span className="prompt-heading">
                <strong title={item.name}>{item.name}</strong>
                <small>{item.charCount} 字符</small>
                <span className="prompt-view"><EyeOutlined /> 查看全文</span>
              </span>
              <span className="prompt-excerpt">{item.excerpt}</span>
            </button>
            <div className="prompt-dates">
              <small>创建 {date.format(item.createdAt)}</small>
              <small>更新 {date.format(item.updatedAt)}</small>
            </div>
            <div className="model-preset-actions">
              <Button className="catalog-action catalog-edit" size="small" icon={<EditOutlined />} aria-label={`编辑 ${item.name}`}
                onClick={() => setTarget({ id: item.id, mode: 'edit' })}>编辑</Button>
              <Button className="catalog-action catalog-delete" size="small" danger icon={<DeleteOutlined />} aria-label={`删除 ${item.name}`}
                onClick={() => remove([item.id], item.name)}>删除</Button>
            </div>
          </article>)}
        </div> : !loading && !error && <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={keyword ? '没有匹配的提示词' : '暂无提示词，可新增或批量导入'} />}
      </Spin>
    </div>
    <footer className="model-catalog-pagination" aria-label="提示词分页">
      <Pagination size="small" current={page} pageSize={size} total={total} showLessItems
        showSizeChanger pageSizeOptions={[10, 20, 50]} onChange={(next, count) => {
          setPage(count === size ? next : 1)
          setSize(count)
        }} />
    </footer>
    {target && <PromptDialog key={target.id} target={target} onClose={() => setTarget(undefined)} onSaved={saved} />}
    {importing && <PromptImport onClose={() => setImporting(false)} onSaved={saved} />}
  </section>
}

interface DialogProps {
  onClose: () => void
  onSaved: () => void
}

function PromptDialog({ target: { id, mode }, onClose, onSaved }: DialogProps & { target: PromptTarget }) {
  const { message } = AntApp.useApp()
  const [editing, setEditing] = useState(mode === 'edit')
  const [draft, setDraft] = useState<Prompt | undefined>(id ? undefined : emptyPrompt)
  const charCount = useMemo(() => Array.from(draft?.content ?? '').length, [draft?.content])
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!id) return
    let cancelled = false
    void backend.getPrompt(id).then(prompt => {
      if (cancelled) return
      if (prompt?.id !== id || typeof prompt.content !== 'string') throw new Error('未获取到完整正文，请刷新后重试')
      setDraft(prompt)
    }).catch(err => {
      if (!cancelled) setError(actionError('读取提示词失败', err))
    })
    return () => { cancelled = true }
  }, [id])

  const copy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      message.success('已复制全文')
    } catch (err) {
      message.error(actionError('复制失败，请手动选择正文复制', err))
    }
  }
  const save = async () => {
    if (!draft || !editing || saving) return
    setSaving(true)
    setError('')
    try {
      await backend.savePrompt(draft)
      message.success('提示词已保存')
      onSaved()
    } catch (err) {
      setError(actionError('保存提示词失败', err))
    } finally {
      setSaving(false)
    }
  }

  const title = !id ? '新增提示词' : editing ? '编辑提示词' : '提示词详情'
  const footer = <>
    <Button disabled={saving} onClick={onClose}>{editing ? '取消' : '关闭'}</Button>
    {draft && (editing ? <Button type="primary" loading={saving} onClick={() => void save()}
      disabled={!draft.name.trim() || !draft.content.trim()}>保存</Button> : <>
      <Button icon={<CopyOutlined />} onClick={() => void copy(draft.content)}>复制全文</Button>
      <Button type="primary" icon={<EditOutlined />} onClick={() => setEditing(true)}>编辑</Button>
    </>)}
  </>
  return <Modal open centered width={840} className="prompt-dialog" title={title} footer={footer}
    onCancel={() => { if (!saving) onClose() }}>
    {!draft && !error && <div className="prompt-loading" role="status"><Spin />正在读取提示词…</div>}
    {draft && (editing ? <>
      <label>提示词名称<Input autoFocus={!id} placeholder="例如：代码审查" disabled={saving} value={draft.name}
        onChange={e => setDraft({ ...draft, name: e.target.value })} /></label>
      <label className="prompt-body-field">
        <span className="prompt-heading">提示词内容<small aria-hidden="true">{charCount} 字符</small></span>
        <Input.TextArea disabled={saving} value={draft.content} placeholder="输入角色、任务约束或输出格式…"
          onChange={e => setDraft({ ...draft, content: e.target.value })} />
      </label>
    </> : <>
      <div className="prompt-heading"><strong>{draft.name}</strong><small>{charCount} 字符</small></div>
      <div className="prompt-full-text" role="region" aria-label="提示词全文" tabIndex={0}>{draft.content}</div>
    </>)}
    {error && <Alert type="error" message={error} showIcon />}
  </Modal>
}

function PromptImport({ onClose, onSaved }: DialogProps) {
  const { message } = AntApp.useApp()
  const [source, setSource] = useState<File | string>()
  const [picking, setPicking] = useState(false)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const submit = async () => {
    if (!source || picking || saving) return
    setSaving(true)
    setError('')
    try {
      const count = typeof source === 'string' ? await backend.importPromptFile(source) : await importFile(source)
      message.success(`已导入 ${count} 条提示词`)
      onSaved()
    } catch (err) {
      setError(actionError('导入提示词失败', err))
    } finally {
      setSaving(false)
    }
  }
  return <Modal open centered className="prompt-dialog" title="批量导入提示词" okText="导入" cancelText="取消"
    onCancel={() => { if (!saving && !picking) onClose() }} onOk={() => void submit()} confirmLoading={saving}
    okButtonProps={{ disabled: !source || picking }}>
    <p>选择 UTF-8 JSON 数组文件，最多 1000 条、8 MiB。同名或格式错误时整批取消，不覆盖已有提示词。</p>
    <code>{'[{"name":"翻译","content":"请翻译为中文。"}]'}</code>
    {isWeb ? <input disabled={saving} aria-label="选择 JSON 文件" type="file" accept=".json,application/json"
      onChange={e => { setSource(e.target.files?.[0]); setError('') }} /> : <div className="catalog-import-picker">
      <Button disabled={saving} onClick={() => setPicking(true)}>选择 JSON 文件</Button>
      <span aria-live="polite">{typeof source === 'string' ? source : '未选择文件'}</span>
    </div>}
    {error && <Alert type="error" message={error} showIcon />}
    {picking && <DirectoryPicker open zIndex={1200} title="选择 JSON 文件" confirmText="选择此文件"
      browseFiles={backend.browsePromptJSON} onCancel={() => setPicking(false)}
      onConfirm={path => { setSource(path); setError(''); setPicking(false) }} />}
  </Modal>
}

async function importFile(file: File) {
  if (file.size > 8 * 1024 * 1024) throw new Error('提示词文件不能超过 8 MiB')
  const bytes = await file.arrayBuffer()
  let text: string
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(bytes)
  } catch {
    throw new Error('请使用 UTF-8 编码的 JSON 文件')
  }
  return backend.importPrompts(text)
}
