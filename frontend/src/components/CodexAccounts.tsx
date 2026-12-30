import { useEffect, useRef, useState } from 'react'
import { App, Button, Radio, Typography } from 'antd'
import { PlusOutlined, ReloadOutlined } from '@ant-design/icons'
import { backend, type CodexAccount, type CodexAccountStatus, type CodexLoginTicket } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'

interface Props {
  value: string
  onSelect: (id: string) => void
  onAuthorizing: (active: boolean) => void
}

function accountLabel(account: CodexAccount) {
  return [account.email || 'ChatGPT', account.workspace, account.plan, account.id && `#${account.id.slice(0, 6)}`]
    .filter(Boolean).join(' · ')
}

export default function CodexAccounts(props: Props) {
  const { value } = props
  const { message } = App.useApp()
  const [accounts, setAccounts] = useState<CodexAccount[]>([])
  const [status, setStatus] = useState<CodexAccountStatus>()
  const [checking, setChecking] = useState(true)
  const [checkError, setCheckError] = useState('')
  const [error, setError] = useState('')
  const [revision, setRevision] = useState(0)
  const [busy, setBusy] = useState(false)
  const [ticket, setTicket] = useState<CodexLoginTicket>()
  // The outer confirm form also edits instruction mode during an async sign-in.
  const callbacks = useRef(props)
  callbacks.current = props
  const active = useRef<{ id?: string } | null>(null)
  const hasAccounts = !!accounts.length || !!status?.loggedIn || !!value

  useEffect(() => {
    let disposed = false
    setChecking(true)
    setStatus(undefined)
    setCheckError('')
    void (async () => {
      try {
        const list = await backend.listCodexAccounts()
        if (disposed) return
        setAccounts(list)
        const result = await backend.checkCodexAccount(value)
        if (!disposed) setStatus(result)
      } catch (err) {
        if (!disposed) setCheckError(actionError('检查 Codex 授权失败', err))
      } finally {
        if (!disposed) setChecking(false)
      }
    })()
    return () => { disposed = true }
  }, [value, revision])

  useEffect(() => {
    const leave = () => {
      const attempt = active.current
      active.current = null
      callbacks.current.onAuthorizing(false)
      if (attempt?.id) {
        void backend.cancelCodexLogin(attempt.id).catch(err => message.error(actionError('取消授权失败', err)))
      }
    }
    const hide = () => {
      if (!active.current) return
      leave()
      setTicket(undefined)
      setBusy(false)
      setRevision(n => n + 1)
    }
    window.addEventListener('pagehide', hide)
    return () => {
      window.removeEventListener('pagehide', hide)
      leave()
    }
  }, [message])

  function finish() {
    active.current = null
    callbacks.current.onAuthorizing(false)
    setBusy(false)
    setTicket(undefined)
  }

  async function begin(renew: boolean) {
    if (active.current) return
    const attempt: { id?: string } = {}
    active.current = attempt
    callbacks.current.onAuthorizing(true)
    setBusy(true)
    setError('')
    try {
      const login = await backend.startCodexLogin(renew ? value : '', renew)
      if (active.current !== attempt) {
        await backend.cancelCodexLogin(login.id)
        return
      }
      attempt.id = login.id
      setTicket(login)
      if (!isWeb) void openBrowser(login)
    } catch (err) {
      if (active.current !== attempt) {
        message.error(actionError('授权请求已关闭', err))
        return
      }
      setError(actionError('发起授权失败', err))
      finish()
    }
  }

  async function openBrowser(login: CodexLoginTicket) {
    try {
      await backend.openExternalURL(login.url)
    } catch {
      // OS URL handlers can include the full OAuth URL in failure details.
      message.error('无法打开系统浏览器，请重试或取消本次授权')
    }
  }

  useEffect(() => {
    if (!ticket) return
    let disposed = false
    let timer: number
    let errors = 0
    const poll = async () => {
      try {
        const result = await backend.codexLoginStatus(ticket.id)
        if (disposed || active.current?.id !== ticket.id) return
        errors = 0
        setError('')
        if (result.state === 'pending') {
          timer = window.setTimeout(poll, 1100)
          return
        }
        if (result.state === 'succeeded') {
          const account = result.account
          setAccounts(prev => [...prev.filter(a => a.id !== account.id), account])
          callbacks.current.onSelect(account.id)
          setRevision(n => n + 1)
          message.success('已完成授权，保存供应商后使用所选账号')
        } else if (result.state !== 'cancelled' && 'problem' in result) {
          setError(result.problem)
        }
        finish()
      } catch (err) {
        if (disposed || active.current?.id !== ticket.id) return
        if (++errors >= 3) {
          finish()
          setRevision(n => n + 1)
          setError(actionError('无法确认授权结果，请刷新账号列表', err))
          void backend.cancelCodexLogin(ticket.id).catch(cancelErr => message.error(actionError('无法确认取消结果', cancelErr)))
          return
        }
        setError(actionError('获取授权结果失败，请重试或取消', err))
        timer = window.setTimeout(poll, 3000)
      }
    }
    timer = window.setTimeout(poll, 600)
    return () => { disposed = true; window.clearTimeout(timer) }
  }, [ticket, message])

  async function cancel() {
    if (!ticket) return
    try {
      await backend.cancelCodexLogin(ticket.id)
      if (active.current?.id === ticket.id) {
        setError('')
        finish()
      }
    } catch (err) {
      setError(actionError('取消授权失败', err))
    }
  }

  return <section className="codex-accounts" aria-label="Codex 官方账号">
    {isWeb && <Typography.Text type="warning">授权保存在服务器，本实例的其他已登录用户也可使用。只在可信服务器上授权。</Typography.Text>}
    <Radio.Group aria-label="选择 Codex 账号" value={value} disabled={busy} onChange={e => {
      setError('')
      props.onSelect(e.target.value)
    }}>
      <Radio value="">跟随{isWeb ? '服务器' : '系统'} Codex 登录</Radio>
      {accounts.map(a => <Radio value={a.id} key={a.id}>{accountLabel(a)}</Radio>)}
    </Radio.Group>
    {busy ? <div className="codex-login-pending" role="status">
      {!ticket ? <div className="codex-account-actions">
        <span>正在发起官方授权…</span>
        <Button size="small" onClick={finish}>取消授权</Button>
      </div> : <>
        {isWeb ? <>
          <span>在官方页面输入一次性设备码：<code>{ticket.userCode}</code></span>
          <span>只确认自己发起的登录，不要分享设备码。</span>
        </> : <span>请在系统浏览器中完成登录，完成后此处会自动更新。</span>}
        <div className="codex-account-actions">
          {isWeb ? <a href={ticket.url} target="_blank" rel="noopener noreferrer">打开官方授权页</a>
            : <Button type="link" size="small" onClick={() => void openBrowser(ticket)}>重新打开授权页</Button>}
          <Button size="small" onClick={() => void cancel()}>取消授权</Button>
        </div>
      </>}
    </div> : <div className="codex-account-actions">
      <span role="status">
        {checking ? '检查授权中…' : status?.loggedIn ? <Typography.Text type="success">已授权{!value && ` · ${accountLabel(status.account)}`}</Typography.Text>
          : checkError ? '未能确认授权' : value ? '授权已失效' : '未授权'}
        <Button type="text" size="small" aria-label="刷新授权状态" loading={checking} icon={<ReloadOutlined />} onClick={() => setRevision(n => n + 1)} />
      </span>
      {(value || status?.loggedIn) && <Button size="small" disabled={checking} onClick={() => void begin(true)}>重新授权</Button>}
      <Button type="primary" size="small" disabled={checking} icon={hasAccounts ? <PlusOutlined /> : undefined} onClick={() => void begin(false)}>
        {hasAccounts ? '新增授权' : '授权'}
      </Button>
    </div>}
    {(error || checkError) && <Typography.Text role="alert" type="danger">{error || checkError}</Typography.Text>}
    <Typography.Text type="secondary">
      {value ? '重新授权需使用原账号和工作区，并更新所有引用这份授权的供应商。' : '在 Lathe 授权不会覆盖终端登录。'}
      保存后仅本供应商从下一轮开始使用所选账号。继续已有对话时，新账号会收到该对话的上下文。不会自动切换账号或改用 API Key。
    </Typography.Text>
  </section>
}
