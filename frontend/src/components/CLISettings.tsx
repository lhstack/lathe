import { useCallback, useEffect, useRef, useState } from 'react'
import { App, Button, Checkbox, Modal, Select, Space, Tag, Typography } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { backend, type CLIInstallState, type CLIManager, type CLIManagerStatus, type CLISnapshot, type CLIStatus } from '../api/backend'
import { isWeb } from '../api/web'
import { EVENT_CLI_CHECKED, onEvent } from '../api/events'
import { actionError } from '../lib/errors'
import { protocolLabel } from './labels'

const packages = { 'codex-cli': '@openai/codex', 'claude-cli': '@anthropic-ai/claude-code' }
const host = isWeb ? '服务器' : '本机'

function versionLabel(row: CLIStatus | CLIManagerStatus) {
  return row.installed || (row.missing ? '未安装' : '检测异常')
}

type Plan = Pick<CLIInstallState, 'target' | 'installer' | 'action'> & { command?: string; needsDir: boolean }

function title(task: Plan | CLIInstallState) {
  const name = task.target in packages ? protocolLabel(task.target) : task.target
  return `${task.action === 'install' ? '安装' : '更新'} ${name}`
}

function active(task: CLIInstallState) {
  return task.phase === 'running' || task.phase === 'checking' || task.phase === 'cancelling'
}

export default function CLISettings() {
  const { message } = App.useApp()
  const [manager, setManager] = useState<CLIManager>('npm')
  const [state, setState] = useState<CLISnapshot>()
  const [problem, setProblem] = useState('')
  const selected = state?.managers.find(row => row.name === manager)
  const [plan, setPlan] = useState<Plan>()
  const [privateDir, setPrivateDir] = useState(false)
  const [job, setJob] = useState<CLIInstallState>()
  const [visible, setVisible] = useState(false)
  const [request, setRequest] = useState<'check' | 'start' | 'cancel' | ''>('')
  const pending = useRef(false)
  const queryId = useRef(0)
  const tracking = useRef('')
  const mounted = useRef(false)
  const busy = job?.target || request || (plan ? 'confirm' : '')
  const running = !!job

  const observe = useCallback((task: CLIInstallState) => {
    if (active(task)) {
      if (tracking.current !== task.id) {
        setVisible(false)
        setPlan(undefined)
      }
      tracking.current = task.id
      setJob(task)
      return
    }
    if (tracking.current && tracking.current === task.id) {
      if (task.phase === 'succeeded') message.success(`${title(task)}完成，已重新检测`)
      if (task.phase === 'cancelled') message.info(`已取消${title(task)}，将重新检测实际状态`)
      if (task.phase === 'failed') message.error(actionError(`${title(task)}失败`, task.problem))
    }
    tracking.current = ''
    setJob(undefined)
    setVisible(false)
  }, [message])

  const check = useCallback(async (refresh: boolean) => {
    if (pending.current) return
    pending.current = true
    const id = ++queryId.current
    if (!tracking.current) setRequest('check')
    try {
      const current = await backend.cliInstallStatus()
      if (!mounted.current || id !== queryId.current) return
      observe(current)
      if (active(current)) {
        setProblem('')
        return
      }
      setRequest('check')
      const result = await backend.cliStatus(refresh)
      if (!mounted.current || id !== queryId.current) return
      setState(result)
      setProblem('')
    } catch (err) {
      if (!mounted.current || id !== queryId.current) return
      if (!tracking.current) setState(undefined)
      setProblem(actionError('检查 CLI 失败', err))
    } finally {
      if (id === queryId.current) {
        setRequest('')
        pending.current = false
      }
    }
  }, [observe])

  useEffect(() => {
    mounted.current = true
    void check(false)
    const refreshLocal = () => { void check(false) }
    window.addEventListener('focus', refreshLocal)
    const unsubscribe = onEvent(EVENT_CLI_CHECKED, refreshLocal)
    return () => {
      mounted.current = false
      unsubscribe()
      window.removeEventListener('focus', refreshLocal)
    }
  }, [check])

  useEffect(() => {
    if (!running) return
    const timer = window.setInterval(() => void check(false), 750)
    return () => window.clearInterval(timer)
  }, [check, running])

  const install = (row: CLIStatus | CLIManagerStatus) => {
    if (busy || pending.current || (!row.missing && !row.update)) return
    const action = row.missing ? 'install' : 'update'
    const client = 'protocol' in row
    const target = client ? row.protocol : row.name
    if (client ? !selected?.installed : !row.installer) return
    setPrivateDir(false)
    setPlan({ target, action, installer: client ? manager : row.installer!, command: client ? undefined : row.command,
      needsDir: client && manager === 'pnpm' && selected?.pnpmDir === 'missing' })
  }

  const start = async () => {
    if (!plan || pending.current || tracking.current || (plan.needsDir && !privateDir)) return
    pending.current = true
    setRequest('start')
    try {
      const task = await backend.startCLIInstall(plan.target, plan.installer, plan.action, plan.needsDir && privateDir)
      if (!mounted.current) return
      tracking.current = task.id
      observe(task)
      setVisible(active(task))
      setProblem('')
    } catch (err) {
      if (mounted.current) message.error(actionError(`启动${title(plan)}失败`, err))
    } finally {
      pending.current = false
      setRequest('')
      setPlan(undefined)
      if (mounted.current) void check(false)
    }
  }

  const cancel = async () => {
    if (!job || job.phase !== 'running' || request === 'cancel') return
    // An in-flight poll may still return 'running' after cancellation finishes.
    ++queryId.current
    pending.current = true
    setRequest('cancel')
    try {
      const result = await backend.cancelCLIInstall(job.id)
      if (mounted.current && tracking.current === job.id) observe(result)
    } catch (err) {
      if (mounted.current) message.error(actionError(`取消${title(job)}失败`, err))
    } finally {
      pending.current = false
      setRequest('')
      if (mounted.current) void check(false)
    }
  }

  const cancelling = request === 'cancel' || job?.phase === 'cancelling'
  const phase = cancelling ? '正在取消，等待进程退出' : job?.phase === 'checking' ? '正在复检' : '正在执行'
  const verb = plan?.action === 'update' ? '更新' : '安装'

  return <section className="settings-card" aria-labelledby="cli-heading">
    <div className="settings-card-head" id="cli-heading">{host} CLI 客户端</div>
    <div className="settings-card-desc">
      {isWeb && '使用服务器上 Lathe 运行账号的工具和配置，不使用浏览器所在设备。'}
      {state && `命令 Shell：${state.shell}。`}每天按{host}时间 06:00 检查版本，启动或唤醒时补检。不会自动安装或更新。
    </div>
    {job && <Space wrap role="status">
      <Typography.Text>{title(job)} · {phase}</Typography.Text>
      <Button type="link" onClick={() => setVisible(true)}>查看进度</Button>
    </Space>}
    <Space wrap>
      <Select<CLIManager> aria-label="CLI 包管理器" style={{ width: 172 }} value={manager} disabled={!!busy || !state}
        onChange={setManager} options={state?.managers.map(row => ({ value: row.name,
          label: <span style={{ color: row.installed ? undefined : 'var(--text-muted)' }}>{row.name} · {versionLabel(row)}</span>,
        }))} />
      {selected?.installer && <Button loading={busy === manager} disabled={!!busy} onClick={() => install(selected)}>
        {selected.missing ? '安装' : '更新'} {manager}{manager === 'npm' && selected.missing ? '（含 Node.js）' : ''}
      </Button>}
      <Button icon={<ReloadOutlined />} loading={busy === 'check'} disabled={!!busy} onClick={() => void check(true)}>检查版本</Button>
      {!!state?.checkedAt && <Typography.Text type="secondary">上次检查：{new Date(state.checkedAt).toLocaleString()}</Typography.Text>}
    </Space>
    {problem && <div role="alert"><Typography.Text type="danger">{problem}</Typography.Text></div>}
    {selected && <div className="settings-card-desc">
      {selected.problem && <Typography.Text type="danger">{selected.name} 检测异常：{selected.problem}</Typography.Text>}
      {selected.pnpmDir === 'missing' && 'pnpm 未配置全局命令目录。安装时可选择 Lathe 专用目录，或自行配置 PNPM_HOME 和 PATH 后重新检测。'}
      {selected.hint || (selected.missing ? '请先安装选中的包管理器，再安装客户端。' : selected.update ? `可更新至 ${selected.latest}。` : '')}
      {selected.registryProblem}
    </div>}
    {state?.clients.map(client => <div key={client.protocol} style={{ display: 'flex', alignItems: 'center', gap: 12, flexWrap: 'wrap', marginTop: 14 }}>
      <div style={{ flex: '1 1 190px', minWidth: 0 }}>
        <Space size={6} wrap>
          <Typography.Text strong>{protocolLabel(client.protocol)}</Typography.Text>
          <Tag color={client.installed ? 'green' : client.missing ? undefined : 'orange'}>{versionLabel(client)}</Tag>
          <Typography.Text type="secondary">{client.latest ? `最新 ${client.latest}` : '最新版本未知'}</Typography.Text>
        </Space>
        {(client.problem || client.registryProblem) && <div className="settings-card-desc">{client.problem} {client.registryProblem}</div>}
      </div>
      <Button aria-label={client.update ? '更新' : client.installed ? '已安装' : '安装'} loading={busy === client.protocol}
        disabled={!!busy || !selected?.installed || selected.pnpmDir === 'error' || (!client.missing && !client.update)}
        onClick={() => install(client)}>{client.update ? '更新' : client.installed ? '已安装' : '安装'}</Button>
    </div>)}
    {plan && <Modal open title={`${title(plan)}？`} okText={verb} cancelText="取消" confirmLoading={request === 'start'}
      okButtonProps={{ disabled: (plan.needsDir && !privateDir) || !!request }} cancelButtonProps={{ disabled: request === 'start' }}
      onOk={() => void start()} onCancel={() => { if (request !== 'start') setPlan(undefined) }}>
      <p>将以{host}上的 Lathe 运行账号执行。{isWeb && '更改发生在服务器上，不影响浏览器所在设备。'}</p>
      {plan.target === 'codex-cli' || plan.target === 'claude-cli'
        ? <p>使用 {plan.installer} 全局{verb} {packages[plan.target]}@latest。请先结束正在运行的客户端会话。</p>
        : <p>{plan.target === 'npm' && plan.action === 'install' ? '将安装 Node.js（含 npm）。' : `将全局${verb} ${plan.target}。`}不会同时安装 CLI。<br />
          <code style={{ overflowWrap: 'anywhere' }}>{plan.command}</code></p>}
      {plan.needsDir && <>
        <p>pnpm 未配置全局命令目录。可取消并手动配置，或选择以下方式继续：</p>
        <Checkbox checked={privateDir} disabled={!!request} onChange={e => setPrivateDir(e.target.checked)}>使用 Lathe 专用目录（数据目录下的 pnpm-cli）</Checkbox>
        <p>仅为此次安装设置 PNPM_HOME。Lathe 将优先使用该目录中的客户端，不修改系统 PATH 或 Shell 配置。</p>
      </>}
    </Modal>}
    {job && <Modal open={visible} title={title(job)} onCancel={() => setVisible(false)} footer={[
      <Button key="close" onClick={() => setVisible(false)}>关闭</Button>,
      <Button key="cancel" danger aria-label={job.action === 'update' ? '取消更新' : '取消安装'}
        disabled={job.phase !== 'running' || cancelling} loading={cancelling} onClick={() => void cancel()}>
        {job.action === 'update' ? '取消更新' : '取消安装'}
      </Button>,
    ]}>
      <p role="status">{phase} · {job.installer}{job.privateDir ? '（Lathe 专用目录）' : ''}</p>
      <p>关闭窗口不会停止任务，可在设置中查看进度。取消会停止本次任务，不会回滚已经写入的文件。</p>
      {problem && <Typography.Text type="danger">{problem}</Typography.Text>}
    </Modal>}
  </section>
}
