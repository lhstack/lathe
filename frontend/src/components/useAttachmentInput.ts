import { useCallback, useEffect, useRef } from 'react'
import type { ClipboardEvent, Dispatch, SetStateAction } from 'react'
import { App as AntApp } from 'antd'
import { actionError } from '../lib/errors'
import { checkAttachmentFile, pasteWithAttachments, readAttachmentFile } from '../lib/images'
import type { AttachmentDraft } from '../types/chat'

export type AttachmentReads = { pending: number; onIdle?: () => void }

/** 发送和队列编辑共用；旧草稿的异步回调不能把文件追加到下一条消息。 */
export function useAttachmentInput(draftKey: string, setDrafts: Dispatch<SetStateAction<AttachmentDraft[]>>, shared?: AttachmentReads) {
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
  }, [message, setDrafts])

  const readingAttachments = useCallback(() => {
    if (!reads.current.pending) return false
    message.warning('附件正在读取，请稍后再提交')
    return true
  }, [message])
  return { importFiles, readingAttachments }
}
