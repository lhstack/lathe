import { useCallback, useEffect, useState } from 'react'
import {
  App as AntApp,
  Button,
  Checkbox,
  Empty,
  Input,
  Modal,
  Select,
  Space,
  Tooltip,
  Typography,
} from 'antd'
import {
  PlusOutlined,
  ReloadOutlined,
  RobotOutlined,
  ScissorOutlined,
  StopOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import {
  backend,
  type BackgroundTaskView,
  type ProviderView,
  type Session,
  type SubAgentView,
} from '../api/backend'
import { formatDuration } from '../types/chat'
import { actionError } from '../lib/errors'
import { shellLabel } from './labels'

const { Text } = Typography

interface Props {
  session: Session | null
  providers: ProviderView[]
  /** 子代理、压缩模型或后台任务变更后通知外层刷新会话。 */
  onChanged: () => void
}

/**
 * 会话右栏配置：压缩摘要模型、子代理启用列表、后台任务。
 *
 * 单独成组件是因为这三块都要读写库或后端状态：放进纯展示的 ContextPanel
 * 会让那个组件变成有副作用的状态机，也难在切换会话时正确重置。
 */
export default function SessionConfigPanel({ session, providers, onChanged }: Props) {
  const [agents, setAgents] = useState<SubAgentView[]>([])
  const [enabled, setEnabled] = useState<string[]>([])
  const [editing, setEditing] = useState<SubAgentView | null>(null)
  const [saving, setSaving] = useState(false)
  const [tasks, setTasks] = useState<BackgroundTaskView[]>([])
  const { message } = AntApp.useApp()

  const sessionId = session?.id ?? ''

  const load = useCallback(async () => {
    if (!sessionId) {
      setAgents([])
      setEnabled([])
      setTasks([])
      return
    }
    try {
      const result = await backend.sessionSubAgents(sessionId)
      setAgents(result.agents)
      setEnabled(result.enabled)
    } catch {
      setAgents([])
      setEnabled([])
    }
    try {
      setTasks(await backend.backgroundTasks(sessionId))
    } catch {
      setTasks([])
    }
  }, [sessionId])

  useEffect(() => {
    void load()
  }, [load])

  // 后台命令是「跑着就不管」的东西，但没有轮询界面就永远停在打开那一刻。
  useEffect(() => {
    if (!sessionId) return
    const timer = window.setInterval(() => {
      void backend
        .backgroundTasks(sessionId)
        .then(setTasks)
        .catch(() => {})
    }, 3000)
    return () => window.clearInterval(timer)
  }, [sessionId])

  /** 勾选变化立即落库：勾选本身就表达「这一轮生效」，不该再点保存。 */
  const toggleAgent = async (id: string, checked: boolean) => {
    const next = checked ? [...enabled, id] : enabled.filter((item) => item !== id)
    const previous = enabled
    setEnabled(next)
    try {
      await backend.setSessionSubAgents(sessionId, next)
      onChanged()
    } catch (err) {
      // 写库失败必须回退勾选，否则界面会显示一个后端并不认的启用集。
      setEnabled(previous)
      message.error(err instanceof Error ? err.message : '保存子代理选择失败')
    }
  }

  const currentProvider = providers.find((p) => p.id === session?.compactionProviderId)
  const compactionModels = currentProvider?.models ?? []

  const changeCompaction = async (providerId: string, modelId: string) => {
    if (!sessionId) return
    setSaving(true)
    try {
      await backend.setSessionCompactionModel(sessionId, providerId, modelId)
      onChanged()
    } catch (err) {
      message.error(err instanceof Error ? err.message : '保存压缩模型失败')
    } finally {
      setSaving(false)
    }
  }

  const changeCompactionMode = async (synchronous: boolean) => {
    if (!sessionId) return
    setSaving(true)
    try {
      await backend.setSessionCompactionSync(sessionId, synchronous)
      onChanged()
    } catch (err) {
      message.error(actionError('保存摘要请求模式失败', err))
    } finally {
      setSaving(false)
    }
  }

  const saveAgent = async (draft: SubAgentView) => {
    try {
      await backend.saveSubAgent(draft)
      setEditing(null)
      await load()
      message.success('已保存')
    } catch (err) {
      message.error(err instanceof Error ? err.message : '保存子代理失败')
    }
  }

  const removeAgent = async (id: string) => {
    try {
      await backend.deleteSubAgent(id)
      await load()
      message.success('已删除')
    } catch (err) {
      message.error(err instanceof Error ? err.message : '删除子代理失败')
    }
  }

  const stopTask = async (id: string) => {
    try {
      await backend.stopBackgroundTask(sessionId, id)
      setTasks(await backend.backgroundTasks(sessionId))
    } catch (err) {
      message.error(err instanceof Error ? err.message : '停止后台任务失败')
    }
  }

  return (
    <>
      <section className="context-section">
        <div className="context-head">
          <ScissorOutlined /> 压缩摘要
          <div className="compaction-mode" role="radiogroup" aria-label="摘要请求模式">
            {[
              { label: '流式', sync: false, hint: '实时显示摘要生成字数' },
              { label: '同步', sync: true, hint: '等待一次性返回完整摘要' },
            ].map(({ label, sync, hint }) => (
              <label key={label} title={hint}>
                <input
                  type="radio"
                  name="compaction-mode"
                  disabled={saving || !sessionId}
                  checked={Boolean(session?.compactionSync) === sync}
                  onChange={() => void changeCompactionMode(sync)}
                />
                <span>{label}</span>
              </label>
            ))}
          </div>
        </div>
        <Text className="context-hint">
          自动和手动压缩共用此模式与模型。
        </Text>
        <Select
          style={{ width: '100%', marginTop: 6 }}
          size="small"
          value={session?.compactionProviderId || ''}
          disabled={saving || providers.length === 0}
          onChange={(providerId) => {
            // 换供应商必须同时落到该供应商的第一个模型，否则模型 id 会指向别家。
            const provider = providers.find((p) => p.id === providerId)
            const modelId = providerId ? provider?.models?.[0]?.id ?? '' : ''
            void changeCompaction(providerId, modelId)
          }}
          options={[
            { value: '', label: '跟随会话模型' },
            ...providers.map((p) => ({ value: p.id, label: p.name })),
          ]}
        />
        <Select
          style={{ width: '100%', marginTop: 6 }}
          size="small"
          value={session?.compactionModelId || ''}
          disabled={saving || !session?.compactionProviderId || compactionModels.length === 0}
          placeholder="跟随会话模型"
          onChange={(modelId) =>
            void changeCompaction(session?.compactionProviderId ?? '', modelId)
          }
          options={compactionModels.map((m) => ({
            value: m.id,
            label: m.label && m.label !== m.name ? `${m.label} (${m.name})` : m.name,
          }))}
        />
      </section>

      <section className="context-section">
        <div className="context-head">
          <RobotOutlined /> 子代理
          <Button
            size="small"
            type="text"
            icon={<PlusOutlined />}
            style={{ marginLeft: 'auto' }}
            onClick={() =>
              setEditing({
                id: '',
                name: '',
                description: '',
                providerId: providers[0]?.id ?? '',
                modelId: providers[0]?.models?.[0]?.id ?? '',
                instruction: '',
                createdAt: 0,
                updatedAt: 0,
              })
            }
          >
            新建
          </Button>
        </div>
        <Text className="context-hint">
          勾选后本轮才注册 list_subagents / run_subagent；子代理使用自己配置的模型。
        </Text>
        {agents.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={<span style={{ fontSize: 12 }}>还没有定义子代理</span>}
          />
        ) : (
          <div className="session-config-agents">
            {agents.map((agent) => (
              <div key={agent.id} className="session-config-agent">
                <div className="session-config-agent-head">
                  <Checkbox
                    checked={enabled.includes(agent.id)}
                    onChange={(event) => void toggleAgent(agent.id, event.target.checked)}
                  >
                    <span className="session-config-agent-name">{agent.name}</span>
                  </Checkbox>
                  <Button size="small" type="text" onClick={() => setEditing(agent)}>
                    编辑
                  </Button>
                  <Button size="small" type="text" danger onClick={() => void removeAgent(agent.id)}>
                    删除
                  </Button>
                </div>
                {agent.description ? (
                  <div className="session-config-agent-desc">{agent.description}</div>
                ) : null}
              </div>
            ))}
          </div>
        )}
      </section>

      <section className="context-section">
        <div className="context-head">
          <ThunderboltOutlined /> 后台任务
          <Tooltip title="刷新">
            <button type="button" className="icon-btn" style={{ marginLeft: 'auto' }} onClick={() => void load()}>
              <ReloadOutlined />
            </button>
          </Tooltip>
        </div>
        {tasks.length === 0 ? (
          <div className="context-hint">
            没有后台命令。让助手用 run_command_background 启动的长任务会出现在这里。
          </div>
        ) : (
          <div className="bg-tasks">
            {tasks.map((task) => (
              <div key={task.id} className={`bg-task ${task.status}`}>
                <div className="bg-task-head">
                  <span className="bg-task-command" title={task.command}>
                    {task.command}
                  </span>
                  <span className={`tool-badge ${task.status === 'running' ? 'running' : 'ok'}`}>
                    {task.status === 'running' ? '运行中' : `退出 ${task.exitCode}`}
                  </span>
                </div>
                <div className="bg-task-meta">
                  {task.startedAt ? new Date(task.startedAt).toLocaleTimeString('zh-CN') : ''}
                  {task.finishedAt && task.startedAt
                    ? ` · ${formatDuration(task.finishedAt - task.startedAt)}`
                    : ''}
                  {/* 方言随设置变：同一条命令在改设置前后执行者不同，
                      不标出来就无法解释「昨天能跑今天不行」。 */}
                  {task.shellId ? ` · ${shellLabel(task.shellId)}` : ''}
                  {task.status === 'running' ? (
                    <Button
                      size="small"
                      type="text"
                      danger
                      icon={<StopOutlined />}
                      onClick={() => void stopTask(task.id)}
                    >
                      停止
                    </Button>
                  ) : null}
                </div>
                {task.output ? <pre className="bg-task-output">{task.output}</pre> : null}
              </div>
            ))}
          </div>
        )}
      </section>

      <SubAgentEditor
        draft={editing}
        providers={providers}
        onCancel={() => setEditing(null)}
        onSave={(draft) => void saveAgent(draft)}
      />
    </>
  )
}

/** 子代理定义弹窗：名称、用途、模型与系统提示词都在这里配。 */
function SubAgentEditor({
  draft,
  providers,
  onCancel,
  onSave,
}: {
  draft: SubAgentView | null
  providers: ProviderView[]
  onCancel: () => void
  onSave: (draft: SubAgentView) => void
}) {
  const [form, setForm] = useState<SubAgentView | null>(draft)

  useEffect(() => {
    setForm(draft)
  }, [draft])

  if (!form) return null

  const provider = providers.find((p) => p.id === form.providerId)
  const models = provider?.models ?? []

  return (
    <Modal
      open
      title={form.id ? `编辑子代理 ${form.name}` : '新建子代理'}
      onCancel={onCancel}
      onOk={() => onSave(form)}
      okText="保存"
      cancelText="取消"
      width={560}
    >
      <Space direction="vertical" style={{ width: '100%' }} size={8}>
        <Input
          placeholder="名称，供模型在 list_subagents 里识别，例如 reviewer"
          value={form.name}
          onChange={(e) => setForm({ ...form, name: e.target.value })}
        />
        <Input
          placeholder="一句话说明用途，模型据此判断何时调用"
          value={form.description}
          onChange={(e) => setForm({ ...form, description: e.target.value })}
        />
        <Select
          style={{ width: '100%' }}
          value={form.providerId}
          onChange={(providerId) => {
            const next = providers.find((p) => p.id === providerId)
            setForm({ ...form, providerId, modelId: next?.models?.[0]?.id ?? '' })
          }}
          options={providers.map((p) => ({ value: p.id, label: p.name }))}
        />
        <Select
          style={{ width: '100%' }}
          value={form.modelId}
          disabled={models.length === 0}
          onChange={(modelId) => setForm({ ...form, modelId })}
          options={models.map((m) => ({
            value: m.id,
            label: m.label && m.label !== m.name ? `${m.label} (${m.name})` : m.name,
          }))}
        />
        <Input.TextArea
          rows={5}
          placeholder="系统提示词：这个子代理的角色与输出要求。留空使用默认提示词。"
          value={form.instruction}
          onChange={(e) => setForm({ ...form, instruction: e.target.value })}
        />
      </Space>
    </Modal>
  )
}
