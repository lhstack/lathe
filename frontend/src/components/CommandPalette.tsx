import { useEffect, useMemo, useRef, useState } from 'react'
import { Modal } from 'antd'
import {
  ApiOutlined,
  RadarChartOutlined,
  BarChartOutlined,
  CheckSquareOutlined,
  CodeOutlined,
  DatabaseOutlined,
  FolderOpenOutlined,
  MessageOutlined,
  PlusOutlined,
  ReadOutlined,
  SearchOutlined,
  SettingOutlined,
  ToolOutlined,
} from '@ant-design/icons'
import type { Session } from '../api/backend'
import type { ViewKey } from '../types/chat'
import { formatRelativeTime } from '../types/chat'

interface Props {
  open: boolean
  sessions: Session[]
  onClose: () => void
  onSelectView: (view: ViewKey) => void
  onSelectSession: (sessionId: string) => void
  onCreateSession: () => void
}

interface Entry {
  key: string
  label: string
  hint: string
  icon: React.ReactNode
  run: () => void
}

/** 命令面板：Ctrl+K 唤起，统一入口到各功能页与最近会话。 */
export default function CommandPalette({
  open,
  sessions,
  onClose,
  onSelectView,
  onSelectSession,
  onCreateSession,
}: Props) {
  const [query, setQuery] = useState('')
  const [cursor, setCursor] = useState(0)
  const listRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (open) {
      setQuery('')
      setCursor(0)
    }
  }, [open])

  const entries = useMemo<Entry[]>(() => {
    const navigation: Entry[] = [
      {
        key: 'view-control',
        label: '主控中心',
        hint: '首页、语音与应用控制',
        icon: <RadarChartOutlined />,
        run: () => onSelectView('control'),
      },
      {
        key: 'view-chat',
        label: '对话',
        hint: '会话列表与聊天',
        icon: <MessageOutlined />,
        run: () => onSelectView('chat'),
      },
      {
        key: 'view-providers',
        label: '供应商',
        hint: '供应商与模型维护',
        icon: <ApiOutlined />,
        run: () => onSelectView('providers'),
      },
      {
        key: 'view-model-catalog',
        label: '模型能力库',
        hint: '搜索和编辑批量导入的模型预设',
        icon: <DatabaseOutlined />,
        run: () => onSelectView('model-catalog'),
      },
      {
        key: 'view-prompts',
        label: '提示词管理',
        hint: '编辑、导入或导出会话提示词',
        icon: <ReadOutlined />,
        run: () => onSelectView('prompts'),
      },
      {
        key: 'view-mcp',
        label: 'MCP（全局）',
        hint: '跨项目共享的 MCP 服务器',
        icon: <ToolOutlined />,
        run: () => onSelectView('mcp'),
      },
      {
        key: 'view-skills',
        label: '技能（全局）',
        hint: '跨项目共享的技能包',
        icon: <ReadOutlined />,
        run: () => onSelectView('skills'),
      },
      {
        key: 'view-tasks',
        label: '任务与审批',
        hint: '待办与审批记录',
        icon: <CheckSquareOutlined />,
        run: () => onSelectView('tasks'),
      },
      {
        key: 'view-schedules',
        label: '定时任务',
        hint: '自动运行 LLM 或脚本，查看执行日志和投递回执',
        icon: <CheckSquareOutlined />,
        run: () => onSelectView('schedules'),
      },
      {
        key: 'view-usage',
        label: '用量',
        hint: '跨会话 token 统计',
        icon: <BarChartOutlined />,
        run: () => onSelectView('usage'),
      },
      {
        key: 'view-terminal',
        label: '终端',
        hint: '交互式 shell',
        icon: <CodeOutlined />,
        run: () => onSelectView('terminal'),
      },
      {
        key: 'view-files',
        label: '文件',
        hint: '浏览、预览与管理主机文件',
        icon: <FolderOpenOutlined />,
        run: () => onSelectView('files'),
      },
      {
        key: 'view-settings',
        label: '设置',
        hint: '运行设置',
        icon: <SettingOutlined />,
        run: () => onSelectView('settings'),
      },
      {
        key: 'action-new',
        label: '新建对话',
        hint: '以当前默认模型开始',
        icon: <PlusOutlined />,
        run: onCreateSession,
      },
    ]

    const recent: Entry[] = sessions.slice(0, 8).map((session) => ({
      key: `session-${session.id}`,
      label: session.title || '未命名',
      hint: `会话 · ${formatRelativeTime(session.updatedAt)}`,
      icon: <SearchOutlined />,
      run: () => onSelectSession(session.id),
    }))

    return [...navigation, ...recent]
  }, [sessions, onSelectView, onSelectSession, onCreateSession])

  const filtered = useMemo(() => {
    const keyword = query.trim().toLowerCase()
    if (!keyword) return entries
    return entries.filter(
      (entry) =>
        entry.label.toLowerCase().includes(keyword) ||
        entry.hint.toLowerCase().includes(keyword),
    )
  }, [entries, query])

  // 过滤后游标可能越界，及时收敛。
  useEffect(() => {
    if (cursor >= filtered.length) {
      setCursor(filtered.length === 0 ? 0 : filtered.length - 1)
    }
  }, [filtered, cursor])

  useEffect(() => {
    if (!open) return
    const node = listRef.current?.querySelector<HTMLElement>('.cmdk-row.active')
    node?.scrollIntoView({ block: 'nearest' })
  }, [cursor, open])

  const commit = (entry: Entry | undefined) => {
    if (!entry) return
    onClose()
    entry.run()
  }

  return (
    <Modal
      open={open}
      onCancel={onClose}
      footer={null}
      closable={false}
      width={520}
      destroyOnClose
      styles={{ body: { padding: 0 }, content: { padding: 0, overflow: 'hidden' } }}
    >
      <div className="cmdk">
        <input
          className="cmdk-input"
          autoFocus
          value={query}
          placeholder="搜索页面或会话…"
          onChange={(e) => {
            setQuery(e.target.value)
            setCursor(0)
          }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowDown') {
              e.preventDefault()
              setCursor((prev) => Math.min(prev + 1, Math.max(filtered.length - 1, 0)))
            } else if (e.key === 'ArrowUp') {
              e.preventDefault()
              setCursor((prev) => Math.max(prev - 1, 0))
            } else if (e.key === 'Enter') {
              e.preventDefault()
              commit(filtered[cursor])
            } else if (e.key === 'Escape') {
              e.preventDefault()
              onClose()
            }
          }}
        />
        <div className="cmdk-list" ref={listRef}>
          {filtered.length === 0 ? (
            <div className="cmdk-empty">没有匹配项</div>
          ) : (
            filtered.map((entry, index) => (
              <button
                key={entry.key}
                type="button"
                className={`cmdk-row${index === cursor ? ' active' : ''}`}
                onMouseEnter={() => setCursor(index)}
                onClick={() => commit(entry)}
              >
                <span className="cmdk-icon">{entry.icon}</span>
                <span className="cmdk-label">{entry.label}</span>
                <span className="cmdk-hint">{entry.hint}</span>
              </button>
            ))
          )}
        </div>
        <div className="cmdk-foot">
          <span>↑↓ 选择</span>
          <span>Enter 打开</span>
          <span>Esc 关闭</span>
        </div>
      </div>
    </Modal>
  )
}
