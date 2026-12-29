import { backend, type ControlVoiceState, type ListeningAction, type ListeningSource } from '../api/backend'
import { browserListening } from './browserListening'
import { pcmWAV, type VoicePrefs } from './capture'
import { decodeNativeWAV, microphoneInfo, voiceError, type MicrophoneAccess, type VoiceHint } from './microphone'
import { transcriptionQueue } from './voiceJobs'

export interface ListeningState {
  phase: 'authorizing' | 'starting' | 'restarting' | 'listening'
  level?: number
  duration: number
  inPhrase: boolean
  processing: boolean
  full: boolean
  muted: boolean
}
interface Events {
  update: (state: ListeningState) => void
  preview: (wav?: ArrayBuffer) => void
  recognized: (text: string) => void
  failed: (reason: VoiceHint) => void
  cleanup: (reason: string) => void
}
type Frame = Omit<ControlVoiceState, 'id'> & { pcm?: Float32Array }
type Read = (action: ListeningAction) => Promise<Frame>
const expired = '常驻麦克风状态已失效，已停止收音。'

// 开启状态和未发录音只属于这次显式启动。所有操作共用一条队列，取消不等待读取返回。
export function listen(source: ListeningSource, lang: VoicePrefs['lang'], access: MicrophoneAccess, events: Events) {
  const controller = new AbortController()
  const { signal } = controller
  let state: ListeningState = { phase: 'authorizing', duration: 0, inPhrase: false, processing: false, full: false, muted: false }
  let read: Read
  let saved: ArrayBuffer | undefined
  let chain = Promise.resolve()
  let timer: number | undefined
  const startup = window.setTimeout(() => fail(new Error('常驻麦克风启动超时，请检查权限或设备。')), 60000)
  let enqueue: ReturnType<typeof transcriptionQueue> | undefined

  function update(next: ListeningState) {
    if (signal.aborted) return
    if (state.phase === next.phase && state.level === next.level && state.inPhrase === next.inPhrase && state.processing === next.processing &&
        state.duration === next.duration && state.full === next.full && state.muted === next.muted) return
    state = next
    events.update(state)
  }
  function cancel() {
    controller.abort()
    window.clearTimeout(startup)
    window.clearTimeout(timer)
    saved = undefined
  }
  function fail(error: unknown) {
    if (signal.aborted) return
    cancel()
    events.failed(voiceError(error, '常驻麦克风处理失败，已停止收音。'))
  }
  function accept(text: string) {
    if (signal.aborted) return
    if (typeof text !== 'string' || text.length > 8192) return fail(new Error('听写结果无效或过长，已停止收音。'))
    if (text.trim()) events.recognized(text.trim())
  }

  async function open() {
    const info = await microphoneInfo(signal, access)
    signal.throwIfAborted()
    const adapter = source === 'local' && info.platform === 'windows' ? 'windows-sapi' : source
    if (adapter === 'whisper' || adapter === 'windows-sapi') {
      enqueue = transcriptionQueue(adapter, lang, signal, accept,
        processing => update({ ...state, processing }), fail, events.cleanup)
    }
    if (info.native) {
      const first = await backend.startControlListening(source, lang)
      const id = first.id
      if (!Number.isSafeInteger(id) || id < 1) throw new Error(first.issue || expired)
      const close = () => void backend.cancelControlVoice(id).catch(() => events.cleanup('无法确认麦克风已关闭，请检查设备状态。'))
      if (signal.aborted) return close()
      signal.addEventListener('abort', close, { once: true })
      read = async action => {
        const frame = await backend.readControlListening(id, action)
        if (frame.id !== id) throw new Error(expired)
        return frame
      }
      consume('read', first)
    } else {
      read = await browserListening(adapter, lang, info.platform, signal, accept, fail, events.cleanup)
    }
    poll()
  }

  function consume(action: ListeningAction, frame: Frame) {
    const { phase, activeMs = 0, level, full = false } = frame
    if (frame.issue || phase === 'error') throw new Error(frame.issue || expired)
    if (phase !== 'listening') {
      if (state.phase === 'listening' || action !== 'read' || phase === 'finished' || phase === 'transcribing') throw new Error(expired)
      update({ ...state, phase })
      return
    }
    window.clearTimeout(startup)
    if (!Number.isInteger(activeMs) || activeMs < 0 || activeMs > 60000 ||
        (level !== undefined && (!Number.isInteger(level) || level < 0 || level > 100))) throw new Error(expired)
    if (frame.text) {
      if (source !== 'local' || enqueue) throw new Error(expired)
      accept(frame.text)
    }
    let part: ArrayBuffer | undefined
    if (frame.wav !== undefined || frame.pcm) {
      if ((!enqueue && source !== 'direct') || action === 'discard') throw new Error(expired)
      const wav = frame.pcm ? pcmWAV(frame.pcm.length, [frame.pcm]) : decodeNativeWAV(frame.wav)
      // 格式校验仍须通过。空白片段不启动识别，也不覆盖上一段可试听的录音。
      if (hasSignal(wav)) {
        if (enqueue) enqueue(wav)
        else { part = wav; saved = appendWAV(saved, wav) }
      }
    }
    const muted = action === 'mute' || (state.muted && action !== 'resume')
    let taken: ArrayBuffer | undefined
    if (action === 'cut' || action === 'discard') {
      if (full || activeMs) throw new Error(expired)
      if (action === 'cut') taken = saved
      saved = undefined
      events.preview()
      previewPending = false
    } else if (saved && (part || previewPending)) {
      // 试听触发静音时，正在说的尾段会被封存。先累计，不替换播放中的 URL。
      previewPending = muteRequested || muted
      if (!previewPending) events.preview(saved)
    }
    if (full && !saved) throw new Error(expired)
    const duration = saved ? (saved.byteLength - 44) / 32 : 0
    update({ phase, muted, inPhrase: !muted && !full && activeMs > 0, level: muted || full ? 0 : level, full,
      duration: Math.min(60000, duration + activeMs), processing: enqueue ? state.processing : !!frame.processing })
    return taken
  }

  function perform(action: ListeningAction) {
    const run = chain.then(async () => {
      if (signal.aborted) return
      if ((action === 'mute' && state.muted) || (action === 'resume' && !state.muted)) return
      const timeout = window.setTimeout(() => fail(new Error('麦克风响应超时，已停止收音。')), 8000)
      let abort: () => void
      try {
        const frame = await new Promise<Frame>((resolve, reject) => {
          abort = () => reject(signal.reason)
          signal.addEventListener('abort', abort, { once: true })
          read(action).then(resolve, reject)
        })
        if (!signal.aborted) return consume(action, frame)
      } finally {
        window.clearTimeout(timeout)
        signal.removeEventListener('abort', abort!)
      }
    }).catch(fail)
    chain = run.then(() => {})
    return run
  }
  function poll() {
    if (signal.aborted) return
    void perform('read').then(() => {
      if (!signal.aborted) timer = window.setTimeout(poll, 120)
    })
  }
  let muteRequested = false, previewPending = false
  events.update(state)
  void open().catch(fail)
  return {
    cancel,
    get ready() { return !signal.aborted && state.phase === 'listening' },
    async mute(muted: boolean) {
      if (!this.ready) return false
      // 在排队前就保护正在播放的版本，包含尚未返回的 read。
      muteRequested = muted
      await perform(muted ? 'mute' : 'resume')
      return this.ready && state.muted === muted
    },
    discard() { if (this.ready && source === 'direct') return perform('discard') },
    cut() { if (this.ready && source === 'direct') return perform('cut') },
  }
}

function hasSignal(wav: ArrayBuffer) {
  const view = new DataView(wav)
  for (let i = 44; i < wav.byteLength; i += 2) if (Math.abs(view.getInt16(i, true)) > 32) return true
  return false
}

function appendWAV(previous: ArrayBuffer | undefined, part: ArrayBuffer) {
  if (!previous) return part
  const existing = previous.byteLength - 44
  // 分段重采样可能产生零头，最终 PCM 帧数也必须满足接收端的 60 秒限制。
  const length = Math.min(16000 * 60, (existing + part.byteLength - 44) / 2)
  const wav = pcmWAV(length)
  const data = new Uint8Array(wav, 44)
  data.set(new Uint8Array(previous, 44))
  data.set(new Uint8Array(part, 44, data.length - existing), existing)
  return wav
}
