import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { App, Button, Input, Modal, Popconfirm, Progress, Radio, Select } from 'antd'
import { capture, systemVoice, validateVoice, type MicState, type VoicePrefs } from './capture'
import { listen, type ListeningState } from './listening'
import { MicrophoneError, webMicrophoneIssue, type VoiceHint } from './microphone'
import { humanizeError } from '../lib/errors'
import { useWhisper } from './useWhisper'
import { modelSize } from './whisperModel'
import type { ControlVoiceInfo } from '../api/backend'
import { EVENT_CONTROL_WINDOW_HIDDEN, onEvent } from '../api/events'
import { isWeb } from '../api/web'

const preferenceKey = 'lathe.control.voice.v1'
const defaults: VoicePrefs = { voice: false, notice: false, source: 'local', lang: 'zh-CN', endpoint: '', model: '', token: '' }

function restore() {
  try {
    const data = localStorage.getItem(preferenceKey)
    if (!data) return { prefs: defaults, hint: '' }
    const { voice, notice, source, lang, endpoint, model } = JSON.parse(data)
    const prefs = { voice, notice, source, lang, endpoint, model, token: '' }
    if (typeof voice === 'boolean' && typeof notice === 'boolean' && typeof endpoint === 'string' && typeof model === 'string' && !validateVoice(prefs)) {
      return { prefs, hint: '' }
    }
  } catch { /* 无法读取时不能默认启用麦克风或远端接口。 */ }
  return { prefs: defaults, hint: '无法读取语音偏好，已关闭语音，请重新设置。' }
}

// 主控只读自然语言回答。会话结束通知只用固定模板，不朗读标题、正文或错误详情。
function spokenAnswer(text: string) {
  const sensitive = /[`$<>{}\\/|=]|https?:|\b(?:curl|wget|bash|sudo|powershell|git|npm|pip|python|rm|chmod|ssh|cmd|docker|export|token|authorization|bearer|password|secret|api[-_ ]?key)\b|密钥|口令|密码|凭据|令牌|验证码|命令|终端|[a-z\d_-]{20,}|\d{7,}/i
  if (sensitive.test(text) || text.length > 700) return '主控已回复，请在屏幕上查看。'
  return text.replace(/[*#~]/g, '')
}

type Kind = 'reply' | 'notice'
type Line = { kind: Kind; text: string }
const unavailable = '没有可用的本地合成音色，请安装对应的系统语音包。文字功能不受影响。'
function localVoice(lang: string) {
  return window.speechSynthesis?.getVoices().find(v => v.localService && v.lang.toLowerCase().split(/[-_]/)[0] === lang.slice(0, 2))
}

export function useVoice(active: boolean, covered: boolean, recognized: (text: string, continuous: boolean) => void, audioIssue: string, targetKey?: string) {
  const { message } = App.useApp()
  const [initial] = useState(restore)
  const [prefs, setPrefs] = useState<VoicePrefs>(initial.prefs)
  const [hint, setHint] = useState<VoiceHint>(initial.hint)
  const [mic, setMic] = useState<MicState>('idle')
  const [level, setLevel] = useState<number>()
  const [speaking, setSpeaking] = useState(false)
  const [hasVoice, setHasVoice] = useState(false)
  const settings = useRef(prefs)
  const visible = useRef(active)
  const obscured = useRef(covered)
  const access = useRef({ confirmed: false })
  const input = useRef<ReturnType<typeof capture>>()
  const session = useRef<ReturnType<typeof listen>>()
  const [live, setLive] = useState<ListeningState>()
  const player = useRef<{ audio: HTMLAudioElement; muted: boolean }>()
  const playback = useRef<HTMLAudioElement>(null)
  const clip = useRef<{ url: string; wav: ArrayBuffer; targetKey: string }>()
  const [preview, setPreview] = useState('')
  const output = useRef<{ kind: Kind; utterance: SpeechSynthesisUtterance }>()
  const queue = useRef<Line[]>([])
  const whisper = useWhisper(active && prefs.source === 'whisper')
  const webIssue = active && prefs.voice ? webMicrophoneIssue() : undefined
  const system = useSystemVoice(active && prefs.voice && !webIssue && prefs.source === 'local', prefs.lang)
  const inputIssue = prefs.source === 'direct' ? audioIssue : prefs.source === 'local' ? system?.issue
    : prefs.source === 'whisper' ? whisper.issue || whisper.error || (whisper.ready === false ? '请先在语音设置中下载本地模型。' : '') : ''

  const pump = useCallback(function play() {
    const current = session.current
    if (input.current || output.current || player.current || (current && !current.ready)) return
    if (!queue.current.length) {
      void current?.mute(obscured.current)
      return
    }
    const line = queue.current.shift()!
    const lang = line.kind === 'notice' ? 'zh-CN' : settings.current.lang
    const voice = localVoice(lang)
    if (!voice || !window.SpeechSynthesisUtterance) {
      setHint(previous => previous instanceof MicrophoneError ? previous : unavailable)
      play()
      return
    }
    const utterance = new SpeechSynthesisUtterance(line.text)
    utterance.lang = voice.lang
    utterance.voice = voice
    function complete(error: boolean) {
      if (output.current?.utterance !== utterance) return
      output.current = undefined
      setSpeaking(false)
      if (error) setHint(previous => previous instanceof MicrophoneError ? previous : '本地播报失败，请检查音色和播放权限。')
      play()
    }
    utterance.onend = () => complete(false)
    utterance.onerror = () => complete(true)
    output.current = { kind: line.kind, utterance }
    setSpeaking(true)
    function speak(ready: boolean) {
      if (output.current?.utterance !== utterance) return
      if (!ready) return complete(true)
      try { window.speechSynthesis.speak(utterance) } catch { complete(true) }
    }
    if (current) void current.mute(true).then(speak)
    else speak(true)
  }, [])

  const stop = useCallback((kind?: Kind) => {
    queue.current = kind ? queue.current.filter(line => line.kind !== kind) : []
    if (!output.current || (kind && output.current.kind !== kind)) return
    output.current = undefined
    window.speechSynthesis.cancel()
    setSpeaking(false)
    pump()
  }, [pump])

  const stopPlayer = useCallback(() => {
    const playing = player.current
    if (!playing) return
    player.current = undefined
    playing.audio.pause()
    playing.audio.muted = playing.muted
    pump()
  }, [pump])
  const onPlayback = useCallback((audio: HTMLAudioElement, playing: boolean) => {
    if (!playing) {
      if (player.current?.audio === audio) stopPlayer()
      return
    }
    if (input.current || document.hidden) { audio.pause(); return }
    const previous = player.current
    const entry = { audio, muted: audio.muted }
    player.current = entry
    if (previous && previous.audio !== audio) {
      previous.audio.pause()
      previous.audio.muted = previous.muted
    }
    stop()
    const current = session.current
    if (!current) return
    // 等设备确认静音再放声，避免播放的第一帧被当成新一段。
    const position = audio.currentTime
    audio.muted = true
    void current.mute(true).then(ready => {
      if (player.current !== entry) return
      if (!ready || session.current !== current) { stopPlayer(); return }
      audio.currentTime = position
      audio.muted = entry.muted
    })
  }, [stop, stopPlayer])
  const discard = useCallback(() => {
    if (!clip.current) return
    if (player.current?.audio === playback.current) stopPlayer()
    playback.current?.pause()
    URL.revokeObjectURL(clip.current.url)
    clip.current = undefined
    setPreview('')
  }, [stopPlayer])
  const showPreview = useCallback((wav?: ArrayBuffer) => {
    discard()
    if (!wav || !targetKey) return
    const url = URL.createObjectURL(new Blob([wav], { type: 'audio/wav' }))
    clip.current = { url, wav, targetKey }
    setPreview(url)
  }, [discard, targetKey])
  const cancel = useCallback(() => {
    input.current?.cancel()
    input.current = undefined
    session.current?.cancel()
    session.current = undefined
    setLive(undefined)
    stopPlayer()
    discard()
    setMic('idle')
    pump()
  }, [discard, pump, stopPlayer])
  const notify = useCallback((text: string) => {
    if (!settings.current.notice) return
    queue.current.push({ kind: 'notice', text })
    pump()
  }, [pump])
  const reply = useCallback((text: string) => {
    if (!visible.current || !settings.current.voice) return
    queue.current.push({ kind: 'reply', text: spokenAnswer(text) })
    pump()
  }, [pump])

  // 阅读主控内的面板时暂停写入而不是释放设备。播报和播放器仍持有各自的静音条件。
  useLayoutEffect(() => {
    obscured.current = covered
    if (live?.phase !== 'listening') return
    if (covered) void session.current?.mute(true)
    else pump()
  }, [covered, live?.phase, pump])
  useLayoutEffect(() => {
    visible.current = active
    if (!active) { access.current.confirmed = false; stop('reply'); cancel() }
  }, [active, cancel, stop])
  useLayoutEffect(() => {
    if (settings.current.source === 'direct') { cancel(); setHint('') }
  }, [targetKey, cancel])
  useEffect(() => {
    const cleanup = () => { access.current.confirmed = false; stop(); cancel() }
    const releaseHidden = () => {
      access.current.confirmed = false
      if (input.current || session.current) setHint('页面已隐藏，语音输入已中断，请返回后重新开始。')
      cancel()
    }
    // 截图浮层等短暂夺走焦点时不关麦。返回时若播放器已结束或暂停，补上漏掉的结束事件。
    const reconcilePlayback = () => {
      const audio = player.current?.audio
      if (!document.hidden && audio && (audio.ended || audio.paused)) stopPlayer()
    }
    const hidden = () => { if (document.hidden) releaseHidden() }
    const off = isWeb ? undefined : onEvent(EVENT_CONTROL_WINDOW_HIDDEN, releaseHidden)
    window.addEventListener('pagehide', cleanup)
    window.addEventListener('focus', reconcilePlayback)
    document.addEventListener('visibilitychange', hidden)
    return () => {
      off?.()
      window.removeEventListener('pagehide', cleanup)
      window.removeEventListener('focus', reconcilePlayback)
      document.removeEventListener('visibilitychange', hidden)
      cleanup()
    }
  }, [cancel, stop, stopPlayer])
  useEffect(() => {
    const update = () => setHasVoice(!!window.SpeechSynthesisUtterance && (!prefs.voice || !!localVoice(prefs.lang)) && (!prefs.notice || !!localVoice('zh-CN')))
    update()
    window.speechSynthesis?.addEventListener?.('voiceschanged', update)
    return () => window.speechSynthesis?.removeEventListener?.('voiceschanged', update)
  }, [prefs])

  function save(next: VoicePrefs) {
    const invalid = validateVoice(next)
    if (invalid) { message.warning(invalid); return false }
    const { voice, notice, lang, source, endpoint, model } = next
    if (!voice) access.current.confirmed = false
    if (!voice || source !== prefs.source || endpoint !== prefs.endpoint || lang !== prefs.lang) {
      stop('reply')
      cancel()
    }
    if (!notice) stop('notice')
    settings.current = next
    setPrefs(next)
    setHint('')
    try { localStorage.setItem(preferenceKey, JSON.stringify({ voice, notice, source, lang, endpoint, model })) }
    catch { message.warning('保存语音偏好失败，修改仅在本窗口生效') }
    return true
  }

  function start(continuous: boolean) {
    if (!active || document.hidden || input.current || session.current || !prefs.voice) return
    if (webIssue) return // 当前连接或浏览器不支持录音时，空闲状态已经展示原因。
    if (webIssue) { setHint(webIssue); return }
    if (prefs.source === 'whisper' && (!whisper.ready || whisper.issue)) {
      setHint(whisper.issue || whisper.error || (whisper.ready === undefined ? '正在检查本地模型，请稍后重试。' : '请先在语音设置中下载本地模型。'))
      return
    }
    if (prefs.source === 'direct' && !targetKey) {
      setHint(audioIssue)
      return
    }
    stopPlayer()
    discard()
    // 切断当前音色，防止设备把正在播报的通知录回去。已排队的通知在识别结束后继续。
    const waiting = queue.current.filter(line => line.kind === 'notice')
    stop()
    queue.current = waiting
    setHint('')
    if (continuous && prefs.source !== 'custom') {
      session.current = listen(prefs.source, prefs.lang, access.current, {
        update: setLive, preview: showPreview,
        recognized: text => recognized(text, true),
        failed: reason => { cancel(); setHint(reason) },
        cleanup: text => message.error(text),
      })
      return
    }
    input.current = capture(prefs, access.current, setMic, (text, error, wav) => {
      input.current = undefined
      setMic('idle')
      if (error) setHint(error)
      else if (prefs.source === 'direct') {
        if (!wav || !targetKey) setHint('录音无效，未上传。')
        else {
          try { showPreview(wav) } catch { setHint('无法创建本机试听，录音已丢弃。') }
        }
      } else { recognized(text, false); setHint('已识别，请校对后发送。') }
      pump()
    }, text => message.error(text), setLevel)
  }

  async function takeRecording() {
    const current = session.current
    if (current) {
      if (!targetKey || prefs.source !== 'direct' || !current.ready) return
      const wav = await current.cut()
      if (session.current !== current || !visible.current || document.hidden) return
      if (!wav) { setHint('未采集到有效语音，请说话后再发送。'); return }
      return { wav, lang: prefs.lang }
    }
    const saved = clip.current
    discard()
    if (!saved || saved.targetKey !== targetKey || !active || !prefs.voice || prefs.source !== 'direct') {
      setHint('录音或接收方已失效，请重新录音。')
      return
    }
    return { wav: saved.wav, lang: prefs.lang }
  }

  const capability = (prefs.voice || prefs.notice) && !hasVoice ? unavailable : ''
  const idle = prefs.voice && !live && mic === 'idle'
  const feedback = (idle && webIssue) || hint
  const issue = feedback instanceof MicrophoneError ? feedback.kind : undefined
  const denied = idle && issue === 'windows-denied'
  const chooseInput = idle && issue === 'dictation'
  const idleStatus = !prefs.voice ? '语音对话未开启' : preview ? '录音待确认'
    : issue === 'insecure' ? '录音需要安全连接' : issue === 'unsupported' ? '浏览器不支持录音'
    : denied || issue === 'web-denied' ? '麦克风权限受限'
    : issue === 'declined' ? '未授权使用麦克风' : issue === 'device' ? '麦克风不可用'
    : chooseInput ? '麦克风可用 · 听写不可用'
    : isWeb && prefs.source === 'local' && inputIssue ? '点击录音可检查麦克风'
    : inputIssue ? '请检查输入方式' : '点击录音开始收音'
  return {
    prefs, save, start: () => start(false), startListening: () => start(true), cancel, live,
    mic: live?.phase ?? mic, level: live ? live.level : level, speaking,
    idleStatus, denied, chooseInput,
    hint: feedback instanceof MicrophoneError ? humanizeError(feedback) : feedback || (idle && inputIssue) || capability, notify, reply,
    preview, playback, onPlayback, takeRecording, discard,
    clearRecording: () => { setHint(''); void session.current?.discard() },
    finish: () => input.current?.submit(), interrupt: () => stop(),
    beforeSend: () => { stop('reply'); setHint('') },
    toggleVoice: (voice: boolean) => save({ ...prefs, voice }),
    toggleNotice: (notice: boolean) => save({ ...prefs, notice }),
  }
}

function useSystemVoice(enabled: boolean, lang: VoicePrefs['lang']) {
  const [info, setInfo] = useState<ControlVoiceInfo>()
  useEffect(() => {
    let live = true
    setInfo(undefined)
    if (enabled) void systemVoice(lang).then(
      value => { if (live) setInfo(value) },
      () => { if (live) setInfo({ native: false, onDevice: false, issue: '无法检查本机听写能力，请检查权限或改用本地模型。' }) },
    )
    return () => { live = false }
  }, [enabled, lang])
  return info
}

export const sourceOptions = [
  { value: 'local', label: '系统听写 · 本机' },
  { value: 'whisper', label: '本地模型 · Whisper' },
  { value: 'direct', label: '音频直发 · 主控模型' },
  { value: 'custom', label: '远程识别 · HTTP' },
] as const

interface SettingsProps {
  prefs: VoicePrefs
  close: () => void
  save: (p: VoicePrefs) => boolean
  recipient?: string
  audioIssue: string
  initialSource?: VoicePrefs['source']
  enable: boolean
}

export function VoiceSettings({ prefs, close, save, recipient, audioIssue, initialSource, enable }: SettingsProps) {
  const [form, setForm] = useState({ ...prefs, voice: enable || prefs.voice, source: initialSource || prefs.source })
  const system = useSystemVoice(true, form.lang)
  const whisper = useWhisper(true)
  const downloading = whisper.loaded !== undefined
  const summary = {
    local: system ? (system.onDevice ? `${system.wavInput ? 'Windows' : system.native ? 'macOS' : '浏览器'} 离线听写，转文字后校对` : system.issue) : '正在检查本机语言包…',
    whisper: whisper.issue || (whisper.ready ? '已下载 · 本机转文字后校对' : '下载一次，断网可用 · 约 42 MiB'),
    direct: audioIssue || `试听后手动发送给 ${recipient}`,
    custom: '结束录音时上传到指定接口，转文字后校对',
  }
  function apply(next: VoicePrefs) {
    if (save({ ...next, endpoint: next.endpoint.trim(), model: next.model.trim(), token: next.token.trim() })) close()
  }
  return <Modal open centered title="语音输入方式" okText={enable ? '启用语音对话' : '保存'} cancelText="取消" onCancel={close}
    okButtonProps={{ disabled: downloading }} onOk={() => apply(form)}>
    <div className="control-dialog cc-settings">
      <Radio.Group aria-label="语音输入方式" value={form.source} disabled={downloading} onChange={e => setForm({ ...form, source: e.target.value, token: '' })}>
        {sourceOptions.map(({ value, label }) => <Radio value={value} key={value}>
          {label}<small>{summary[value]}</small>
        </Radio>)}
      </Radio.Group>
      {form.source === 'whisper' && <div className="cc-download">
        <b>Whisper Tiny · 多语言版</b>
        {whisper.ready ? <Popconfirm title="删除本机缓存的 Whisper Tiny？" description="之后需重新下载才能使用本地模型。" okText="确认删除" cancelText="取消" onConfirm={whisper.remove}>
          <Button danger size="small">删除模型</Button>
        </Popconfirm> : downloading ? <>
          <Progress percent={Math.floor(100 * whisper.loaded! / modelSize)} />
          <Button size="small" onClick={whisper.cancel}>取消下载</Button>
        </> : <>
          <Select aria-label="模型下载源" size="small" value={whisper.host} onChange={whisper.setHost} options={[
            { label: 'Hugging Face', value: 'huggingface.co' }, { label: 'HF 镜像', value: 'hf-mirror.com' },
          ]} />
          <Button type="primary" size="small" disabled={!!whisper.issue || whisper.ready === undefined} onClick={async () => {
            if (await whisper.download()) apply({ ...form, voice: true })
          }}>下载并启用语音</Button>
        </>}
        {whisper.error && <small role="alert">{whisper.error}</small>}
        <small>仅下载模型文件并校验，不上传录音。常驻期间复用模型，关闭后释放。</small>
      </div>}
      {form.source !== 'custom' && system?.wavInput && <small>Windows 会在本机降噪、调节音量。音频直发的试听和发送使用同一份处理后的录音。</small>}
      {form.source === 'direct' && <p>最长 60 秒，点击“发送录音”后才将录音交给上述模型，不会自动听写。回放仅在当前窗口保留，清空记录后释放，不随历史重发。可用已安装的 Whisper 在本机转文字。</p>}
      {form.source !== 'custom' && <small>单次录音由你结束；常驻麦克风持续采集，按停顿分句，静音不累计。{form.source === 'direct'
        ? '多句话累计为一条，发送或清空后继续收音。关闭时丢弃未发录音。'
        : '停顿后自动转写到输入框，由你校对并发送，不会自动提交。'}</small>}
      {form.source === 'custom' && <>
        <label>识别接口地址<Input placeholder="https://…/audio/transcriptions" value={form.endpoint} onChange={e => setForm({ ...form, endpoint: e.target.value, token: '' })} /></label>
        <details><summary>高级选项 · 模型与访问令牌</summary>
          <label>识别模型（可选）<Input value={form.model} onChange={e => setForm({ ...form, model: e.target.value })} /></label>
          <label>Bearer 令牌（仅本窗口）<Input.Password autoComplete="off" value={form.token} onChange={e => setForm({ ...form, token: e.target.value })} /></label>
          <small>需允许跨域及 multipart/form-data 的 file、language、可选 model，返回 JSON 的 text 字段。录音最长 60 秒，取消录音或超时不提交。</small>
        </details>
      </>}
      <label>{form.source === 'direct' ? '播报与本机转写语言' : '识别语言'}<Select aria-label={form.source === 'direct' ? '播报与本机转写语言' : '识别语言'} value={form.lang} disabled={downloading} onChange={lang => setForm({ ...form, lang })}
        options={[{ label: '简体中文', value: 'zh-CN' }, { label: 'English', value: 'en-US' }]} /></label>
      <small>使用系统默认麦克风（含蓝牙）。不会自动切换识别方式。首页可单独开启完成播报，仅在会话完成、失败或主动停止时提醒。</small>
    </div>
  </Modal>
}
