// 浏览器和桌面共用同一个构建。只在本机 HTTP 宿主下启用 Web 传输。
export const isWeb = !window.go?.main?.App && (location.protocol === 'http:' || location.protocol === 'https:')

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
export async function connectWeb(accessToken: string) {
  token = accessToken.trim()
  if (!token) throw new Error('请输入访问令牌')
  try {
    await post('auth', [], token)
    const eventResponse = await post('events', [])
    if (!eventResponse.body) throw new Error('浏览器不支持流式读取')
    connected = true
    void consumeEvents(eventResponse.body).catch(() => {
      connected = false
      const notice = document.createElement('dialog')
      notice.textContent = '事件连接已断开，请刷新页面同步会话。如果服务已重启，请重新输入启动日志中的令牌。'
      const reload = document.createElement('button')
      reload.textContent = '刷新'
      reload.onclick = () => location.reload()
      notice.append(reload)
      notice.oncancel = (event) => event.preventDefault()
      document.body.append(notice)
      notice.showModal()
    })
  } catch (err) {
    token = ''
    connected = false
    throw err
  }
}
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

async function post(path: string, args: unknown, authToken = token, signal?: AbortSignal) {
  const response = await fetch(`/api/${path}`, {
    method: 'POST',
    redirect: 'error',
    signal,
    headers: { Authorization: `Bearer ${authToken}`, 'Content-Type': 'application/json' },
    body: JSON.stringify(args),
  })
  if (!response.ok) throw new Error((await response.text()).trim())
  return response
}

type WebDownloadRequest =
  | { scope: 'filesystem'; paths: string[] }
  | { scope: 'workspace' | 'preview'; sessionId: string; paths: string[] }
  | { scope: 'attachment'; name: string; paths: string[] }
  | { scope: 'markdown'; sessionId: string }
  | { scope: 'prompts'; ids: string[] }
  | { scope: 'model-template' }

export async function prepareWebDownload(request: WebDownloadRequest, signal: AbortSignal) {
  if (!connected) throw new Error('事件连接不可用，请刷新页面')
  const response = await post('download', request, token, signal)
  const link: { url: string; name: string } = await response.json()
  if (typeof link?.url !== 'string' || !/^\/api\/download\/[a-f0-9]{64}$/.test(link.url) || typeof link.name !== 'string' || !link.name) {
    throw new Error('下载链接无效，请重新下载')
  }
  return link
}

type AppBindings = NonNullable<Window['go']>['main']['App']
export const webApp = new Proxy({} as AppBindings, {
  get: (_, method: string) => async (...args: unknown[]) => {
    if (!connected) throw new Error('事件连接不可用，请刷新页面')
    const response = await post(`call/${method}`, args)
    return response.json()
  },
})
