import { useEffect, useRef, useState } from 'react'
import { humanizeError } from '../lib/errors'
import { downloadModel } from './voiceJobs'
import { installed, removeModel, saveModel, type DownloadSource } from './whisperModel'

export function useWhisper(enabled: boolean) {
  const [ready, setReady] = useState<boolean>()
  const [loaded, setLoaded] = useState<number>()
  const [error, setError] = useState('')
  const [host, setHost] = useState<DownloadSource>('huggingface.co')
  const pending = useRef<AbortController>()
  const issue = !window.Worker || !window.WebAssembly || !window.indexedDB || !window.crypto?.subtle
    ? '需要安全环境、WebAssembly 与本地存储。' : ''

  useEffect(() => {
    if (!enabled || issue) return
    let live = true
    void installed().then(count => { if (live && !pending.current) setReady(count === 1) }, () => {
      if (live) setError('无法读取本地模型缓存，请检查存储权限。')
    })
    return () => { live = false; pending.current?.abort() }
  }, [enabled, issue])

  async function download() {
    if (pending.current || issue) return
    const request = new AbortController()
    pending.current = request
    setLoaded(0)
    setError('')
    const timer = window.setTimeout(() => request.abort(new Error('模型下载超时，请重新下载。')), 600000)
    try {
      const files = await downloadModel(host, request.signal, setLoaded)
      await saveModel(files, request.signal)
      setReady(true)
      return !request.signal.aborted
    } catch (e) {
      if (!request.signal.aborted || request.signal.reason?.name !== 'AbortError') {
        setError(humanizeError(e, '模型安装失败，请检查网络和可用空间。'))
      }
    } finally {
      window.clearTimeout(timer)
      pending.current = undefined
      setLoaded(undefined)
    }
  }

  async function remove() {
    if (pending.current) return
    try {
      await removeModel()
      setReady(false)
      setError('')
    } catch { setError('删除本地模型失败，请检查存储权限。') }
  }

  return { host, setHost, ready, loaded, issue, error, download, remove, cancel: () => pending.current?.abort() }
}
