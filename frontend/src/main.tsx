import React from 'react'
import ReactDOM from 'react-dom/client'
import { ConfigProvider, App as AntApp, theme } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import App from './App'
import { connectWeb, isWeb } from './api/web'
import { humanizeError } from './lib/errors'
import './index.css'

const root = document.getElementById('root')!
if (isWeb) {
  void connectWeb().then(render).catch((err) => {
    root.textContent = humanizeError(err, '无法连接 Lathe，请检查终端中的启动地址')
  })
} else {
  render()
}

function render() {
  ReactDOM.createRoot(root).render(
  <React.StrictMode>
    <ConfigProvider
      locale={zhCN}
      theme={{
        algorithm: theme.darkAlgorithm,
        token: {
          colorPrimary: '#5b8def',
          colorBgBase: '#0f0f11',
          colorBgContainer: '#17171b',
          colorBgElevated: '#1e1e23',
          colorBorder: '#34343c',
          colorText: '#ececf1',
          colorTextSecondary: '#9b9ba7',
          borderRadius: 8,
          fontFamily:
            "-apple-system, BlinkMacSystemFont, 'Segoe UI', 'Microsoft YaHei', sans-serif",
        },
      }}
    >
      <AntApp>
        <App />
      </AntApp>
    </ConfigProvider>
  </React.StrictMode>,
  )
}
