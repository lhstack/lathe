import { useCallback, useEffect, useState } from 'react'
import { App as AntApp, Empty, Segmented, Spin, Tag, Tooltip } from 'antd'
import {
  CheckCircleOutlined,
  ClockCircleOutlined,
  CloseCircleOutlined,
  LoadingOutlined,
  MinusCircleOutlined,
} from '@ant-design/icons'
import { backend, type ApprovalRecord, type Session } from '../api/backend'
import { approvalLabel, POLICY_LABELS } from '../components/labels'
import { actionError } from '../lib/errors'
import { formatRelativeTime, type TodoView } from '../types/chat'

interface Props {
  sessions: Session[]
  activeSessionId: string
  /** 当前会话的实时待办，来自对话面板上报的状态。 */
  todos: TodoView[]
  /** 审批记录刷新信号。 */
  refreshKey: number
}

type Scope = 'session' | 'all'

/** 任务与审批页：当前会话待办 + 审批审计记录。 */
export default function TasksPanel({ sessions, activeSessionId, todos, refreshKey }: Props) {
  const [scope, setScope] = useState<Scope>('session')
  const [records, setRecords] = useState<ApprovalRecord[]>([])
  const [loading, setLoading] = useState(false)
  const { message } = AntApp.useApp()

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const list = await backend.listApprovals(
        scope === 'session' ? activeSessionId : '',
        100,
      )
      setRecords(list)
    } catch (err) {
      message.error(actionError('加载审批记录失败', err))
      setRecords([])
    } finally {
      setLoading(false)
    }
  }, [scope, activeSessionId, message])

  useEffect(() => {
    void load()
  }, [load, refreshKey])

  const titleOf = useCallback(
    (sessionId: string) => {
      const found = sessions.find((s) => s.id === sessionId)
      return found?.title || '已删除的会话'
    },
    [sessions],
  )

  const done = todos.filter((todo) => todo.status === 'completed').length
  const denied = records.filter((record) => !record.approved).length

  return (
    <div className="page-pane">
      <div className="page-head">
        <div>
          <div className="page-title">任务与审批</div>
          <div className="page-sub">
            {scope === 'session'
              ? `当前会话 · 待办 ${done}/${todos.length || 0} · 审批 ${records.length} 条`
              : `全部会话 · 审批 ${records.length} 条 · 拒绝 ${denied} 条`}
          </div>
        </div>
        <Segmented
          size="small"
          value={scope}
          onChange={(value) => setScope(value as Scope)}
          options={[
            { value: 'session', label: '当前会话' },
            { value: 'all', label: '全部会话' },
          ]}
        />
      </div>

      <div className="tasks-body">
        <section className="tasks-section">
          <div className="tasks-head">
            待办清单
            <span className="tasks-head-note">当前会话</span>
            {todos.length ? <span className="context-count">{done}/{todos.length}</span> : null}
          </div>
          {scope === 'all' ? (
            <div className="context-hint">待办清单只在内存中维护，按会话隔离，切回对应会话才能看到</div>
          ) : null}
          {todos.length === 0 ? (
            <div className="context-hint">
              当前会话还没有待办。多步骤任务时助手会通过 todo_write 自动拆分。
            </div>
          ) : (
            <ul className="tasks-todos">
              {todos.map((todo) => (
                <li key={todo.id} className={`tasks-todo ${todo.status}`}>
                  {todo.status === 'completed' ? (
                    <CheckCircleOutlined />
                  ) : todo.status === 'in_progress' ? (
                    <LoadingOutlined />
                  ) : (
                    <MinusCircleOutlined />
                  )}
                  <span>{todo.status === 'in_progress' ? todo.activeForm : todo.content}</span>
                </li>
              ))}
            </ul>
          )}
        </section>

        <section className="tasks-section">
          <div className="tasks-head">审批记录</div>
          {loading ? (
            <div className="workspace-loading">
              <Spin size="small" />
            </div>
          ) : records.length === 0 ? (
            <Empty
              image={Empty.PRESENTED_IMAGE_SIMPLE}
              description={<span style={{ fontSize: 12 }}>还没有审批记录</span>}
              style={{ marginTop: 24 }}
            />
          ) : (
            <div className="tasks-records">
              {records.map((record) => (
                <div key={record.id} className="task-record">
                  <div className="task-record-head">
                    <span className="task-record-tool">{record.toolName}</span>
                    <Tag bordered={false} style={{ fontSize: 10.5, marginInlineEnd: 0 }}>
                      {POLICY_LABELS[record.policy] ?? record.policy}
                    </Tag>
                    <Tag
                      bordered={false}
                      color={record.approved ? 'success' : 'error'}
                      style={{ fontSize: 10.5, marginInlineEnd: 0 }}
                    >
                      {record.approved ? '放行' : '拒绝'}
                    </Tag>
                    {record.alwaysAllow ? (
                      <Tag bordered={false} color="processing" style={{ fontSize: 10.5 }}>
                        总是允许
                      </Tag>
                    ) : null}
                    <span className="task-record-time">
                      <ClockCircleOutlined /> {formatRelativeTime(record.createdAt)}
                    </span>
                  </div>
                  {scope === 'all' ? (
                    <div className="task-record-session">会话：{titleOf(record.sessionId)}</div>
                  ) : null}
                  {record.arguments ? (
                    <Tooltip title={record.arguments} placement="bottom">
                      <pre className="task-record-args">{record.arguments}</pre>
                    </Tooltip>
                  ) : null}
                  {record.reason ? (
                    <div className="task-record-reason">
                      <CloseCircleOutlined /> {record.reason}
                    </div>
                  ) : null}
                </div>
              ))}
            </div>
          )}
        </section>

        <section className="tasks-section">
          <div className="tasks-head">当前审批档位</div>
          {sessions.length === 0 ? (
            <div className="context-hint">还没有会话</div>
          ) : (
            <div className="tasks-sessions">
              {sessions.slice(0, 12).map((session) => (
                <div key={session.id} className="tasks-session-row">
                  <span className="tasks-session-title" title={session.title}>
                    {session.title || '未命名'}
                  </span>
                  <span className="tasks-session-mode">{approvalLabel(session.approval)}</span>
                </div>
              ))}
            </div>
          )}
        </section>
      </div>
    </div>
  )
}
