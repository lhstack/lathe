import { useCallback, useEffect, useState } from 'react'
import { Button, Empty, Spin, Tag, Tooltip } from 'antd'
import {
  ArrowUpOutlined,
  FileOutlined,
  FolderOpenOutlined,
  FolderOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { backend, type DirListing, type FileContent } from '../api/backend'
import { actionError } from '../lib/errors'
import { highlightToHtml, languageForPath } from '../lib/highlight'
import { formatBytes, formatRelativeTime } from '../types/chat'

interface Props {
  /** 当前会话 id：浏览根目录跟着会话走，切会话必须重新加载。 */
  sessionId: string
  /** 抽屉是否打开；关闭后不保留上次的位置。 */
  open: boolean
}

/**
 * 本会话文件浏览：只读列出工作目录与文件内容。
 *
 * 路径边界由后端 `BrowseDir` / `ReadWorkspaceFile` 按会话工作目录把关，
 * 越界路径直接报错，不做静默回退。
 */
export default function SessionFiles({ sessionId, open }: Props) {
  const [listing, setListing] = useState<DirListing | null>(null)
  const [file, setFile] = useState<FileContent | null>(null)
  const [loading, setLoading] = useState(false)
  const [fileLoading, setFileLoading] = useState(false)
  const [error, setError] = useState('')

  const openDir = useCallback(
    async (path: string) => {
      setLoading(true)
      setError('')
      try {
        setListing(await backend.browseDir(sessionId, path))
        setFile(null)
      } catch (err) {
        setError(actionError('读取目录失败', err))
      } finally {
        setLoading(false)
      }
    },
    [sessionId],
  )

  const openFile = useCallback(
    async (path: string) => {
      setFileLoading(true)
      try {
        setFile(await backend.readWorkspaceFile(sessionId, path))
        setError('')
      } catch (err) {
        setError(actionError('读取文件失败', err))
      } finally {
        setFileLoading(false)
      }
    },
    [sessionId],
  )

  // 打开抽屉或切会话时都从会话根重新开始：
  // 拿着上个会话的相对路径去新会话里解析会指向另一个文件。
  useEffect(() => {
    if (!open) return
    setFile(null)
    setListing(null)
    void openDir('.')
  }, [open, openDir])

  const entries = listing?.entries ?? []
  // 语言：先用前端的全量扩展名映射（比后端 `languageOf` 覆盖多），
  // 两者都没有时给空，高亮层会自己走自动探测。
  const language = file ? languageForPath(file.path) || file.language || '' : ''

  return (
    <div className="files-pane">
      <div className="files-head">
        <span className="files-path" title={listing?.path ?? '.'}>
          {listing?.path ?? '.'}
        </span>
        <Tooltip title={listing?.parent ? `上级：${listing.parent}` : '已是根目录'}>
          <Button
            size="small"
            icon={<ArrowUpOutlined />}
            disabled={!listing?.parent}
            onClick={() => listing?.parent && void openDir(listing.parent)}
          />
        </Tooltip>
        <Tooltip title="刷新">
          <Button
            size="small"
            icon={<ReloadOutlined />}
            onClick={() => void openDir(listing?.path ?? '.')}
          />
        </Tooltip>
      </div>

      {error ? <div className="files-error">{error}</div> : null}

      <div className="files-body">
        <div className="files-tree">
          {loading ? (
            <div className="files-loading">
              <Spin size="small" />
            </div>
          ) : entries.length === 0 ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description={<span style={{ fontSize: 12 }}>目录为空</span>}
              style={{ marginTop: 24 }}
            />
          ) : (
            entries.map((entry) => (
              <button
                key={entry.path}
                type="button"
                className={`files-row${file?.path === entry.path ? ' active' : ''}`}
                title={entry.path}
                onClick={() =>
                  entry.isDir ? void openDir(entry.path) : void openFile(entry.path)
                }
              >
                <span className="files-icon">
                  {entry.isDir ? <FolderOutlined /> : <FileOutlined />}
                </span>
                <span className="files-name">{entry.name}</span>
                {!entry.isDir ? (
                  <span className="files-meta">{formatBytes(entry.size)}</span>
                ) : null}
                <span className="files-meta">{formatRelativeTime(entry.modTime)}</span>
              </button>
            ))
          )}
          {listing?.truncated ? (
            <div className="files-hint">条目过多，仅展示前 500 条</div>
          ) : null}
        </div>

        <div className="files-view">
          {fileLoading ? (
            <div className="files-loading">
              <Spin size="small" />
            </div>
          ) : !file ? (
            <div className="files-placeholder">
              <FolderOpenOutlined style={{ fontSize: 20, opacity: 0.4 }} />
              <div>选择左侧文件查看内容</div>
              <div style={{ fontSize: 11.5, opacity: 0.7 }}>
                只读视图，修改请让助手在对话中完成
              </div>
            </div>
          ) : (
            <>
              <div className="files-view-head">
                <span className="files-view-name" title={file.path}>
                  {file.path}
                </span>
                <span className="files-view-meta">
                  {language ? (
                    <Tag bordered={false} style={{ fontSize: 10.5 }}>
                      {language}
                    </Tag>
                  ) : null}
                  {formatBytes(file.size)}
                  {file.truncated ? ' · 已截断' : ''}
                </span>
              </div>
              {file.binary ? (
                <div className="files-placeholder">二进制文件，不展示内容</div>
              ) : (
                <pre className="files-code hljs">
                  <code
                    // 与预览弹窗共用同一套高亮（整包语言），保持两处观感一致。
                    dangerouslySetInnerHTML={{ __html: highlightToHtml(file.content, language) }}
                  />
                </pre>
              )}
            </>
          )}
        </div>
      </div>
    </div>
  )
}
