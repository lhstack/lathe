import { createContext, useCallback, useContext, useState, type ReactNode } from 'react'
import { App as AntApp } from 'antd'
import { backend, type WorkspaceDownload } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'
import DirectoryPicker from './DirectoryPicker'

interface DownloadJob {
  save: (directory: string) => Promise<string>
  browser: () => Promise<void>
}

const DownloadContext = createContext<((job: DownloadJob) => void) | null>(null)

function downloadInBrowser({ name, mimeType, data }: WorkspaceDownload) {
  const raw = atob(data)
  const bytes = new Uint8Array(raw.length)
  for (let i = 0; i < raw.length; i += 1) bytes[i] = raw.charCodeAt(i)
  const url = URL.createObjectURL(new Blob([bytes], { type: mimeType || 'application/octet-stream' }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name || 'download'
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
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

/** 整个桌面应用只挂一个目录弹窗；来源菜单或虚拟消息行卸载不影响已发起的下载。 */
export function DownloadProvider({ children }: { children: ReactNode }) {
  const { message } = AntApp.useApp()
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
        const path = await job.save(directory)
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
