import type { KeyboardEvent, SyntheticEvent } from 'react'

// 预览层会在关闭时恢复打开前的焦点。明确聚焦触发控件，避免 WebView 聚焦整个消息滚动区。
export function focusPreviewTrigger(event: SyntheticEvent<HTMLElement>) {
  event.currentTarget.focus({ preventScroll: true })
}

/** antd Image 把点击事件挂在缩略图外层的 div 上，键盘操作也从这里进入同一预览。 */
export const imagePreviewTrigger = {
  role: 'button',
  tabIndex: 0,
  onClickCapture: focusPreviewTrigger,
  onKeyDown(event: KeyboardEvent<HTMLElement>) {
    if (event.key !== 'Enter' && event.key !== ' ') return
    event.preventDefault()
    if (!event.repeat) event.currentTarget.click()
  },
}
