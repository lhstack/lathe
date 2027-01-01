import { useEffect, useMemo, useRef, useState, type ReactElement } from 'react'
import { Image } from 'antd'
import { workspaceImage } from '../lib/chatImages'
import { imagePreviewTrigger } from '../lib/imagePreviewTrigger'
import { actionError } from '../lib/errors'
import WorkspaceResourceContextMenu from './WorkspaceResourceContextMenu'

// 缩略图和大图共用已解码来源。会话/路径变化、关闭或卸载后不接受迟到的结果。
export function useWorkspaceImage(sessionId: string, path: string, enabled: boolean) {
  const file = useMemo(() => workspaceImage(sessionId, path), [sessionId, path])
  const request = useRef(0)
  const [state, setState] = useState({ file, src: file.cached ?? '', error: '', visible: false })
  const current = state.file === file ? state : { file, src: file.cached ?? '', error: '', visible: false }
  function fail(error: unknown) {
    request.current++
    file.invalidate()
    setState({ file, src: '', error: actionError('图片预览失败', error), visible: false })
  }
  function read(visible: boolean) {
    const id = ++request.current
    file.read().then(src => {
      if (id === request.current) setState({ file, src, visible, error: '' })
    }).catch(error => { if (id === request.current) fail(error) })
  }
  useEffect(() => {
    if (enabled) read(false)
    return () => { request.current++ }
  }, [file, enabled])
  return {
    ...current,
    retry: () => read(false),
    onError: () => fail('浏览器无法解码此图片'),
    onVisibleChange: (open: boolean) => {
      if (open) return read(true)
      request.current++
      setState({ ...current, visible: false })
    },
  }
}

type Props = {
  sessionId: string; path: string; src: string; alt: string; visible: boolean
  onVisibleChange: (visible: boolean) => void; onError?: () => void
  mode: 'markdown' | 'generated' | 'link'
}

/** 正文链接只挂预览层；回显图和生成结果保留各自的缩略图布局。 */
export default function WorkspaceImage({ sessionId, path, src, alt, visible, onVisibleChange, onError, mode }: Props) {
  const menu = (node: ReactElement) => <WorkspaceResourceContextMenu sessionId={sessionId} path={path} imageDataUrl={src}>{node}</WorkspaceResourceContextMenu>
  const markdown = mode === 'markdown'
  const image = <Image src={src} alt={alt} draggable={false} onError={onError}
    {...(mode === 'link' ? {} : imagePreviewTrigger)}
    className={markdown ? 'md-media-image' : undefined}
    width={markdown ? 240 : '100%'} height={markdown ? 160 : undefined}
    style={{ objectFit: 'contain' }} wrapperStyle={mode === 'link' ? { display: 'none' } : undefined}
    preview={{ mask: markdown ? '预览' : false, src, visible, onVisibleChange,
      imageRender: node => menu(node as ReactElement) }} />
  return mode === 'link' ? image : menu(image)
}
