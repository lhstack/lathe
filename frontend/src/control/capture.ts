import { backend, type ControlMicrophoneInfo, type ControlVoiceInfo } from '../api/backend'
import { isWeb } from '../api/web'
import { enhanceRecording, recognizeLocally, recognizeWindows, uploadRecording } from './voiceJobs'
import { isVoiceEndpoint } from './voiceEndpoint'
import { captureError, decodeNativeWAV, microphoneDenied, microphoneInfo, openMicrophone, prepareDictation, prepareWindowsInput,
  MicrophoneError, OfflineDictationError, speechServiceIssue, voiceError, watchLevel, type MicrophoneAccess, type VoiceHint } from './microphone'

export interface VoicePrefs {
  voice: boolean
  notice: boolean
  lang: 'zh-CN' | 'en-US'
  source: 'local' | 'whisper' | 'custom' | 'direct'
  endpoint: string
  model: string
  token: string
}
export type MicState = 'idle' | 'authorizing' | 'starting' | 'restarting' | 'listening' | 'transcribing'

interface Recognition {
  lang: string
  processLocally: boolean
  continuous: boolean
  onresult: (event: { resultIndex: number; results: ArrayLike<{ isFinal: boolean; 0: { transcript: string } }> }) => void
  onerror: (event: { error: string }) => void
  onend: () => void
  onstart: () => void
  start(track?: MediaStreamTrack): void
  stop(): void
  abort(): void
}
interface Recognizer {
  new(): Recognition
  available?: (options: { langs: string[]; processLocally: true }) => Promise<string>
}

export function localRecognizer() {
  const api = window as Window & { SpeechRecognition?: Recognizer; webkitSpeechRecognition?: Recognizer }
  const Type = api.SpeechRecognition ?? api.webkitSpeechRecognition
  // 给旧实现任意添加一个 processLocally 属性并不会阻止浏览器上传录音。
  return Type && 'processLocally' in Type.prototype ? Type : undefined
}

export async function systemVoice(lang: VoicePrefs['lang']): Promise<ControlVoiceInfo> {
  if (!isWeb) {
    const info = await backend.controlVoiceInfo(lang)
    if (info.native) return info
  }
  return browserVoice(lang)
}

async function browserVoice(lang: VoicePrefs['lang']): Promise<ControlVoiceInfo> {
  const Type = localRecognizer()
  if (!Type) return { native: false, onDevice: false, issue: noLocal }
  if (Type.available) {
    try {
      if (await Type.available({ langs: [lang], processLocally: true }) !== 'available') {
        return { native: false, onDevice: false, issue: '请先在设备上安装对应的离线识别语言包，或选择本地模型。' }
      }
    } catch { return { native: false, onDevice: false, issue: '无法检查本机离线听写，请选择本地模型。' } }
  }
  return { native: false, onDevice: true }
}

export function validateVoice(p: VoicePrefs) {
  if (!['local', 'whisper', 'custom', 'direct'].includes(p.source)) return '请选择语音输入方式'
  if (!['zh-CN', 'en-US'].includes(p.lang)) return '请选择识别语言'
  if ((p.endpoint || p.source === 'custom') && !isVoiceEndpoint(p.endpoint)) {
    return '请输入 HTTPS 或本机回环 HTTP 地址，不含凭据、查询参数或片段'
  }
  if (/[\r\n]/.test(p.token)) return '令牌格式无效'
  return ''
}

const noLocal = '当前环境不支持设备端听写，可下载本地模型或使用文字。'
const noText = '未识别到文字，请重试或直接输入。'

// 每次点击独占一个生命周期。先使回调失效，再关闭硬件；晚到的权限结果也必须释放。
export function capture(prefs: VoicePrefs, access: MicrophoneAccess, phase: (state: MicState) => void,
  done: (text: string, error: VoiceHint, wav?: ArrayBuffer) => void, cleanupError: (message: string) => void,
  level: (value: number | undefined) => void) {
  const controller = new AbortController()
  const { signal } = controller
  const chunks: Blob[] = []
  let releaseStream: (() => void) | undefined
  let recorder: MediaRecorder | undefined
  let recognition: Recognition | undefined
  let stopLevel: (() => void) | undefined
  let native = false
  let submitting = false
  let bytes = 0
  let timer = window.setTimeout(() => fail('录音或等待权限超过 60 秒，已取消。'), 60000)

  function stopTracks() {
    stopLevel?.()
    stopLevel = undefined
    releaseStream?.()
    releaseStream = undefined
  }
  function release() {
    controller.abort()
    window.clearTimeout(timer)
    stopTracks()
    try {
      if (recorder?.state === 'recording') recorder.stop()
      recognition?.abort()
    } catch { cleanupError('语音输入停止异常，请检查麦克风状态。') }
    level(undefined)
    chunks.length = 0
  }
  function finish(text: string, error: VoiceHint, wav?: ArrayBuffer) {
    if (signal.aborted) return
    release()
    done(text, error, wav)
  }
  function fail(error: VoiceHint) { finish('', error) }
  function accept(value: unknown) {
    if (typeof value !== 'string' || !value.trim()) return fail(noText)
    if (value.length > 8192) return fail('识别文字过长，请分段输入。')
    finish(value.trim(), '')
  }

  async function start() {
    const invalid = validateVoice(prefs)
    if (invalid) return fail(invalid)
    const mic = await microphoneInfo(signal, access)
    if (signal.aborted) return
    if (prefs.source !== 'local' || mic.platform === 'windows') return record(mic)
    if (mic.native) {
      const info = await backend.controlVoiceInfo(prefs.lang)
      if (signal.aborted) return
      return info.native && info.onDevice ? nativeInput(true) : fail(info.issue || noLocal)
    }
    const { engine, input } = await prepareDictation(mic.platform, signal, async () => {
      const info = await browserVoice(prefs.lang)
      signal.throwIfAborted()
      const Type = localRecognizer()
      if (!info.onDevice || !Type) throw new OfflineDictationError(info.issue || noLocal)
      const engine = new Type()
      engine.processLocally = true
      engine.lang = prefs.lang
      if (engine.processLocally !== true) throw new OfflineDictationError(noLocal)
      return engine
    })
    if (signal.aborted) return
    if (input) {
      phase('starting')
      releaseStream = input.release
      input.track.addEventListener('ended', () => fail(new MicrophoneError('device', '麦克风已断开，听写已停止。')), { once: true, signal })
      stopLevel = watchLevel(input.stream, value => { if (!signal.aborted && !submitting) level(value) }, cleanupError)
    }
    recognition = engine
    engine.onstart = () => { if (!signal.aborted) phase('listening') }
    engine.onresult = e => accept(e.results[0]?.[0]?.transcript)
    engine.onerror = e => {
      if (!input && (e.error === 'not-allowed' || e.error === 'service-not-allowed')) return fail(microphoneDenied(mic.platform))
      if (e.error === 'audio-capture') return fail(new MicrophoneError('device', '无法采集音频，请检查麦克风和系统默认输入。'))
      if (e.error === 'aborted') return fail('系统听写已中断。')
      fail(e.error === 'no-speech' ? noText : input ? speechServiceIssue() : noLocal)
    }
    engine.onend = () => fail(noText)
    if (input) {
      try { engine.start(input.track) } catch { fail(speechServiceIssue()) }
    } else engine.start()
  }

  // 串行读取原生状态，结束和轮询不抢同一份结果。授权晚到时仍按本次标识取消。
  async function nativeInput(dictation: boolean) {
    native = true
    let state = dictation ? await backend.startControlVoice(prefs.lang) : await backend.startControlRecording()
    const id = state.id
    const cancel = () => {
      if (id) void backend.cancelControlVoice(id).catch(() => cleanupError('无法确认语音输入已停止，请检查麦克风状态。'))
    }
    if (signal.aborted) return cancel()
    signal.addEventListener('abort', cancel, { once: true })
    let ended = false
    while (!signal.aborted) {
      if (state.id !== id) return fail('语音输入已失效，请重新开始。')
      if (state.phase === 'error') return fail(state.issue || '本机语音输入失败。')
      if (!Number.isSafeInteger(id) || id <= 0) return fail('未取得有效的原生语音标识。')
      if (state.phase === 'finished') {
        signal.removeEventListener('abort', cancel)
        if (dictation) return accept(state.text)
        if (!ended) return fail('本机录音意外结束，未上传。')
        return useWAV(decodeNativeWAV(state.wav))
      }
      if (!submitting) {
        phase(state.phase)
        level(state.phase === 'listening' ? state.level : undefined)
      }
      await new Promise(resolve => window.setTimeout(resolve, 160))
      if (signal.aborted) return
      if (submitting && !ended) {
        ended = true
        state = await backend.finishControlVoice(id)
      } else state = await backend.pollControlVoice(id)
    }
  }

  async function record(info: ControlMicrophoneInfo) {
    if (info.native) return nativeInput(false)
    if (!window.MediaRecorder) {
      return fail(isWeb ? '当前浏览器不支持麦克风录音。' : '当前桌面 WebView 不支持麦克风录音，请检查系统组件或使用支持录音的浏览器。')
    }
    if (prefs.source !== 'custom' && !window.OfflineAudioContext) return fail('设备不支持本地音频转换，未录音。')
    const enhance = info.platform === 'windows' && prefs.source !== 'custom'
    const { stream, track, release } = prefs.source === 'local'
      ? await prepareWindowsInput(prefs.lang, signal) : await openMicrophone(info.platform, signal, enhance)
    if (signal.aborted) return
    releaseStream = release
    phase('starting')
    track.addEventListener('ended', () => {
      if (!submitting) fail(new MicrophoneError('device', '麦克风已断开，录音中断，未上传。'))
    }, { once: true, signal })
    try { startRecorder(stream, info.platform, enhance) }
    catch (err) { fail(captureError(err, info.platform, 'recorder')) }
  }

  function startRecorder(input: MediaStream, platform: string, enhance: boolean) {
    const audio = new MediaRecorder(input)
    recorder = audio
    audio.ondataavailable = e => {
      if (signal.aborted || !e.data.size) return
      bytes += e.data.size
      if (bytes > 8 * 1024 * 1024) return fail('录音超过 8 MiB，已取消。')
      chunks.push(e.data)
    }
    audio.onerror = e => fail(captureError('error' in e ? e.error : e, platform, 'recorder'))
    audio.onstop = () => {
      if (signal.aborted) return
      stopTracks()
      if (!submitting || !chunks.length) return fail('录音中断或为空，未上传。')
      void processRecording(audio.mimeType || chunks[0].type, enhance)
    }
    audio.start(1000)
    if (signal.aborted) return
    stopLevel = watchLevel(input, value => { if (!signal.aborted && !submitting) level(value) }, cleanupError)
    phase('listening')
  }

  async function processRecording(mime: string, enhance: boolean) {
    const clip = new Blob(chunks, { type: mime })
    chunks.length = 0
    try {
      if (prefs.source === 'custom') return accept(await uploadRecording(prefs, clip, signal))
      let channels: Float32Array[]
      try { channels = await decodeRecording(clip, signal) }
      catch { return fail('录音格式无法在本机转换或时长超限，未上传，请重新录音。') }
      if (enhance) channels = [await enhanceRecording(channels, signal)]
      return await useWAV(pcmWAV(channels[0].length, channels))
    } catch (e) { fail(voiceError(e, '语音处理失败，请重试。')) }
  }

  async function useWAV(wav: ArrayBuffer) {
    if (signal.aborted || !submitting) return
    if (prefs.source === 'local') return accept(await recognizeWindows(wav, prefs.lang, signal, cleanupError))
    if (prefs.source === 'direct') return finish('', '', wav)
    if (prefs.source === 'whisper') return accept(await recognizeLocally(wav, prefs.lang, signal))
    if (prefs.source === 'custom') return accept(await uploadRecording(prefs, new Blob([wav], { type: 'audio/wav' }), signal))
    fail('未选择有效的录音方式。')
  }

  phase('authorizing')
  // 构造完成后才允许失败回调清除上层引用。
  void Promise.resolve().then(() => {
    if (!signal.aborted) return start()
  }).catch(e => fail(voiceError(e, prefs.source === 'local' ? noLocal : '本机录音处理失败。')))
  return {
    cancel: release,
    submit() {
      if (signal.aborted || submitting) return
      submitting = true
      level(undefined)
      window.clearTimeout(timer)
      timer = window.setTimeout(() => fail('录音处理超时，已取消。'), prefs.source === 'whisper' ? 120000 : 30000)
      phase('transcribing')
      if (native) return
      try {
        if (recognition) { recognition.stop(); stopTracks() }
        else if (recorder?.state === 'recording') recorder.stop()
        else fail('麦克风尚未就绪或已断开。')
      } catch { fail('停止录音失败，已取消。') }
    },
  }
}

// 解码并重采样，降噪在量化成 PCM16 之前进行。试听和发送复用同一份 WAV。
async function decodeRecording(blob: Blob, signal: AbortSignal) {
  const rate = 16000
  const decoder = new OfflineAudioContext(1, 1, rate)
  const buffer = await decoder.decodeAudioData(await blob.arrayBuffer())
  signal.throwIfAborted()
  if (buffer.sampleRate !== rate || !buffer.length || buffer.length > rate * 60 || !buffer.numberOfChannels) throw new Error('invalid audio')
  return Array.from({ length: buffer.numberOfChannels }, (_, i) => buffer.getChannelData(i))
}

// 统一构造 16 kHz 单声道 PCM16 头；合并已编码分段时只填充头后的采样数据。
export function pcmWAV(length: number, channels?: Float32Array[]) {
  if (!Number.isSafeInteger(length) || length < 1 || length > 16000 * 60) throw new Error('录音为空或超过 60 秒，未上传。')
  const rate = 16000
  const wav = new ArrayBuffer(44 + length * 2)
  const view = new DataView(wav)
  const put = (offset: number, text: string) => new Uint8Array(wav, offset, text.length).set(new TextEncoder().encode(text))
  put(0, 'RIFF')
  view.setUint32(4, wav.byteLength - 8, true)
  put(8, 'WAVEfmt ')
  view.setUint32(16, 16, true)
  view.setUint16(20, 1, true)
  view.setUint16(22, 1, true)
  view.setUint32(24, rate, true)
  view.setUint32(28, rate * 2, true)
  view.setUint16(32, 2, true)
  view.setUint16(34, 16, true)
  put(36, 'data')
  view.setUint32(40, length * 2, true)
  if (!channels) return wav
  for (let i = 0; i < length; i++) {
    let sum = 0
    for (const channel of channels) sum += channel[i]
    const sample = Math.max(-1, Math.min(1, sum / channels.length))
    view.setInt16(44 + i * 2, Math.round(sample * (sample < 0 ? 32768 : 32767)), true)
  }
  return wav
}
