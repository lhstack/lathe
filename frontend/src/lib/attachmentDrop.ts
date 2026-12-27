import type { DragEvent } from 'react'
import type { AttachmentDraft } from '../types/chat'
import { checkAttachmentFile, newDraftId, transferFiles } from './images'

const imageType = 'application/x-lathe-image'
let dragging: { id: string; name: string; dataUrl: string } | undefined

/** 拖动缩略图外层，而非原生 img。拖放通道只传一次性标识，不序列化整张图。 */
export function imageDragProps(name: string, dataUrl: string) {
  if (!dataUrl.startsWith('data:')) return {}
  return {
    draggable: true,
    onDragStart(event: DragEvent<HTMLElement>) {
      const id = newDraftId()
      event.dataTransfer.clearData()
      event.dataTransfer.setData(imageType, id)
      event.dataTransfer.effectAllowed = 'copy'
      dragging = { id, name, dataUrl }
    },
    onDragEnd() { dragging = undefined },
  }
}

/** dragover 阶段只能看类型；仅有 HTML 或 URI 的图片也要等到 drop 才能取到内容。 */
export function isAttachmentDrag(data: DataTransfer): boolean {
  return data.types.includes(imageType) || hasFiles(data) || data.types.includes('text/uri-list') ||
    (data.types.includes('text/html') && !data.types.includes('text/plain'))
}

/** 不拼入拖放附带的文本。普通文字和链接返回 undefined，保留原生编辑行为。 */
export function readAttachmentDrop(data: DataTransfer): File[] | AttachmentDraft | undefined {
  if (data.types.includes(imageType)) {
    const image = dragging
    dragging = undefined
    if (!image || image.id !== data.getData(imageType)) throw new Error('图片拖放已失效，请重新拖入')
    return imageDraft(image.dataUrl, image)
  }
  const files = transferFiles(data)
  if (files.length) return files

  // 部分 WebView 只暴露图片地址。只接受随拖放提供的字节，不读路径、不请求外链。
  const url = (data.getData('text/uri-list') || data.getData('text/plain')).trim()
  if (/^data:image\//i.test(url)) return imageDraft(url)
  const html = data.getData('text/html')
  if (/<img\b/i.test(html)) {
    const template = document.createElement('template')
    template.innerHTML = html
    const src = template.content.querySelector('img')?.getAttribute('src')
    if (src && /^data:image\//i.test(src)) return imageDraft(src)
    throw new Error('未获取到图片内容，请先保存图片再添加附件')
  }
  if (hasFiles(data) || /^file:/i.test(url)) throw new Error('未获取到文件内容，请使用「添加附件」选择文件')
}

function hasFiles(data: DataTransfer): boolean {
  return data.types.includes('Files') || data.files.length > 0 || Array.from(data.items ?? []).some(item => item.kind === 'file')
}

/** 直接复用已加载的 data URL，避免大图在主线程上解码、再转回 base64。 */
function imageDraft(dataUrl: string, local?: Pick<AttachmentDraft, 'id' | 'name'>): AttachmentDraft {
  const header = /^data:(image\/[\w.+-]+);base64,/i.exec(dataUrl)
  if (!header) throw new Error('不支持的拖放图片格式')
  const mimeType = header[1].toLowerCase()
  const length = dataUrl.length - header[0].length
  const padding = dataUrl.endsWith('==') ? 2 : dataUrl.endsWith('=') ? 1 : 0
  const bytes = length / 4 * 3 - padding
  const reason = checkAttachmentFile({ size: bytes })
  if (reason) throw new Error(reason)
  // 应用内的字节已经过附件或预览读取，只对外部拖入的字符串扫描整个编码。
  if (length % 4 || (!local && /[^a-zA-Z0-9+/]/.test(dataUrl.slice(header[0].length, dataUrl.length - padding)))) {
    throw new Error('拖放的图片数据不完整')
  }
  const name = local?.name || `拖入图片.${mimeType.slice(6).split('+')[0]}`
  return { id: local?.id ?? newDraftId(), name, mimeType, bytes, dataUrl }
}
