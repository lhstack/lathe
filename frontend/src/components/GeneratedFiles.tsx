import { useEffect, useRef, useState } from 'react'
import { App, Button } from 'antd'
import { backend } from '../api/backend'
import { imageDragProps } from '../lib/attachmentDrop'
import { actionError } from '../lib/errors'
import { GENERATION_TOOLS, type ToolCallView } from '../types/chat'
import { useDownload, workspaceDownload } from './DownloadProvider'
import { previewKind } from '../lib/previewKind'
import WorkspaceImage, { useWorkspaceImage } from './WorkspaceImage'
import './Generation.css'

// Historical results still point to generated/ at the workspace root.
const generatedPath = /^(generated|\.lathe\/generated\/(images|audio|videos))\/[a-f0-9]{8}-(?:[a-f0-9]{4}-){3}[a-f0-9]{12}-\d{2}\.(png|jpeg|webp|svg|mp3|wav|mp4)$/
function isGeneratedPath(path: unknown): path is string {
  if (typeof path !== 'string') return false
  const match = generatedPath.exec(path)
  if (!match) return false
  const [, directory, category, ext] = match
  if (directory === 'generated') return true
  if (ext === 'mp4') return category === 'videos'
  if (ext === 'mp3' || ext === 'wav') return category === 'audio'
  return category === 'images'
}

function paths(tool: ToolCallView): string[] {
  if (tool.status !== 'ok' || !Object.prototype.hasOwnProperty.call(GENERATION_TOOLS, tool.name)) return []
  try {
    const data = JSON.parse(tool.content)
    if (!Array.isArray(data?.generated) || data.generated.length > 10) return []
    return data.generated.filter(isGeneratedPath)
  } catch { return [] } // Older tool results can be plain text.
}

type Props = { sessionId: string; onOpenPath?: (path: string) => void }
export default function GeneratedFiles({ tools, ...props }: Props & { tools: ToolCallView[] }) {
  const files = [...new Set(tools.flatMap(paths))]
  if (!files.length) return null
  return <div className="gen-outputs">{files.map(path => <Output key={`${props.sessionId}:${path}`} {...props} path={path} />)}</div>
}

function Output({ sessionId, path, onOpenPath }: Props & { path: string }) {
  const ref = useRef<HTMLDivElement>(null)
  const isImage = previewKind(path) === 'image'
  const [ready, setReady] = useState(false)
  const image = useWorkspaceImage(sessionId, path, ready && isImage)
  const [media, setSrc] = useState('')
  const [mediaError, setError] = useState('')
  const download = useDownload()
  const { message } = App.useApp()
  async function copyPath() {
    try { await navigator.clipboard.writeText(path); message.success('已复制工作区相对路径，可在后续消息中引用') }
    catch (e) { message.error(actionError('复制路径失败', e)) }
  }
  useEffect(() => {
    let live = true
    const observer = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting || !live) return
      observer.disconnect()
      if (isImage) return setReady(true)
      backend.readWorkspaceBinary(sessionId, path).then(file => {
        if (!live) return
        if (file.truncated) setError('文件超出内联预览上限，请下载查看')
        else setSrc(file.dataUrl)
      }).catch(e => { if (live) setError(actionError('生成文件预览失败', e)) })
    }, { rootMargin: '200px' })
    observer.observe(ref.current!)
    return () => { live = false; observer.disconnect() }
  }, [sessionId, path, isImage])
  const src = isImage ? image.src : media
  const error = isImage ? image.error : mediaError
  const fail = () => setError('浏览器无法解码此文件，请下载查看')
  return <div className="gen-output" ref={ref}>
    {error ? <span className="gen-hint">{error}</span> : !src ? <span className="gen-hint">加载生成文件…</span> :
      path.endsWith('.mp4') ? <video controls src={src} preload="metadata" onError={fail} /> :
      /\.(mp3|wav)$/.test(path) ? <audio controls src={src} preload="metadata" onError={fail} /> :
      <div {...imageDragProps(path.slice(path.lastIndexOf('/') + 1), src)}>
        <WorkspaceImage mode="generated" sessionId={sessionId} path={path} src={src} alt="生成图片"
          visible={image.visible} onVisibleChange={image.onVisibleChange} onError={image.onError} />
      </div>}
    <div className="gen-line"><span className="gen-path" title={path}>{path}</span>
      <Button type="link" size="small" onClick={() => void copyPath()}>复制路径</Button>
      {isImage ? <Button type="link" size="small" onClick={() => image.onVisibleChange(true)}>{error ? '重试' : '预览'}</Button> :
        onOpenPath && <Button type="link" size="small" onClick={() => onOpenPath(path)}>预览</Button>}
      <Button size="small" onClick={() => download(workspaceDownload(sessionId, [path]))}>下载</Button>
    </div>
  </div>
}
