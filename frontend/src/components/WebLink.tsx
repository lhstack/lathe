import type { MouseEvent, ReactNode } from 'react'
import { App as AntApp } from 'antd'
import { backend } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'

/** Wails 的 WebView 不保证支持新窗口；普通浏览器保留原生链接行为。 */
export default function WebLink({ href = '', children }: { href?: string; children?: ReactNode }) {
  const { message } = AntApp.useApp()
  const label = children || href
  // 只有完整的 HTTP(S) 地址能交给系统浏览器。文件、锚点和媒体地址不走此入口。
  let url: URL
  try {
    url = new URL(href)
  } catch {
    return <span title={href}>{label}</span>
  }
  if (url.protocol !== 'https:' && url.protocol !== 'http:') {
    return <span title={href}>{label}</span>
  }

  const open = (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.defaultPrevented || event.button > 1 || isWeb) return
    event.preventDefault()
    void backend.openExternalURL(url.href).catch((err: unknown) => {
      message.error(actionError('打开链接失败', err))
    })
  }

  return (
    <a href={url.href} target="_blank" rel="noopener noreferrer" onClick={open} onAuxClick={open}>
      {label}
    </a>
  )
}
