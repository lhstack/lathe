import { createContext, useCallback, useContext, useState, type ReactNode } from 'react'
import { App as AntApp } from 'antd'
import { backend, type SaveResult, type WorkspaceDownload } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'
import DirectoryPicker from './DirectoryPicker'

interface DownloadJob {
  save: (directory: string) => Promise<SaveResult>
  browser: () => Promise<void>
}

const DownloadContext = createContext<((job: DownloadJob) => void) | null>(null)

function downloadInBrowser({ name, mimeType, data }: WorkspaceDownload) {
  const raw = atob(data)
  const bytes = new Uint8Array(raw.length)
  for (let i = 0; i < raw.length; i += 1) bytes[i] = raw.charCodeAt(i)
  const url = URL.createObjectURL(new Blob([bytes], { type: mimeType || 'application/octet-stream' }))
  clickDownload(name, url)
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function clickDownload(name: string, url: string) {
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name || 'download'
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
}

export function fileSystemDownload(paths: string[]): DownloadJob {
  return {
    save: (directory) => backend.saveFileSystemDownload(paths, directory),
    browser: async () => downloadInBrowser(await backend.fileSystemDownload(paths)),
  }
}

export function workspaceDownload(sessionId: string, paths: string[]): DownloadJob {
  return {
    save: (directory) => backend.saveWorkspaceDownload(sessionId, paths, directory),
    browser: async () => {
      for (const [index, path] of paths.entries()) {
        if (index > 0) await new Promise((resolve) => window.setTimeout(resolve, 120))
        downloadInBrowser(await backend.downloadWorkspace(sessionId, path))
      }
    },
  }
}

export function previewDownload(sessionId: string, path: string): DownloadJob {
  return {
    save: (directory) => backend.savePreviewDownload(sessionId, path, directory),
    browser: async () => downloadInBrowser(await backend.downloadPreviewWorkspace(sessionId, path)),
  }
}

export function sessionMarkdownDownload(sessionId: string): DownloadJob {
  return {
    save: (directory) => backend.saveSessionMarkdownDownload(sessionId, directory),
    browser: async () => downloadInBrowser(await backend.downloadSessionMarkdown(sessionId)),
  }
}

export function promptDownload(ids: string[]): DownloadJob {
  return {
    save: directory => backend.savePromptDownload(ids, directory),
    browser: async () => downloadInBrowser(await backend.exportPrompts(ids)),
  }
}

export function modelCapabilityTemplateDownload(): DownloadJob {
  return {
    save: (directory) => backend.saveModelCapabilityTemplateDownload(directory),
    browser: async () => downloadInBrowser(await backend.downloadModelCapabilityTemplate()),
  }
}

export function attachmentDownload(item: { name?: string; path?: string; mimeType: string }, dataUrl: string): DownloadJob {
  const name = item.name || 'attachment'
  const path = item.path || ''
  return {
    save: directory => backend.saveAttachmentDownload(name, path, path ? '' : dataUrl, directory),
    browser: async () => {
      // 卡片右键下载时通常还没预览过；只在浏览器真正下载时读取原件。
      const src = dataUrl || (path && await backend.readAttachment(path, item.mimeType))
      if (!src || !/^data:[^,]*;base64,/i.test(src)) throw new Error('附件数据不可用')
      clickDownload(name, src)
    },
  }
}

/** 整个桌面应用只挂一个目录弹窗；来源菜单或虚拟消息行卸载不影响已发起的下载。 */
export function DownloadProvider({ children }: { children: ReactNode }) {
  const { message, modal } = AntApp.useApp()
  const [job, setJob] = useState<DownloadJob | null>(null)
  const [lastDirectory, setLastDirectory] = useState('')
  const request = useCallback((next: DownloadJob) => {
    if (isWeb) {
      void next.browser().then(() => { message.success('已开始下载') })
        .catch((err: unknown) => message.error(actionError('下载失败', err)))
      return
    }
    setJob((current) => current ?? next)
  }, [message])

  return <DownloadContext.Provider value={request}>
    {children}
    {job && <DirectoryPicker
      open
      zIndex={1200}
      initialPath={lastDirectory}
      title="选择下载目录"
      confirmText="保存到此目录"
      confirmErrorTitle="保存下载失败"
      onCancel={() => setJob(null)}
      onConfirm={async (directory) => {
        const { path, conflictToken } = await job.save(directory)
        if (conflictToken) {
          const overwrite = await modal.confirm({
            title: '文件已存在，是否覆盖？',
            centered: true, zIndex: 1210, width: 480,
            content: <>
              <p style={{ overflowWrap: 'anywhere', maxHeight: '30dvh', overflowY: 'auto' }}>{path}</p>
              覆盖将替换原文件，无法撤销。取消后可选择其他目录。
            </>,
            okText: '确认覆盖', okButtonProps: { danger: true }, cancelText: '取消', autoFocusButton: 'cancel',
          })
          await backend.resolveDownloadConflict(conflictToken, overwrite)
          if (!overwrite) return
        }
        setLastDirectory(directory)
        setJob(null)
        message.success(`已保存到：${path}`)
      }}
    />}
  </DownloadContext.Provider>
}

export function useDownload() {
  const request = useContext(DownloadContext)
  if (!request) throw new Error('缺少下载弹窗容器')
  return request
}
