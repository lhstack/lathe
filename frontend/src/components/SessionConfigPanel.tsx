import { useCallback, useEffect, useState } from 'react'
import type { Commands } from '../pages/useCommands'
import {
  App as AntApp,
  Button,
  Checkbox,
  Input,
  Modal,
  Select,
  Space,
  Typography,
} from 'antd'
import {
  BugOutlined,
  CaretRightOutlined,
  DeleteOutlined,
  EditOutlined,
  LoadingOutlined,
  PlusOutlined,
  RobotOutlined,
  ScissorOutlined,
  StopOutlined,
} from '@ant-design/icons'
import {
  backend,
  type ProviderView,
  type Session,
  type SubAgentView,
} from '../api/backend'
import type { SubagentLink } from '../types/chat'
import { actionError } from '../lib/errors'
import BackgroundTasks from './BackgroundTasks'
import RunElapsed from './RunElapsed'
import SubagentDebugModal from './SubagentDebugModal'

const { Text } = Typography

interface Props {
  commands: Commands
  session: Session | null
  providers: ProviderView[]
  runningSubagents?: SubagentLink[]
  onOpenSubagent: (id: string) => void
  /** 子代理、压缩模型或后台任务变更后通知外层刷新会话。 */
  onChanged: () => void
}

/**
 * 会话右栏配置：压缩摘要模型、子代理启用列表、后台任务。
 *
 * 单独成组件是因为这三块都要读写库或后端状态：放进纯展示的 ContextPanel
 * 会让那个组件变成有副作用的状态机，也难在切换会话时正确重置。
 */
export default function SessionConfigPanel({ session, commands, providers, onChanged, runningSubagents, onOpenSubagent }: Props) {
  const [agents, setAgents] = useState<SubAgentView[]>([])
  const [enabled, setEnabled] = useState<string[]>([])
  const [editing, setEditing] = useState<SubAgentView | null>(null)
  const [debugging, setDebugging] = useState<{ sessionId: string; agentId: string } | null>(null)
  const [saving, setSaving] = useState(false)
  const { message, modal } = AntApp.useApp()

  const sessionId = session?.id ?? ''
  const debugTarget = debugging?.sessionId === sessionId ? agents.find(agent => agent.id === debugging.agentId) : undefined
  const [stopping, setStopping] = useState<ReadonlySet<string>>(new Set())
  // 停止请求被接受并不代表已经退出，直到终态或切换会话才移除等待标记。
  useEffect(() => {
    setStopping(previous => {
      if (!previous.size) return previous
      const active = new Set([
        ...(runningSubagents ?? []).map(run => run.id),
      ])
      const remaining = new Set([...previous].filter(id => active.has(id)))
      return remaining.size === previous.size ? previous : remaining
    })
  }, [runningSubagents, sessionId])

  const load = useCallback(async () => {
    if (!sessionId) {
      setAgents([])
      setEnabled([])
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
  }, [sessionId])

  useEffect(() => {
    setDebugging(null)
    void load()
  }, [load])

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
      message.error(actionError('保存子代理选择失败', err))
    }
  }

  const nativeCodex = providers.find(p => p.id === session?.providerId)?.protocol === 'codex-cli'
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
      message.error(actionError('保存子代理失败', err))
    }
  }

  const removeAgent = (agent: SubAgentView) => {
    modal.confirm({
      title: `删除子代理「${agent.name}」？`,
      content: '此操作也会从所有会话中移除该子代理。',
      okText: '删除', cancelText: '取消', okButtonProps: { danger: true },
      onOk: async () => {
        try {
          await backend.deleteSubAgent(agent.id)
          await load()
          message.success('已删除')
        } catch (err) {
          message.error(actionError('删除子代理失败', err))
          throw err
        }
      },
    })
  }

  const stopSubagent = async (id: string) => {
    if (stopping.has(id)) return
    setStopping(previous => new Set(previous).add(id))
    try {
      await backend.stopSubagentTask(sessionId, id)
    } catch (err) {
      setStopping(previous => {
        const next = new Set(previous)
        next.delete(id)
        return next
      })
      message.error(actionError('取消子代理失败', err))
    }
  }

  return (
    <>
      {runningSubagents?.length ? (
        <section className="context-section" aria-label="运行中的子代理">
          <div className="context-head">
            <RobotOutlined /> 运行中的子代理 <span className="bg-task-count">{runningSubagents.length}</span>
          </div>
          <ul className="subagent-links">
            {runningSubagents.map((run) => (
              <li key={run.id} className="subagent-link-row">
                <button type="button" className="subagent-link" title={run.prompt || run.name}
                  aria-label={`查看子代理 ${run.name}${run.prompt ? `：${run.prompt}` : ''}`} onClick={() => onOpenSubagent(run.id)}>
                  <LoadingOutlined aria-hidden />
                  <span className="subagent-link-main">
                    <span className="subagent-link-title">
                      <strong title={run.name}>{run.name}</strong>
                      <span className="subagent-link-status">{stopping.has(run.id) ? '正在取消' : '运行中'}</span>
                    </span>
                    {run.prompt && <span className="subagent-link-prompt">{run.prompt}</span>}
                    <span className="subagent-link-meta"><span>{run.activity}</span><RunElapsed startedAt={run.startedAt} /></span>
                  </span>
                  <CaretRightOutlined />
                </button>
                <button type="button" className="icon-btn bg-task-stop subagent-cancel"
                  aria-label={`取消子代理 ${run.name}`} title={`取消子代理：${run.prompt || run.name}`}
                  disabled={stopping.has(run.id)} onClick={() => void stopSubagent(run.id)}>
                  <StopOutlined />
                </button>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {!nativeCodex && <section className="context-section">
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
      </section>}

      <section className="context-section" aria-label="子代理">
        <div className="context-head">
          <RobotOutlined /> 子代理
          {agents.length > 0 && (
            <span className="bg-task-count" title="已启用 / 总数">{enabled.length}/{agents.length}</span>
          )}
          <Button
            size="small"
            type="text"
            icon={<PlusOutlined />}
            className="subagent-create"
            onClick={() =>
              setEditing({
                id: '',
                name: '',
                description: '',
                providerId: providers[0]?.id ?? '',
                modelId: providers[0]?.models?.[0]?.id ?? '',
                instruction: '',
                allowBash: false,
                createdAt: 0,
                updatedAt: 0,
              })
            }
          >
            新建
          </Button>
        </div>
        {agents.length === 0 ? (
          <div className="context-hint">还没有定义子代理。</div>
        ) : (
          <>
            <div className="context-hint">勾选后助手可调用，手动调试无需勾选。后台任务结束后，助手会在本会话继续处理结果。</div>
            <ul className="session-config-agents">
              {agents.map((agent) => {
                const checked = enabled.includes(agent.id)
                return (
                  <li key={agent.id} className={`session-config-agent${checked ? ' enabled' : ''}`}>
                    <div className="session-config-agent-head">
                      <Checkbox checked={checked} onChange={event => void toggleAgent(agent.id, event.target.checked)}>
                        <span className="session-config-agent-name" title={agent.name}>
                          <span>{agent.name}</span>{agent.allowBash && <span className="session-config-bash"> · Bash</span>}
                        </span>
                      </Checkbox>
                      <button type="button" className="icon-btn" aria-label={`调试子代理 ${agent.name}`}
                        title="调试子代理" disabled={!sessionId}
                        onClick={() => setDebugging({ sessionId, agentId: agent.id })}><BugOutlined /></button>
                      <button type="button" className="icon-btn" aria-label={`编辑子代理 ${agent.name}`} title="编辑子代理"
                        onClick={() => setEditing(agent)}><EditOutlined /></button>
                      <button type="button" className="icon-btn danger" aria-label={`删除子代理 ${agent.name}`} title="删除子代理"
                        onClick={() => removeAgent(agent)}><DeleteOutlined /></button>
                    </div>
                    {agent.description && (
                      <div className="session-config-agent-desc" title={agent.description}>{agent.description}</div>
                    )}
                  </li>
                )
              })}
            </ul>
          </>
        )}
      </section>

      {debugTarget && <SubagentDebugModal key={`${sessionId}:${debugTarget.id}`} sessionId={sessionId}
        codex={providers.find(p => p.id === debugTarget.providerId)?.protocol === 'codex-cli'}
        target={debugTarget} onClose={() => setDebugging(null)} />}
      <BackgroundTasks commands={commands} />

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
        <div>
          <Checkbox checked={form.allowBash} onChange={(e) => setForm({ ...form, allowBash: e.target.checked })}>
            允许执行命令（Bash）
          </Checkbox>
          <div className="context-hint">
            命令可以修改文件。使用此子代理的所有会话都会生效，按各会话的审批模式执行；全自动模式下不会询问。
          </div>
        </div>
        <Input.TextArea
          aria-label="系统提示词"
          rows={5}
          placeholder="系统提示词：这个子代理的角色与输出要求。留空使用默认提示词。"
          value={form.instruction}
          onChange={(e) => setForm({ ...form, instruction: e.target.value })}
        />
        <div className="context-hint">系统提示词在子代理启动时读取；已启动的任务不会因保存而改变。</div>
      </Space>
    </Modal>
  )
}
