import type { VoicePrefs } from './capture'
import type { DownloadSource, ModelFiles } from './whisperModel'

export function downloadModel(host: DownloadSource, signal: AbortSignal, progress: (loaded: number) => void) {
  return job<ModelFiles>(network(), { action: 'download', host }, signal, progress)
}

export function uploadRecording({ endpoint, token, model, lang }: VoicePrefs, clip: Blob, signal: AbortSignal) {
  return job<string>(network(), { action: 'upload', endpoint, token, model, language: lang.slice(0, 2), clip }, signal)
}

export function recognizeLocally(wav: ArrayBuffer, lang: string, signal: AbortSignal) {
  const worker = whisperWorker()
  return job<string>(worker, { wav, language: lang.slice(0, 2) }, signal, undefined, [wav])
}

function whisperWorker() {
  return new Worker(new URL('./whisper.worker.ts', import.meta.url), { type: 'module' })
}

// 仅常驻会话持有 Worker。最多一段推理、三段等待；绝不并发覆盖同一 Worker 的回调。
export function whisperQueue(lang: string, signal: AbortSignal, result: (text: string) => void,
  processing: (busy: boolean) => void, fail: (error: unknown) => void) {
  const waiting: ArrayBuffer[] = []
  let worker: Worker | undefined
  let running = false
  signal.addEventListener('abort', () => {
    waiting.length = 0
    worker?.terminate()
    worker = undefined
  }, { once: true })

  async function drain() {
    running = true
    processing(true)
    try {
      const thread = worker ??= whisperWorker()
      while (waiting.length && !signal.aborted) {
        const wav = waiting.shift()!
        const timer = window.setTimeout(() => fail(new Error('本机 Whisper 识别超时，已停止收音。')), 120000)
        try {
          const text = await job<string>(thread, { wav, language: lang.slice(0, 2) }, signal, undefined, [wav], true)
          if (!signal.aborted) result(text)
        } finally { window.clearTimeout(timer) }
      }
    } catch (error) { if (!signal.aborted) fail(error) }
    finally {
      running = false
      if (!signal.aborted) processing(false)
    }
  }
  return (wav: ArrayBuffer) => {
    if (signal.aborted) return
    if (waiting.length >= 3) throw new Error('本机 Whisper 处理速度不足，已停止收音，请分段重试。')
    waiting.push(wav)
    if (!running) void drain()
  }
}

function network() {
  return new Worker(new URL('./voiceNetwork.worker.ts', import.meta.url), { type: 'module' })
}

async function job<T>(worker: Worker, request: object, signal: AbortSignal, progress?: (n: number) => void, transfer: Transferable[] = [], reuse = false) {
  let abort: (() => void) | undefined
  try {
    signal.throwIfAborted()
    return await new Promise<T>((resolve, reject) => {
      abort = () => reject(signal.reason)
      signal.addEventListener('abort', abort, { once: true })
      worker.onerror = worker.onmessageerror = () => reject(new Error('无法启动语音处理线程，请检查浏览器支持。'))
      worker.onmessage = ({ data }) => {
        if (data.error) reject(new Error(data.error))
        else if ('loaded' in data) progress?.(data.loaded)
        else resolve(data.result)
      }
      worker.postMessage(request, transfer)
    })
  } finally {
    if (abort) signal.removeEventListener('abort', abort)
    if (reuse) worker.onmessage = worker.onerror = worker.onmessageerror = null
    else worker.terminate()
  }
}
