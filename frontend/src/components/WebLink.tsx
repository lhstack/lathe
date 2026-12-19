import type { MouseEvent, ReactNode } from 'react'

/** Wails 的 WebView 不保证支持新窗口；普通浏览器保留原生链接行为。 */
export default function WebLink({ href = '', children }: { href?: string; children?: ReactNode }) {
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
    if (event.defaultPrevented || event.button > 1 || !window.runtime?.BrowserOpenURL) return
    event.preventDefault()
    window.runtime.BrowserOpenURL(url.href)
  }

  return (
    <a href={url.href} target="_blank" rel="noopener noreferrer" onClick={open} onAuxClick={open}>
      {label}
    </a>
  )
}
