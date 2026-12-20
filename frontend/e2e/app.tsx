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
  ReactDOM.createRoot(document.getElementById('root')!).render(
    <React.StrictMode>
      <ThemeProvider>
        <App />
      </ThemeProvider>
    </React.StrictMode>,
  )
}

void renderScreenshotApp()
