// 附件的浏览器侧处理：读文件、转 data URL、基础校验。
//
// 后端负责校验实际数据和体积，前端提前提示空文件与超限文件。
//
// 注意语义：这里产出的 data URL 只用于「预览 + 上传落盘」，
// 从不进入消息正文，也不会作为文本发给模型。

import type { ClipboardEvent } from 'react'
import { isWeb } from '../api/web'
import { backend } from '../api/backend'
import { actionError } from './errors'
import type { AttachmentDraft, AttachmentView } from '../types/chat'

/** 粘贴、拖放和文件选择共用的单文件上限，与后端 config.MaxAttachmentBytes 对齐。 */
export const MAX_ATTACHMENT_BYTES = 200 * 1024 * 1024
const MAX_ATTACHMENT_MB = MAX_ATTACHMENT_BYTES / (1024 * 1024)

/** 按 MIME 推断模态；未知类型返回空串。 */
export function kindOf(mimeType: string): 'image' | 'video' | 'audio' | '' {
  if (mimeType.startsWith('image/')) return 'image'
  if (mimeType.startsWith('video/')) return 'video'
  if (mimeType.startsWith('audio/')) return 'audio'
  return ''
}

/** 校验文件是否为受支持的附件；不支持时返回面向用户的中文原因。 */
export function checkAttachmentFile(file: Pick<File, 'size'>): string | null {
  if (file.size === 0) {
    return '文件内容为空'
  }
  if (file.size > MAX_ATTACHMENT_BYTES) {
    return `单个文件不能超过 ${MAX_ATTACHMENT_MB} MB，当前 ${formatBytes(file.size)}`
  }
  return null
}

export function newDraftId(): string {
  return `draft-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
}

/** 把一个文件读成 data URL；失败时抛出带原因的异常。 */
export function readAttachmentFile(file: File): Promise<AttachmentDraft> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(new Error('读取文件失败，请重试'))
    reader.onabort = () => reject(new Error('文件读取已取消'))
    reader.onload = () => {
      const result = reader.result
      if (typeof result !== 'string') {
        reject(new Error('读取文件失败：结果不是文本'))
        return
      }
      resolve({
        id: newDraftId(),
        mimeType: file.type || 'application/octet-stream',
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

/** 粘贴和拖放都必须在事件返回前取出文件。files 和 items 通常是同一批对象。 */
export function transferFiles(data: DataTransfer): File[] {
  const files = Array.from(data.files)
  if (files.length) return files
  for (const item of Array.from(data.items ?? [])) {
    if (item.kind !== 'file') continue
    const file = item.getAsFile()
    if (file) files.push(file)
  }
  return files
}

/** 纯文本走原生粘贴；有文件时先替换选区，再异步读取附件。 */
export async function pasteWithAttachments(
  event: ClipboardEvent<HTMLTextAreaElement>,
  addFiles: (files: File[]) => Promise<void>,
  warn: (reason: string) => void,
) {
  const data = event.clipboardData
  const files = transferFiles(data)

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
  // 只有图片文件能替代 HTML 里的图片，其他附件不能被图片占位吞掉。
  const imageFiles = files.filter(file => kindOf(file.type) === 'image')
  if (files.length && imageFiles.length >= images.length) return addFiles(files)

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
  for (let i = 0; i < slots.length && imageFiles.length; i++) {
    if (!slots[i]) slots[i] = imageFiles.shift()
  }
  if (!isWeb && !files.length && !slots.some(Boolean)) {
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
  const combined = [...files.filter(file => kindOf(file.type) !== 'image'), ...attachments]
  if (combined.length) await addFiles(combined)
}

function embeddedImage(src: string, index: number): File {
  const header = /^data:(image\/(?:png|jpe?g|gif|webp));base64,/i.exec(src)
  if (!header) throw new Error('不支持的剪贴板图片格式')
  const mime = header[1].toLowerCase()
  const encoded = src.slice(header[0].length).replace(/\s/g, '')
  const oversize = `剪贴板图片超过 ${MAX_ATTACHMENT_MB} MB`
  if (encoded.length > Math.ceil(MAX_ATTACHMENT_BYTES / 3) * 4) throw new Error(oversize)
  let binary: string
  try {
    binary = atob(encoded)
  } catch {
    throw new Error('剪贴板图片数据不完整')
  }
  if (!binary.length) throw new Error('剪贴板图片为空')
  if (binary.length > MAX_ATTACHMENT_BYTES) throw new Error(oversize)
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i)
  return new File([bytes], `粘贴图片-${index}.${mime.slice(6)}`, { type: mime })
}
