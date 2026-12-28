import { backend, type WorkspacePathInfo } from '../api/backend'
import type { AttachmentView } from '../types/chat'

// 仅缓存已成功读取的 data URL。按 base64 字符数和条数双重限制，命中移到末尾。
type Entry = { src: string; version?: string }
const images = new Map<string, Entry>()
const pending = new Map<string, Promise<Entry>>()
const limit = 64 * 1024 * 1024
let used = 0

function forget(key: string) {
  const old = images.get(key)
  if (!old) return
  used -= old.src.length
  images.delete(key)
}

function load(key: string, read: (cached?: Entry) => Promise<Entry>) {
  const active = pending.get(key)
  if (active) return active
  const task = read(images.get(key)).then(entry => {
    if (!entry.src) throw new Error('图片数据为空')
    forget(key)
    if (entry.src.length <= limit) {
      images.set(key, entry)
      used += entry.src.length
      while (images.size > 40 || used > limit) forget(images.keys().next().value!)
    }
    return entry
  }).catch(error => {
    forget(key)
    throw error
  }).finally(() => pending.delete(key))
  pending.set(key, task)
  return task
}

export function workspaceImage(sessionId: string, path: string) {
  const key = JSON.stringify(['workspace', sessionId, path])
  return {
    cached: images.get(key)?.src,
    invalidate: () => forget(key),
    read: async (info?: WorkspacePathInfo) => (await load(key, async cached => {
      // 重新挂载或点开大图只校验版本，不重复传输图片；正文链接已有 stat 结果。
      if (cached) {
        if (!cached.version) return cached
        const current = info ?? await backend.workspacePathInfo(sessionId, path)
        if (!current.exists || current.isDir) throw new Error('图片不存在或不可访问')
        if (current.version === cached.version) return cached
      }
      const file = await backend.readWorkspaceBinary(sessionId, path)
      if (file.truncated) throw new Error('图片超出内联预览上限，请下载查看')
      return { src: file.dataUrl, version: file.version }
    })).src,
  }
}

// 附件按不可变的附件 ID 落盘；尚未落盘的草稿只用本地数据，不进入共享缓存。
export function attachmentImage(sessionId: string | undefined, item: AttachmentView) {
  // 本地回显没有持久化路径，不创建或查询任何共享缓存项。
  if (item.dataUrl) {
    const src = item.dataUrl
    return { cached: src, read: async () => src, invalidate: () => {} }
  }
  const key = JSON.stringify(['attachment', sessionId, item.id, item.path, item.mimeType, item.bytes])
  return {
    cached: images.get(key)?.src,
    invalidate: () => forget(key),
    read: async () => {
      if (!sessionId) throw new Error('读取图片附件需要会话标识')
      if (!item.path) throw new Error('图片附件没有可读路径')
      return (await load(key, async cached => cached ?? { src: await backend.readAttachment(item.path, item.mimeType) })).src
    },
  }
}
