// 消息附件共用的右键菜单。文件操作使用已落盘的原件，复制图片则使用预览像素。

import { Dropdown } from 'antd'
import {
  CopyOutlined,
  FileOutlined,
  FileImageOutlined,
  FolderOpenOutlined,
  SaveOutlined,
} from '@ant-design/icons'
import { isWeb } from '../api/web'
import { backend } from '../api/backend'
import type { AttachmentView } from '../types/chat'
import { attachmentDownload, useDownload } from './DownloadProvider'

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
  if (isWeb) return navigator.clipboard.writeText(abs)
  if (!await window.runtime?.ClipboardSetText(abs)) throw new Error('复制文件路径失败')
}

/** 在系统文件管理器中定位附件。 */
export async function revealAttachment(item: AttachmentView): Promise<void> {
  await backend.revealAttachment(item.path)
}

interface ContextMenuProps {
  item: AttachmentView
  /** 仅图片缩略图和大图预览传入；普通附件即使有本地数据也不显示复制图片。 */
  imageDataUrl?: string
  children: React.ReactNode
  onError: (message: string) => void
}

/** 右键菜单的一个动作键。 */
export type AttachmentActionKey = 'copy-image' | 'copy-file' | 'copy-path' | 'reveal' | 'save'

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
  requestDownload: ReturnType<typeof useDownload>,
): void {
  const run = (task: () => Promise<void> | void) => {
    void Promise.resolve()
      .then(task)
      .catch((err: unknown) => {
        onError(err instanceof Error ? err.message : String(err))
      })
  }

  if (key === 'copy-image') run(() => copyImage(item, dataUrl))
  if (key === 'copy-file') run(() => backend.copyAttachmentFile(item.path))
  if (key === 'copy-path') run(() => copyAttachmentPath(item))
  if (key === 'reveal') run(() => revealAttachment(item))
  if (key === 'save') requestDownload(attachmentDownload(item, dataUrl))
}

/** 未落盘的附件没有可定位的文件，只允许使用已有的本地数据。 */
function attachmentMenuItems(item: AttachmentView, imageDataUrl?: string) {
  const desktopFile = !!item.path && !isWeb
  const canCopyPath = !!item.path && (!isWeb || !!navigator.clipboard?.writeText)
  return [
    ...(imageDataUrl ? [{
      key: 'copy-image',
      icon: <FileImageOutlined />,
      label: '复制图片',
    }] : []),
    ...(desktopFile ? [{
      key: 'copy-file',
      icon: <FileOutlined />,
      label: '复制文件',
    }] : []),
    ...(canCopyPath ? [{
      key: 'copy-path',
      icon: <CopyOutlined />,
      label: '复制文件路径',
    }] : []),
    ...(desktopFile ? [{
      key: 'reveal',
      icon: <FolderOpenOutlined />,
      label: '在系统中打开所在目录',
    }] : []),
    ...(imageDataUrl || desktopFile || canCopyPath ? [{ type: 'divider' as const }] : []),
    {
      key: 'save',
      icon: <SaveOutlined />,
      label: isWeb ? '下载' : '另存为…',
      disabled: !item.path && !imageDataUrl && !item.dataUrl,
    },
  ]
}

export default function AttachmentContextMenu({
  item,
  imageDataUrl,
  children,
  onError,
}: ContextMenuProps) {
  const requestDownload = useDownload()
  return (
    <Dropdown
      trigger={['contextMenu']}
      menu={{
        items: attachmentMenuItems(item, imageDataUrl),
        onClick: ({ key, domEvent }) => {
          domEvent.stopPropagation()
          runAttachmentAction(key as AttachmentActionKey, item, imageDataUrl ?? item.dataUrl ?? '', onError, requestDownload)
        },
      }}
    >
      {children}
    </Dropdown>
  )
}
