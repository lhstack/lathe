import { useCallback, useEffect, useRef, useState } from 'react'
import { App, Button, type ButtonProps, Select, Space, Tag, Tooltip, Typography } from 'antd'
import { ArrowUpOutlined, CloudSyncOutlined, DownloadOutlined, ReloadOutlined, ToolOutlined } from '@ant-design/icons'
import { backend, type CLIManager, type CLIStatus, type CLITool, type CLIToolchain, type CLIToolStatus } from '../api/backend'
import { EVENT_CLI_CHECKED, onEvent } from '../api/events'
import { actionError } from '../lib/errors'
import { protocolLabel } from './labels'

const packages = { 'codex-cli': '@openai/codex', 'claude-cli': '@anthropic-ai/claude-code' }
const managers: CLIManager[] = ['npm', 'pnpm', 'bun']
const toolNames = { node: 'Node.js', npm: 'npm', pnpm: 'pnpm', bun: 'Bun' }
const toolVerb = (name: CLITool) => name === 'npm' ? '修复' : '安装'

export default function CLISettings() {
  const { message, modal } = App.useApp()
  const [preferred, setPreferred] = useState<CLIManager>('npm')
  const [chain, setChain] = useState<CLIToolchain | null>(null)
  const status = (name: CLITool) => chain?.tools.find(tool => tool.name === name)
  const tool = status(preferred)
  const node = status('node')
  // Node.js 只是前置依赖。已可用的独立 pnpm、Bun 或直接安装方案不需要它。
  const needsNode = tool && !tool.version && !tool.method && preferred !== 'bun' && node && !node.version
  const target = needsNode ? node : tool
  const canInstall = !!(target && !target.version && target.method && target.plan)
  const manager = [preferred, ...managers].find(name => status(name)?.version)
  const [clients, setClients] = useState<CLIStatus[]>([])
  const [ready, setReady] = useState(false)
  const [busy, setBusy] = useState('')
  const pending = useRef(false)
  const revision = useRef(0)
  const readCache = useCallback(async () => {
    const id = ++revision.current
    const [local, versions] = await Promise.allSettled([backend.cliToolchain(), backend.cliStatus(false)])
    if (revision.current !== id) return
    setReady(true)
    setChain(local.status === 'fulfilled' ? local.value : null)
    if (versions.status === 'fulfilled') setClients(versions.value)
    if (local.status === 'rejected') message.error(actionError('读取本机工具状态失败', local.reason))
    if (versions.status === 'rejected') message.error(actionError('读取 CLI 版本失败', versions.reason))
  }, [message])

  useEffect(() => {
    void readCache()
    const unsubscribe = onEvent(EVENT_CLI_CHECKED, () => { void readCache() })
    return () => { ++revision.current; unsubscribe() }
  }, [readCache])

  async function check(kind: 'local' | 'updates') {
    if (pending.current) return
    pending.current = true
    setBusy(kind)
    try {
      if (kind === 'local') {
        await backend.refreshCLILocal()
        await readCache()
      } else {
        const versions = await backend.cliStatus(true)
        ++revision.current
        setClients(versions)
      }
    } catch (err) {
      message.error(actionError(kind === 'local' ? '重新检测失败' : '检查更新失败', err))
    } finally {
      pending.current = false
      setBusy('')
    }
  }

  function installTool(tool: CLIToolStatus) {
    const { method, plan, name } = tool
    if (!method || !plan || !chain || busy) return
    const verb = toolVerb(name)
    modal.confirm({
      title: `${verb} ${toolNames[name]}？`,
      content: `将在 ${chain.shell} 中${plan}。这会更改本机软件，可能需要系统权限。结束后会重新检测，失败不会改用其他安装方式。`,
      okText: `确认${verb}`, cancelText: '取消', autoFocusButton: 'cancel',
      onOk: async () => {
        if (pending.current) throw new Error('请等待检测完成')
        pending.current = true
        setBusy(name)
        try {
          setChain(await backend.installCLITool(name, method, chain.shellId))
          ++revision.current
          setClients(await backend.cliStatus(false))
          message.success(`${toolNames[name]} 已${verb}并重新检测`)
        } catch (err) {
          message.error(actionError(`${verb} ${toolNames[name]} 失败`, err))
          await readCache()
        } finally {
          pending.current = false
          setBusy('')
        }
      },
    })
  }

  const install = (client: CLIStatus) => {
    if (!manager || !chain || busy) return
    const { protocol, installed } = client
    const verb = installed ? '更新' : '安装'
    modal.confirm({
      title: `${verb} ${protocolLabel(protocol)}？`,
      content: `将在 ${chain.shell} 中使用 ${toolNames[manager]} 全局${verb} ${packages[protocol]}@latest。请先结束正在运行的客户端会话。`,
      okText: verb, cancelText: '取消', autoFocusButton: 'cancel',
      onOk: async () => {
        if (pending.current) throw new Error('请等待检测完成')
        pending.current = true
        setBusy(protocol)
        try {
          setClients(await backend.installCLI(protocol, manager, installed ? 'update' : 'install', chain.shellId))
          ++revision.current
          message.success(`${protocolLabel(protocol)} 已${verb}并重新检测`)
        } catch (err) {
          message.error(actionError(`${verb} CLI 失败`, err))
          await readCache()
        } finally {
          pending.current = false
          setBusy('')
        }
      },
    })
  }

  const hint = tool ? tool.problem || (!canInstall && '请手动安装或修复该包管理器后重新检测') : '未获取到该工具的状态，请重新检测'
  return <section className="settings-card cli-settings" aria-labelledby="cli-heading">
    <div className="settings-card-head" id="cli-heading">本机 CLI 客户端</div>
    <div className="settings-card-desc">启动时检测本机工具和客户端。「重新检测」只检查本机；「检查更新」联网查询 npm。每天本地时间 06:00 检查更新，启动或唤醒时补检，不自动安装。请在客户端完成账号登录。</div>
    <div className="cli-toolbar">
      <div className="cli-tool-picker">
        <Select<CLIManager> aria-label="CLI 包管理器" value={preferred} disabled={!!busy} virtual={false}
          styles={{ popup: { root: { minWidth: 'min(210px, 90vw)' } } }} onChange={setPreferred} options={managers.map(value => {
            const item = status(value)
            const version = item ? item.version || '未安装' : ready ? '状态未知' : '读取中'
            const title = `${toolNames[value]} ${version}`
            return { value, title, label: <span className="cli-tool-option" title={title}>
              <span>{toolNames[value]}</span> <span className="cli-tool-version">{version}</span>
            </span> }
          })} />
        {canInstall && <ActionButton label={`${toolVerb(target.name)} ${toolNames[target.name]}`}
          icon={target.name === 'npm' ? <ToolOutlined /> : <DownloadOutlined />}
          loading={busy === target.name} disabled={!!busy} onClick={() => installTool(target)} />}
      </div>
      <div className="cli-checks">
        <ActionButton label="重新检测" icon={<ReloadOutlined />} loading={busy === 'local'}
          disabled={!ready || !!busy} onClick={() => void check('local')} />
        <ActionButton label="检查更新" icon={<CloudSyncOutlined />} loading={busy === 'updates'}
          disabled={!ready || !!busy} onClick={() => void check('updates')} />
      </div>
    </div>
    {needsNode ? <div className="settings-card-desc">
      请先安装 Node.js{!canInstall && `：${node.problem || '请手动安装后重新检测'}`}
    </div> : chain && !tool?.version && hint && <div className="settings-card-desc">{hint}</div>}
    {chain && <div className="settings-card-desc" role="status">
      生效 Shell：{chain.shell} · {manager
        ? <>实际使用：{toolNames[manager]}{manager !== preferred && `（首选 ${toolNames[preferred]} 不可用，已回落）`}</>
        : '没有可用的包管理器，请选择 npm、pnpm 或 Bun 安装或修复'}
    </div>}
    {!!clients[0]?.checkedAt && <div className="settings-card-desc">上次检查：{new Date(clients[0].checkedAt).toLocaleString()}</div>}
    {clients.map(client => <div key={client.protocol} className="cli-client">
      <div>
        <Space size={6} wrap>
          <Typography.Text strong>{protocolLabel(client.protocol)}</Typography.Text>
          <Tag color={client.installed ? 'green' : undefined}>{client.installed || '未检测到'}</Tag>
          <Typography.Text type="secondary">{client.latest ? `最新 ${client.latest}` : '最新版本未知'}</Typography.Text>
        </Space>
        {client.problem && <div className="settings-card-desc">{client.problem}</div>}
      </div>
      {client.installed && !client.update ? <Button disabled>已安装</Button> :
        <ActionButton label={`${client.update ? '更新' : '安装'} ${protocolLabel(client.protocol)}`}
          icon={client.update ? <ArrowUpOutlined /> : <DownloadOutlined />} loading={busy === client.protocol}
          disabled={!!busy || !manager} onClick={() => install(client)}>{client.update ? '更新' : '安装'}</ActionButton>}
    </div>)}
  </section>
}

function ActionButton({ label, children, ...props }: ButtonProps & { label: string }) {
  return <Tooltip title={label}>
    <Button {...props} className="cli-action" aria-label={label}>
      <span className="cli-action-label">{children ?? label}</span>
    </Button>
  </Tooltip>
}
