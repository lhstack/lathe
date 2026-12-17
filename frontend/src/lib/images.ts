// 附件的浏览器侧处理：读文件、转 data URL、基础校验。
//
// 后端才是唯一权威校验点（MIME 白名单与体积上限），这里只做前置过滤，
// 让用户在选文件时就能看到明确的错误，而不是等到发送失败。
//
// 注意语义：这里产出的 data URL 只用于「预览 + 上传落盘」，
// 从不进入消息正文，也不会作为文本发给模型。

import type { ClipboardEvent } from 'react'
import { isWeb } from '../api/web'
import { backend } from '../api/backend'
import { actionError } from './errors'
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

/** 纯文本走原生粘贴。图文混合时分别处理选区和附件，不能让 preventDefault 丢掉文字。 */
export async function pasteWithImages(
  event: ClipboardEvent<HTMLTextAreaElement>,
  addFiles: (files: File[]) => Promise<void>,
  warn: (reason: string) => void,
) {
  const data = event.clipboardData
  const files = Array.from(data.files).filter((file) => file.size && file.type.startsWith('image/'))
  if (!files.length) {
    for (const item of Array.from(data.items)) {
      if (item.kind !== 'file') continue
      const file = item.getAsFile()
      if (file?.size && file.type.startsWith('image/')) files.push(file)
    }
  }

  const html = data.getData('text/html')
  let text = data.getData('text/plain')
  let images: HTMLImageElement[] = []
  if (/<img\b/i.test(html)) {
    // template 的内容不会执行脚本或加载资源。只使用剪贴板内的图片字节，
    // 不根据外部 HTML 访问 file:// 路径或带跟踪参数的网络地址。
    const template = document.createElement('template')
    template.innerHTML = html
    const fragment = template.content
    images = Array.from(fragment.querySelectorAll('img'))
    if (!text) {
      fragment.querySelectorAll('style,script,noscript').forEach((node) => node.remove())
      fragment.querySelectorAll('br,p,div,li,tr').forEach((node) => node.after('\n'))
      text = (fragment.textContent ?? '').trim()
    }
  }
  const imageHint = Array.from(data.items).some((item) => item.type.startsWith('image/'))
  if (!files.length && !images.length && !imageHint) return
  // await 之前完成选区替换，不能在位图返回时覆盖用户后续输入。
  event.preventDefault()
  if (text) {
    const input = event.currentTarget
    input.setRangeText(text, input.selectionStart, input.selectionEnd, 'end')
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }
  // 文件足够时直接使用，避免同一张图的 file / HTML / 位图被重复添加。
  if (files.length && files.length >= images.length) return addFiles(files)

  let failure = ''
  const slots = images.map((image, index) => {
    const src = image.getAttribute('src') ?? ''
    if (!/^data:/i.test(src)) return undefined
    try {
      return embeddedImage(src, index + 1)
    } catch (err) {
      failure = actionError('读取内嵌图片失败', err)
      return undefined
    }
  })
  if (!slots.length) slots.push(undefined)
  // 先按文档顺序补入文件。Windows 只提供一张位图，且通常就是 file 的
  // 另一种表示，因此 WebView 未提供任何图片字节时才调用系统剪贴板。
  for (let i = 0; i < slots.length && files.length; i++) {
    if (!slots[i]) slots[i] = files.shift()
  }
  if (!isWeb && !slots.some(Boolean)) {
    try {
      const bitmap = await backend.readClipboardImage()
      if (bitmap) slots[0] = embeddedImage(bitmap, 1)
    } catch (err) {
      failure = actionError('读取剪贴板图片失败', err)
    }
  }
  const attachments = slots.filter((file): file is File => Boolean(file))
  const missing = slots.length - attachments.length
  if (missing) warn(failure || `剪贴板中缺少 ${missing} 张图片的数据，请单独复制图片或添加附件`)
  if (attachments.length) await addFiles(attachments)
}

function embeddedImage(src: string, index: number): File {
  const header = /^data:(image\/(?:png|jpe?g|gif|webp));base64,/i.exec(src)
  if (!header) throw new Error('不支持的剪贴板图片格式')
  const mime = header[1].toLowerCase()
  const encoded = src.slice(header[0].length).replace(/\s/g, '')
  if (encoded.length > Math.ceil(MAX_IMAGE_BYTES / 3) * 4) throw new Error('剪贴板图片超过 8 MB')
  let binary: string
  try {
    binary = atob(encoded)
  } catch {
    throw new Error('剪贴板图片数据不完整')
  }
  if (!binary.length) throw new Error('剪贴板图片为空')
  if (binary.length > MAX_IMAGE_BYTES) throw new Error('剪贴板图片超过 8 MB')
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i)
  return new File([bytes], `粘贴图片-${index}.${mime.slice(6)}`, { type: mime })
}
