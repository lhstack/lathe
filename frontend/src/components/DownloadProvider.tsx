import { createContext, useCallback, useContext, useState, type ReactNode } from 'react'
import { App as AntApp } from 'antd'
import { backend, type SaveResult } from '../api/backend'
import { isWeb, prepareWebDownload } from '../api/web'
import { actionError } from '../lib/errors'
import DirectoryPicker from './DirectoryPicker'

interface DownloadJob {
  save: (directory: string) => Promise<SaveResult>
  browser: (signal: AbortSignal) => Promise<void>
}

const DownloadContext = createContext<((job: DownloadJob) => void) | null>(null)

async function downloadInBrowser(request: Parameters<typeof prepareWebDownload>[0], signal: AbortSignal) {
  const { name, url } = await prepareWebDownload(request, signal)
  signal.throwIfAborted()
  clickDownload(name, url)
}

function clickDownload(name: string, url: string) {
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name || 'download'
  anchor.referrerPolicy = 'no-referrer'
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
}

export function fileSystemDownload(paths: string[]): DownloadJob {
  return {
    save: (directory) => backend.saveFileSystemDownload(paths, directory),
    browser: signal => downloadInBrowser({ scope: 'filesystem', paths }, signal),
  }
}

export function workspaceDownload(sessionId: string, paths: string[]): DownloadJob {
  return {
    save: (directory) => backend.saveWorkspaceDownload(sessionId, paths, directory),
    browser: signal => downloadInBrowser({ scope: 'workspace', sessionId, paths }, signal),
  }
}

export function previewDownload(sessionId: string, path: string): DownloadJob {
  return {
    save: (directory) => backend.savePreviewDownload(sessionId, path, directory),
    browser: signal => downloadInBrowser({ scope: 'preview', sessionId, paths: [path] }, signal),
  }
}

export function sessionMarkdownDownload(sessionId: string): DownloadJob {
  return {
    save: (directory) => backend.saveSessionMarkdownDownload(sessionId, directory),
    browser: signal => downloadInBrowser({ scope: 'markdown', sessionId }, signal),
  }
}

export function promptDownload(ids: string[]): DownloadJob {
  return {
    save: directory => backend.savePromptDownload(ids, directory),
    browser: signal => downloadInBrowser({ scope: 'prompts', ids }, signal),
  }
}

export function modelCapabilityTemplateDownload(): DownloadJob {
  return {
    save: (directory) => backend.saveModelCapabilityTemplateDownload(directory),
    browser: signal => downloadInBrowser({ scope: 'model-template' }, signal),
  }
}

export function attachmentDownload(item: { name?: string; path?: string; mimeType: string }, dataUrl: string): DownloadJob {
  const name = item.name || 'attachment'
  const path = item.path || ''
  return {
    save: directory => backend.saveAttachmentDownload(name, path, path ? '' : dataUrl, directory),
    browser: async signal => {
      if (path) return downloadInBrowser({ scope: 'attachment', paths: [path], name }, signal)
      // 未落盘的本地草稿没有服务器资源，不能为下载而上传。
      if (!/^data:[^,]*;base64,/i.test(dataUrl)) throw new Error('附件数据不可用')
      clickDownload(name, dataUrl)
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
      const controller = new AbortController()
      const hide = message.loading(<>正在准备下载… <button type="button" onClick={() => controller.abort()}>取消下载</button></>, 0)
      void next.browser(controller.signal).then(() => { message.success('已发起下载，请在浏览器中查看进度') })
        .catch((err: unknown) => { if (!controller.signal.aborted) message.error(actionError('下载失败', err)) })
        .finally(() => { hide() })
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
