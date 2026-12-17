// 浏览器和桌面共用同一个构建。只在本机 HTTP 宿主下启用 Web 传输。
export const isWeb = !window.go?.main?.App && location.protocol === 'http:' && location.hostname === '127.0.0.1'

type Handler = (payload: unknown) => void
const listeners = new Map<string, Set<Handler>>()
let token = ''
let connected = false

export function subscribe(name: string, handler: Handler) {
  const group = listeners.get(name) ?? new Set<Handler>()
  listeners.set(name, group)
  group.add(handler)
  return () => { group.delete(handler) }
}

// 在请求快照和允许发送消息之前，确保事件队列已经注册。
export async function connectWeb() {
  const fragment = new URLSearchParams(location.hash.slice(1))
  if (fragment.has('token')) {
    sessionStorage.setItem('lathe-token', fragment.get('token')!)
    history.replaceState(null, '', location.pathname)
  }
  token = sessionStorage.getItem('lathe-token') ?? ''
  if (!token) throw new Error('请用终端显示的完整链接打开 Lathe')
  const response = await post('events', [])
  if (!response.body) throw new Error('浏览器不支持流式读取')
  connected = true
  void consumeEvents(response.body).catch(() => {
    connected = false
    const notice = document.createElement('dialog')
    notice.textContent = '事件连接已断开，请刷新页面同步会话。如果服务已重启，请使用终端中的新链接。'
    const reload = document.createElement('button')
    reload.textContent = '刷新'
    reload.onclick = () => location.reload()
    notice.append(reload)
    notice.oncancel = (event) => event.preventDefault()
    document.body.append(notice)
    notice.showModal()
  })
}

// 服务端固定写入一行 JSON + 空行，心跳和 ready 用 SSE 注释帧。
async function consumeEvents(body: ReadableStream<Uint8Array>) {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let pending = ''
  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) {
        pending += decoder.decode()
        throw new Error('事件连接已断开')
      }
      const lines = (pending + decoder.decode(value, { stream: true })).split('\n')
      pending = lines.pop()!
      for (const line of lines) {
        if (!line.startsWith('data: ')) continue
        const { name, payload } = JSON.parse(line.slice(6))
        listeners.get(name)?.forEach((handler) => handler(payload))
      }
    }
  } finally {
    await reader.cancel()
  }
}

async function post(path: string, args: unknown[]) {
  const response = await fetch(`/api/${path}`, {
    method: 'POST',
    redirect: 'error',
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
    body: JSON.stringify(args),
  })
  if (!response.ok) throw new Error((await response.text()).trim())
  return response
}

type AppBindings = NonNullable<Window['go']>['main']['App']
export const webApp = new Proxy({} as AppBindings, {
  get: (_, method: string) => async (...args: unknown[]) => {
    if (!connected) throw new Error('事件连接不可用，请刷新页面')
    const response = await post(`call/${method}`, args)
    return response.json()
  },
})
