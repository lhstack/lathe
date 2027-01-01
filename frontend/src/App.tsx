import { wheelScroll } from './lib/wheelScroll'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Button, Drawer, Input, Spin, Tooltip } from 'antd'
import {
  ApiOutlined,
  AppstoreOutlined,
  InboxOutlined,
  BarChartOutlined,
  CaretDownOutlined,
  CaretRightOutlined,
  CheckOutlined,
  CheckSquareOutlined,
  ClockCircleOutlined,
  CloseOutlined,
  DatabaseOutlined,
  FileTextOutlined,
  DeleteOutlined,
  EditOutlined,
  FolderOutlined,
  InfoCircleOutlined,
  MenuOutlined,
  MessageOutlined,
  RadarChartOutlined,
  PlusOutlined,
  PushpinFilled,
  PushpinOutlined,
  ReadOutlined,
  SearchOutlined,
  SettingOutlined,
  ToolOutlined,
  CodeOutlined,
  FolderOpenOutlined,
} from '@ant-design/icons'
import { backend, type MessageHit, type NativeTool, type ProviderView, type RuntimeInfo, type Session } from './api/backend'
import ChatPanel from './pages/ChatPanel'
import ControlCenter from './control/ControlCenter'
import TerminalPanel from './components/TerminalPanel'
import TasksPanel from './pages/TasksPanel'
import ProvidersPage from './pages/ProvidersPage'
import ModelCatalogPage from './pages/ModelCatalogPage'
import PromptsPage from './pages/PromptsPage'
import SchedulePage from './pages/SchedulePage'
import MCPServersPage from './pages/MCPServersPage'
import SkillsPage from './pages/SkillsPage'
import MCPServersPanel from './pages/MCPServersPanel'
import SkillsPanel from './pages/SkillsPanel'
import UsagePanel from './pages/UsagePanel'
import SettingsPage from './pages/SettingsPage'
import FileSystemPage from './pages/FileSystemPage'
import { DownloadProvider } from './components/DownloadProvider'
import ContextPanel from './components/ContextPanel'
import { useCommands } from './pages/useCommands'
import SessionConfigPanel from './components/SessionConfigPanel'
import DirectoryPicker from './components/DirectoryPicker'
import CommandPalette from './components/CommandPalette'
import { approvalLabel } from './components/labels'
import { actionError, humanizeError } from './lib/errors'
import { loadProjects, mergeSessions, setProjectVisible, type SidebarProjects } from './lib/sidebarProjects'
import {
  formatRelativeTime,
  formatTokens,
  VIEW_LABELS,
  type ChatContextState,
  type ViewKey,
} from './types/chat'
import { EVENT_DONE, EVENT_QUEUED, EVENT_TASK, EVENT_USER, onEvent, type DonePayload, type QueuedPayload, type TaskPayload, type UserPayload } from './api/events'

/** 左侧图标轨道的入口，顺序即视觉顺序。 */
const NAV_ITEMS: { key: ViewKey; icon: React.ReactNode }[] = [
  { key: 'control', icon: <RadarChartOutlined /> },
  { key: 'chat', icon: <MessageOutlined /> },
  { key: 'providers', icon: <ApiOutlined /> },
  { key: 'model-catalog', icon: <DatabaseOutlined /> },
  { key: 'prompts', icon: <FileTextOutlined /> },
  { key: 'mcp', icon: <ToolOutlined /> },
  { key: 'skills', icon: <ReadOutlined /> },
  { key: 'tasks', icon: <CheckSquareOutlined /> },
  { key: 'schedules', icon: <ClockCircleOutlined /> },
  { key: 'usage', icon: <BarChartOutlined /> },
  { key: 'terminal', icon: <CodeOutlined /> },
  { key: 'files', icon: <FolderOpenOutlined /> },
  { key: 'settings', icon: <SettingOutlined /> },
]

const PHONE_TABS: ViewKey[] = ['control', 'chat', 'tasks', 'files', 'settings']
const desktopViewport = window.matchMedia('(min-width: 1024px)')
const tabletViewport = window.matchMedia('(min-width: 768px)')

function viewportLayout() {
  if (desktopViewport.matches) return 'desktop'
  return tabletViewport.matches ? 'tablet' : 'phone'
}

/** 只在这些视图下展示右侧上下文面板。 */
const CONTEXT_VIEWS: ViewKey[] = ['chat']

/**
 * 只在这些视图下展示第二列会话列表。
 *
 * 第二列装的始终是会话（新建、搜索、会话行），其余视图的主区已经自带内容面板，
 * 留着会话列既占宽度又与页头标题矛盾。
 */
const SIDEBAR_VIEWS: ViewKey[] = ['chat']

/** 空上下文：没有会话时右侧面板与状态条都按空值渲染。 */
const EMPTY_CONTEXT: ChatContextState = {
  todos: [],
  running: false,
  promptTokens: 0,
  completionTokens: 0,
  contextUsed: 0,
}

/** 侧栏折叠偏好的存储键。 */
const COLLAPSED_DIRS_KEY = 'lathe.collapsed-workdirs'

/** 右侧上下文面板的展开偏好：默认收起，避免挤占对话宽度。 */
const CONTEXT_OPEN_KEY = 'lathe.context-open'

/** 每个目录组默认最多展示的会话数，超出后展开。 */
const SESSIONS_PER_GROUP = 5

/** 读取折叠偏好；格式不对或读失败时当作全部展开。 */
function loadCollapsedDirs(): string[] {
  try {
    const raw = window.localStorage.getItem(COLLAPSED_DIRS_KEY)
    if (!raw) return []
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    return parsed.filter((item): item is string => typeof item === 'string')
  } catch {
    // 本地偏好只是体验优化，读不出来就按默认展开，不影响会话数据。
    return []
  }
}

/** 写入折叠偏好；写失败（如禁用存储）不影响本次操作。 */
function saveCollapsedDirs(dirs: string[]): void {
  try {
    window.localStorage.setItem(COLLAPSED_DIRS_KEY, JSON.stringify(dirs))
  } catch {
    // 同上：存储不可用只是丢了偏好，不应当成业务错误。
  }
}

/** 读取右栏展开偏好；默认收起。 */
function loadContextOpen(): boolean {
  try {
    return window.localStorage.getItem(CONTEXT_OPEN_KEY) === '1'
  } catch {
    return false
  }
}

/** 写入右栏展开偏好。 */
function saveContextOpen(open: boolean): void {
  try {
    window.localStorage.setItem(CONTEXT_OPEN_KEY, open ? '1' : '0')
  } catch {
    // 存储不可用只丢偏好。
  }
}

export default function App() {
  return <DownloadProvider><AppShell /></DownloadProvider>
}

function AppShell() {
  const [view, setView] = useState<ViewKey>('control')
  // 保存期间也按会话隔离，立即发送或切换面板时仍用刚选的值。
  const [pendingTools, setPendingTools] = useState<Record<string, NativeTool[]>>({})
  const [sessions, setSessions] = useState<Session[]>([])
  const [projects, setProjects] = useState<SidebarProjects>({ dirs: [], removed: [] })
  const projectKey = useRef('')
  const listRequest = useRef(0)
  const runtimeRequest = useRef(0)
  const selection = useRef(0)
  const creating = useRef(false)
  const [creatingDir, setCreatingDir] = useState<string | null>(null)
  const [providers, setProviders] = useState<ProviderView[]>([])
  const providersRequest = useRef(0)
  const [activeId, setActiveId] = useState('')
  const liveStatus = useRef(new Map<string, { request: number; running: boolean; revision: number }>())
  const savedTools = useRef(new Map<string, { request: number; patch: Pick<Session, 'webSearch' | 'enabledNativeTools'> }>())
  const [lastRead, setLastRead] = useState<Record<string, number>>(() => {
    try { return JSON.parse(localStorage.getItem('lathe.session-read') || '{}') as Record<string, number> }
    catch { return {} }
  })
  const [bootstrapping, setBootstrapping] = useState(true)
  const [query, setQuery] = useState('')
  const [renamingId, setRenamingId] = useState('')
  const [renameDraft, setRenameDraft] = useState('')
  const [showArchived, setShowArchived] = useState(false)
  const [context, setContext] = useState<ChatContextState>(EMPTY_CONTEXT)
  const [runtime, setRuntime] = useState<RuntimeInfo | null>(null)
  const [hits, setHits] = useState<MessageHit[]>([])
  const [paletteOpen, setPaletteOpen] = useState(false)
  // 项目级 MCP / 技能抽屉：直接记目标目录，不依赖「当前选中会话」。
  const [projectPanel, setProjectPanel] = useState<{
    workDir: string
    kind: 'mcp' | 'skills'
  } | null>(null)
  const [defaultDir, setDefaultDir] = useState('')
  const [newSessionPickerOpen, setNewSessionPickerOpen] = useState(false)
  // 审批记录与右侧面板的刷新信号。
  const [refreshKey, setRefreshKey] = useState(0)
  // 侧栏工作目录组的折叠状态，按目录路径存进本地偏好。
  const [collapsedDirs, setCollapsedDirs] = useState<string[]>(() => loadCollapsedDirs())
  // 已展开全部会话的目录组；不进本地偏好，刷新后回到默认折叠。
  const [expandedDirs, setExpandedDirs] = useState<string[]>([])
  // 右侧面板默认收起：只留一条窄栏，把宽度让给对话。
  const [contextOpen, setContextOpen] = useState(() => loadContextOpen())
  // 抽屉只在当前视口有效，不覆盖桌面的右栏展开偏好。
  const [layout, setLayout] = useState(viewportLayout)
  const [drawer, setDrawer] = useState<'sessions' | 'context' | 'more' | null>(null)
  const compact = layout !== 'desktop'
  const phone = layout === 'phone'
  const sidebarWheel = useRef<ReturnType<typeof wheelScroll> | null>(null)
  const attachSidebar = useCallback((el: HTMLDivElement | null) => {
    sidebarWheel.current?.dispose()
    sidebarWheel.current = el ? wheelScroll(el, () => true) : null
  }, [])
  const searchRef = useRef<HTMLInputElement | null>(null)
  const { message, modal } = AntApp.useApp()

  // visualViewport 在 H5 软键盘弹出时提供实际可见高度，避免 composer 被键盘盖住。
  useEffect(() => {
    const viewport = window.visualViewport
    const syncViewport = () => {
      const height = viewport?.height || window.innerHeight
      document.documentElement.style.setProperty('--app-viewport-height', `${Math.round(height)}px`)
    }
    syncViewport()
    window.addEventListener('resize', syncViewport)
    window.addEventListener('orientationchange', syncViewport)
    viewport?.addEventListener('resize', syncViewport)
    return () => {
      window.removeEventListener('resize', syncViewport)
      window.removeEventListener('orientationchange', syncViewport)
      viewport?.removeEventListener('resize', syncViewport)
      document.documentElement.style.removeProperty('--app-viewport-height')
    }
  }, [])

  useEffect(() => {
    const update = () => {
      setLayout(viewportLayout())
      setDrawer(null)
    }
    desktopViewport.addEventListener('change', update)
    tabletViewport.addEventListener('change', update)
    return () => {
      desktopViewport.removeEventListener('change', update)
      tabletViewport.removeEventListener('change', update)
    }
  }, [])

  useEffect(() => {
    setDrawer(null)
  }, [view])

  useEffect(() => {
    if (!projectKey.current) return
    try {
      localStorage.setItem(projectKey.current, JSON.stringify(projects))
    } catch (err) {
      message.warning(actionError('项目列表只在本次运行中生效，保存失败', err))
    }
  }, [projects, message])

  // 拉取会话列表；失败时返回 null 并提示，调用方可据此跳过后续动作。
  const refreshSessions = useCallback(async (): Promise<Session[] | null> => {
    const request = ++listRequest.current
    try {
      const list = await backend.listSessions()
      if (request !== listRequest.current) return null
      setProjects((prev) => mergeSessions(prev, list))
      // 保护请求发出后刚保存的开关和实时运行状态，标题、未读仍接受刷新。
      setSessions(list.map((session) => {
        const saved = savedTools.current.get(session.id)
        const status = liveStatus.current.get(session.id)
        if (saved && saved.request < request) savedTools.current.delete(session.id)
        return {
          ...session,
          ...(saved && saved.request >= request ? saved.patch : {}),
          running: status && status.request >= request ? status.running : session.running,
        }
      }))
      setActiveId((current) =>
        list.some((s) => s.id === current) ? current : (list[0]?.id ?? ''),
      )
      return list
    } catch (err) {
      if (request !== listRequest.current) return null
      message.error(actionError('加载会话失败', err))
      return null
    }
  }, [message])

  // ChatPanel 只在当前会话挂载。切换到别的会话后，后台会话的 agent:done
  // 仍然必须由 App 层接收，否则侧栏只能等用户再次点击会话时才刷新。
  useEffect(() => {
    const updateRunning = (id: string, running: boolean, revision?: number) => {
      const last = liveStatus.current.get(id)?.revision ?? -1
      if (revision != null && revision < last) return
      liveStatus.current.set(id, { request: listRequest.current, running, revision: revision ?? last })
      setSessions((prev) => prev.map((s) => s.id === id && s.running !== running ? { ...s, running } : s))
    }
    const offUser = onEvent<UserPayload>(EVENT_USER, (payload) => updateRunning(payload.sessionId, true))
    const offTask = onEvent<TaskPayload>(EVENT_TASK, (payload) => updateRunning(payload.sessionId, true))
    const offQueued = onEvent<QueuedPayload>(EVENT_QUEUED, (payload) => {
      if (payload.running != null) updateRunning(payload.sessionId, payload.running, payload.queueRevision)
    })
    const offDone = onEvent<DonePayload>(EVENT_DONE, (payload) => {
      if (!payload?.sessionId) return
      updateRunning(payload.sessionId, Boolean(payload.more), payload.queueRevision)
      void refreshSessions()
    })
    return () => { offUser(); offTask(); offQueued(); offDone() }
  }, [refreshSessions])

  const refreshProviders = useCallback(async () => {
    const request = ++providersRequest.current
    try {
      const list = await backend.listProviders()
      if (request === providersRequest.current) setProviders(list)
    } catch (err) {
      if (request !== providersRequest.current) return
      message.error(actionError('加载供应商失败', err))
    }
  }, [message])

  /** 重新读取运行期生效参数：工作目录、AGENTS.md 注入与压缩阈值。 */
  const refreshRuntime = useCallback(async (sessionId: string) => {
    const request = ++runtimeRequest.current
    try {
      const info = await backend.runtimeInfo(sessionId)
      if (request === runtimeRequest.current) setRuntime({ ...info, sessionId })
    } catch (err) {
      if (request !== runtimeRequest.current) return
      message.error(actionError('读取运行状态失败', err))
    }
  }, [message])

  // 供应商视图中已包含各模型的可选推理级别。
  useEffect(() => {
    let cancelled = false
    const bootstrap = async () => {
      try {
        const [providersData, sessionsData, info] = await Promise.all([
          backend.listProviders(),
          backend.listSessions(),
          backend.runtimeInfo(''),
        ])
        if (cancelled) return
        setProviders(providersData)
        projectKey.current = `lathe.sidebar-projects:${info.dataDir}`
        let saved: SidebarProjects = { dirs: [], removed: [] }
        try {
          saved = loadProjects(projectKey.current)
        } catch (err) {
          message.warning(actionError('无法恢复项目列表，已根据现有会话重新分组', err))
        }
        setProjects(mergeSessions(saved, sessionsData))
        setSessions(sessionsData)
        setRuntime(info)
        setActiveId(sessionsData[0]?.id ?? '')
      } catch (err) {
        if (!cancelled) message.error(actionError('初始化失败', err))
      } finally {
        if (!cancelled) setBootstrapping(false)
      }
    }
    void bootstrap()
    return () => {
      cancelled = true
    }
  }, [message])

  // 会话切换、审批完成或设置保存后重新读取生效参数。
  useEffect(() => {
    if (bootstrapping) return
    void refreshRuntime(activeId)
  }, [activeId, refreshKey, bootstrapping, refreshRuntime])

  // 关键词达到 2 个字符后检索正文：标题过滤在本地完成，正文命中需要后端查询。
  useEffect(() => {
    const keyword = query.trim()
    if (keyword.length < 2) {
      setHits([])
      return
    }
    let cancelled = false
    const timer = window.setTimeout(() => {
      void backend
        .searchMessages(keyword, 20)
        .then((list) => {
          if (!cancelled) setHits(list)
        })
        .catch(() => {
          if (!cancelled) setHits([])
        })
    }, 250)
    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [query])

  // Ctrl+K / Cmd+K 唤起命令面板，Ctrl+N 新建对话。
  useEffect(() => {
    const handler = (event: KeyboardEvent) => {
      const meta = event.ctrlKey || event.metaKey
      if (meta && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        setPaletteOpen((prev) => !prev)
      }
    }
    window.addEventListener('keydown', handler)
    return () => window.removeEventListener('keydown', handler)
  }, [])

  const activeSession = sessions.find((s) => s.id === activeId) ?? null
  const commands = useCommands(activeSession?.id ?? '')
  const workDir = activeSession?.workDir || runtime?.workDir || ''

  useEffect(() => {
    if (!newSessionPickerOpen) return
    let cancelled = false
    setDefaultDir('')
    backend.workDir().then((dir) => {
      if (!cancelled) setDefaultDir(dir)
    }).catch((err) => {
      if (!cancelled) message.warning(actionError('读取默认目录失败', err))
    })
    return () => { cancelled = true }
  }, [newSessionPickerOpen, message])

  const handleCreate = useCallback(
    async (dir?: string) => {
      // 无参数打开选择器，空串表示用户明确选择了默认目录。
      if (dir === undefined) {
        setNewSessionPickerOpen(true)
        return
      }
      if (creating.current) return
      creating.current = true
      setCreatingDir(dir)
      const intent = ++selection.current
      try {
        const session = await backend.createSession('新对话', dir)
        // 旧的列表请求可能在创建后才返回，不能让它把刚建的会话和选中态覆盖掉。
        ++listRequest.current
        setSessions((prev) => [session, ...prev.filter((item) => item.id !== session.id)])
        if (!session.useDefaultDir && session.workDir) {
          setProjects((prev) => setProjectVisible(prev, session.workDir, true))
          setCollapsedDirs((prev) => {
            const next = prev.filter((path) => path !== session.workDir)
            saveCollapsedDirs(next)
            return next
          })
        }
        if (selection.current === intent) {
          setQuery('')
          setHits([])
          setActiveId(session.id)
          setDrawer(null)
          setView('chat')
          setRefreshKey((prev) => prev + 1)
          requestAnimationFrame(() => document.querySelector('.sidebar .session-row.active')?.scrollIntoView({ block: 'nearest' }))
        }
      } catch (err) {
        message.warning(humanizeError(err, '创建会话失败'))
        // 没有供应商/模型时后端会拒绝建会话，只有这种情况才引导去供应商页。
        // 若已配好供应商，失败就是其他原因，不能把用户甩到无关页面。
        if (providers.length === 0) setView('providers')
      } finally {
        creating.current = false
        setCreatingDir(null)
      }
    },
    [message, providers.length],
  )

  const handleDelete = useCallback(
    (session: Session) => {
      modal.confirm({
        title: `删除会话「${session.title || '未命名'}」？`,
        content: '该会话的消息记录与审批记录会一并删除，无法恢复。',
        okText: '删除',
        okButtonProps: { danger: true },
        cancelText: '取消',
        onOk: async () => {
          try {
            await backend.deleteSession(session.id)
            ++listRequest.current
            setSessions((prev) => prev.filter((item) => item.id !== session.id))
            setHits((prev) => prev.filter((hit) => hit.sessionId !== session.id))
            setActiveId((id) => {
              if (id !== session.id) return id
              const remaining = sessions.filter((item) => item.id !== id && !item.archived)
              return remaining.find((item) => item.workDir === session.workDir)?.id ?? remaining[0]?.id ?? ''
            })
            setRefreshKey((prev) => prev + 1)
            message.success('已删除')
          } catch (err) {
            message.error(actionError('删除失败', err))
          }
        },
      })
    },
    [message, modal, sessions],
  )

  function removeProject(group: WorkDirGroup) {
    const hasSessions = sessions.some((item) => !item.useDefaultDir && item.workDir === group.key)
    modal.confirm({
      title: `删除项目「${group.label}」？`,
      content: (
        <>
          <p style={{ overflowWrap: 'anywhere' }}>{group.key}</p>
          仅从侧栏移除，磁盘上的文件和目录都会保留。
          {hasSessions && '现有对话会保留在「其他会话」、置顶或归档中。'}
        </>
      ),
      okText: '删除项目',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: () => {
        setProjects((prev) => setProjectVisible(prev, group.key, false))
        setExpandedDirs((prev) => prev.filter((dir) => dir !== group.key))
        if (collapsedDirs.includes(group.key)) toggleDirGroup(group.key)
      },
    })
  }

  /** 进入重命名态，预填当前标题。 */
  const startRename = (session: Session) => {
    setRenamingId(session.id)
    setRenameDraft(session.title || '')
  }

  /** 提交重命名；空标题视为放弃，不做静默改名。 */
  const commitRename = async () => {
    const id = renamingId
    const title = renameDraft.trim()
    setRenamingId('')
    if (!id || !title) return
    try {
      await backend.renameSession(id, title)
      setSessions((prev) => prev.map((s) => (s.id === id ? { ...s, title } : s)))
    } catch (err) {
      message.error(actionError('重命名失败', err))
    }
  }

  const togglePinned = async (session: Session) => {
    try {
      await backend.setSessionPinned(session.id, !session.pinned)
      await refreshSessions()
    } catch (err) {
      message.error(actionError('置顶失败', err))
    }
  }

  const toggleArchived = async (session: Session) => {
    try {
      await backend.setSessionArchived(session.id, !session.archived)
      await refreshSessions()
      message.success(session.archived ? '已取消归档' : '已归档')
    } catch (err) {
      message.error(actionError('归档失败', err))
    }
  }

  const markSessionRead = useCallback((sessionId: string) => {
    if (!sessionId) return
    const readAt = Date.now()
    setLastRead((prev) => {
      const next = { ...prev, [sessionId]: readAt }
      try { localStorage.setItem('lathe.session-read', JSON.stringify(next)) } catch { /* 可忽略的本地状态 */ }
      return next
    })
  }, [])

  const handleChatContext = useCallback((state: ChatContextState) => {
    setContext(state)
    if (!state.running && activeId) markSessionRead(activeId)
  }, [activeId, markSessionRead])

  const handleSelectSession = useCallback(
    async (sessionId: string) => {
      const intent = ++selection.current
      setDrawer(null)
      setView('chat')
      setRefreshKey((prev) => prev + 1)
      // 普通导航立即切换。新分支或搜索命中可能还不在本地列表，单独按 id 读取，
      // 只有下一次导航才能废弃这次选择。
      if (!sessions.some((s) => s.id === sessionId)) {
        try {
          const target = await backend.getSession(sessionId)
          if (intent !== selection.current) return
          if (target.id !== sessionId) throw new Error('会话不存在')
          ++listRequest.current
          setSessions((prev) => [target, ...prev.filter((s) => s.id !== sessionId)])
          setProjects((prev) => mergeSessions(prev, [target]))
        } catch (err) {
          if (intent === selection.current) message.warning(actionError('打开会话失败', err))
          return
        }
      }
      markSessionRead(sessionId)
      setActiveId(sessionId)
    },
    [sessions, message, markSessionRead],
  )

  // 列表已由 App 的全局 done 订阅刷新，当前面板只需更新右栏。
  const handleFinished = useCallback(() => {
    setRefreshKey((prev) => prev + 1)
  }, [])

  const handleNativeToolsChange = async (session: Session, tools: NativeTool[]) => {
    const { id } = session
    const legacy = session.enabledNativeTools == null && !tools.includes('read_url')
    const patch = { webSearch: tools.includes('web_search'), enabledNativeTools: legacy ? undefined : tools }
    setPendingTools((prev) => ({ ...prev, [id]: tools }))
    try {
      if (legacy) await backend.setSessionWebSearch(id, patch.webSearch)
      else await backend.setSessionNativeTools(id, tools)
      savedTools.current.set(id, { request: listRequest.current, patch })
      setSessions((prev) => prev.map((s) => s.id === id ? { ...s, ...patch } : s))
    } catch (err) {
      message.error(actionError(legacy ? '保存联网搜索设置失败' : '保存联网工具设置失败', err))
    } finally {
      setPendingTools((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
    }
  }

  const handleSessionChanged = useCallback(() => {
    void refreshSessions()
    setRefreshKey((prev) => prev + 1)
  }, [refreshSessions])

  /** 切换工作目录组的折叠状态，并落盘到本地偏好。 */
  const toggleDirGroup = (key: string) => {
    setCollapsedDirs((prev) => {
      const next = prev.includes(key)
        ? prev.filter((item) => item !== key)
        : [...prev, key]
      saveCollapsedDirs(next)
      return next
    })
  }

  /** 展开某个目录组被折起的其余会话。 */
  const expandDirGroup = (key: string) => {
    setExpandedDirs((prev) => (prev.includes(key) ? prev : [...prev, key]))
  }

  /** 置顶会话单独成组，其余按工作目录分组；归档会话默认折叠。 */
  const { pinned, workDirGroups, other, archived } = useMemo(() => {
    const keyword = query.trim().toLowerCase()
    const visible = sessions.filter(
      (s) => !keyword || (s.title || '未命名').toLowerCase().includes(keyword),
    )
    const pinnedList = visible.filter((s) => s.pinned && !s.archived)
    const archivedList = visible.filter((s) => s.archived)
    const ordinary = visible.filter((s) => !s.pinned && !s.archived)
    const removed = new Set(projects.removed)
    const isOther = (s: Session) => s.useDefaultDir || removed.has(s.workDir)
    return {
      pinned: pinnedList,
      archived: archivedList,
      other: ordinary.filter(isOther),
      workDirGroups: groupByWorkDir(
        ordinary.filter((s) => !isOther(s)),
        keyword ? [] : projects.dirs,
      ),
    }
  }, [projects, sessions, query])

  const currentModel = useMemo(() => {
    if (!activeSession) return ''
    const provider = providers.find((p) => p.id === activeSession.providerId)
    const model = provider?.models?.find((m) => m.id === activeSession.modelId)
    return model?.label || model?.name || ''
  }, [activeSession, providers])

  const showContext = CONTEXT_VIEWS.includes(view)
  const contextExpanded = compact ? drawer === 'context' : contextOpen
  const closeDrawer = () => setDrawer(null)
  const toggleContextOpen = () => {
    if (compact) return closeDrawer()
    setContextOpen(!contextOpen)
    saveContextOpen(!contextOpen)
  }

  const totalTokens = context.promptTokens + context.completionTokens
  // 会话列只在对话视图出现，其余视图为全宽主区。
  const showSidebar = SIDEBAR_VIEWS.includes(view)

  if (bootstrapping) {
    return (
      <div className="app-shell boot-screen">
        <Spin />
      </div>
    )
  }

  /** 渲染单条会话行，置顶/归档状态影响图标而非布局。 */
  const renderSessionRow = (session: Session) => {
    const active = session.id === activeId && view === 'chat'
    if (session.id === renamingId) {
      return (
        <div key={session.id} className="session-row active">
          <input
            className="session-rename"
            autoFocus
            value={renameDraft}
            onChange={(e) => setRenameDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') void commitRename()
              if (e.key === 'Escape') setRenamingId('')
            }}
            onBlur={() => void commitRename()}
          />
          <button
            type="button"
            className="icon-btn"
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => void commitRename()}
          >
            <CheckOutlined />
          </button>
          <button
            type="button"
            className="icon-btn"
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => setRenamingId('')}
          >
            <CloseOutlined />
          </button>
        </div>
      )
    }
    return (
      <div
        key={session.id}
        className={`session-row${active ? ' active' : ''}${session.archived ? ' archived' : ''}`}
        onClick={() => handleSelectSession(session.id)}
        onDoubleClick={() => startRename(session)}
      >
        {(() => {
          const status = (active ? context.running : session.running) ? 'running' : session.lastReplyAt > 0 && session.lastReplyAt > (lastRead[session.id] ?? 0) ? 'unread' : 'idle'
          return <span className={`session-state ${status}`} title={status === 'running' ? '进行中' : status === 'unread' ? '已完成（未读）' : '空闲中（已读或无消息）'}>{status === 'running' ? '进行中' : status === 'unread' ? '未读' : '空闲'}</span>
        })()}
        <span className="session-row-title" title={session.title || '未命名'}>
          {session.pinned ? (
            <PushpinFilled style={{ fontSize: 10, marginRight: 5, color: 'var(--accent)' }} />
          ) : null}
          {session.title || '未命名'}
        </span>
        <span className="session-row-time">{formatRelativeTime(session.createdAt)}</span>
        <span className="session-row-actions">
          <Tooltip title={session.pinned ? '取消置顶' : '置顶'}>
            <button
              type="button"
              className="icon-btn"
              onClick={(e) => {
                e.stopPropagation()
                void togglePinned(session)
              }}
            >
              {session.pinned ? <PushpinFilled /> : <PushpinOutlined />}
            </button>
          </Tooltip>
          <Tooltip title={session.archived ? '取消归档' : '归档'}>
            <button
              type="button"
              className="icon-btn"
              onClick={(e) => {
                e.stopPropagation()
                void toggleArchived(session)
              }}
            >
              <InboxOutlined />
            </button>
          </Tooltip>
          <Tooltip title="重命名">
            <button
              type="button"
              className="icon-btn"
              onClick={(e) => {
                e.stopPropagation()
                startRename(session)
              }}
            >
              <EditOutlined />
            </button>
          </Tooltip>
          <Tooltip title="删除">
            <button
              type="button"
              className="icon-btn danger"
              onClick={(e) => {
                e.stopPropagation()
                handleDelete(session)
              }}
            >
              <DeleteOutlined />
            </button>
          </Tooltip>
        </span>
      </div>
    )
  }

  const sidebar = showSidebar ? (
      <aside className="sidebar">
        <div className="sidebar-head">
          <div className="sidebar-title">
            {VIEW_LABELS.chat}
          </div>
          <Button
            type="primary"
            block
            disabled={creatingDir !== null}
            icon={<PlusOutlined />}
            onClick={() => void handleCreate()}
            style={{ height: 32 }}
          >
            新建对话
          </Button>
          <Input
            ref={(node) => {
              searchRef.current = node?.input ?? null
            }}
            allowClear
            size="small"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索标题与正文（Ctrl+K 全局搜索）"
            prefix={<SearchOutlined style={{ color: 'var(--text-muted)', fontSize: 12 }} />}
            style={{ background: 'var(--bg-input)' }}
          />
        </div>

        <div className="sidebar-body" ref={attachSidebar}>
          {!pinned.length && !workDirGroups.length && !archived.length && !other.length && !hits.length ? (
            <div className="sidebar-empty">
              {query ? '没有匹配的会话' : '还没有会话，点上方新建'}
            </div>
          ) : null}

          {/* 正文命中：标题不匹配但内容命中的会话也能从搜索里找到 */}
          {hits.length > 0 ? (
            <div>
              <div className="session-group-label">正文命中 ({hits.length})</div>
              {hits.map((hit) => (
                <button
                  key={hit.messageId}
                  type="button"
                  className="session-row hit-row"
                  title={hit.snippet}
                  onClick={() => handleSelectSession(hit.sessionId)}
                >
                  <span className="session-row-title">
                    {hit.sessionTitle || '未命名'}
                    <span className="hit-role">{hit.role === 'task' ? '任务通知' : hit.role === 'user' ? '我' : '助手'}</span>
                  </span>
                  <span className="hit-snippet">{hit.snippet}</span>
                </button>
              ))}
            </div>
          ) : null}

          {pinned.length > 0 ? (
            <div>
              <div className="session-group-label">置顶</div>
              {pinned.map(renderSessionRow)}
            </div>
          ) : null}

          {workDirGroups.map((group) => {
            const collapsed = collapsedDirs.includes(group.key)
            const expanded = expandedDirs.includes(group.key)
            const shown = expanded ? group.items : group.items.slice(0, SESSIONS_PER_GROUP)
            const hidden = group.items.length - shown.length
            return (
              <div key={group.key} className="dir-group">
                <div className="dir-group-head">
                  <button
                    type="button"
                    className="dir-group-toggle"
                    title={group.key || '创建时未指定目录的会话'}
                    onClick={() => toggleDirGroup(group.key)}
                  >
                    {collapsed ? (
                      <CaretRightOutlined style={{ fontSize: 10 }} />
                    ) : (
                      <CaretDownOutlined style={{ fontSize: 10 }} />
                    )}
                    <FolderOutlined style={{ fontSize: 11 }} />
                    <span className="dir-group-name">{group.label}</span>
                    <span className="dir-group-count">{group.items.length}</span>
                  </button>
                  {group.key ? (
                    <>
                      <Tooltip title="这个项目的 MCP 服务器">
                        <button
                          type="button"
                          className="icon-btn dir-group-action"
                          aria-label="这个项目的 MCP 服务器"
                          onClick={() => setProjectPanel({ workDir: group.key, kind: 'mcp' })}
                        >
                          <ToolOutlined />
                        </button>
                      </Tooltip>
                      <Tooltip title="这个项目的技能包">
                        <button
                          type="button"
                          className="icon-btn dir-group-action"
                          aria-label="这个项目的技能包"
                          onClick={() => setProjectPanel({ workDir: group.key, kind: 'skills' })}
                        >
                          <ReadOutlined />
                        </button>
                      </Tooltip>
                      <Tooltip title="删除项目">
                        <button
                          type="button"
                          aria-label="删除项目"
                          className="icon-btn danger dir-group-action"
                          disabled={creatingDir !== null}
                          onClick={() => removeProject(group)}
                        >
                          <DeleteOutlined />
                        </button>
                      </Tooltip>
                      <Tooltip title="在这个目录新建会话">
                        <button
                          type="button"
                          className="icon-btn dir-group-action"
                          aria-label="在这个目录新建会话"
                          disabled={creatingDir !== null}
                          onClick={() => void handleCreate(group.key)}
                        >
                          {creatingDir === group.key ? <Spin size="small" /> : <PlusOutlined />}
                        </button>
                      </Tooltip>
                    </>
                  ) : null}
                </div>
                {collapsed ? null : (
                  <>
                    {shown.map(renderSessionRow)}
                    {hidden > 0 ? (
                      <button
                        type="button"
                        className="dir-group-more"
                        onClick={() => expandDirGroup(group.key)}
                      >
                        展开其余 {hidden} 条
                      </button>
                    ) : null}
                  </>
                )}
              </div>
            )
          })}

          {other.length > 0 && (
            <div>
              <div className="session-group-label">其他会话</div>
              {other.map(renderSessionRow)}
            </div>
          )}

          {archived.length > 0 ? (
            <div>
              <button
                type="button"
                className="session-group-toggle"
                onClick={() => setShowArchived((prev) => !prev)}
              >
                <InboxOutlined style={{ fontSize: 11 }} /> 已归档 ({archived.length})
              </button>
              {showArchived ? archived.map(renderSessionRow) : null}
            </div>
          ) : null}
        </div>

        <div className="sidebar-foot">
          <button type="button" className="sidebar-foot-btn" onClick={() => setView('settings')}>
            <SettingOutlined />
            设置
          </button>
        </div>
      </aside>
  ) : null

  const contextPanel = showContext ? (
    <ContextPanel
      session={activeSession}
      providers={providers}
      onPromptChanged={handleSessionChanged}
      context={context}
      workDir={workDir}
      runtime={runtime?.sessionId === activeId ? runtime : null}
      refreshKey={refreshKey}
      collapsed={!contextExpanded}
      onToggle={toggleContextOpen}
    >
      {contextExpanded && activeSession ? (
        <SessionConfigPanel key={activeSession.id} commands={commands}
          session={activeSession} providers={providers} onChanged={handleSessionChanged}
          runningSubagents={context.subagents?.filter((run) => run.sessionId === activeSession.id)}
          onOpenSubagent={(id) => {
            context.openSubagent?.(id)
            if (compact) closeDrawer()
          }}
        />
      ) : null}
    </ContextPanel>
  ) : null

  const renderNavItem = (item: typeof NAV_ITEMS[number]) => (
    <Tooltip key={item.key} title={phone ? null : VIEW_LABELS[item.key]} placement="right">
      <button
        type="button"
        className={`rail-btn${view === item.key ? ' active' : ''}`}
        aria-label={VIEW_LABELS[item.key]}
        aria-current={view === item.key ? 'page' : undefined}
        onClick={() => {
          closeDrawer()
          setView(item.key)
        }}
      >
        {item.icon}
        {phone && <span>{item.key === 'tasks' ? '任务' : VIEW_LABELS[item.key]}</span>}
      </button>
    </Tooltip>
  )

  // 抽屉挂到 portal，不能再为它保留桌面网格的列。
  return (
    <div className={`app-shell shell${compact || !showSidebar ? ' no-sidebar' : ''}${
      !compact && showContext ? ` with-context${contextOpen ? '' : ' context-collapsed'}` : ''
    }`}>
      {compact && (
        <header className="mobile-topbar">
          {showSidebar && (
            <button type="button" aria-label="打开会话列表" aria-expanded={drawer === 'sessions'}
              onClick={() => setDrawer('sessions')}>
              <MenuOutlined />
            </button>
          )}
          <span className="mobile-topbar-title">
            {showSidebar ? activeSession?.title || VIEW_LABELS.chat : 'Lathe'}
          </span>
          <button type="button" aria-label="搜索与命令" onClick={() => setPaletteOpen(true)}>
            <SearchOutlined />
          </button>
          {showContext && (
            <button type="button" aria-label="打开会话状态面板" aria-expanded={contextExpanded}
              onClick={() => setDrawer('context')}>
              <InfoCircleOutlined />
            </button>
          )}
        </header>
      )}
      <nav className="rail" aria-label="主导航">
        {!phone && <div className="rail-brand" title="Lathe"><span className="brand-dot" /></div>}
        {NAV_ITEMS.filter(({ key }) => !phone || PHONE_TABS.includes(key)).map(renderNavItem)}
        {phone && (
          <button type="button" className={`rail-btn${PHONE_TABS.includes(view) ? '' : ' active'}`}
            aria-expanded={drawer === 'more'} onClick={() => setDrawer('more')}>
            <AppstoreOutlined /><span>更多</span>
          </button>
        )}
        {!compact && (
          <>
            <div className="rail-spacer" />
            <Tooltip title="搜索与命令 (Ctrl+K)" placement="right">
              <button type="button" className="rail-btn" aria-label="搜索与命令" onClick={() => setPaletteOpen(true)}>
                <SearchOutlined />
              </button>
            </Tooltip>
          </>
        )}
      </nav>
      {phone && (
        <Drawer title="更多功能" placement="bottom" height="auto" open={drawer === 'more'} onClose={closeDrawer}>
          <nav className="more-nav" aria-label="更多功能">
            {NAV_ITEMS.filter(({ key }) => !PHONE_TABS.includes(key)).map(renderNavItem)}
          </nav>
        </Drawer>
      )}
      {compact && sidebar ? (
        <Drawer placement="left" title="会话列表" width="min(90vw, 360px)" open={drawer === 'sessions'}
          styles={{ body: { padding: 0 } }} onClose={closeDrawer}>
          {sidebar}
        </Drawer>
      ) : sidebar}

      {/* 主区：随视图切换 */}
      <ControlCenter active={view === 'control'} sessions={sessions} providers={providers}
        navigate={setView} selectSession={handleSelectSession} createSession={() => void handleCreate()}
        deleteSession={handleDelete} onChanged={handleSessionChanged}
        onAdminChanged={() => { handleSessionChanged(); void refreshProviders() }} />
      {view === 'control' ? null : view === 'chat' ? (
        activeSession ? (
          <ChatPanel commands={commands}
            key={activeSession.id}
            session={activeSession}
            polishModelId={runtime?.sessionId === activeSession.id ? runtime.polishModelId : undefined}
            providers={providers}
            onFinished={handleFinished}
            pendingTools={pendingTools[activeSession.id]}
            onNativeToolsChange={handleNativeToolsChange}
            onSessionChanged={handleSessionChanged}
            onSelectSession={handleSelectSession}
            onCreateSession={() => void handleCreate()}
            onOpenPalette={() => setPaletteOpen(true)}
            onOpenSettings={() => setView('settings')}
            onContext={handleChatContext}
          />
        ) : (
          <div className="main-pane empty-center">
            <div className="empty-state">
              <div className="empty-title">Lathe</div>
              <div style={{ fontSize: 12.5 }}>
                {providers.length === 0
                  ? '先在「供应商」页添加一个供应商，或添加离线 Mock 供应商试用'
                  : '点击「新建对话」并先选一个工作目录，或按 Ctrl+K 搜索'}
              </div>
              <div className="empty-actions">
                <Button type="primary" icon={<PlusOutlined />} onClick={() => void handleCreate()}>
                  新建对话
                </Button>
                {providers.length === 0 ? (
                  <Button icon={<ApiOutlined />} onClick={() => setView('providers')}>
                    打开供应商页
                  </Button>
                ) : null}
              </div>
            </div>
          </div>
        )
      ) : view === 'tasks' ? (
        <TasksPanel
          sessions={sessions}
          activeSessionId={activeId}
          todos={context.todos}
          refreshKey={refreshKey}
        />
      ) : view === 'usage' ? (
        <UsagePanel />
      ) : view === 'terminal' ? (
        <TerminalPanel />
      ) : view === 'files' ? (
        <FileSystemPage compact={compact} />
      ) : view === 'providers' ? (
        <ProvidersPage
          onChanged={updated => {
            if (updated) {
              ++providersRequest.current
              setProviders(updated)
            } else {
              void refreshProviders()
            }
            void refreshSessions()
            void refreshRuntime(activeId)
          }}
        />
      ) : view === 'model-catalog' ? (
        <ModelCatalogPage onChanged={refreshProviders} />
      ) : view === 'schedules' ? (
        <SchedulePage providers={providers} sessions={sessions} />
      ) : view === 'prompts' ? (
        <PromptsPage onChanged={handleSessionChanged} />
      ) : view === 'mcp' ? (
        <MCPServersPage />
      ) : view === 'skills' ? (
        <SkillsPage />
      ) : (
        <SettingsPage
          onChanged={() => {
            void refreshProviders()
            void refreshSessions()
            void refreshRuntime(activeId)
          }}
        />
      )}

      {compact && contextPanel ? (
        <Drawer placement="right" aria-label="会话状态" closable={false} width="min(90vw, 360px)"
          open={drawer === 'context'} styles={{ body: { padding: 0 } }} onClose={closeDrawer}>
          {contextPanel}
        </Drawer>
      ) : contextPanel}

      {view === 'control' ? <footer className="status-strip">
        <span className="strip-state">主控中心 · 独立上下文</span>
        <span className="strip-grow" /><span className="strip-item strip-hint">Ctrl+K</span>
      </footer> : <>
      {/* 底部状态条 */}
      <footer className="status-strip">
        <span className="strip-item" title={workDir}>
          <span className="strip-key">工作目录</span>
          {shortPath(workDir)}
        </span>
        <span className="strip-divider" />
        <span className="strip-item">
          <span className="strip-key">审批</span>
          {activeSession ? approvalLabel(activeSession.approval) : '—'}
        </span>
        <span className="strip-divider" />
        <span className="strip-item">
          <span className="strip-key">模型</span>
          {currentModel || '未配置'}
        </span>
        <span className="strip-divider" />
        <span className="strip-item">
          <span className="strip-key">累计</span>
          {totalTokens ? `${formatTokens(totalTokens)} tokens` : '—'}
        </span>
        <span className="strip-grow" />
        <span className={`strip-state${context.running ? ' running' : ''}`}>
          {context.running ? '执行中' : '空闲'}
        </span>
        <span className="strip-item strip-hint">Ctrl+K</span>
      </footer>
      </>}

      <CommandPalette
        open={paletteOpen}
        sessions={sessions.filter((s) => !s.archived)}
        onClose={() => setPaletteOpen(false)}
        onSelectView={setView}
        onSelectSession={handleSelectSession}
        onCreateSession={() => void handleCreate()}
      />

      {/*
       * 项目级 MCP / 技能：从侧栏的目录分组进入。
       * 作用域锁在 project 上，工作目录由入口位置决定，
       * 不再隐含地去猜「当前会话用的是哪个目录」。
       */}
      <Drawer
        className="project-config-drawer"
        title={
          <span className="project-panel-title">
            <span className="project-panel-title-label">{projectPanel?.kind === 'mcp' ? 'MCP（项目）' : '技能（项目）'}</span>
            <code title={projectPanel?.workDir}>{projectPanel?.workDir ?? ''}</code>
          </span>
        }
        placement="right"
        width="min(760px, 100vw)"
        open={projectPanel !== null}
        onClose={() => setProjectPanel(null)}
        destroyOnClose
        styles={{ body: { padding: 0, display: 'flex', flexDirection: 'column', minHeight: 0 } }}
      >
        {projectPanel ?
          projectPanel.kind === 'mcp' ? (
            <MCPServersPanel key={projectPanel.workDir} workDir={projectPanel.workDir} lockScope="project" />
          ) : (
            <SkillsPanel key={projectPanel.workDir} workDir={projectPanel.workDir} lockScope="project" />
          )
        : null}
      </Drawer>

      <DirectoryPicker
        open={newSessionPickerOpen}
        initialPath={workDir}
        title="新建对话：选择工作目录"
        confirmText="用这个目录新建"
        defaultAction={{
          hint: defaultDir ? `在 ${defaultDir} 新建，归入「其他会话」` : '使用默认工作目录，归入「其他会话」',
          onClick: () => {
            setNewSessionPickerOpen(false)
            void handleCreate('')
          },
        }}
        onCancel={() => setNewSessionPickerOpen(false)}
        onConfirm={(path) => {
          setNewSessionPickerOpen(false)
          // 目录合法性已在选择器里校验过；这里失败属于后端侧问题（如未配供应商），
          // 由 handleCreate 统一提示，不重弹选择器。
          void handleCreate(path)
        }}
      />
    </div>
  )
}

/** 路径过长时保留尾部两级目录，供状态条展示。 */
function shortPath(path: string): string {
  if (!path) return '未配置'
  const parts = path.split(/[\\/]/).filter(Boolean)
  if (parts.length <= 3) return path
  return `…/${parts.slice(-2).join('/')}`
}

/** 侧栏单个工作目录组。 */
interface WorkDirGroup {
  /** 分组键：工作目录绝对路径；空串代表创建时没拿到目录的旧会话。 */
  key: string
  /** 组名取 basename，完整路径走 tooltip。 */
  label: string
  items: Session[]
}

/** 目录名：取路径最后一段；空目录归为「未指定目录」。 */
function workDirLabel(path: string): string {
  if (!path) return '未指定目录'
  const parts = path.split(/[\\/]/).filter(Boolean)
  return parts[parts.length - 1] || path
}

/**
 * 把会话按工作目录分组。
 *
 * 目录按最近一次新建会话的顺序排列，删除最后一条时仍保留原位置。
 */
function groupByWorkDir(sessions: Session[], dirs: string[]): WorkDirGroup[] {
  const groups = new Map<string, Session[]>(dirs.map((dir) => [dir, []]))
  for (const session of sessions) {
    const key = session.workDir || ''
    const bucket = groups.get(key)
    if (bucket) {
      bucket.push(session)
    } else {
      groups.set(key, [session])
    }
  }
  return [...groups.entries()]
    .map(([key, items]) => ({
      key,
      label: workDirLabel(key),
      items: [...items].sort((a, b) => b.createdAt - a.createdAt),
    }))
}
