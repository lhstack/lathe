import { useCallback, useEffect, useRef, useState } from 'react'
import { App as AntApp, Button, Input, Modal, Spin, Tooltip } from 'antd'
import {
  ArrowUpOutlined,
  CheckOutlined,
  DesktopOutlined,
  FileOutlined,
  FolderAddOutlined,
  FolderOutlined,
  HomeOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { isWeb } from '../api/web'
import { backend, type DirectoryFiles, type DirNode, type DirTree } from '../api/backend'
import { actionError, humanizeError } from '../lib/errors'

const desktopLabel = isWeb ? '服务器桌面' : '桌面'

interface Props {
  open: boolean
  /** 打开时的起始目录；空串表示从用户主目录开始。 */
  initialPath?: string
  /** 标题与确认按钮文案，由调用方决定语义。 */
  title?: string
  hint?: string
  confirmText?: string
  onCancel: () => void
  onConfirm: (path: string) => void | Promise<void>
  confirmErrorTitle?: string
  zIndex?: number
  defaultAction?: { hint: string; onClick: () => void }
  /** 提供文件列表时进入文件选择模式，不调用系统选择框。 */
  browseFiles?: (path: string) => Promise<DirectoryFiles>
}

/** 面包屑的一段：显示名 + 该段自己的绝对路径。 */
interface Crumb {
  name: string
  /** 点这一跳时传给后端的路径（绝对路径）。 */
  path: string
}

/**
 * 把路径拆成可点击的面包屑。
 *
 * 每段必须携带自己的完整路径：只管段名而无路径的话，
 * 用户就只能用「上一级」逐级退，路径一深就非常低效。
 *
 * 同时处理 Windows（`D:\a\b`）与 POSIX（`/a/b`）两种形式：
 * 盘符单独成段且带尾部反斜杠（`D:\` 才是合法绝对路径）。
 */
function pathCrumbs(path: string): Crumb[] {
  if (!path) return []
  const parts = path.split(/[\\/]+/).filter(Boolean)
  if (parts.length === 0) return []

  // POSIX 根目录：/a/b 的首段是绝对路径 /a。
  const posix = path.startsWith('/')
  const crumbs: Crumb[] = []

  if (posix) {
    let acc = ''
    for (const part of parts) {
      acc += `/${part}`
      crumbs.push({ name: part, path: acc })
    }
    return crumbs
  }

  // Windows 桌面可能重定向到网络共享，\\服务器\共享名 必须作为一个完整的根。
  const unc = path.startsWith('\\\\') && parts.length >= 2
  const root = unc ? `\\\\${parts[0]}\\${parts[1]}` : parts[0]
  const rest = parts.slice(unc ? 2 : 1)
  let acc = `${root}\\`
  crumbs.push({ name: root, path: acc })
  for (const part of rest) {
    // 第一段已经带尾部反斜杠，后续拼接时去掉多余的那个。
    acc = acc.endsWith('\\') ? `${acc}${part}` : `${acc}\\${part}`
    crumbs.push({ name: part, path: acc })
  }
  return crumbs
}

/**
 * 通用目录及文件选择器。文件选择模式仅显示调用方返回的文件类型。
 *
 * 三种入口并存，按用户习惯自由切换：
 * - 面包屑：逐级回退，路径长时可读性最好；
 * - 列表：点开子目录，适合逐层浏览；
 * - 原生选择器 + 手输：直接跳到已知路径，省掉层层点击。
 *
 * 组件只管「选路径」，不判断该路径是否合法可用；
 * 校验属于调用方（例如工作目录必须是存在的绝对目录）。
 */
export default function DirectoryPicker({
  open,
  initialPath,
  title = '选择目录',
  hint,
  confirmText = '选择此目录',
  onCancel,
  onConfirm,
  confirmErrorTitle = '确认失败',
  zIndex,
  defaultAction,
  browseFiles,
}: Props) {
  const [tree, setTree] = useState<(DirTree & Partial<DirectoryFiles>) | null>(null)
  const [selectedFile, setSelectedFile] = useState<DirNode>()
  const [current, setCurrent] = useState('')
  const [manual, setManual] = useState('')
  const [loading, setLoading] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [error, setError] = useState('')
  const { message, modal } = AntApp.useApp()
  // 关闭后到达的响应不该再改状态，避免下次打开闪现旧目录。
  const aliveRef = useRef(true)
  const loadID = useRef(0)
  const fileMode = browseFiles !== undefined

  const load = useCallback(
    async (target: string | (() => Promise<string>), errorTitle = '读取目录失败') => {
      const id = ++loadID.current
      const active = () => aliveRef.current && loadID.current === id
      setLoading(true)
      setError('')
      try {
        // 路径解析和目录读取共用一次导航序号，避免慢响应覆盖之后的跳转。
        const path = typeof target === 'string' ? target : await target()
        if (!active()) return
        const next = await (browseFiles ?? backend.browseDirectories)(path)
        if (!active()) return
        setSelectedFile(undefined)
        setTree(next)
        setCurrent(next.path)
        setManual(next.path)
      } catch (err) {
        if (!active()) return
        // 失败时保留上一个成功的位置，不要把用户丢进空白弹窗。
        setError(actionError(errorTitle, err))
      } finally {
        if (active()) setLoading(false)
      }
    },
    [browseFiles],
  )

  useEffect(() => {
    aliveRef.current = open
    if (!open) return
    void load(initialPath ?? '')
  }, [open, initialPath, load])

  useEffect(() => {
    return () => {
      aliveRef.current = false
    }
  }, [])

  const pickNative = async () => {
    try {
      const path = await backend.pickDirectory()
      // 取消返回空串，属于正常操作，不提示也不改动当前目录。
      if (!path) return
      await load(path)
    } catch (err) {
      message.error(humanizeError(err, '系统选择框不可用'))
    }
  }

  const cancel = () => { if (!confirming) onCancel() }

  // 目录模式确认前校验手输路径；文件模式传回已选文件，读取由调用方负责。
  const confirm = async () => {
    if (loading || confirming) return
    const path = fileMode ? selectedFile?.path : manual.trim()
    if (!path) {
      setError(fileMode ? '请先选择一个文件' : '请先选择或输入一个目录')
      return
    }
    setConfirming(true)
    setError('')
    let verified = false
    try {
      if (fileMode) {
        verified = true
        await onConfirm(path)
        return
      }
      const next = await backend.browseDirectories(path)
      if (!aliveRef.current) return
      // 顺手把用户输入统一成后端解析后的绝对路径。
      verified = true
      await onConfirm(next.path)
    } catch (err) {
      if (!aliveRef.current) return
      setError(actionError(verified ? confirmErrorTitle : '这个目录不可用', err))
    } finally {
      setConfirming(false)
    }
  }

  // 新建文件夹：在当前目录下建，成功后直接切过去，省得用户再找一遭。
  const createFolder = () => {
    let name = ''
    modal.confirm({
      title: '在当前目录新建文件夹',
      zIndex: zIndex === undefined ? undefined : zIndex + 1,
      width: 460,
      content: (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
          <span style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            建在：{current || '（尚未读取到目录）'}
          </span>
          <Input
            autoFocus
            placeholder="文件夹名称"
            onChange={(e) => {
              name = e.target.value
            }}
          />
        </div>
      ),
      okText: '创建',
      cancelText: '取消',
      onOk: async () => {
        if (!name.trim()) {
          message.warning('文件夹名称不能为空')
          throw new Error('name required')
        }
        try {
          const created = await backend.createDirectory(current, name.trim())
          await load(created)
          message.success('已创建并切换到新目录')
        } catch (err) {
          // 失败不能关弹窗：用户要改的是名字，关掉就得重来。
          message.error(actionError('新建文件夹失败', err))
          throw err
        }
      },
    })
  }

  const goToDirectory = () => { if (manual.trim() && !confirming) void load(manual.trim()) }
  const dirs = tree?.dirs ?? []
  const files = fileMode ? tree?.files ?? [] : []

  return (
    <Modal
      open={open}
      title={title}
      onCancel={cancel}
      closable={!confirming}
      zIndex={zIndex}
      keyboard={!confirming}
      width={640}
      destroyOnClose
      footer={
        <div className="dir-picker-footer">
          {!fileMode && defaultAction && (
            <Tooltip title={defaultAction.hint}>
              <Button type="link" className="dir-picker-default" onClick={defaultAction.onClick}>
                使用默认目录
              </Button>
            </Tooltip>
          )}
          {!fileMode && <Button disabled={loading || confirming || !current} icon={<FolderAddOutlined />} onClick={createFolder}>新建文件夹</Button>}
          {!fileMode && !isWeb && <Button disabled={confirming} onClick={() => void pickNative()}>系统选择框</Button>}
          <Button disabled={confirming} onClick={cancel}>取消</Button>
          <Button type="primary" disabled={loading || (fileMode && !selectedFile)} loading={confirming} icon={<CheckOutlined />} onClick={() => void confirm()}>
            {confirmText}
          </Button>
        </div>
      }
    >
      <div className="dir-picker">
        {hint && <div className="dir-picker-hint">{hint}</div>}
        {/* 面包屑：路径长时逐级回退，比反复点「上一级」直观 */}
        <div className="dir-picker-crumbs">
          <Tooltip title="回上级">
            <button
              type="button"
              className="dir-picker-crumb-btn"
              disabled={!tree?.parent || confirming}
              onClick={() => tree?.parent && void load(tree.parent)}
            >
              <ArrowUpOutlined />
            </button>
          </Tooltip>
          <Tooltip title="用户主目录">
            <button
              disabled={confirming}
              type="button"
              className="dir-picker-crumb-btn"
              aria-label="用户主目录"
              onClick={() => void load('')}
            >
              <HomeOutlined />
            </button>
          </Tooltip>
          <Tooltip title={desktopLabel}>
            <button
              type="button"
              className="dir-picker-crumb-btn"
              aria-label={desktopLabel}
              disabled={confirming}
              onClick={() => void load(backend.desktopDirectory, `打开${desktopLabel}失败`)}
            >
              <DesktopOutlined aria-hidden="true" />
            </button>
          </Tooltip>
          <span className="dir-picker-crumb-list" title={current}>
            {pathCrumbs(current).map((crumb, index, all) => (
              <span key={crumb.path} className="dir-picker-crumb-item">
                {/* 每一级都是按钮：路径一深，逐级回退比反复点「上一级」快得多。
                    最后一段是当前目录，点它没有意义，因此只做高亮不做按钮。 */}
                {index < all.length - 1 ? (
                  <button
                    type="button"
                    className="dir-picker-crumb"
                    title={`跳到 ${crumb.path}`}
                    disabled={confirming}
                    onClick={() => void load(crumb.path)}
                  >
                    {crumb.name}
                  </button>
                ) : (
                  <span className="dir-picker-crumb current">{crumb.name}</span>
                )}
                {index < all.length - 1 ? <span className="dir-picker-sep">/</span> : null}
              </span>
            ))}
          </span>
          <Tooltip title="刷新">
            <button
              type="button"
              className="dir-picker-crumb-btn"
              disabled={confirming}
              onClick={() => void load(current)}
            >
              <ReloadOutlined />
            </button>
          </Tooltip>
        </div>

        {error ? <div className="dir-picker-error">{error}</div> : null}

        <div className="dir-picker-list">
          {loading ? (
            <div className="dir-picker-loading">
              <Spin size="small" />
            </div>
          ) : dirs.length || files.length ? (
            <>
              {dirs.map((dir) => (
                <button key={dir.path} type="button" className="dir-picker-row" title={dir.path}
                  disabled={confirming} onClick={() => void load(dir.path)}>
                  <FolderOutlined aria-hidden="true" />
                  <span className="dir-picker-name">{dir.name}</span>
                </button>
              ))}
              {files.map((file) => (
                <button key={file.path} type="button" className="dir-picker-row" title={file.path}
                  disabled={confirming} aria-pressed={file.path === selectedFile?.path}
                  onClick={() => { setSelectedFile(file); setError('') }}>
                  <FileOutlined aria-hidden="true" />
                  <span className="dir-picker-name">{file.name}</span>
                </button>
              ))}
            </>
          ) : (
            <div className="dir-picker-loading">{fileMode ? '没有子目录或可选文件' : '没有子目录'}</div>
          )}
          {tree?.truncated && <div className="dir-picker-hint">子目录过多，仅展示前 500 条</div>}
          {fileMode && tree?.filesTruncated && <div className="dir-picker-hint">匹配文件过多，仅展示前 500 条</div>}
        </div>

        <div className="dir-picker-path">
          <Input
            value={manual}
            disabled={confirming}
            onChange={(e) => setManual(e.target.value)}
            onPressEnter={() => fileMode ? goToDirectory() : void confirm()}
            placeholder="绝对路径，可直接输入"
            prefix={<FolderOutlined style={{ color: 'var(--text-muted)', fontSize: 12 }} />}
          />
          {fileMode && <Button disabled={loading || confirming || !manual.trim()} onClick={goToDirectory}>前往目录</Button>}
        </div>
      </div>
    </Modal>
  )
}
