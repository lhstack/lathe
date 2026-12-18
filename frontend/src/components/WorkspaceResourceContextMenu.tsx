import { useEffect, useRef, useState, type ReactNode } from 'react'
import { App as AntApp, Dropdown, type MenuProps } from 'antd'
import { DownloadOutlined, FileImageOutlined, FolderOpenOutlined } from '@ant-design/icons'
import { isWeb } from '../api/web'
import { backend } from '../api/backend'
import { actionError } from '../lib/errors'
import { copyImageDataUrl } from './AttachmentContextMenu'

interface Props {
  sessionId: string
  path: string
  children: ReactNode
  imageDataUrl?: string
}

/** 右键菜单仅在本地文件确实存在时出现；Web 模式只提供浏览器下载。 */
export default function WorkspaceResourceContextMenu({ sessionId, path, children, imageDataUrl }: Props) {
  const { message } = AntApp.useApp()
  const [open, setOpen] = useState(false)
  const [isDirectory, setIsDirectory] = useState(false)
  const requestId = useRef(0)

  useEffect(() => {
    requestId.current += 1
    setOpen(false)
    setIsDirectory(false)
    return () => { requestId.current += 1 }
  }, [sessionId, path])

  const items: MenuProps['items'] = isDirectory
    ? (isWeb
      ? [{ key: 'web-dir', label: '目录仅支持在桌面端打开', disabled: true }]
      : [{ key: 'reveal', icon: <FolderOpenOutlined />, label: '打开目录' }])
    : [
      ...(imageDataUrl ? [{ key: 'copy-image', icon: <FileImageOutlined />, label: '复制图片' }] : []),
      ...(!isWeb ? [{ key: 'reveal', icon: <FolderOpenOutlined />, label: '在系统中打开所在目录' }] : []),
      { key: 'download', icon: <DownloadOutlined />, label: '下载' },
    ]

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen) {
      requestId.current += 1
      setOpen(false)
      return
    }
    const request = ++requestId.current
    void backend.workspacePathInfo(sessionId, path).then((info) => {
      if (request !== requestId.current) return
      if (!info.exists) {
        setOpen(false)
        void message.info('引用的文件或目录不存在或不可访问')
        return
      }
      setIsDirectory(info.isDir)
      setOpen(true)
    }).catch((err: unknown) => {
      if (request !== requestId.current) return
      setOpen(false)
      message.error(actionError('检查资源失败', err))
    })
  }

  const handleMenuClick: MenuProps['onClick'] = ({ key }) => {
    requestId.current += 1
    setOpen(false)
    const task = async () => {
      if (key === 'copy-image' && imageDataUrl) {
        await copyImageDataUrl(imageDataUrl)
        message.success('图片已复制')
        return
      }
      if (key === 'reveal') {
        await backend.revealWorkspace(sessionId, path)
        return
      }
      if (key === 'download') {
        const file = await backend.downloadPreviewWorkspace(sessionId, path)
        const raw = atob(file.data)
        const bytes = Uint8Array.from(raw, (char) => char.charCodeAt(0))
        const url = URL.createObjectURL(new Blob([bytes], { type: file.mimeType || 'application/octet-stream' }))
        const anchor = document.createElement('a')
        anchor.href = url
        anchor.download = file.name || path.split(/[\\/]/).pop() || 'download'
        document.body.appendChild(anchor)
        anchor.click()
        anchor.remove()
        window.setTimeout(() => URL.revokeObjectURL(url), 1000)
      }
    }
    void task().catch((err: unknown) => message.error(actionError('资源操作失败', err)))
  }

  return (
    <Dropdown
      trigger={['contextMenu']}
      open={open}
      onOpenChange={handleOpenChange}
      menu={{ items, onClick: handleMenuClick }}
    >
      <span style={{ display: 'contents' }}>{children}</span>
    </Dropdown>
  )
}
