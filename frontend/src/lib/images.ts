// 附件的浏览器侧处理：读文件、转 data URL、基础校验。
//
// 后端才是唯一权威校验点（MIME 白名单与体积上限），这里只做前置过滤，
// 让用户在选文件时就能看到明确的错误，而不是等到发送失败。
//
// 注意语义：这里产出的 data URL 只用于「预览 + 上传落盘」，
// 从不进入消息正文，也不会作为文本发给模型。

import type { AttachmentDraft, AttachmentView } from '../types/chat'

/** 允许的 MIME 类型，与 internal/attachments 的白名单保持一致。 */
const ACCEPTED_MIME = [
  'image/png',
  'image/jpeg',
  'image/jpg',
  'image/gif',
  'image/webp',
  'video/mp4',
  'video/webm',
  'video/quicktime',
  'audio/mpeg',
  'audio/wav',
  'audio/x-wav',
  'audio/ogg',
  'audio/mp4',
  'audio/m4a',
  'audio/x-m4a',
  'audio/webm',
]

/** 体积上限（字节），与 internal/config 的分档上限保持一致。 */
export const MAX_IMAGE_BYTES = 8 << 20
export const MAX_VIDEO_BYTES = 32 << 20
export const MAX_AUDIO_BYTES = 16 << 20

/** 按 MIME 推断模态；未知类型返回空串。 */
export function kindOf(mimeType: string): 'image' | 'video' | 'audio' | '' {
  if (mimeType.startsWith('image/')) return 'image'
  if (mimeType.startsWith('video/')) return 'video'
  if (mimeType.startsWith('audio/')) return 'audio'
  return ''
}

/** 返回某个模态的体积上限，与后端 config.AttachmentLimit 对齐。 */
export function limitOf(kind: ReturnType<typeof kindOf>): number {
  switch (kind) {
    case 'image':
      return MAX_IMAGE_BYTES
    case 'video':
      return MAX_VIDEO_BYTES
    case 'audio':
      return MAX_AUDIO_BYTES
    default:
      return 0
  }
}

/** 校验文件是否为受支持的附件；不支持时返回面向用户的中文原因。 */
export function checkAttachmentFile(file: File): string | null {
  if (!ACCEPTED_MIME.includes(file.type)) {
    return `不支持的文件格式「${file.type || '未知'}」，支持 png / jpeg / gif / webp、mp4 / webm / mov、mp3 / wav / ogg / m4a`
  }
  const limit = limitOf(kindOf(file.type))
  if (file.size === 0) {
    return '文件内容为空'
  }
  if (file.size > limit) {
    return `单个文件不能超过 ${limit >> 20} MB，当前 ${(file.size / (1 << 20)).toFixed(1)} MB`
  }
  return null
}

/** 把一个文件读成 data URL；失败时抛出带原因的异常。 */
export function readAttachmentFile(file: File): Promise<AttachmentDraft> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(new Error('读取文件失败，请重试'))
    reader.onload = () => {
      const result = reader.result
      if (typeof result !== 'string') {
        reject(new Error('读取文件失败：结果不是文本'))
        return
      }
      resolve({
        id: `draft-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
        mimeType: file.type,
        bytes: file.size,
        dataUrl: result,
        name: file.name,
      })
    }
    reader.readAsDataURL(file)
  })
}

/** 把待发送草稿转成界面统一的附件形态，供气泡立即渲染。 */
export function draftToAttachment(draft: AttachmentDraft): AttachmentView {
  return {
    id: draft.id,
    name: draft.name,
    mimeType: draft.mimeType,
    path: '',
    bytes: draft.bytes,
    dataUrl: draft.dataUrl,
  }
}

/** 把字节数写成易读名字，与后端 humanSize 的档位一致。 */
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

/** 剪贴板事件里取出图片文件；没有图片时返回空数组。 */
export function imagesFromClipboard(data: DataTransfer | null): File[] {
  if (!data) return []
  const files: File[] = []
  for (const item of Array.from(data.items)) {
    if (item.kind !== 'file') continue
    const file = item.getAsFile()
    if (file && file.type.startsWith('image/')) {
      files.push(file)
    }
  }
  return files
}
