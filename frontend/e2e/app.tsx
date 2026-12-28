import React from 'react'
import ReactDOM from 'react-dom/client'
import App from '../src/App'
import { connectWeb, isWeb } from '../src/api/web'
import { ThemeProvider } from '../src/theme'
import '../src/index.css'

async function renderScreenshotApp() {
  const params = new URLSearchParams(window.location.search)
  if (params.has('readmeDemo')) {
    const { installReadmeDemo } = await import('./readme-demo')
    await installReadmeDemo()
  }
  if (isWeb && params.get('transport') === 'web') {
    await connectWeb('lathe-e2e-screenshot-token')
  }
  // 既有用例从普通对话操作；先走生产启动，再点真实入口。首页用例保留原生初始视图。
  if (!params.has('home')) {
    const observer = new MutationObserver(() => {
      const chat = document.querySelector<HTMLButtonElement>('nav.rail button[aria-label="对话"]')
      if (!chat) return
      observer.disconnect()
      chat.click()
    })
    observer.observe(document.getElementById('root')!, { childList: true, subtree: true })
  }
  ReactDOM.createRoot(document.getElementById('root')!).render(
    <React.StrictMode>
      <ThemeProvider>
        <App />
      </ThemeProvider>
    </React.StrictMode>,
  )
}

void renderScreenshotApp()
