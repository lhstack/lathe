import { useEffect, useRef, useState, type ReactNode } from 'react'
import { App, Button, Checkbox, Empty, Input, Modal, Pagination, Select, Tag } from 'antd'
import { DeleteOutlined, DownloadOutlined, UndoOutlined } from '@ant-design/icons'
import { backend, type GenerationDiscovery, type GenerationKind, type GenerationListAPI, type GenerationModel, type GenerationProvider, type GenerationView } from '../api/backend'
import { kindLabel, kinds } from '../components/GenerationPicker'
import { actionError } from '../lib/errors'
import { toolLabel } from '../types/chat'

function useChecked() {
  const [checked, setChecked] = useState(new Set<string>())
  function choose(ids: string[], value: boolean) {
    setChecked(prev => {
      const next = new Set(prev)
      for (const id of ids) {
        if (value) next.add(id)
        else next.delete(id)
      }
      return next
    })
  }
  return { checked, choose, clear: () => setChecked(new Set()) }
}

type CatalogProps = {
  presets: GenerationModel[]
  filtered: GenerationModel[]
  filterKey: string
  loading: boolean
  refresh: () => void
  row: (model: GenerationModel, remove: () => void) => ReactNode
}

export function GenerationCatalog({ presets, filtered, filterKey, loading, refresh, row }: CatalogProps) {
  const { modal, message } = App.useApp()
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(10)
  const list = useRef<HTMLDivElement>(null)
  const { checked, choose, clear } = useChecked()
  const current = Math.min(page, Math.max(1, Math.ceil(filtered.length / size)))
  const shown = filtered.slice((current - 1) * size, current * size)
  const selected = presets.filter(p => checked.has(p.id))
  const here = shown.filter(p => checked.has(p.id)).length
  useEffect(() => setPage(1), [filterKey])
  useEffect(() => { if (list.current) list.current.scrollTop = 0 }, [current, size, filterKey])

  function confirmChange(targets?: GenerationModel[]) {
    const title = targets ? `删除 ${targets.length} 条生成预设？` : '恢复内置生成预设？'
    modal.confirm({
      title, centered: true, className: 'gen-modal', okText: targets ? '确认删除' : '确认恢复', cancelText: '取消',
      okButtonProps: { danger: true },
      content: <div className="gen-confirm">
        {targets ? <><p>将删除以下预设（包括其他页的勾选项），自定义预设不可恢复。</p>
          <ul>{targets.map(m => <li key={m.id}>{m.label || m.name} · {m.name}</li>)}</ul></> :
          <p>补回已删除的内置预设，覆盖相同协议和模型 ID 的本地修改。其他自定义预设不变。</p>}
        <p>不会修改已添加的供应商模型、会话或生成文件。</p>
      </div>,
      onOk: async () => {
        try {
          if (targets) await backend.deleteGenerationPresets(targets.map(m => m.id))
          else await backend.restoreGenerationPresets()
          if (targets) choose(targets.map(m => m.id), false)
          else clear()
          refresh()
          message.success(targets ? `已删除 ${targets.length} 条预设` : '已恢复内置生成预设')
        } catch (err) {
          message.error(actionError(targets ? '删除生成预设失败' : '恢复生成预设失败', err))
          throw err
        }
      },
    })
  }
  return <>
    <div className="gen-catalog-bar">
      <Checkbox disabled={!shown.length || loading} checked={!!shown.length && here === shown.length}
        indeterminate={here > 0 && here < shown.length} onChange={e => choose(shown.map(m => m.id), e.target.checked)}>全选本页</Checkbox>
      <span className="gen-hint" aria-live="polite">已选 {selected.length} 条{selected.length > here && `（${selected.length - here} 条不在本页）`}</span>
      {!!selected.length && <Button size="small" type="link" onClick={clear}>清空选择</Button>}
      <div className="gen-actions">
        <Button size="small" icon={<DeleteOutlined />} danger disabled={loading || !selected.length || selected.length > 1000} onClick={() => confirmChange(selected)}>批量删除</Button>
        <Button size="small" icon={<UndoOutlined />} disabled={loading} onClick={() => confirmChange()}>恢复内置预设</Button>
      </div>
      {selected.length > 1000 && <span role="alert">每次最多删除 1000 条</span>}
    </div>
    <div className="gen-list" ref={list} aria-busy={loading}>
      {shown.map(m => <article key={m.id} className={`gen-preset${checked.has(m.id) ? ' selected' : ''}`}>
        <Checkbox aria-label={`选择 ${m.label || m.name}`} disabled={loading} checked={checked.has(m.id)} onChange={e => choose([m.id], e.target.checked)} />
        {row(m, () => confirmChange([m]))}
      </article>)}
      {!shown.length && <Empty description={presets.length ? '无匹配预设' : '暂无预设，可新建或恢复内置预设'} />}
    </div>
    <footer className="gen-pagination" aria-label="生成模型分页">
      <span className="gen-hint">共 {filtered.length} 条</span>
      <Pagination size="small" showLessItems showSizeChanger={false} current={current} pageSize={size} total={filtered.length} onChange={setPage} />
      <Select size="small" aria-label="生成模型每页条数" value={size} options={[10, 20, 50].map(value => ({ value, label: `${value} 条/页` }))}
        onChange={value => { setSize(value); setPage(1) }} />
    </footer>
  </>
}

type ImportProps = { provider: GenerationProvider; data: GenerationView; refresh: () => void }

export function GenerationImport({ provider, data, refresh }: ImportProps) {
  const { message } = App.useApp()
  const [api, setAPI] = useState<GenerationListAPI>(provider.listAPIs[0])
  const [pending, setPending] = useState(false)
  const [remote, setRemote] = useState<GenerationDiscovery>()
  if (!provider.listAPIs.length) return null
  async function probe() {
    setPending(true)
    try {
      const result = await backend.probeGenerationModels(provider, api)
      if (!result.total) message.info('连接成功，供应商没有返回模型')
      else if (!result.matches.length) message.info(`远端返回 ${result.total} 个模型，未匹配生成预设。可添加预设或别名后重试。`)
      else setRemote(result)
    } catch (err) { message.error(actionError('获取远端模型失败', err)) }
    finally { setPending(false) }
  }
  return <>
    {provider.listAPIs.length > 1 && <Select aria-label="模型列表协议" size="small" value={api} disabled={pending}
      options={provider.listAPIs.map(value => ({ value, label: value === 'gemini' ? 'Gemini' : 'OpenAI 兼容' }))} onChange={setAPI} />}
    <Button size="small" icon={<DownloadOutlined />} loading={pending} title={`GET ${provider.baseURL}/models`} onClick={probe}>获取远端模型</Button>
    {remote && <ImportDialog provider={provider} data={data} api={api} remote={remote} close={() => setRemote(undefined)} refresh={refresh} />}
  </>
}

function ImportDialog({ provider, data, refresh, api, remote, close }: ImportProps & {
  api: GenerationListAPI; remote: GenerationDiscovery; close: () => void
}) {
  const { message } = App.useApp()
  const [query, setQuery] = useState('')
  const [kind, setKind] = useState<GenerationKind | ''>('')
  const [saving, setSaving] = useState(false)
  const { checked, choose, clear } = useChecked()
  const presets = new Map(data.presets.map(m => [m.id, m]))
  const local = new Set(data.models.filter(m => m.providerId === provider.id).map(m => `${m.protocol}:${m.name.toLowerCase()}`))
  const entries = remote.matches.flatMap(pick => {
    const m = presets.get(pick.presetId)
    return m ? [{ pick, m, disabled: local.has(`${m.protocol}:${pick.name.toLowerCase()}`) }] : []
  })
  const search = query.trim().toLowerCase()
  const visible = entries.filter(({ pick, m }) => (!kind || m.kind === kind) && `${pick.name} ${m.name} ${m.label} ${m.aliases ?? ''}`.toLowerCase().includes(search))
  const available = visible.filter(t => !t.disabled).map(t => t.pick.name)
  const selected = entries.filter(t => !t.disabled && checked.has(t.pick.name)).map(t => t.pick)
  const here = available.filter(name => checked.has(name)).length
  const [page, setPage] = useState(1)
  const shown = visible.slice((page - 1) * 30, page * 30)
  const body = useRef<HTMLDivElement>(null)
  useEffect(() => { if (body.current?.parentElement) body.current.parentElement.scrollTop = 0 }, [query, kind, page])
  async function submit() {
    setSaving(true)
    try {
      await backend.importGenerationModels(provider, api, selected)
      message.success(`已导入 ${selected.length} 个生成模型`)
      close()
      refresh()
    } catch (err) { message.error(actionError('导入生成模型失败', err)) }
    finally { setSaving(false) }
  }
  return <Modal open centered width={620} className="gen-modal" title={`导入「${provider.name}」的生成模型`}
    okText={`导入 ${selected.length} 个`} onOk={submit} confirmLoading={saving} okButtonProps={{ disabled: !selected.length || selected.length > 256 }}
    cancelText="取消" onCancel={saving ? undefined : close} cancelButtonProps={{ disabled: saving }}>
    <div ref={body} className="gen-import">
      <div className="gen-hint">远端共 {remote.total} 个，匹配 {entries.length} 个。已添加的模型不会重复导入。</div>
      {entries.length !== remote.matches.length && <div role="alert">预设已变化，请刷新后重新获取。</div>}
      <div className="gen-bar">
        <Input allowClear aria-label="搜索远端模型" placeholder="搜索远端 ID、预设或别名" value={query} onChange={e => { setQuery(e.target.value); setPage(1) }} />
        <Select aria-label="远端模型类型" value={kind} options={[{ value: '', label: '全部类型' }, ...kinds.map(value => ({ value, label: kindLabel[value] }))]}
          onChange={value => { setKind(value); setPage(1) }} />
      </div>
      <div className="gen-actions">
        <Checkbox disabled={!available.length || saving} indeterminate={here > 0 && here < available.length}
          checked={!!available.length && here === available.length} onChange={e => choose(available, e.target.checked)}>全选结果</Checkbox>
        <span className="gen-hint">已选 {selected.length} 个</span>
        {!!selected.length && <Button disabled={saving} type="link" size="small" onClick={clear}>清空选择</Button>}
        {selected.length > 256 && <span role="alert">每次最多导入 256 个，请缩小选择范围。</span>}
      </div>
      {!shown.length && <Empty description="无匹配的生成模型" />}
      {shown.map(({ m, pick, disabled }) => <Checkbox className="gen-remote-row" key={pick.name} disabled={saving || disabled}
        checked={disabled || checked.has(pick.name)} onChange={e => choose([pick.name], e.target.checked)}>
        <strong>{pick.name}</strong> {disabled && <Tag>已在本地</Tag>}
        <div className="gen-hint"><Tag>{kindLabel[m.kind]}</Tag>{m.label || m.name} · {m.protocol} · {m.caps.tools.map(toolLabel).join(' / ')}</div>
      </Checkbox>)}
      {visible.length > 30 && <Pagination size="small" simple current={page} total={visible.length} pageSize={30} showSizeChanger={false} onChange={setPage} />}
    </div>
  </Modal>
}
