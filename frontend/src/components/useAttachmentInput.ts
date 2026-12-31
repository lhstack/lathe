import { useCallback, useEffect, useRef } from 'react'
import type { ClipboardEvent, Dispatch, DragEvent, SetStateAction } from 'react'
import { App as AntApp } from 'antd'
import { isAttachmentDrag, readAttachmentDrop } from '../lib/attachmentDrop'
import { actionError, humanizeError } from '../lib/errors'
import { checkAttachmentFile, pasteWithAttachments, readAttachmentFile } from '../lib/images'
import type { AttachmentDraft } from '../types/chat'

export type AttachmentReads = { pending: number; onIdle?: () => void }

function isVideo(name: string, mime: string) {
  const type = mime.split(';')[0].trim().toLowerCase()
  return type.startsWith('video/') || ((!type || type === 'application/octet-stream') &&
    /\.(mp4|m4v|mov|webm|mkv|avi|mpg|mpeg|flv|wmv|3gp|ogv)$/i.test(name))
}

/** 发送和队列编辑共用；旧草稿的异步回调不能把文件追加到下一条消息。 */
export function useAttachmentInput(draftKey: string, setDrafts: Dispatch<SetStateAction<AttachmentDraft[]>>, shared?: AttachmentReads, codex = false) {
  const { message } = AntApp.useApp()
  // Only session drafts outlive the panel. Queue edits and polish references stay local.
  const reads = useRef<AttachmentReads>(shared ?? { pending: 0 })
  useEffect(() => () => { if (!shared) reads.current = { pending: 0 } }, [draftKey, shared])

  const importFiles = useCallback(async (source: File[] | ClipboardEvent<HTMLTextAreaElement>) => {
    const batch = reads.current
    const append = async (files: File[]) => {
      const accepted: AttachmentDraft[] = []
      for (const file of files) {
        if (reads.current !== batch) return
        if (codex && isVideo(file.name, file.type)) {
          message.warning('Codex CLI 不支持视频输入，请选择其他文件或切换模型')
          continue
        }
        const reason = checkAttachmentFile(file)
        if (reason) {
          message.warning(reason)
          continue
        }
        try {
          accepted.push(await readAttachmentFile(file))
        } catch (err) {
          if (reads.current === batch) message.error(actionError(`读取「${file.name}」失败`, err))
        }
      }
      if (accepted.length && reads.current === batch) setDrafts(prev => [...prev, ...accepted])
    }
    batch.pending++
    try {
      if (Array.isArray(source)) await append(source)
      else await pasteWithAttachments(source, append, reason => message.warning(reason))
    } catch (err) {
      if (reads.current === batch) message.error(actionError('添加附件失败', err))
    } finally {
      batch.pending--
      if (!batch.pending) batch.onIdle?.()
    }
  }, [codex, message, setDrafts])

  function dropTarget(enabled: boolean) {
    return {
      onDragOver(event: DragEvent<HTMLElement>) {
        if (!event.currentTarget.contains(event.target as Node) || !isAttachmentDrag(event.dataTransfer)) return
        event.preventDefault()
        event.dataTransfer.dropEffect = enabled ? 'copy' : 'none'
      },
      onDrop(event: DragEvent<HTMLElement>) {
        // React Portal 内的润色等弹窗不属于下层会话草稿。
        if (!event.currentTarget.contains(event.target as Node)) return
        try {
          const dropped = readAttachmentDrop(event.dataTransfer)
          if (!dropped) return
          event.preventDefault()
          if (!enabled) return
          if (Array.isArray(dropped)) void importFiles(dropped)
          else if (codex && isVideo(dropped.name, dropped.mimeType)) message.warning('Codex CLI 不支持视频输入，请选择其他文件或切换模型')
          else setDrafts(prev => [...prev, dropped])
        } catch (err) {
          event.preventDefault()
          message.warning(humanizeError(err))
        }
      },
    }
  }

  const readingAttachments = useCallback(() => {
    if (!reads.current.pending) return false
    message.warning('附件正在读取，请稍后再提交')
    return true
  }, [message])
  return { importFiles, readingAttachments, dropTarget }
}
