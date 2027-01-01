import { useCallback, useEffect, useState } from 'react'
import { Alert, App, Button, Empty, Grid, Input, Modal, Pagination, Select, Spin, Tag, Tooltip, type ButtonProps } from 'antd'
import {
  ClockCircleOutlined, CopyOutlined, DeleteOutlined, EditOutlined, ExperimentOutlined, HistoryOutlined,
  PauseCircleOutlined, PlayCircleOutlined, PlusOutlined, PoweroffOutlined, ReloadOutlined, StopOutlined,
} from '@ant-design/icons'
import { backend, type ProviderView, type Session } from '../api/backend'
import { actionError } from '../lib/errors'
import type { ScheduledTask, SchedulePageData, ScheduleRun, ScheduleRunSummary, ScheduleSummary, ScheduleTrigger } from '../types/schedule'
import ScheduleEditor, { bashWarning, copySchedule, emptySchedule } from './ScheduleEditor'
import './schedule.css'

const sources = { manual: '手动', timer: '定时', test: '测试' }
const statusText: Record<string, string> = {
  running: '执行中', succeeded: '成功', failed: '失败', timeout: '超时', cancelled: '已停止', interrupted: '已中断', skipped: '已跳过',
  pending: '待投递', sending: '投递中', accepted: '等待当前轮接收', started: '已发起新一轮', appended: '已追加到当前轮', unknown: '未确认',
}
const formatTime = (n: number) => n ? new Date(n).toLocaleString('zh-CN', { hour12: false }) : '—'
const duration = (r: ScheduleRunSummary) => r.finishedAt ? `${((r.finishedAt - r.startedAt) / 1000).toFixed(2)} 秒` : '进行中'
function ruleText(t: ScheduleTrigger) {
  switch (t.kind) {
    case 'once': return `单次 · ${formatTime(t.at)}`
    case 'interval': return `每 ${t.seconds} 秒`
    case 'daily': return `每天 ${t.time}`
    case 'weekly': return `每周${t.days.map(d => '日一二三四五六'[d]).join('、')} ${t.time}`
    case 'monthly': return `每月 ${t.days.join('、')} 日 ${t.time}`
    case 'cron': return `Cron · ${t.cron}`
  }
}
function Status({ value }: { value: string }) {
  const color = ['succeeded', 'started', 'appended'].includes(value) ? 'success' : ['failed', 'timeout', 'unknown'].includes(value) ? 'error' : ['running', 'accepted', 'sending'].includes(value) ? 'processing' : undefined
  return <Tag color={color}>{value ? statusText[value] ?? value : '尚未执行'}</Tag>
}
function deliveryText(run: ScheduleRunSummary) {
  if (!run.deliveries) return '未投递'
  return [`已送达 ${run.deliveries - run.failed - run.pending}/${run.deliveries}`, run.pending && `处理中 ${run.pending}`, run.failed && `失败或未确认 ${run.failed}`].filter(Boolean).join(' · ')
}

// Separate instances keep log navigation independent of the underlying list.
function usePages<T>(load: (page: number, size: number) => Promise<SchedulePageData<T>>, label: string) {
  const { xs } = Grid.useBreakpoint()
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(10)
  const [data, setData] = useState<SchedulePageData<T>>({ total: 0, items: [] })
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  const [loading, setLoading] = useState(true)
  const refresh = useCallback(() => setRevision(n => n + 1), [])
  useEffect(() => {
    let stale = false
    let timer: number
    async function request() {
      try {
        const result = await load(page, size)
        if (stale) return
        const last = Math.max(1, Math.ceil(result.total / size))
        if (page > last) { setPage(last); return }
        setData(result)
        setError('')
      } catch (err) {
        if (!stale) setError(actionError(`加载${label}失败`, err))
      } finally {
        if (!stale) { setLoading(false); timer = window.setTimeout(request, 5000) }
      }
    }
    setLoading(true)
    void request()
    return () => { stale = true; window.clearTimeout(timer) }
  }, [page, size, load, label, revision])
  const pager = <footer className="sch-pagination" aria-label={`${label}分页`}>
    <span>共 {data.total} 条</span>
    <Pagination size="small" current={page} pageSize={size} total={data.total} showLessItems showSizeChanger pageSizeOptions={[10, 20, 50]}
      simple={xs && data.total > size * 3}
      onChange={(n, count) => { setPage(size === count ? n : 1); setSize(count) }} />
  </footer>
  return { items: data.items, error, loading, pager, refresh, setPage }
}

type Props = { providers: ProviderView[]; sessions: Session[] }
type LogTarget = { id: string; name: string }
export default function SchedulePage({ providers, sessions }: Props) {
  const { modal, message } = App.useApp()
  const TaskAction = Grid.useBreakpoint().md === false ? IconAction : TextAction
  const [keyword, setKeyword] = useState('')
  const [kind, setKind] = useState('')
  const [editor, setEditor] = useState<ScheduledTask>()
  const [log, setLog] = useState<LogTarget>()
  const [detail, setDetail] = useState('')
  const [busy, setBusy] = useState(false)
  const load = useCallback((page: number, size: number) => backend.listSchedules(keyword, kind, page, size), [keyword, kind])
  const list = usePages(load, '定时任务')

  async function act(title: string, fn: () => Promise<void>) {
    setBusy(true)
    try { await fn(); list.refresh() }
    catch (err) { message.error(actionError(`${title}失败`, err)) }
    finally { setBusy(false) }
  }
  function edit(row: ScheduleSummary, copy = false) {
    void act('读取任务', async () => {
      const t = await backend.getSchedule(row.id)
      setEditor(copy ? copySchedule(t) : t)
    })
  }
  function confirm(row: ScheduleSummary, title: string, content: string, fn: () => Promise<unknown>) {
    const risk = row.bashAuthorized && ['启用', '测试执行', '立即执行'].includes(title)
    modal.confirm({ title: `${title}「${row.name}」？`, content: risk ? bashWarning + content : content, okText: title, cancelText: '取消',
      okButtonProps: { danger: risk || title === '删除' }, onOk: () => act(title, async () => { await fn() }) })
  }
  function execute(row: ScheduleSummary, test: boolean) {
    confirm(row, test ? '测试执行' : '立即执行', `将真实执行${row.type === 'script' ? '脚本，可能更改本机文件' : '模型请求，可能产生费用或调用工具'}。${test ? '仅记录测试日志，不投递。' : '按任务配置投递，不改变下次执行时间。'}`, async () => {
      const id = test ? await backend.testSchedule(await backend.getSchedule(row.id)) : await backend.runSchedule(row.id)
      setDetail(id)
    })
  }
  return <section className="page-pane sch-page" aria-labelledby="schedule-title">
    <div className="sch-controls">
      <header className="page-head">
        <h1 className="page-title" id="schedule-title">定时任务</h1>
        <div className="page-sub">由后端按时执行。关闭此页面不影响任务，退出应用后停止调度。</div>
        <div className="sch-actions">
          <Button size="small" onClick={() => setLog({ id: '', name: '未保存的测试' })}>草稿测试日志</Button>
          <Button size="small" type="primary" icon={<PlusOutlined />} onClick={() => setEditor(emptySchedule())}>新建任务</Button>
        </div>
      </header>
      <div className="sch-toolbar">
        <Input.Search aria-label="搜索定时任务" allowClear placeholder="搜索任务名" onSearch={value => { list.setPage(1); setKeyword(value.trim()) }} />
        <Select aria-label="筛选任务类型" value={kind} onChange={value => { list.setPage(1); setKind(value) }} options={[{ value: '', label: '全部类型' }, { value: 'llm', label: 'LLM' }, { value: 'script', label: 'Script' }]} />
        <Button aria-label="刷新任务列表" icon={<ReloadOutlined />} loading={list.loading} onClick={list.refresh} />
      </div>
    </div>
    <div className="sch-list" role="list" aria-label="任务列表">
      {list.error && <Alert type="error" message={list.error} />}
      {!list.items.length && !list.error && (list.loading ? <Spin /> : <Empty description="暂无定时任务" />)}
      {list.items.map(row => <article role="listitem" key={row.id} className="sch-row">
        <div className="sch-main">
          <div className="sch-line"><Tag color={row.type === 'llm' ? 'blue' : 'purple'}>{row.type === 'llm' ? 'LLM' : 'Script'}</Tag>{row.bashAuthorized && <Tag color="warning">bash 已授权</Tag>}<strong>{row.name}</strong><span>{row.enabled ? '已启用' : '已暂停'}</span></div>
          <div className="sch-line sch-muted"><ClockCircleOutlined /> {ruleText(row.trigger)} · {row.targetCount ? `投递到 ${row.targetCount} 个目标` : '仅记录'}</div>
          <div className="sch-line sch-muted">下次：{formatTime(row.nextAt)} <Status value={row.activeRunId ? 'running' : row.lastStatus} /></div>
        </div>
        <div className="sch-actions">
          <TaskAction label="日志" onClick={() => setLog(row)} />
          <TaskAction label="编辑" disabled={busy} onClick={() => edit(row)} />
          <TaskAction label="复制" disabled={busy} onClick={() => edit(row, true)} />
          <TaskAction label={row.enabled ? '暂停' : '启用'} disabled={busy} onClick={() => row.enabled
            ? void act('暂停', async () => { await backend.enableSchedule(row.id, row.revision, false) })
            : confirm(row, '启用', '将按计划真实执行，可产生费用或对本机进行操作。请先核对脚本、工具和投递目标。', () => backend.enableSchedule(row.id, row.revision, true))} />
          {row.activeRunId ? <TaskAction label="停止" danger onClick={() => confirm(row, '停止', '停止本次执行，已产生的操作无法撤回。', () => backend.stopSchedule(row.activeRunId))} /> : <>
            <TaskAction label="立即执行" disabled={busy} onClick={() => execute(row, false)} />
            <TaskAction label="测试执行" disabled={busy} onClick={() => execute(row, true)} />
          </>}
          <TaskAction label="删除" danger disabled={busy || !!row.activeRunId} onClick={() => confirm(row, '删除', '归档后不再执行，保留已有执行记录和回执。', () => backend.deleteSchedule(row.id, row.revision))} />
        </div>
      </article>)}
    </div>
    {list.pager}
    {editor && <ScheduleEditor initial={editor} providers={providers} sessions={sessions} onTest={setDetail} close={() => setEditor(undefined)} saved={() => {
      if (!editor.id) { setKind(''); setKeyword(''); list.setPage(1) }
      setEditor(undefined); list.refresh()
    }} />}
    {log && <ScheduleLog task={log} openRun={setDetail} close={() => setLog(undefined)} />}
    {detail && <RunDetail id={detail} sessions={sessions} close={() => { setDetail(''); list.refresh() }} />}
  </section>
}

const taskIcons = {
  日志: <HistoryOutlined />, 编辑: <EditOutlined />, 复制: <CopyOutlined />,
  暂停: <PauseCircleOutlined />, 启用: <PoweroffOutlined />,
  立即执行: <PlayCircleOutlined />, 测试执行: <ExperimentOutlined />,
  停止: <StopOutlined />, 删除: <DeleteOutlined />,
}
type TaskActionProps = Pick<ButtonProps, 'onClick' | 'disabled' | 'danger'> & { label: keyof typeof taskIcons }

function IconAction({ label, ...props }: TaskActionProps) {
  return <Tooltip title={label} trigger={['hover', 'focus']}>
    <Button {...props} type="text" aria-label={label} icon={taskIcons[label]} />
  </Tooltip>
}

function TextAction({ label, ...props }: TaskActionProps) {
  return <Button {...props} size="small" aria-label={label} icon={label === '日志' ? taskIcons[label] : undefined}>{label}</Button>
}

function ScheduleLog({ task, openRun, close }: { task: LogTarget; openRun: (id: string) => void; close: () => void }) {
  const load = useCallback((page: number, size: number) => backend.listScheduleRuns(task.id, page, size), [task.id])
  const logs = usePages(load, '执行日志')
  return <Modal open title={`执行日志 · ${task.name}`} width={820} footer={logs.pager} onCancel={close} className="sch-modal">
    <div className="sch-log-head sch-muted"><span>按执行时间倒序 · 时间按当前设备显示</span><Button size="small" onClick={logs.refresh} loading={logs.loading}>刷新</Button></div>
    <div className="sch-scroll" role="list" aria-label="执行记录">
      {logs.error && <Alert type="error" message={logs.error} />}
      {!logs.items.length && !logs.error && (logs.loading ? <Spin /> : <Empty description="暂无执行记录" />)}
      {logs.items.map(r => <article key={r.id} role="listitem" className="sch-row">
        <div className="sch-main">
          <div className="sch-line"><Status value={r.status} />{sources[r.source]} · {formatTime(r.startedAt)}</div>
          <div className="sch-muted">{duration(r)} · {deliveryText(r)}</div>
        </div>
        <Button size="small" aria-label="详情" onClick={() => openRun(r.id)}>详情</Button>
      </article>)}
    </div>
  </Modal>
}

function RunDetail({ id, sessions, close }: { id: string; sessions: Session[]; close: () => void }) {
  const [open, setOpen] = useState(true)
  const { message, modal } = App.useApp()
  const [data, setData] = useState<ScheduleRun>()
  const [revision, setRevision] = useState(0)
  const [error, setError] = useState('')
  const refresh = () => setRevision(n => n + 1)
  useEffect(() => {
    let stale = false
    let timer: number
    async function load() {
      try {
        const result = await backend.getScheduleRun(id)
        if (stale) return
        setData(result); setError('')
        if (result.run.status === 'running' || result.run.pending) timer = window.setTimeout(load, 1200)
      } catch (err) { if (!stale) setError(actionError('读取执行详情失败', err)) }
    }
    void load()
    return () => { stale = true; window.clearTimeout(timer) }
  }, [id, revision])
  function confirm(action: string, content: string, fn: () => Promise<void>) {
    modal.confirm({ title: `${action}？`, content, okText: action, cancelText: '取消', onOk: async () => {
      try { await fn() } catch (err) { message.error(actionError(`${action}失败`, err)) }
      finally { refresh() }
    } })
  }
  const r = data?.run
  const output = data?.output
  return <Modal open={open} afterClose={close} title="执行详情" width={820} className="sch-modal" onCancel={() => setOpen(false)} footer={<div className="sch-actions">
    {r?.status === 'running' && <Button danger onClick={() => confirm('停止执行', '此次执行将被取消，已发生的操作不会撤回。', () => backend.stopSchedule(id))}>停止执行</Button>}
    <Button aria-label="刷新" onClick={refresh}>刷新</Button><Button aria-label="关闭" type="primary" onClick={() => setOpen(false)}>关闭</Button>
  </div>}>
    <div className="sch-scroll">
      {error && <Alert type="error" message={error} />}
      {!data && !error && <Spin />}
      {data && r && output && <>
        <div className="sch-line"><strong>{data.snapshot.name}</strong><Status value={r.status} />{sources[r.source]} · {duration(r)}</div>
        <p className="sch-muted">执行 ID：{r.id}
          <span className="sch-run-times">
            <span>计划：{formatTime(r.scheduledAt)}</span>
            <span>开始：{formatTime(r.startedAt)}</span>
            <span>结束：{formatTime(r.finishedAt)}</span>
          </span>
        </p>
        {data.error && <Alert type="error" message={data.error} />}
        {output.truncated && <Alert type="warning" message="输出超出限制，已截断，未自动投递。" />}
        {data.snapshot.type === 'script' ? <>
          <h4>退出码：{output.exitCode ?? '—'}</h4><h4>标准输出 stdout</h4><pre>{output.text || '（无）'}</pre>
          <h4>标准错误 stderr</h4><pre>{output.stderr || '（无）'}</pre>
        </> : <>
          <h4>模型结果</h4><pre>{output.text || '（无）'}</pre>
          <p className="sch-muted">工具：{output.tools?.join(' → ') || '无'} · Token（输入 / 输出）：{output.promptTokens || '—'} / {output.completionTokens || '—'}</p>
        </>}
        <h4>投递回执 · {deliveryText(r)}</h4>
        {data.deliveries.map(d => <section className="sch-receipt" key={d.id}>
          <div className="sch-line"><strong>{d.target === 'control' ? '主控' : sessions.find(s => s.id === d.target)?.title || d.target}</strong><Status value={d.status} />
            {d.status === 'failed' && !!d.content && <Button size="small" onClick={() => confirm('重新投递', '仅向此目标投递已保存的内容，不会再次执行原任务。', () => backend.redeliverSchedule(id, d.id))}>重新投递</Button>}
          </div>
          <small className="sch-muted">{formatTime(d.updatedAt)} · {d.id}</small>
          {d.error && <Alert type="warning" message={d.error} />}
          {d.content && <details><summary>投递正文</summary><pre>{d.content}</pre></details>}
        </section>)}
        <details><summary>执行配置快照（不含环境变量）</summary><pre>{JSON.stringify(data.snapshot, null, 2)}</pre></details>
      </>}
    </div>
  </Modal>
}
