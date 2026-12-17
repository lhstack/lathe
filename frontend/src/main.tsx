import React, { useState } from 'react'
import ReactDOM from 'react-dom/client'
import { App as AntApp, Button, Input } from 'antd'
import App from './App'
import { connectWeb, isWeb } from './api/web'
import { actionError } from './lib/errors'
import { ThemeProvider, useThemeMode } from './theme'
import './index.css'

function Root() {
  const [authenticated, setAuthenticated] = useState(!isWeb)
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const { message } = AntApp.useApp()
  const { mode } = useThemeMode()

  const authenticate = async () => {
    if (busy) return
    setBusy(true)
    try {
      await connectWeb(token)
      setAuthenticated(true)
    } catch (err) {
      message.error(actionError('访问令牌验证失败', err))
    } finally {
      setBusy(false)
    }
  }

  if (authenticated) return <App />
  return (
    <main className="web-login" data-theme={mode}>
      <form className="web-login-card" onSubmit={(event) => { event.preventDefault(); void authenticate() }}>
        <div className="web-login-title">Lathe Web</div>
        <div className="web-login-subtitle">请输入服务端启动日志中显示的访问令牌</div>
        <Input.Password
          autoFocus
          autoComplete="current-password"
          placeholder="访问令牌"
          value={token}
          onChange={(event) => setToken(event.target.value)}
        />
        <Button type="primary" htmlType="submit" block loading={busy} disabled={!token.trim()}>
          验证并进入
        </Button>
      </form>
    </main>
  )
}

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ThemeProvider>
      <Root />
    </ThemeProvider>
  </React.StrictMode>,
)
