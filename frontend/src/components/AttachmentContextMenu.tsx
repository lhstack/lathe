// 图片附件的右键菜单与复制动作。
//
// 右键菜单只在缩略图上弹出：对话正文里的图片本来就是「缩略图 + 大图预览」，
// 用户在那儿右键最想要的是拿走图片本身或它的路径。

import { Dropdown } from 'antd'
import {
  CopyOutlined,
  FileImageOutlined,
  FolderOpenOutlined,
  SaveOutlined,
} from '@ant-design/icons'
import { isWeb } from '../api/web'
import { backend } from '../api/backend'
import type { AttachmentView } from '../types/chat'

/** 把 data URL 解成二进制，供剪贴板写入。 */
async function dataUrlToBlob(dataUrl: string): Promise<Blob> {
  const response = await fetch(dataUrl)
  return response.blob()
}

/**
 * 复制图片内容到剪贴板。
 *
 * 只支持 clipboard API 可写的类型：PNG 是各平台都认的格式。
 * 非 PNG 先画到 canvas 再导出成 PNG，避免 Safari/Edge 拒绝写入。
 */
export async function copyImageDataUrl(dataUrl: string): Promise<void> {
  if (typeof navigator === 'undefined' || !navigator.clipboard?.write) {
    throw new Error('当前环境不支持写入剪贴板')
  }
  let blob = await dataUrlToBlob(dataUrl)
  if (blob.type !== 'image/png') {
    const bitmap = await createImageBitmap(blob)
    const canvas = document.createElement('canvas')
    canvas.width = bitmap.width
    canvas.height = bitmap.height
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('无法绘制图片')
    ctx.drawImage(bitmap, 0, 0)
    blob = await new Promise<Blob>((resolve, reject) => {
      canvas.toBlob((value) => (value ? resolve(value) : reject(new Error('图片转码失败'))), 'image/png')
    })
  }
  await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })])
}

export async function copyImage(item: AttachmentView, dataUrl: string): Promise<void> {
  void item
  await copyImageDataUrl(dataUrl)
}

/** 复制附件的绝对路径（后端给出真实磁盘路径）。 */
export async function copyAttachmentPath(item: AttachmentView): Promise<void> {
  const abs = await backend.attachmentPath(item.path)
  await navigator.clipboard.writeText(abs)
}

/** 另存为：用浏览器下载通道落一份到用户选择的位置。 */
export function saveAttachment(item: Pick<AttachmentView, 'name'>, dataUrl: string): void {
  const link = document.createElement('a')
  link.href = dataUrl
  link.download = item.name || 'attachment'
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
}

/** 在系统文件管理器中定位附件。 */
export async function revealAttachment(item: AttachmentView): Promise<void> {
  await backend.revealAttachment(item.path)
}

interface ContextMenuProps {
  item: AttachmentView
  /** 当前可用的 data URL；为空表示还没读回来，复制/另存为要禁用。 */
  dataUrl: string
  children: React.ReactNode
  onError: (message: string) => void
}

/** 右键菜单的一个动作键。 */
export type AttachmentActionKey = 'copy-image' | 'copy-path' | 'reveal' | 'save'

/**
 * 执行一个附件动作。
 *
 * 抽成导出函数是为了让「缩略图右键」与「大图预览右键」共用同一套语义：
 * 两处各写一份的话，迟早会出现一边能复制一边不能。
 */
export function runAttachmentAction(
  key: AttachmentActionKey,
  item: AttachmentView,
  dataUrl: string,
  onError: (message: string) => void,
): void {
  const run = (task: () => Promise<void> | void) => {
    void Promise.resolve()
      .then(task)
      .catch((err: unknown) => {
        onError(err instanceof Error ? err.message : String(err))
      })
  }

  if (key === 'copy-image') run(() => copyImage(item, dataUrl))
  if (key === 'copy-path') run(() => copyAttachmentPath(item))
  if (key === 'reveal') run(() => revealAttachment(item))
  if (key === 'save') run(() => saveAttachment(item, dataUrl))
}

/** 右键菜单的四项；缩略图与预览层共用同一份定义。 */
export function attachmentMenuItems(dataUrl: string) {
  return [
    {
      key: 'copy-image',
      icon: <FileImageOutlined />,
      label: '复制图片',
      // 数据还没读回来时不能假装能复制。
      disabled: !dataUrl,
    },
    {
      key: 'copy-path',
      icon: <CopyOutlined />,
      label: '复制文件路径',
      // 未落盘的草稿没有磁盘路径，复制路径对它无意义。
    },
    ...(isWeb ? [] : [{
      key: 'reveal',
      icon: <FolderOpenOutlined />,
      label: '在系统中打开',
    }]),
    { type: 'divider' as const },
    {
      key: 'save',
      icon: <SaveOutlined />,
      label: '另存为…',
      disabled: !dataUrl,
    },
  ]
}

/** 图片右键菜单：复制图片 / 复制路径 / 在系统中打开 / 另存为。 */
export default function AttachmentContextMenu({
  item,
  dataUrl,
  children,
  onError,
}: ContextMenuProps) {
  return (
    <Dropdown
      trigger={['contextMenu']}
      menu={{
        items: attachmentMenuItems(dataUrl),
        onClick: ({ key }) =>
          runAttachmentAction(key as AttachmentActionKey, item, dataUrl, onError),
      }}
    >
      {children}
    </Dropdown>
  )
}
