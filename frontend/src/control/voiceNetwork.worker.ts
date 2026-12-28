import { modelFiles, repo, revision, verified, type DownloadSource, type ModelFiles } from './whisperModel'
import { isVoiceEndpoint } from './voiceEndpoint'

type Request = { action: 'download'; host: DownloadSource } | {
  action: 'upload'; endpoint: string; token: string; model: string; language: string; clip: Blob
}
const worker = self as unknown as { postMessage: (data: unknown, transfer?: Transferable[]) => void }
const fetchOptions = { credentials: 'omit', cache: 'no-store', referrerPolicy: 'no-referrer' } as const

self.onmessage = ({ data }: MessageEvent<Request>) => {
  if (data.action === 'download') {
    void download(data.host).catch(() => worker.postMessage({ error: '模型下载中断，请检查网络或手动切换下载源。' }))
  } else if (data.action === 'upload') {
    void transcribe(data).catch(() => worker.postMessage({ error: '无法识别录音，请检查网络、跨域许可和接口响应格式。' }))
  }
}

async function download(host: DownloadSource) {
  if (host !== 'huggingface.co' && host !== 'hf-mirror.com') return worker.postMessage({ error: '未知模型下载源' })
  const files: ModelFiles = {}
  let loaded = 0
  for (const [path, size, hash] of modelFiles) {
    const response = await fetch(`https://${host}/${repo}/resolve/${revision}/${path}`, fetchOptions)
    if (!response.ok || !response.body) return worker.postMessage({ error: `模型下载失败（HTTP ${response.status}），请稍后重试或切换下载源。` })
    const reader = response.body.getReader()
    const bytes = new Uint8Array(size)
    let offset = 0
    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      if (offset + value.length > size) return worker.postMessage({ error: '模型文件超出预期大小，已拒绝安装。' })
      bytes.set(value, offset)
      offset += value.length
      worker.postMessage({ loaded: loaded + offset })
    }
    if (offset !== size || !await verified(bytes.buffer, size, hash)) return worker.postMessage({ error: `模型文件校验失败：${path}，未安装。` })
    files[path] = bytes.buffer
    loaded += size
  }
  worker.postMessage({ result: files }, Object.values(files))
}

async function transcribe(input: Extract<Request, { action: 'upload' }>) {
  const { endpoint, token, model, language, clip } = input
  if (!isVoiceEndpoint(endpoint)) return worker.postMessage({ error: '请检查识别接口地址。' })
  const body = new FormData()
  const ext = clip.type.includes('wav') ? 'wav' : clip.type.includes('mp4') ? 'm4a' : clip.type.includes('ogg') ? 'ogg' : 'webm'
  body.set('file', clip, `voice.${ext}`)
  if (model) body.set('model', model)
  body.set('language', language)
  const response = await fetch(endpoint, {
    ...fetchOptions, method: 'POST', body, redirect: 'error', headers: token ? { Authorization: `Bearer ${token}` } : {},
  })
  if (!response.ok) return worker.postMessage({ error: `识别接口请求失败（HTTP ${response.status}），请核对地址和凭据。` })
  const result: unknown = await response.json()
  if (!result || typeof result !== 'object' || !('text' in result) || typeof result.text !== 'string') {
    return worker.postMessage({ error: '识别接口未返回 text 字段。' })
  }
  worker.postMessage({ result: result.text })
}
