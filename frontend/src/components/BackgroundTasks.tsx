import { useLayoutEffect, useRef, useState } from 'react'
import { Modal, Tooltip } from 'antd'
import {
  ArrowDownOutlined,
  CheckCircleOutlined,
  CloseCircleOutlined,
  EyeOutlined,
  LoadingOutlined,
  MinusCircleOutlined,
  ReloadOutlined,
  StopOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import type { BackgroundTaskView } from '../api/backend'
import type { Commands } from '../pages/useCommands'
import { formatDuration, TASK_STATUS_LABELS } from '../types/chat'
import { shellLabel } from './labels'

const STATUS_ICONS = {
  running: LoadingOutlined,
  success: CheckCircleOutlined,
  failed: CloseCircleOutlined,
  stopped: MinusCircleOutlined,
}

type TaskProps = { task: BackgroundTaskView; commands: Commands }

function TaskStatus({ task, commands, showLabel }: TaskProps & { showLabel?: boolean }) {
  const stopping = commands.stopping.has(task.id)
  const label = stopping ? '正在停止' : TASK_STATUS_LABELS[task.status]
  const Icon = STATUS_ICONS[task.status]
  return (
    <span className={`bg-task-status ${stopping ? 'stopping' : task.status}`}
      role={showLabel ? 'status' : 'img'} aria-label={label} title={label}>
      <Icon aria-hidden />{showLabel && label}
    </span>
  )
}

function StopTask({ task, commands, beforeStop }: TaskProps & { beforeStop?: () => void }) {
  if (task.status !== 'running') return null
  const stopping = commands.stopping.has(task.id)
  return (
    <Tooltip title={stopping ? '正在停止' : '停止任务'} placement="left">
      <button type="button" className="icon-btn bg-task-stop" aria-label="停止后台任务"
        disabled={stopping} onClick={() => {
          beforeStop?.()
          void commands.stop(task.id)
        }}>
        <StopOutlined />
      </button>
    </Tooltip>
  )
}

function TaskDetail({ task, commands }: TaskProps) {
  const output = useRef<HTMLPreElement>(null)
  const content = useRef<HTMLSpanElement>(null)
  const [following, setFollowing] = useState(true)
  const running = task.status === 'running'
  const duration = task.startedAt && task.finishedAt ? formatDuration(task.finishedAt - task.startedAt) : ''
  // 停止、置底按钮点击后会禁用或消失，先把焦点交给输出区，保留键盘滚动和 Esc 关闭。
  const focusOutput = () => output.current?.focus({ preventScroll: true })

  // 弹窗初次挂载可能仍不可见。观察视口和正文的实际高度，兼顾打开、折行和新输出。
  useLayoutEffect(() => {
    const el = output.current
    if (!following || !el || !content.current) return
    const observer = new ResizeObserver(() => { el.scrollTop = el.scrollHeight })
    observer.observe(el)
    observer.observe(content.current)
    return () => observer.disconnect()
  }, [following])

  return (
    <div className="bg-task-detail">
      <div className="bg-task-meta">
        <TaskStatus task={task} commands={commands} showLabel />
        {task.startedAt > 0 && <span>开始 {new Date(task.startedAt).toLocaleString('zh-CN')}</span>}
        {duration && <span>耗时 {duration}</span>}
        {!running && task.status !== 'stopped' && <span>退出码 {task.exitCode}</span>}
        <StopTask task={task} commands={commands} beforeStop={focusOutput} />
      </div>
      <div className="bg-task-label">执行命令{task.shellId && <span>{shellLabel(task.shellId)}</span>}</div>
      <pre className="bg-task-script">{task.command}</pre>
      <div className="bg-task-label">
        {running ? '实时输出' : '任务输出'}
        {!following && (
          <button type="button" className="icon-btn" aria-label="回到最新输出" title="回到最新输出"
            onClick={() => {
              focusOutput()
              setFollowing(true)
            }}>
            <ArrowDownOutlined />
          </button>
        )}
      </div>
      <pre className="bg-task-output" ref={output} tabIndex={0} aria-label="任务输出" onScroll={event => {
        const el = event.currentTarget
        setFollowing(el.scrollHeight - el.clientHeight - el.scrollTop <= 2)
      }}>
        <span ref={content} className={task.output ? undefined : 'context-hint'}>
          {task.output || (running ? '等待输出…' : '无输出')}
        </span>
      </pre>
      <div className="bg-task-id">任务 ID：{task.id}</div>
    </div>
  )
}

export default function BackgroundTasks({ commands }: { commands: Commands }) {
  // 仅保存 ID，弹窗和列表始终读取与消息卡片相同的最新任务快照。
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const selected = commands.tasks.find(task => task.id === selectedId)
  const tasks = [...commands.tasks].sort((a, b) =>
    Number(b.status === 'running') - Number(a.status === 'running') || b.startedAt - a.startedAt)

  return (
    <section className="context-section" aria-label="后台任务">
      <div className="context-head">
        <ThunderboltOutlined /> 后台任务
        {tasks.length > 0 && <span className="bg-task-count">{tasks.length}</span>}
        <Tooltip title="刷新后台任务" placement="left">
          <button type="button" className="icon-btn" aria-label="刷新后台任务" style={{ marginLeft: 'auto' }} onClick={commands.refresh}>
            <ReloadOutlined />
          </button>
        </Tooltip>
      </div>
      {tasks.length === 0 ? (
        <div className="context-hint">暂无后台命令。命令结束后，结果会发回发起会话，主模型将自动继续。</div>
      ) : (
        <ul className="bg-tasks">
          {tasks.map(task => (
            <li key={task.id} className={`bg-task ${task.status}`}>
              <TaskStatus task={task} commands={commands} />
              <span className="bg-task-command" title={task.command}>{task.command}</span>
              <div className="bg-task-actions">
                <StopTask task={task} commands={commands} />
                <Tooltip title="查看任务详情" placement="left">
                  <button type="button" className="icon-btn" aria-label="查看任务详情" aria-haspopup="dialog"
                    onClick={() => setSelectedId(task.id)}><EyeOutlined /></button>
                </Tooltip>
              </div>
            </li>
          ))}
        </ul>
      )}
      <Modal open={!!selected} centered destroyOnHidden width={760} title="后台任务详情" footer={null}
        onCancel={() => setSelectedId(null)}>
        {selected && <TaskDetail key={selected.id} task={selected} commands={commands} />}
      </Modal>
    </section>
  )
}
