import { backend, type ControlMicrophoneInfo } from '../api/backend'
import { isWeb } from '../api/web'
import { humanizeError } from '../lib/errors'

// 随主控页面持有，不写入偏好，也不缓存系统的设备权限。
export interface MicrophoneAccess { confirmed: boolean }

// 保留故障类型，避免通用错误本地化或提示文案变化影响操作入口。
export class MicrophoneError extends Error {
  constructor(readonly kind: 'declined' | 'windows-denied' | 'web-denied' | 'insecure' | 'unsupported' | 'device' | 'dictation', message: string) { super(message) }
}
export type VoiceHint = string | MicrophoneError
export function voiceError(error: unknown, fallback: string): VoiceHint {
  return error instanceof MicrophoneError ? error : humanizeError(error, fallback)
}

// 只有应用自己生成的能力说明可以直接展示，浏览器抛出的异常不作为提示文案。
export class OfflineDictationError extends Error {}

export function speechServiceIssue() {
  return new MicrophoneError('dictation', '麦克风可以访问，但本机离线听写服务不可用，已停止收音。请检查听写权限或选择其他输入方式。')
}

// 只检查当前页面环境，不查询授权、不打开麦克风。
export function webMicrophoneIssue() {
  if (!isWeb) return
  if (!window.isSecureContext) {
    return new MicrophoneError('insecure', '麦克风需要安全连接。手机或其他设备访问时，请使用受信任的 HTTPS 地址；仅在运行 Lathe 的设备上可使用 localhost。')
  }
  if (!navigator.mediaDevices?.getUserMedia) {
    return new MicrophoneError('unsupported', '当前浏览器无法请求麦克风。请用支持录音的系统浏览器打开此页面。')
  }
}

// Web 只使用访问页面的设备，绝不向 Web 服务端请求麦克风。
export async function microphoneInfo(signal: AbortSignal, access: MicrophoneAccess): Promise<ControlMicrophoneInfo> {
  signal.throwIfAborted()
  if (isWeb) {
    const issue = webMicrophoneIssue()
    if (issue) throw issue
    return { platform: 'web', native: false }
  }
  const info = await backend.controlMicrophoneInfo()
  signal.throwIfAborted()
  if (!info?.platform || typeof info.native !== 'boolean') throw new Error('无法确认桌面录音能力，请检查应用版本。')
  if (info.issue) throw new Error(info.issue)
  if (info.platform === 'windows' && !access.confirmed) {
    const granted = await backend.confirmMicrophoneAccess()
    // 确认框可能晚于停止、关闭语音、隐藏到托盘或页面卸载返回。
    signal.throwIfAborted()
    if (granted !== true) throw new MicrophoneError('declined', '未允许 Lathe 使用麦克风。点击录音按钮可重新确认。')
    access.confirmed = true
  }
  return info
}

// 单次和常驻共用一条设备请求路径。getUserMedia 本身不可取消，晚到的流也必须释放。
export async function openMicrophone(platform: string, signal: AbortSignal, enhance: boolean) {
  signal.throwIfAborted()
  if (!window.isSecureContext || !navigator.mediaDevices?.getUserMedia) {
    throw new Error(platform === 'windows' ? '当前 WebView2 无法请求麦克风，请更新 Microsoft Edge WebView2 运行时。'
      : '当前环境不支持录音，请通过 HTTPS 或本机回环地址打开支持录音的浏览器。')
  }
  let stream: MediaStream
  // 只表达设备偏好。不要求设备具备全部处理能力，也不因失败二次申请权限。
  const audio = enhance ? {
    noiseSuppression: { ideal: true }, echoCancellation: { ideal: true }, autoGainControl: { ideal: true },
  } : true
  try { stream = await navigator.mediaDevices.getUserMedia({ audio }) }
  catch (err) {
    const reason = captureError(err, platform, 'device')
    if (isPermissionError(err) && (platform === 'windows' || platform === 'web')) {
      throw new MicrophoneError(platform === 'web' ? 'web-denied' : 'windows-denied', reason)
    }
    throw new MicrophoneError('device', reason)
  }
  let released = false
  const release = () => {
    if (released) return
    released = true
    signal.removeEventListener('abort', release)
    stream.getTracks().forEach(track => track.stop())
  }
  if (signal.aborted) { release(); signal.throwIfAborted() }
  signal.addEventListener('abort', release, { once: true })
  const track = stream.getAudioTracks()[0]
  if (!track || track.readyState !== 'live') {
    release()
    throw new MicrophoneError('device', '没有可用的麦克风音轨，请检查默认输入设备。')
  }
  return { stream, track, release }
}

// 网页和 Windows 在用户点击后先取音轨，避免离线能力检查阻塞授权。
// 听写使用同一条音轨；检查失败时不创建录音器，也不改用联网识别。
export async function prepareDictation<T>(platform: string, signal: AbortSignal, create: () => Promise<T>) {
  signal.throwIfAborted()
  if (platform !== 'windows' && platform !== 'web') return { engine: await create(), input: undefined }
  const input = await openMicrophone(platform, signal, platform === 'windows')
  signal.throwIfAborted()
  let timer: number | undefined
  let engine: T
  try {
    // 查询可能一直不返回，不能让一次能力检查长时间持有设备。
    const deadline = new Promise<never>((_, reject) => {
      timer = window.setTimeout(() => reject(new OfflineDictationError('未能及时确认离线听写能力，请重试或选择其他输入方式。')), 3000)
    })
    engine = await Promise.race([create(), deadline])
  } catch (err) {
    signal.throwIfAborted()
    const disconnected = input.track.readyState !== 'live'
    input.release()
    if (disconnected) throw new MicrophoneError('device', '麦克风已断开，听写已停止。')
    const reason = err instanceof OfflineDictationError ? err.message
      : platform === 'windows' ? '无法检查 Windows 本机听写，请检查离线语音组件。'
      : '当前浏览器无法启动离线听写，请选择其他输入方式。'
    throw new MicrophoneError('dictation', `已验证麦克风并释放，未保存或上传音频。${reason}`)
  } finally { window.clearTimeout(timer) }
  signal.throwIfAborted()
  if (input.track.readyState !== 'live') {
    input.release()
    throw new MicrophoneError('device', '麦克风已断开，听写已停止。')
  }
  return { engine, input }
}
// 采集仍由 WebView2 持有。缺少指定语言的系统引擎时在创建录音器前释放同一条音轨。
export async function prepareWindowsInput(lang: string, signal: AbortSignal) {
  const { input } = await prepareDictation('windows', signal, async () => {
    const info = await backend.controlVoiceInfo(lang)
    if (!info.native || !info.wavInput || !info.onDevice) {
      throw new OfflineDictationError(info.issue || '当前桌面版本不支持 Windows 本机听写，请检查应用版本。')
    }
  })
  return input!
}


export function microphoneDenied(platform: string) {
  if (platform === 'windows') return '麦克风权限被拒绝。请在 Windows 中开启“麦克风访问”和“允许桌面应用访问麦克风”，然后重新点击录音。'
  if (platform === 'web') return '麦克风访问受限。请在浏览器站点权限中允许此网站使用麦克风，并在系统设置中允许浏览器使用麦克风，然后重新点击录音。'
  return '麦克风权限被拒绝，请检查系统隐私设置和桌面 WebView 的录音权限。'
}

export function captureError(error: unknown, platform: string, stage: 'device' | 'recorder') {
  const name = error instanceof Error || error instanceof DOMException ? error.name : ''
  if (isPermissionError(error)) return microphoneDenied(platform)
  if (stage === 'recorder') {
    if (name === 'NotSupportedError') return '录音器不支持当前音频格式，请检查系统输入设备或更新浏览器内核。'
    return '录音器无法启动或录制中断，请检查输入格式及录音支持。'
  }
  switch (name) {
    case 'NotFoundError': return '没有找到可用的麦克风，请连接设备并检查系统默认输入。'
    case 'NotReadableError': return '无法读取麦克风，设备可能被占用或已断开，请检查默认输入和蓝牙连接。'
    case 'OverconstrainedError': return '麦克风不支持所需的采集参数，请更换系统默认输入设备。'
    case 'AbortError': return '麦克风启动中断，请确认设备连接稳定后重试。'
    case 'InvalidStateError': return '当前页面未激活，请返回主控中心后重新录音。'
    default: return '麦克风启动失败，请检查系统输入设备和录音支持。'
  }
}

function isPermissionError(error: unknown) {
  return (error instanceof Error || error instanceof DOMException) && (error.name === 'NotAllowedError' || error.name === 'SecurityError')
}

// 直接分析同一条音轨，不另开设备，不接扬声器。计量不可用不影响已有的录音。
export function watchLevel(stream: MediaStream, update: (value: number) => void, report: (text: string) => void) {
  if (!window.AudioContext || !window.MediaStream || !(stream instanceof MediaStream)) return
  let context: AudioContext | undefined
  let input: MediaStreamAudioSourceNode | undefined
  let timer: number | undefined
  let closed = false
  function close() {
    if (closed) return
    closed = true
    window.clearInterval(timer)
    input?.disconnect()
    if (context && context.state !== 'closed') void context.close().catch(() => report('无法关闭音量检测，请检查设备状态。'))
  }
  function unavailable() {
    if (closed) return
    close()
    report('无法检测实时音量，录音仍可继续。')
  }
  try {
    const audio = context = new AudioContext()
    input = audio.createMediaStreamSource(stream)
    const analyser = audio.createAnalyser()
    analyser.fftSize = 2048
    input.connect(analyser)
    const samples = new Float32Array(analyser.fftSize)
    if (audio.state === 'suspended') void audio.resume().catch(unavailable)
    timer = window.setInterval(() => {
      if (audio.state !== 'running') return
      analyser.getFloatTimeDomainData(samples)
      let energy = 0
      for (const sample of samples) energy += sample * sample
      const rms = Math.sqrt(energy / samples.length)
      update(rms ? Math.round(Math.max(0, Math.min(100, 100 + 40 * Math.log10(rms)))) : 0)
    }, 120)
  } catch { unavailable() }
  return close
}

// 只接受本机采集层规定的 PCM16/16 kHz/单声道格式，不能把损坏的内容传给远端或 Worker。
export function decodeNativeWAV(encoded?: string): ArrayBuffer {
  const invalid = new Error('本机录音为空、格式无效或超过 60 秒，未上传。')
  if (!encoded || encoded.length > 4 * Math.ceil((44 + 60 * 32000) / 3)) throw invalid
  let raw: string
  try { raw = atob(encoded) } catch { throw invalid }
  const bytes = raw.length - 44
  if (bytes <= 0 || bytes > 60 * 32000 || bytes % 2 || raw.slice(0, 4) !== 'RIFF' ||
      raw.slice(8, 16) !== 'WAVEfmt ' || raw.slice(36, 40) !== 'data') throw invalid
  const wav = Uint8Array.from(raw, char => char.charCodeAt(0)).buffer
  const view = new DataView(wav)
  if (view.getUint32(4, true) !== bytes + 36 || view.getUint32(16, true) !== 16 ||
      view.getUint16(20, true) !== 1 || view.getUint16(22, true) !== 1 || view.getUint32(24, true) !== 16000 ||
      view.getUint32(28, true) !== 32000 || view.getUint16(32, true) !== 2 || view.getUint16(34, true) !== 16 ||
      view.getUint32(40, true) !== bytes) throw invalid
  return wav
}
