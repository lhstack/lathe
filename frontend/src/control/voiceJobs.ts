import { backend } from '../api/backend'
import { humanizeError } from '../lib/errors'
import { MicrophoneError } from './microphone'
import type { VoicePrefs } from './capture'
import type { DownloadSource, ModelFiles } from './whisperModel'

export function downloadModel(host: DownloadSource, signal: AbortSignal, progress: (loaded: number) => void) {
  return job<ModelFiles>(network(), { action: 'download', host }, signal, progress)
}

export function uploadRecording({ endpoint, token, model, lang }: VoicePrefs, clip: Blob, signal: AbortSignal) {
  return job<string>(network(), { action: 'upload', endpoint, token, model, language: lang.slice(0, 2), clip }, signal)
}

// 仅在确认直发或提交本机识别时编码。分块大小取 3 的倍数，中间不能出现 base64 填充。
export function encodeRecording(wav: ArrayBuffer) {
  const bytes = new Uint8Array(wav)
  const chunk = 3 * 8192
  let result = ''
  for (let i = 0; i < bytes.length; i += chunk) result += btoa(String.fromCharCode(...bytes.subarray(i, i + chunk)))
  return result
}

// SAPI 只接收完整的 WAV。单次和常驻使用相同的任务契约，不调用原生采音或联网识别。
export async function recognizeWindows(wav: ArrayBuffer, lang: string, signal: AbortSignal, cleanup: (text: string) => void) {
  signal.throwIfAborted()
  let active: number | undefined
  const cancel = () => {
    if (!active) return
    const id = active
    active = undefined
    void backend.cancelControlVoice(id).catch(() => cleanup('无法确认 Windows 本机听写已停止。'))
  }
  try {
    let state = await backend.startControlWAVDictation(lang, encodeRecording(wav))
    const id = state?.id
    if (!Number.isSafeInteger(id) || id <= 0) throw new Error('未取得有效的 Windows 听写标识。')
    active = id
    signal.addEventListener('abort', cancel, { once: true })
    for (;;) {
      // 取消可能早于启动返回，也可能发生在等待后端结果期间。
      signal.throwIfAborted()
      if (state?.id !== id) throw new Error('Windows 听写任务已失效。')
      if (state.phase === 'finished' || state.phase === 'error') {
        active = undefined
        if (state.phase === 'error' || state.issue) throw new Error(state.issue || 'Windows 本机听写失败。')
        return state.text ?? ''
      }
      if (state.phase !== 'transcribing') throw new Error('Windows 听写状态异常。')
      await new Promise(resolve => window.setTimeout(resolve, 120))
      signal.throwIfAborted()
      state = await backend.pollControlVoice(id)
    }
  } catch (error) {
    signal.throwIfAborted()
    throw new MicrophoneError('dictation', humanizeError(error, 'Windows 本机听写失败，请检查离线语音组件。'))
  } finally {
    signal.removeEventListener('abort', cancel)
    cancel()
  }
}

// 解码器返回的声道可能不能转移；交给独立 Worker 的副本只在本机内存中使用。
export async function enhanceRecording(channels: Float32Array[], signal: AbortSignal) {
  signal.throwIfAborted()
  try {
    const worker = new Worker(new URL('./speechEnhancement.worker.ts', import.meta.url), { type: 'module' })
    const result = await job<Float32Array>(worker, channels, signal)
    signal.throwIfAborted()
    if (!(result instanceof Float32Array) || result.length !== channels[0].length) throw new Error('降噪结果长度异常。')
    return result
  } catch (error) {
    signal.throwIfAborted()
    throw new Error(`录音降噪失败，未上传。${humanizeError(error, '请重新录音。')}`)
  }
}

export function recognizeLocally(wav: ArrayBuffer, lang: string, signal: AbortSignal) {
  const worker = whisperWorker()
  return job<string>(worker, { wav, language: lang.slice(0, 2) }, signal, undefined, [wav])
}

function whisperWorker() {
  return new Worker(new URL('./whisper.worker.ts', import.meta.url), { type: 'module' })
}

// 常驻只允许一段识别、三段等待。Windows 和 Whisper 共用排队边界，只有 Whisper 创建 Worker。
export function transcriptionQueue(source: 'whisper' | 'windows-sapi', lang: string, signal: AbortSignal,
  result: (text: string) => void, processing: (busy: boolean) => void, fail: (error: unknown) => void,
  cleanup: (text: string) => void) {
  const engine = source === 'whisper' ? '本机 Whisper' : 'Windows 本机听写'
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
      if (source === 'whisper') worker ??= whisperWorker()
      while (waiting.length && !signal.aborted) {
        const wav = waiting.shift()!
        const timer = window.setTimeout(() => fail(new Error(`${engine}识别超时，已停止收音。`)), source === 'whisper' ? 120000 : 30000)
        try {
          const text = source === 'windows-sapi'
            ? await recognizeWindows(wav, lang, signal, cleanup)
            : await job<string>(worker!, { wav, language: lang.slice(0, 2) }, signal, undefined, [wav], true)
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
    if (waiting.length >= 3) throw new Error(`${engine}处理速度不足，已停止收音，请分段重试。`)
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
