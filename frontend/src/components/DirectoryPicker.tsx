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
  onConfirmFiles?: (paths: string[]) => void | Promise<void>
  confirmErrorTitle?: string
  zIndex?: number
  defaultAction?: { hint: string; onClick: () => void }
  /** 提供文件列表时进入文件选择模式，不调用系统选择框。 */
  browseFiles?: (path: string) => Promise<DirectoryFiles>
  /** 自定义目录浏览器；工作区移动等受限场景不应走宿主文件系统浏览器。 */
  browseDirectories?: (path: string) => Promise<DirTree>
  /** workspace 模式隐藏主目录、桌面和系统选择框，只允许调用方提供的目录范围。 */
  mode?: 'host' | 'workspace'
  /** 这些目录不能作为目标，但仍可打开以定位其中的子目录。 */
  disabledDirectory?: (path: string) => boolean
}

/** 面包屑显示名和该级目录对应的浏览路径。 */
interface Crumb {
  name: string
  path: string
}

/** 仅盘符绝对路径和 UNC 共享有 Windows 根；工作区路径由 BrowseDir 统一以 / 分隔。 */
function pathCrumbs(path: string): Crumb[] {
  const unc = /^\\\\[^\\/]+[\\/]+[^\\/]+/.test(path)
  if (!unc && !/^[a-z]:[\\/]/i.test(path)) {
    // 直接取原路径的前缀，保留 POSIX 开头的 /，不给相对路径补根或尾部分隔符。
    return Array.from(path.matchAll(/[^/]+/g), part => ({
      name: part[0], path: path.slice(0, part.index + part[0].length),
    }))
  }

  // Windows 桌面可能重定向到网络共享，\\服务器\共享名 必须作为一个完整的根。
  const parts = path.split(/[\\/]+/).filter(Boolean)
  const root = unc ? `\\\\${parts[0]}\\${parts[1]}` : parts[0]
  const rest = parts.slice(unc ? 2 : 1)
  let acc = `${root}\\`
  const crumbs: Crumb[] = [{ name: root, path: acc }]
  for (const part of rest) {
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
  onConfirmFiles,
  confirmErrorTitle = '确认失败',
  zIndex,
  defaultAction,
  browseFiles,
  browseDirectories,
  mode = 'host',
  disabledDirectory,
}: Props) {
  const [tree, setTree] = useState<(DirTree & Partial<DirectoryFiles>) | null>(null)
  const [selectedFile, setSelectedFile] = useState<DirNode>()
  const [pickedPaths, setPickedPaths] = useState<string[]>([])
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
  const workspaceMode = mode === 'workspace'
  const destinationDisabled = Boolean(disabledDirectory?.(manual.trim()))
  const browseDirectory = browseDirectories ?? backend.browseDirectories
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
        const next = await (browseFiles ?? browseDirectory)(path)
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
    [browseFiles, browseDirectory],
  )

  useEffect(() => {
    aliveRef.current = open
    if (!open) return
    setPickedPaths([])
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
    const path = fileMode ? (onConfirmFiles ? pickedPaths[0] : selectedFile?.path) : manual.trim()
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
        if (onConfirmFiles) await onConfirmFiles(pickedPaths)
        else await onConfirm(path)
        return
      }
      const next = await browseDirectory(path)
      if (!aliveRef.current) return
      if (disabledDirectory?.(next.path)) {
        setError('不能将项目移动到自身或其子目录，请选择其他文件夹')
        return
      }
      // 顺手把用户输入统一成浏览器返回的规范路径。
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
          {!fileMode && !workspaceMode && defaultAction && (
            <Tooltip title={defaultAction.hint}>
              <Button type="link" className="dir-picker-default" onClick={defaultAction.onClick}>
                使用默认目录
              </Button>
            </Tooltip>
          )}
          {!fileMode && !workspaceMode && <Button disabled={loading || confirming || !current} icon={<FolderAddOutlined />} onClick={createFolder}>新建文件夹</Button>}
          {!fileMode && !workspaceMode && !isWeb && <Button disabled={confirming} onClick={() => void pickNative()}>系统选择框</Button>}
          <Button disabled={confirming} onClick={cancel}>取消</Button>
          <Button type="primary" disabled={loading || destinationDisabled || (fileMode && (onConfirmFiles ? !pickedPaths.length : !selectedFile))} loading={confirming} icon={<CheckOutlined />} onClick={() => void confirm()}>
            {confirmText}{onConfirmFiles && pickedPaths.length > 0 ? ` (${pickedPaths.length})` : ''}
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
          {!workspaceMode && (
            <>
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
            </>
          )}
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
              {dirs.map((dir) => {
                const disabled = Boolean(disabledDirectory?.(dir.path))
                return (
                  <button key={dir.path} type="button" className={`dir-picker-row${disabled ? ' target-disabled' : ''}`}
                    title={disabled ? `${dir.path}（不能作为移动目标，但可打开）` : dir.path}
                    aria-label={disabled ? `${dir.name}，不可作为移动目标，可打开查看子目录` : undefined}
                    data-target-disabled={disabled || undefined}
                    disabled={confirming} onClick={() => void load(dir.path)}>
                    <FolderOutlined aria-hidden="true" />
                    <span className="dir-picker-name">{dir.name}</span>
                    {disabled && <small className="dir-picker-target-note">不可选</small>}
                  </button>
                )
              })}
              {files.map((file) => (
                <button key={file.path} type="button" className="dir-picker-row" title={file.path}
                  disabled={confirming} aria-pressed={onConfirmFiles ? pickedPaths.includes(file.path) : file.path === selectedFile?.path}
                  onClick={() => {
                    if (onConfirmFiles) setPickedPaths(prev => prev.includes(file.path) ? prev.filter(p => p !== file.path) : [...prev, file.path])
                    else setSelectedFile(file)
                    setError('')
                  }}>
                  {onConfirmFiles && pickedPaths.includes(file.path) ? <CheckOutlined /> : <FileOutlined aria-hidden="true" />}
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
            onChange={(e) => { setManual(e.target.value); setError('') }}
            onPressEnter={() => fileMode ? goToDirectory() : void confirm()}
            placeholder={workspaceMode ? '工作区内相对路径，可直接输入' : '绝对路径，可直接输入'}
            prefix={<FolderOutlined style={{ color: 'var(--text-muted)', fontSize: 12 }} />}
          />
          {fileMode && <Button disabled={loading || confirming || !manual.trim()} onClick={goToDirectory}>前往目录</Button>}
        </div>
      </div>
    </Modal>
  )
}
