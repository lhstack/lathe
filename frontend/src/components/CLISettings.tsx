import { useCallback, useEffect, useRef, useState } from 'react'
import { App, Button, Select, Space, Tag, Typography } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { backend, type CLIManager, type CLIStatus } from '../api/backend'
import { EVENT_CLI_CHECKED, onEvent } from '../api/events'
import { actionError } from '../lib/errors'
import { protocolLabel } from './labels'

const packages = { 'codex-cli': '@openai/codex', 'claude-cli': '@anthropic-ai/claude-code' }

export default function CLISettings() {
  const { message, modal } = App.useApp()
  const [manager, setManager] = useState<CLIManager>('npm')
  const [clients, setClients] = useState<CLIStatus[]>([])
  const [busy, setBusy] = useState('')
  const pending = useRef(false)
  const check = useCallback(async (refresh: boolean) => {
    if (pending.current) return
    pending.current = true
    setBusy('check')
    try {
      setClients((await backend.cliStatus(refresh)) ?? [])
    } catch (err) {
      message.error(actionError('检查 CLI 失败', err))
    } finally {
      setBusy('')
      pending.current = false
    }
  }, [message])

  useEffect(() => {
    void check(false)
    const refreshLocal = () => { void check(false) }
    window.addEventListener('focus', refreshLocal)
    const unsubscribe = onEvent(EVENT_CLI_CHECKED, refreshLocal)
    return () => {
      unsubscribe()
      window.removeEventListener('focus', refreshLocal)
    }
  }, [check])

  const install = (client: CLIStatus) => {
    const { protocol, installed } = client
    const verb = installed ? '更新' : '安装'
    modal.confirm({
      title: `${verb} ${protocolLabel(protocol)}？`,
      content: `将使用 ${manager} 全局${verb} ${packages[protocol]}@latest。请先结束正在运行的客户端会话。`,
      okText: verb, cancelText: '取消',
      onOk: async () => {
        if (pending.current) throw new Error('请等待检测完成')
        pending.current = true
        setBusy(protocol)
        try {
          setClients(await backend.installCLI(protocol, manager, installed ? 'update' : 'install'))
          message.success(`${protocolLabel(protocol)} 已${verb}并重新检测`)
        } catch (err) {
          message.error(actionError(`${verb} CLI 失败`, err))
        } finally {
          pending.current = false
          setBusy('')
        }
      },
    })
  }

  return <section className="settings-card" aria-labelledby="cli-heading">
    <div className="settings-card-head" id="cli-heading">本机 CLI 客户端</div>
    <div className="settings-card-desc">每天本地时间 06:00 检查 npm 版本，启动或唤醒时补检。只检查，不自动安装或更新。请在客户端完成账号登录。</div>
    <Space wrap>
      <Select<CLIManager> aria-label="CLI 包管理器" style={{ width: 112 }} value={manager} disabled={!!busy}
        onChange={setManager} options={['npm', 'pnpm', 'bun'].map(value => ({ value, label: value }))} />
      <Button icon={<ReloadOutlined />} loading={busy === 'check'} disabled={!!busy} onClick={() => void check(true)}>检查版本</Button>
      {!!clients[0]?.checkedAt && <Typography.Text type="secondary">上次检查：{new Date(clients[0].checkedAt).toLocaleString()}</Typography.Text>}
    </Space>
    {clients.map(client => <div key={client.protocol} style={{ display: 'flex', alignItems: 'center', gap: 12, flexWrap: 'wrap', marginTop: 14 }}>
      <div style={{ flex: '1 1 190px', minWidth: 0 }}>
        <Space size={6} wrap>
          <Typography.Text strong>{protocolLabel(client.protocol)}</Typography.Text>
          <Tag color={client.installed ? 'green' : undefined}>{client.installed || '未检测到'}</Tag>
          <Typography.Text type="secondary">{client.latest ? `最新 ${client.latest}` : '最新版本未知'}</Typography.Text>
        </Space>
        {client.problem && <div className="settings-card-desc">{client.problem}</div>}
      </div>
      <Button loading={busy === client.protocol} disabled={!!busy || (!!client.installed && !client.update)}
        onClick={() => install(client)}>{client.update ? '更新' : client.installed ? '已安装' : '安装'}</Button>
    </div>)}
  </section>
}
