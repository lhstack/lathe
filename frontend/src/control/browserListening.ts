import type { ListeningAction, ListeningSource } from '../api/backend'
import { localRecognizer, type VoicePrefs } from './capture'
import { microphoneDenied, MicrophoneError, OfflineDictationError, openMicrophone, prepareDictation, prepareWindowsInput, speechServiceIssue } from './microphone'
import { enhanceRecording } from './voiceJobs'

interface Samples {
  frames: number
  level: number
  activeMs: number
  full: boolean
  pcm?: Float32Array
}
const unsupported = '当前环境不支持本机连续听写，可选择本地 Whisper 或单次输入。未联网识别。'
const disconnected = () => new MicrophoneError('device', '麦克风已断开或停止返回音频，已停止收音。')

// Web 和没有原生采集的 WebView 只使用访问端的一条音轨。
export async function browserListening(source: ListeningSource | 'windows-sapi', lang: VoicePrefs['lang'], platform: string,
  signal: AbortSignal, recognized: (text: string) => void, fail: (error: unknown) => void, cleanup: (text: string) => void) {
  if (!window.isSecureContext && platform !== 'windows') throw new Error('常驻收音需要安全连接，请通过 HTTPS 或本机回环地址打开。')
  const prepared = source === 'local' ? await prepareDictation(platform, signal, () => offlineEngine(lang)) : undefined
  const engine = prepared?.engine
  signal.throwIfAborted()
  if (!window.AudioContext || !window.AudioWorkletNode) {
    throw new Error('当前浏览器或 WebView 不支持常驻麦克风，请检查音频采集支持。')
  }
  const enhance = platform === 'windows'
  const { stream, track } = source === 'windows-sapi' ? await prepareWindowsInput(lang, signal)
    : prepared?.input ?? await openMicrophone(platform, signal, enhance)
  signal.throwIfAborted()
  track.addEventListener('ended', () => fail(disconnected()), { once: true, signal })

  const audio = new AudioContext({ sampleRate: 16000 })
  signal.addEventListener('abort', () => {
    if (audio.state !== 'closed') void audio.close().catch(() => cleanup('无法关闭音频处理，请检查麦克风状态。'))
  }, { once: true })
  if (audio.sampleRate !== 16000 || !audio.audioWorklet) throw new Error('当前设备不支持常驻录音的本地音频格式。')
  try { await audio.audioWorklet.addModule(new URL('./listening.worklet.js?no-inline', import.meta.url).href) }
  catch { throw new Error('无法加载常驻收音模块，请使用单次录音或更新浏览器内核。') }
  signal.throwIfAborted()
  const node = new AudioWorkletNode(audio, 'lathe-listening', {
    channelCount: 1, channelCountMode: 'explicit', processorOptions: { source, enhance },
    numberOfOutputs: engine ? 1 : 0, outputChannelCount: engine ? [1] : [],
  })
  node.onprocessorerror = () => fail(new Error('本机音频处理异常，已停止收音。'))
  const input = audio.createMediaStreamSource(stream)
  signal.addEventListener('abort', () => {
    input.disconnect()
    node.disconnect()
    node.port.close()
  }, { once: true })
  input.connect(node)
  await audio.resume()
  signal.throwIfAborted()
  if (engine) {
    const output = audio.createMediaStreamDestination()
    node.connect(output)
    const speech = output.stream.getAudioTracks()[0]
    signal.addEventListener('abort', () => speech.stop(), { once: true })
    await runDictation(engine, speech, lang, platform, signal, recognized, fail, cleanup)
  }

  let frames = 0, lastAudio = performance.now()
  // 外层保证串行；每个操作都等待音频线程确认，尤其是播报前的静音。
  return async (action: ListeningAction) => {
    if (track.readyState !== 'live' || audio.state !== 'running') throw disconnected()
    const part = await new Promise<Samples>(resolve => {
      node.port.onmessage = ({ data }) => resolve(data)
      node.port.postMessage(action)
    })
    if (part.frames !== frames && !track.muted) lastAudio = performance.now()
    frames = part.frames
    if (performance.now() - lastAudio > 5000) throw disconnected()
    // 只处理本次新截取的片段；已试听、已拼接的音频不能再次增强。
    if (enhance && part.pcm) part.pcm = await enhanceRecording([part.pcm], signal)
    return { ...part, phase: frames ? 'listening' as const : 'starting' as const }
  }
}

// 识别服务可以先于音轨结束。轮换离线识别请求，保留原来的麦克风和静音处理链。
function runDictation(first: Awaited<ReturnType<typeof offlineEngine>>, speech: MediaStreamTrack,
  lang: VoicePrefs['lang'], platform: string, signal: AbortSignal, recognized: (text: string) => void,
  fail: (error: unknown) => void, cleanup: (text: string) => void) {
  const hasMicAccess = platform === 'web'
  return new Promise<void>((resolve, reject) => {
    let current: typeof first | undefined, timer: number | undefined
    let fastEnds = 0
    signal.addEventListener('abort', () => {
      window.clearTimeout(timer)
      reject(signal.reason)
      try { current?.abort() } catch { cleanup('无法确认本机听写已停止，请检查麦克风状态。') }
    }, { once: true })

    function start(engine: typeof first) {
      if (signal.aborted) return
      if (speech.readyState !== 'live') return fail(disconnected())
      current = engine
      let consumed = 0, startedAt = 0, heardSpeech = false
      const valid = () => !signal.aborted && current === engine
      function restart(reason: 'end' | 'interrupted' | 'silence' = 'end') {
        if (!valid()) return
        current = undefined
        window.clearTimeout(timer)
        if (reason === 'silence' || heardSpeech || (reason === 'end' && startedAt && performance.now() - startedAt >= 4000)) fastEnds = 0
        else if (++fastEnds > 3) return fail(new Error('本机听写反复中断，已停止收音。请检查离线语音服务。'))
        timer = window.setTimeout(() => {
          if (signal.aborted) return
          timer = window.setTimeout(() => fail(new Error('检查本机听写超时，已停止收音。')), 8000)
          void offlineEngine(lang).then(start).catch(err => fail(hasMicAccess ? speechServiceIssue() : err))
        }, reason === 'silence' ? 250 : fastEnds * 250)
      }
      engine.onstart = () => {
        if (!valid()) return
        window.clearTimeout(timer)
        startedAt = performance.now()
        resolve()
      }
      engine.onresult = ({ resultIndex, results }) => {
        if (!valid()) return
        for (let i = Math.max(consumed, resultIndex); i < results.length; i++) {
          if (!results[i].isFinal) break
          consumed = i + 1
          const text = results[i][0].transcript
          if (text.trim()) heardSpeech = true
          recognized(text)
        }
      }
      engine.onerror = ({ error }) => {
        if (!valid()) return
        if (error === 'no-speech') { restart('silence'); return }
        // 主动关闭会先使 valid() 失效；这里只恢复设备仍在线时的服务中断。
        if (error === 'aborted') { restart('interrupted'); return }
        if (error === 'audio-capture') return fail(disconnected())
        if (hasMicAccess) return fail(speechServiceIssue())
        fail(new Error(error === 'not-allowed' || error === 'service-not-allowed' ? microphoneDenied(platform) : unsupported))
      }
      engine.onend = () => restart()
      window.clearTimeout(timer)
      timer = window.setTimeout(() => fail(new Error('本机听写启动超时，已停止收音。')), 8000)
      try { engine.start(speech) } catch { fail(hasMicAccess ? speechServiceIssue() : new Error(unsupported)) }
    }
    start(first)
  })
}

async function offlineEngine(lang: VoicePrefs['lang']) {
  const Type = localRecognizer()
  if (!Type?.available || !('continuous' in Type.prototype)) throw new OfflineDictationError(unsupported)
  const options = { langs: [lang], processLocally: true as const, quality: 'dictation' }
  if (await Type.available(options) !== 'available') throw new OfflineDictationError('本机连续听写离线语言包不可用，未联网识别。')
  const engine = new Type()
  engine.lang = lang
  engine.processLocally = true
  engine.continuous = true
  if (!engine.processLocally || !engine.continuous) throw new OfflineDictationError(unsupported)
  return engine
}
