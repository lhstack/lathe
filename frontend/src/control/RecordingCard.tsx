import { useEffect, useRef, useState } from 'react'
import { Button } from 'antd'
import { humanizeError } from '../lib/errors'
import type { VoicePrefs } from './capture'
import { installed } from './whisperModel'
import { recognizeLocally } from './voiceJobs'

export interface Recording { wav: ArrayBuffer; lang: VoicePrefs['lang'] }

export default function RecordingCard({ recording, onPlayback, insert }: {
  recording: Recording; onPlayback: (audio: HTMLAudioElement, playing: boolean) => void; insert: (text: string) => void
}) {
  const { wav, lang } = recording
  const [url, setURL] = useState('')
  const [text, setText] = useState('')
  const [error, setError] = useState('')
  const [working, setWorking] = useState(false)
  const pending = useRef<AbortController>()
  const audio = useRef<HTMLAudioElement>(null)
  useEffect(() => {
    const player = audio.current
    const src = URL.createObjectURL(new Blob([wav], { type: 'audio/wav' }))
    setURL(src)
    return () => {
      pending.current?.abort()
      player?.pause()
      if (player) onPlayback(player, false)
      URL.revokeObjectURL(src)
    }
  }, [wav, onPlayback])

  async function transcribe() {
    if (pending.current) return
    const job = new AbortController()
    pending.current = job
    setWorking(true)
    setError('')
    const timer = window.setTimeout(() => job.abort(new Error('本机转写超时，请重试。')), 120000)
    try {
      if (await installed() !== 1) throw new Error('未安装本地 Whisper，请先在语音设置中下载。录音未上传。')
      job.signal.throwIfAborted()
      // Worker 会转移缓冲区，必须保留回放使用的原始 WAV。
      const value = (await recognizeLocally(wav.slice(0), lang, job.signal)).trim()
      if (!value) throw new Error('未识别到文字，请检查录音或识别语言。')
      if (!job.signal.aborted) setText(value)
    } catch (err) {
      if (!job.signal.aborted || job.signal.reason?.name !== 'AbortError') setError(humanizeError(err, '本机转写失败，录音未上传。'))
    } finally {
      window.clearTimeout(timer)
      pending.current = undefined
      setWorking(false)
    }
  }
  return <section className="cc-clip" aria-label="已发送录音">
    <small>［录音］{((wav.byteLength - 44) / 32000).toFixed(1)} 秒 · 已直发模型，未自动转写</small>
    <audio ref={audio} aria-label="回放录音" controls controlsList="nodownload" src={url || undefined}
      onPlay={e => onPlayback(e.currentTarget, true)} onPause={e => onPlayback(e.currentTarget, false)}
      onEnded={e => onPlayback(e.currentTarget, false)} onError={e => onPlayback(e.currentTarget, false)} />
    {text ? <><div>{text}</div><Button size="small" onClick={() => insert(text)}>转写结果加入草稿</Button></>
      : working ? <Button size="small" onClick={() => pending.current?.abort()}>取消转写</Button>
      : <Button size="small" onClick={transcribe}>转文字 · 本机 Whisper</Button>}
    {error && <small role="alert">{error}</small>}
  </section>
}
