import { useEffect, useMemo, useRef, useState } from 'react'
import { App as AntApp, Popover, Select, Typography } from 'antd'
import { DownOutlined, ThunderboltOutlined } from '@ant-design/icons'
import { backend, type ProviderView, type Session } from '../api/backend'
import { actionError } from '../lib/errors'
import {
  APPROVAL_LABELS,
  REASONING_HINTS,
  reasoningHint,
  reasoningLabel,
} from './labels'

const { Text } = Typography

interface Props {
  sessionId: string
  providers: ProviderView[]
  /** 协议 → 可选推理级别。当前供应商的档位从这里取。 */
  protocolLevels: Record<string, string[]>
  /** 会话的审批模式。 */
  approval: string
  disabled: boolean
  /** 设置变更成功后通知外层刷新会话。 */
  onSessionChanged: () => void
  /** 审批模式变更。 */
  onApprovalChange: (mode: string) => void
  /** 是否展开弹层；由外部控制，供斜杠命令直接打开。 */
  open?: boolean
  /** 展开状态变化。 */
  onOpenChange?: (open: boolean) => void
  /** 高亮的分区：斜杠命令进来时让用户一眼看到要找的那项。 */
  focus?: PickerSection
}

/** 弹层内的四个分区。 */
export type PickerSection = 'provider' | 'model' | 'reasoning' | 'approval'

/** 被斜杠命令聚焦的分区加高亮，其余保持原样。 */
function sectionClass(focus: PickerSection | undefined, section: PickerSection): string {
  return focus === section ? 'model-picker-section focused' : 'model-picker-section'
}

/** 把供应商 + 模型压成一行触发文案。 */
function triggerLabel(providerName: string, modelLabel: string): string {
  if (!modelLabel) return '选择模型'
  if (!providerName) return modelLabel
  return modelLabel
}

/**
 * 会话级模型控制：触发按钮显示当前模型与审批档位，
 * 点开后再调整供应商、模型、推理级别与审批方式。
 *
 * 切换立即落库，下一轮对话生效；已产生的历史不受影响。
 */
export default function ModelPicker({
  sessionId,
  providers,
  protocolLevels,
  approval,
  disabled,
  onSessionChanged,
  onApprovalChange,
  open: controlledOpen,
  onOpenChange,
  focus,
}: Props) {
  const [session, setSession] = useState<Session | null>(null)
  const [saving, setSaving] = useState(false)
  // 已经尝试回写过的一次机会：防止「回写失败 → 重跑 effect → 再回写」无限循环。
  const healOnceRef = useRef(false)
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false)
  const { message } = AntApp.useApp()
  // 外部传了 open 就是受控组件，否则自己管展开状态。
  const open = controlledOpen ?? uncontrolledOpen
  const setOpen = (next: boolean) => {
    setUncontrolledOpen(next)
    onOpenChange?.(next)
  }

  useEffect(() => {
    let cancelled = false
    backend
      .getSession(sessionId)
      .then((value) => {
        if (!cancelled) setSession(value)
      })
      .catch(() => {
        if (!cancelled) setSession(null)
      })
    return () => {
      cancelled = true
    }
  }, [sessionId])

  // 供应商被删除后会话会失去绑定，此时回落到第一个可用供应商。
  const effectiveProviderId = useMemo(() => {
    if (!session) return undefined
    if (providers.some((p) => p.id === session.providerId)) return session.providerId
    return providers[0]?.id
  }, [providers, session])

  const currentProvider = providers.find((p) => p.id === effectiveProviderId)
  const models = currentProvider?.models ?? []
  // 推理档位由协议决定：Anthropic 没有 minimal，多了 xhigh/max。
  const protocol = currentProvider?.protocol ?? 'openai-chat'
  const levels = protocolLevels[protocol] ?? protocolLevels['openai-chat'] ?? []

  const effectiveModelId = useMemo(() => {
    if (!session) return undefined
    if (models.some((m) => m.id === session.modelId)) return session.modelId
    return models[0]?.id
  }, [models, session])

  const apply = async (providerId: string, modelId: string, reasoning: string) => {
    setSaving(true)
    try {
      await backend.setSessionModel(sessionId, providerId, modelId, reasoning)
      setSession((prev) => (prev ? { ...prev, providerId, modelId, reasoning } : prev))
      onSessionChanged()
    } catch (err) {
      /*
       * 回写失败有两种典型原因：
       *   1. 旧会话的推理档位在新协议下不存在（如 minimal → Anthropic）；
       *   2. 供应商/模型已被删除。
       * 第一种必须显式降级后重试：否则界面显示着回落后的模型，库里却还是空引用，
       * 发送时后端按空引用拒绝——这就是「回显正确但提示未选择模型」。
       */
      if (reasoning !== '') {
        try {
          await backend.setSessionModel(sessionId, providerId, modelId, '')
          setSession((prev) => (prev ? { ...prev, providerId, modelId, reasoning: '' } : prev))
          onSessionChanged()
          return
        } catch (retryErr) {
          message.error(actionError('切换模型失败', retryErr))
          return
        }
      }
      // 没有任何可降级的空间：必须把错误说出来，不能静默留下空引用。
      message.error(actionError('切换模型失败', err))
    } finally {
      setSaving(false)
    }
  }

  /**
   * 把界面展示的回落结果写回数据库。
   *
   * 供应商/模型被删除后，会话上的引用会被清空，此时上面的回落会展示第一个可用模型。
   * 如果只回落不落库，界面看起来“有模型”，发送时后端却按空引用拒绝——
   * 这正是「回显正确但提示未选择模型」的成因。这里在展示的同时一次性持久化。
   */
  useEffect(() => {
    if (!session || saving) return
    const providerId = effectiveProviderId ?? ''
    const modelId = effectiveModelId ?? ''
    if (!providerId || !modelId) return
    if (providerId === session.providerId && modelId === session.modelId) {
      // 已经一致：允许后续真正需要回写时再尝试一次。
      healOnceRef.current = false
      return
    }
    if (healOnceRef.current) return
    healOnceRef.current = true
    void apply(providerId, modelId, session.reasoning)
    // apply 每次渲染都是新引用，只依赖真正会变的取值。
    // saving 必须入依赖：它从 true 回落到 false 时要重跑，否则
    // 「挂载时正好在保存」会让这次回写被永久跳过——界面显示回落模型、
    // 库里仍是空引用，发送时报「未选择模型」。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session, effectiveProviderId, effectiveModelId, saving])

  const handleProviderChange = (providerId: string) => {
    const next = providers.find((p) => p.id === providerId)
    const modelId = next?.models?.[0]?.id ?? ''
    // 换了协议后旧档位可能不存在（如 anthropic 没有 minimal），
    // 这时先落到 none，避免后端直接报错把整个切换拦下。
    const nextLevels = protocolLevels[next?.protocol ?? 'openai-chat'] ?? []
    const current = session?.reasoning ?? ''
    const reasoning = current === '' || nextLevels.includes(current) ? current : 'none'
    void apply(providerId, modelId, reasoning)
  }

  if (!session) {
    return null
  }

  const currentModel = models.find((m) => m.id === effectiveModelId)
  const currentModelLabel = currentModel
    ? currentModel.label && currentModel.label !== currentModel.name
      ? currentModel.label
      : currentModel.name
    : ''
  const blocked = providers.length === 0 || models.length === 0

  const content = (
    <div className="model-picker-panel">
      <div className={sectionClass(focus, 'provider')}>
        <div className="picker-label">供应商</div>
        <Select
          style={{ width: '100%' }}
          size="small"
          value={effectiveProviderId}
          disabled={saving || providers.length === 0}
          placeholder="尚未添加供应商"
          onChange={handleProviderChange}
          options={providers.map((p) => ({ value: p.id, label: p.name }))}
        />
      </div>

      <div className={sectionClass(focus, 'model')}>
        <div className="picker-label">模型</div>
        <Select
          style={{ width: '100%' }}
          size="small"
          value={effectiveModelId}
          disabled={saving || models.length === 0}
          placeholder={models.length === 0 ? '该供应商没有模型' : '选择模型'}
          onChange={(modelId) =>
            void apply(effectiveProviderId ?? '', modelId, session.reasoning)
          }
          options={models.map((m) => ({
            value: m.id,
            label: m.label && m.label !== m.name ? `${m.label} (${m.name})` : m.name,
          }))}
        />
      </div>

      <div className={sectionClass(focus, 'reasoning')}>
        <div className="picker-label">推理级别</div>
        <Select
          style={{ width: '100%' }}
          size="small"
          value={session.reasoning}
          disabled={saving}
          onChange={(reasoning) =>
            void apply(effectiveProviderId ?? '', effectiveModelId ?? '', reasoning)
          }
          options={levels.map((level) => ({
            value: level,
            label: reasoningLabel(level),
          }))}
        />
        <Text style={{ fontSize: 11, color: 'var(--text-muted)' }}>
          {reasoningHint(protocol, session.reasoning) || REASONING_HINTS[session.reasoning] || ''}
        </Text>
      </div>

      <div className={sectionClass(focus, 'approval')}>
        <div className="picker-label">工具审批</div>
        <Select
          style={{ width: '100%' }}
          size="small"
          value={approval || 'suggest'}
          disabled={saving}
          onChange={onApprovalChange}
          options={Object.entries(APPROVAL_LABELS).map(([value, label]) => ({
            value,
            label,
          }))}
        />
        <Text style={{ fontSize: 11, color: 'var(--text-muted)' }}>
          命令以当前用户身份执行，全部放行等于不再确认
        </Text>
      </div>
    </div>
  )

  return (
    <Popover
      content={content}
      trigger="click"
      placement="bottomRight"
      open={open}
      onOpenChange={setOpen}
      arrow={false}
    >
      <button
        type="button"
        className={`model-trigger${blocked ? ' blocked' : ''}`}
        disabled={disabled}
        title="切换供应商、模型、推理级别与审批方式"
      >
        <ThunderboltOutlined style={{ fontSize: 11 }} />
        <span className="model-trigger-name">
          {blocked ? '未配置模型' : triggerLabel(currentProvider?.name ?? '', currentModelLabel)}
        </span>
        <span className="model-trigger-sep">·</span>
        <span>{reasoningLabel(session.reasoning)}</span>
        <span className="model-trigger-sep">·</span>
        <span>{APPROVAL_LABELS[approval] ?? '逐次确认'}</span>
        <DownOutlined style={{ fontSize: 9, opacity: 0.7 }} />
      </button>
    </Popover>
  )
}
