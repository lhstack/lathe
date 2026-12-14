import { useCallback, useEffect, useRef, useState } from 'react'
import {
  Input,
  Button,
  Space,
  Select,
  InputNumber,
  Empty,
  Typography,
  Spin,
  Tooltip,
  Modal,
  Checkbox,
  Tag,
  App as AntApp,
} from 'antd'
import {
  PlusOutlined,
  DeleteOutlined,
  ReloadOutlined,
  ApiOutlined,
  EditOutlined,
  ExperimentOutlined,
  KeyOutlined,
  CloseCircleOutlined,
  DownOutlined,
  RightOutlined,
  CloudDownloadOutlined,
  InfoCircleOutlined,
} from '@ant-design/icons'
import { backend, type ProviderModel, type ProviderView } from '../api/backend'
import { actionError } from '../lib/errors'
import {
  REASONING_LABELS,
  CAPABILITY_HINTS,
  CAPABILITY_LABELS,
  PROTOCOL_HINTS,
  PROTOCOL_LABELS,
  parseCapabilities,
  protocolLabel,
  reasoningHint,
} from '../components/labels'
import { CapabilityField } from '../components/CapabilityPicker'

const { Text } = Typography

interface Props {
  /** 供应商列表变化时通知外层刷新选择器。 */
  onChanged: () => void
}

/** 供应商行的第二列摘要：只显示 host，完整 URL 走 title。 */
function hostOf(baseURL: string): string {
  if (!baseURL) return '默认端点'
  return baseURL.replace(/^https?:\/\//, '').replace(/\/+$/, '')
}

/** 模型列表里的模态单元格：只列非文本能力，悬停给出完整说明。 */
function capabilityTitle(raw: string): string {
  const items = parseCapabilities(raw)
  if (items.length === 0) return '未声明'
  return items
    .map((item) => `${CAPABILITY_LABELS[item] ?? item}：${CAPABILITY_HINTS[item] ?? ''}`)
    .join('\n')
}

/** 模型列表里的输出预算单元格：0 表示不指定，悬停解释这份预算覆盖什么。 */
function outputBudgetTitle(maxOutputTokens: number): string {
  if (maxOutputTokens <= 0) return '不指定输出预算，跟随供应商默认值'
  return `${maxOutputTokens.toLocaleString()} tokens，覆盖思考、正文与工具参数`
}

/** 时间戳按本地时区展示，用于详情弹窗。 */
function formatTime(seconds: number): string {
  if (!seconds) return '—'
  return new Date(seconds * 1000).toLocaleString('zh-CN', { hour12: false })
}

/**
 * 供应商页：可展开的列表式 CRUD。
 *
 * 第一层是供应商行，点行首箭头展开出该供应商的模型列表；
 * 供应商行右侧固定四个动作（详情 / 编辑 / 添加模型 / 删除），
 * 模型行右侧三个动作（详情 / 编辑 / 删除）。
 *
 * 为什么是展开列表而不是左右两栏：模型数量差异极大（1~几十个），
 * 两栏会让右侧详情在只有一个模型时留出大片空白，而列表式能按需展开，
 * 也天然表达「先有供应商，供应商下面才是模型」的从属关系。
 */
export default function ProvidersPage({ onChanged }: Props) {
  const [providers, setProviders] = useState<ProviderView[]>([])
  // 协议 → 可选推理级别：模型编辑弹窗按所属供应商的协议取档位。
  const [protocolLevels, setProtocolLevels] = useState<Record<string, string[]>>({})
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  // 展开的供应商 id；默认展开第一个，其余按需点开。
  const [expanded, setExpanded] = useState<string[]>([])
  // 只做一次默认展开，用户手动收起后不再强行展开。
  const initialExpandDone = useRef(false)
  // 远端模型导入弹窗。
  const [remote, setRemote] = useState<{ provider: ProviderView; names: string[] } | null>(null)
  const [picked, setPicked] = useState<string[]>([])
  const { message, modal } = AntApp.useApp()

  const refresh = useCallback(async () => {
    setLoading(true)
    try {
      const list = await backend.listProviders()
      setProviders(list)
      if (!initialExpandDone.current && list.length > 0) {
        initialExpandDone.current = true
        setExpanded([list[0].id])
      }
    } catch (err) {
      message.error(actionError('加载供应商失败', err))
    } finally {
      setLoading(false)
    }
  }, [message])

  useEffect(() => {
    void refresh()
    backend
      .protocolReasoningLevels()
      .then(setProtocolLevels)
      .catch(() => setProtocolLevels({}))
  }, [refresh])

  // 某个协议下的推理档位；未知协议按 OpenAI 兼容处理。
  const levelsFor = (protocol: string) =>
    protocolLevels[protocol] ?? protocolLevels['openai-chat'] ?? []

  const toggleExpand = (providerId: string) => {
    setExpanded((prev) =>
      prev.includes(providerId) ? prev.filter((id) => id !== providerId) : [...prev, providerId],
    )
  }

  // ---------- 供应商写操作 ----------

  /**
   * 新建供应商。
   *
   * 后端必然为新建的供应商落一个模型（真实的落 gpt-4o-mini，mock 落全部内置名），
   * 表单里如实写明，避免用户以为「只建了供应商」而在模型列表里看到意外条目。
   */
  const handleCreateProvider = () => {
    let name = ''
    let baseURL = ''
    let apiKey = ''
    let protocol = 'openai-chat'
    modal.confirm({
      title: '新建供应商',
      width: 540,
      content: (
        <Space direction="vertical" style={{ width: '100%' }} size={8}>
          <Input
            autoFocus
            placeholder="名称，例如 OpenAI / 本地 Ollama / Anthropic"
            onChange={(e) => {
              name = e.target.value
            }}
          />
          <Select
            style={{ width: '100%' }}
            defaultValue={protocol}
            options={Object.entries(PROTOCOL_LABELS).map(([value, label]) => ({
              value,
              label,
            }))}
            onChange={(value) => {
              protocol = value
            }}
          />
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            {PROTOCOL_HINTS['openai-chat']}；{PROTOCOL_HINTS.anthropic}。
            协议决定请求形状与推理参数，后期可在这里修改。
          </Text>
          <Input
            placeholder={
              protocol === 'anthropic'
                ? 'Base URL，留空用 https://api.anthropic.com'
                : 'Base URL，留空用 https://api.openai.com/v1'
            }
            onChange={(e) => {
              baseURL = e.target.value
            }}
          />
          <Input.Password
            placeholder="API Key"
            onChange={(e) => {
              apiKey = e.target.value
            }}
          />
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            创建时会自动登记一个默认模型（OpenAI 兼容落 gpt-4o-mini，
            Anthropic 落 claude-sonnet-4-5），之后可以在模型列表里改名、删除或继续添加。
          </Text>
        </Space>
      ),
      okText: '创建',
      cancelText: '取消',
      onOk: async () => {
        if (!name.trim()) {
          message.warning('供应商名称必填')
          throw new Error('name required')
        }
        if (!apiKey.trim()) {
          message.warning('API Key 必填')
          throw new Error('api key required')
        }
        setBusy(true)
        try {
          const created = await backend.createProvider(
            name.trim(),
            baseURL.trim(),
            apiKey.trim(),
            '',
            protocol,
          )
          await refresh()
          // 新建后直接展开，用户马上能看到自动落下的默认模型。
          setExpanded((prev) => (prev.includes(created.id) ? prev : [...prev, created.id]))
          onChanged()
          message.success('供应商已创建')
        } catch (err) {
          message.error(actionError('创建供应商失败', err))
          throw err
        } finally {
          setBusy(false)
        }
      },
    })
  }

  /** 一键创建离线 Mock 供应商，让整条链路无需真实凭据即可验证。 */
  const handleCreateMockProvider = async () => {
    setBusy(true)
    try {
      const created = await backend.createProvider('mock', '', '', '', 'openai-chat')
      await refresh()
      setExpanded((prev) => (prev.includes(created.id) ? prev : [...prev, created.id]))
      onChanged()
      message.success('已添加离线 Mock 供应商，可直接开始对话')
    } catch (err) {
      message.error(actionError('添加离线供应商失败', err))
    } finally {
      setBusy(false)
    }
  }

  const handleEditProvider = (provider: ProviderView) => {
    let name = provider.name
    let baseURL = provider.baseURL
    let apiKey = ''
    let protocol = provider.protocol || 'openai-chat'
    modal.confirm({
      title: `编辑供应商「${provider.name}」`,
      width: 540,
      content: (
        <Space direction="vertical" style={{ width: '100%' }} size={8}>
          <Input
            defaultValue={provider.name}
            placeholder="名称"
            onChange={(e) => {
              name = e.target.value
            }}
          />
          <Input
            defaultValue={provider.baseURL}
            placeholder="Base URL"
            onChange={(e) => {
              baseURL = e.target.value
            }}
          />
          <Select
            style={{ width: '100%' }}
            defaultValue={protocol}
            options={Object.entries(PROTOCOL_LABELS).map(([value, label]) => ({
              value,
              label,
            }))}
            onChange={(value) => {
              protocol = value
            }}
          />
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            {PROTOCOL_HINTS[protocol] ?? ''}
            {protocol !== provider.protocol
              ? '；切换协议后，模型上不适用于新协议的推理级别会在会话里被拒绝，需要重新选档。'
              : ''}
          </Text>
          <Input.Password
            placeholder={provider.hasAPIKey ? '留空则保留原密钥' : 'API Key'}
            onChange={(e) => {
              apiKey = e.target.value
            }}
          />
        </Space>
      ),
      okText: '保存',
      cancelText: '取消',
      onOk: async () => {
        try {
          await backend.updateProvider(provider.id, name.trim(), baseURL.trim(), apiKey, protocol)
          await refresh()
          onChanged()
          message.success('已保存')
        } catch (err) {
          message.error(actionError('保存供应商失败', err))
          throw err
        }
      },
    })
  }

  const handleDeleteProvider = (provider: ProviderView) => {
    const modelCount = provider.models?.length ?? 0
    modal.confirm({
      title: `删除供应商「${provider.name}」？`,
      content:
        modelCount > 0
          ? `该供应商下的 ${modelCount} 个模型会被一并删除，引用它的会话需要重新选择模型。`
          : '引用该供应商的会话需要重新选择模型。',
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          await backend.deleteProvider(provider.id)
          await refresh()
          onChanged()
          message.success('已删除')
        } catch (err) {
          message.error(actionError('删除失败', err))
        }
      },
    })
  }

  /** 只更换密钥：与编辑名称/地址分开，避免改密钥时误改地址。 */
  const handleReplaceKey = (provider: ProviderView) => {
    let apiKey = ''
    modal.confirm({
      title: `更换「${provider.name}」的 API 密钥`,
      width: 520,
      content: (
        <Space direction="vertical" style={{ width: '100%' }}>
          <Text style={{ color: 'var(--text-muted)', fontSize: 11.5 }}>
            当前密钥：{provider.apiKeyPreview || '未设置'}。已保存的密钥不能查看或局部编辑，只能整体替换。
          </Text>
          <Input.Password
            autoFocus
            placeholder="粘贴完整的新密钥"
            onChange={(e) => {
              apiKey = e.target.value
            }}
          />
        </Space>
      ),
      okText: '保存',
      cancelText: '取消',
      onOk: async () => {
        if (!apiKey.trim()) {
          message.warning('新密钥不能为空')
          throw new Error('api key required')
        }
        try {
          await backend.updateProvider(
            provider.id,
            provider.name,
            provider.baseURL,
            apiKey.trim(),
            provider.protocol,
          )
          await refresh()
          onChanged()
          message.success('密钥已更新')
        } catch (err) {
          message.error(actionError('更新失败', err))
          throw err
        }
      },
    })
  }

  /** 清除密钥：清除后该供应商立即失去认证，必须显式确认。 */
  const handleClearKey = (provider: ProviderView) => {
    modal.confirm({
      title: `清除「${provider.name}」的 API 密钥？`,
      content: '清除后使用该供应商的请求会因缺少认证而失败，需要重新填写密钥。',
      okText: '清除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          // 后端把空密钥视为「保留原值」，因此清除走独立的 store 路径。
          await backend.clearProviderKey(provider.id)
          await refresh()
          onChanged()
          message.success('密钥已清除')
        } catch (err) {
          message.error(actionError('清除失败', err))
        }
      },
    })
  }

  /** 供应商详情：只读展示，不做任何写操作。 */
  const handleProviderDetail = (provider: ProviderView) => {
    const models = provider.models ?? []
    modal.info({
      title: `供应商「${provider.name}」`,
      width: 560,
      okText: '关闭',
      content: (
        <div className="detail-list">
          <div className="detail-row">
            <span className="detail-key">ID</span>
            <code className="detail-value">{provider.id}</code>
          </div>
          <div className="detail-row">
            <span className="detail-key">协议</span>
            <span className="detail-value">
              {protocolLabel(provider.protocol)}
              <span style={{ color: 'var(--text-muted)' }}>
                {' · '}
                {PROTOCOL_HINTS[provider.protocol] ?? ''}
              </span>
            </span>
          </div>
          <div className="detail-row">
            <span className="detail-key">Base URL</span>
            <code className="detail-value">{provider.baseURL || '（默认端点）'}</code>
          </div>
          <div className="detail-row">
            <span className="detail-key">API 密钥</span>
            <span className="detail-value">
              {provider.hasAPIKey ? `已设置 · ${provider.apiKeyPreview}` : '未设置'}
            </span>
          </div>
          <div className="detail-row">
            <span className="detail-key">模型</span>
            <span className="detail-value">{models.length} 个</span>
          </div>
          <div className="detail-row">
            <span className="detail-key">模型清单</span>
            <span className="detail-value">
              {models.length === 0
                ? '—'
                : models.map((m) => m.name).join('、')}
            </span>
          </div>
        </div>
      ),
    })
  }

  // ---------- 模型写操作 ----------

  /**
   * 添加模型：支持一次输入多个。
   *
   * 一个端点常有同族多个模型（如 gpt-4o / gpt-4o-mini），
   * 一次一个弹窗加太慢，这里按行拆分逐个创建。
   */
  const handleAddModels = (provider: ProviderView) => {
    let raw = ''
    let label = ''
    let contextWindow = 64000
    // 输出预算默认 0（不指定），与后端「0 = 跟随供应商语义」一致。
    let maxOutputTokens = 0
    // 只支持文本：新建模型默认不声明图片能力，避免把图发给不支持的端点。
    let capabilities: string[] = ['text']
    modal.confirm({
      title: `为「${provider.name}」添加模型`,
      width: 540,
      content: (
        <Space direction="vertical" style={{ width: '100%' }} size={8}>
          <Input.TextArea
            autoFocus
            rows={4}
            placeholder={'模型 ID，一行一个，例如\ngpt-4o-mini\ngpt-4o'}
            onChange={(e) => {
              raw = e.target.value
            }}
          />
          <Input
            placeholder="显示名称（可选，留空则与模型 ID 相同）"
            onChange={(e) => {
              label = e.target.value
            }}
          />
          <InputNumber
            style={{ width: '100%' }}
            defaultValue={64000}
            min={1000}
            addonBefore="上下文 tokens"
            onChange={(value) => {
              contextWindow = value ?? 64000
            }}
          />
          <InputNumber
            style={{ width: '100%' }}
            defaultValue={0}
            min={0}
            addonBefore="最大输出 tokens"
            placeholder="0 表示跟随供应商默认"
            onChange={(value) => {
              maxOutputTokens = value ?? 0
            }}
          />
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            输出预算是思考、正文与工具参数共享的总额。思考重的模型请给大一些，
            否则思考会先把预算用完，表现为「回复是空的，却显示完成」。
          </Text>
          <CapabilityField
            initialValue={capabilities}
            onChange={(next) => {
              capabilities = next
            }}
          />
        </Space>
      ),
      okText: '添加',
      cancelText: '取消',
      onOk: async () => {
        const names = raw
          .split('\n')
          .map((item) => item.trim())
          .filter(Boolean)
        if (names.length === 0) {
          message.warning('模型 ID 必填')
          throw new Error('model name required')
        }
        setBusy(true)
        try {
          for (const name of names) {
            await backend.createModel(provider.id, name, label.trim(), contextWindow, maxOutputTokens, capabilities)
          }
          await refresh()
          setExpanded((prev) => (prev.includes(provider.id) ? prev : [...prev, provider.id]))
          onChanged()
          message.success(`已添加 ${names.length} 个模型`)
        } catch (err) {
          message.error(actionError('添加模型失败', err))
          throw err
        } finally {
          setBusy(false)
        }
      },
    })
  }

  const handleEditModel = (model: ProviderModel, provider: ProviderView) => {
    let label = model.label
    let contextWindow = model.contextWindow
    let maxOutputTokens = model.maxOutputTokens
    let reasoning = model.reasoning
    let capabilities = parseCapabilities(model.capabilities)
    // 档位跟供应商协议走：Anthropic 没有 minimal，多了 xhigh/max。
    const levels = levelsFor(provider.protocol)
    modal.confirm({
      title: `编辑模型 ${model.name}`,
      width: 540,
      content: (
        <Space direction="vertical" style={{ width: '100%' }} size={8}>
          <Input
            defaultValue={model.label}
            placeholder="显示名称"
            onChange={(e) => {
              label = e.target.value
            }}
          />
          <InputNumber
            style={{ width: '100%' }}
            defaultValue={model.contextWindow}
            min={1000}
            addonBefore="上下文 tokens"
            onChange={(value) => {
              contextWindow = value ?? 64000
            }}
          />
          <InputNumber
            style={{ width: '100%' }}
            defaultValue={model.maxOutputTokens}
            min={0}
            addonBefore="最大输出 tokens"
            placeholder="0 表示跟随供应商默认"
            onChange={(value) => {
              maxOutputTokens = value ?? 0
            }}
          />
          <Select
            style={{ width: '100%' }}
            defaultValue={model.reasoning}
            options={[
              { value: '', label: REASONING_LABELS[''] ?? '默认（不指定）' },
              ...levels.map((level) => ({
                value: level,
                label: `${REASONING_LABELS[level] ?? level} — ${reasoningHint(provider.protocol, level)}`,
              })),
            ]}
            onChange={(value) => {
              reasoning = value
            }}
          />
          <CapabilityField
            initialValue={capabilities}
            onChange={(next) => {
              capabilities = next
            }}
          />
        </Space>
      ),
      okText: '保存',
      cancelText: '取消',
      onOk: async () => {
        try {
          await backend.updateModel(model.id, label.trim(), contextWindow, maxOutputTokens, reasoning, capabilities)
          await refresh()
          onChanged()
          message.success('已保存')
        } catch (err) {
          message.error(actionError('保存模型失败', err))
          throw err
        }
      },
    })
  }

  const handleDeleteModel = (model: ProviderModel) => {
    modal.confirm({
      title: `删除模型「${model.label || model.name}」？`,
      content: '引用该模型的会话需要重新选择模型。',
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          await backend.deleteModel(model.id)
          await refresh()
          onChanged()
          message.success('已删除')
        } catch (err) {
          message.error(actionError('删除失败', err))
        }
      },
    })
  }

  /** 模型详情：只读展示，含落库时间。 */
  const handleModelDetail = (model: ProviderModel, providerName: string) => {
    modal.info({
      title: `模型 ${model.name}`,
      width: 520,
      okText: '关闭',
      content: (
        <div className="detail-list">
          <div className="detail-row">
            <span className="detail-key">模型 ID</span>
            <code className="detail-value">{model.name}</code>
          </div>
          <div className="detail-row">
            <span className="detail-key">显示名称</span>
            <span className="detail-value">{model.label || '（与模型 ID 相同）'}</span>
          </div>
          <div className="detail-row">
            <span className="detail-key">所属供应商</span>
            <span className="detail-value">{providerName}</span>
          </div>
          <div className="detail-row">
            <span className="detail-key">上下文窗口</span>
            <span className="detail-value">
              {model.contextWindow > 0 ? `${model.contextWindow.toLocaleString()} tokens` : '未设置'}
            </span>
          </div>
          <div className="detail-row">
            <span className="detail-key">默认推理级别</span>
            <span className="detail-value">
              {model.reasoning ? (REASONING_LABELS[model.reasoning] ?? model.reasoning) : '跟随供应商默认'}
            </span>
          </div>
          <div className="detail-row">
            <span className="detail-key">输入模态</span>
            <span className="detail-value">
              {parseCapabilities(model.capabilities)
                .map((item) => CAPABILITY_LABELS[item] ?? item)
                .join(' · ') || '文本'}
            </span>
          </div>
          <div className="detail-row">
            <span className="detail-key">创建时间</span>
            <span className="detail-value">{formatTime(model.createdAt)}</span>
          </div>
        </div>
      ),
    })
  }

  // ---------- 远端导入 ----------

  /**
   * 探测远端模型后让用户挑选要导入的条目。
   *
   * 不直接全量同步：一个 OpenAI 兼容端点常返回几十个模型，
   * 全导进来会把模型选择器变成垃圾场。
   */
  const handleProbeRemote = async (provider: ProviderView) => {
    setBusy(true)
    try {
      const ids = await backend.testProvider(provider.id)
      if (ids.length === 0) {
        message.warning('连接成功，但该供应商未返回任何模型')
        return
      }
      const local = new Set((provider.models ?? []).map((m) => m.name))
      const fresh = ids.filter((name) => !local.has(name))
      if (fresh.length === 0) {
        message.info(`远端返回 ${ids.length} 个模型，全部已在本地`)
        return
      }
      setRemote({ provider, names: ids })
      setPicked(fresh)
    } catch (err) {
      // 探测失败必须把服务端错误原文报出，不做静默回退。
      message.error(actionError('获取远端模型失败', err))
    } finally {
      setBusy(false)
    }
  }

  const commitRemoteSelection = async () => {
    if (!remote) return
    if (picked.length === 0) {
      message.warning('还没有勾选要导入的模型')
      throw new Error('nothing selected')
    }
    setBusy(true)
    try {
      await backend.syncModels(remote.provider.id, picked)
      await refresh()
      setExpanded((prev) =>
        prev.includes(remote.provider.id) ? prev : [...prev, remote.provider.id],
      )
      onChanged()
      message.success(`已导入 ${picked.length} 个模型`)
      setRemote(null)
      setPicked([])
    } catch (err) {
      message.error(actionError('导入模型失败', err))
      throw err
    } finally {
      setBusy(false)
    }
  }

  const remoteLocal = new Set((remote?.provider.models ?? []).map((m) => m.name))
  const totalModels = providers.reduce((sum, p) => sum + (p.models?.length ?? 0), 0)

  return (
    <div className="page-pane">
      <div className="page-head">
        <div>
          <div className="page-title">供应商</div>
          <div className="page-sub">
            先建供应商，再在它下面添加模型；协议按供应商选，推理档位跟着协议走
          </div>
        </div>
        <Space size={6}>
          <Button size="small" icon={<ReloadOutlined />} loading={loading} onClick={() => void refresh()}>
            刷新
          </Button>
          <Button
            size="small"
            icon={<ExperimentOutlined />}
            loading={busy}
            onClick={() => void handleCreateMockProvider()}
          >
            离线 Mock
          </Button>
          <Button size="small" type="primary" icon={<PlusOutlined />} onClick={handleCreateProvider}>
            新建供应商
          </Button>
        </Space>
      </div>

      <div className="providers-body">
        {loading && providers.length === 0 ? (
          <div className="providers-loading">
            <Spin />
          </div>
        ) : providers.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={<span style={{ fontSize: 12 }}>还没有供应商，先建一个</span>}
            style={{ marginTop: 48 }}
          >
            <Space>
              <Button type="primary" icon={<PlusOutlined />} onClick={handleCreateProvider}>
                新建供应商
              </Button>
              <Button icon={<ExperimentOutlined />} onClick={() => void handleCreateMockProvider()}>
                添加离线 Mock
              </Button>
            </Space>
          </Empty>
        ) : (
          <>
            <div className="providers-summary">
              {providers.length} 个供应商 · {totalModels} 个模型
            </div>
            {providers.map((provider) => {
              const models = provider.models ?? []
              const isOpen = expanded.includes(provider.id)
              return (
                <section key={provider.id} className={`provider-row${isOpen ? ' open' : ''}`}>
                  <div className="provider-row-head">
                    <button
                      type="button"
                      className="provider-toggle"
                      onClick={() => toggleExpand(provider.id)}
                      title={isOpen ? '收起模型' : '展开模型'}
                      aria-expanded={isOpen}
                    >
                      {isOpen ? (
                        <DownOutlined style={{ fontSize: 10 }} />
                      ) : (
                        <RightOutlined style={{ fontSize: 10 }} />
                      )}
                    </button>
                    <button
                      type="button"
                      className="provider-row-main"
                      onClick={() => toggleExpand(provider.id)}
                    >
                      <ApiOutlined className="provider-icon" />
                      <span className="provider-name">{provider.name}</span>
                      <span
                        className={`provider-protocol${provider.protocol === 'anthropic' ? ' anthropic' : ''}`}
                        title={PROTOCOL_HINTS[provider.protocol] ?? ''}
                      >
                        {provider.protocol === 'anthropic' ? 'Anthropic' : 'OpenAI 兼容'}
                      </span>
                      <span className="provider-count">{models.length} 个模型</span>
                      <span className="provider-host" title={provider.baseURL}>
                        {hostOf(provider.baseURL)}
                      </span>
                      <span
                        className={`provider-flag${provider.hasAPIKey ? '' : ' missing'}`}
                        title={provider.hasAPIKey ? provider.apiKeyPreview : '未设置密钥'}
                      >
                        {provider.hasAPIKey ? (
                          <KeyOutlined />
                        ) : (
                          <CloseCircleOutlined />
                        )}
                        {provider.hasAPIKey ? '已配置密钥' : '无密钥'}
                      </span>
                    </button>
                    <Space size={2} className="provider-row-actions">
                      <Tooltip title="详情">
                        <Button
                          size="small"
                          type="text"
                          icon={<InfoCircleOutlined />}
                          onClick={() => handleProviderDetail(provider)}
                        />
                      </Tooltip>
                      <Tooltip title="编辑">
                        <Button
                          size="small"
                          type="text"
                          icon={<EditOutlined />}
                          disabled={busy}
                          onClick={() => handleEditProvider(provider)}
                        />
                      </Tooltip>
                      <Tooltip title="添加模型">
                        <Button
                          size="small"
                          type="text"
                          icon={<PlusOutlined />}
                          disabled={busy}
                          onClick={() => handleAddModels(provider)}
                        />
                      </Tooltip>
                      <Tooltip title="删除供应商">
                        <Button
                          size="small"
                          type="text"
                          danger
                          icon={<DeleteOutlined />}
                          onClick={() => handleDeleteProvider(provider)}
                        />
                      </Tooltip>
                    </Space>
                  </div>

                  {isOpen ? (
                    <div className="provider-row-body">
                      <div className="provider-models-head">
                        <span className="provider-models-title">模型 ({models.length})</span>
                        <Space size={4}>
                          <Button
                            size="small"
                            type="text"
                            icon={<KeyOutlined />}
                            onClick={() => handleReplaceKey(provider)}
                          >
                            更换密钥
                          </Button>
                          {provider.hasAPIKey ? (
                            <Button
                              size="small"
                              type="text"
                              icon={<CloseCircleOutlined />}
                              onClick={() => handleClearKey(provider)}
                            >
                              清除密钥
                            </Button>
                          ) : null}
                          <Button
                            size="small"
                            type="text"
                            icon={<CloudDownloadOutlined />}
                            loading={busy}
                            onClick={() => void handleProbeRemote(provider)}
                          >
                            获取远端模型
                          </Button>
                          <Button
                            size="small"
                            type="text"
                            icon={<PlusOutlined />}
                            onClick={() => handleAddModels(provider)}
                          >
                            手动添加
                          </Button>
                        </Space>
                      </div>

                      {models.length === 0 ? (
                        <div className="model-empty">
                          这个供应商还没有模型。点「获取远端模型」按端点声明导入，或「手动添加」逐个填。
                        </div>
                      ) : (
                        <div className="model-table">
                          <div className="model-row model-head">
                            <span>名称</span>
                            <span>显示名</span>
                            <span>上下文</span>
                            <span>输出</span>
                            <span>推理</span>
                            <span>模态</span>
                            <span className="model-actions-head">操作</span>
                          </div>
                          {models.map((model) => (
                            <div key={model.id} className="model-row">
                              <code className="model-name" title={model.name}>
                                {model.name}
                              </code>
                              <span className="model-label" title={model.label || model.name}>
                                {model.label || model.name}
                              </span>
                              <span className="model-ctx">
                                {model.contextWindow > 0
                                  ? `${model.contextWindow.toLocaleString()}`
                                  : '—'}
                              </span>
                              {/* 输出预算必须能在列表里看到：它是「回复为空却显示完成」的直接成因，
                                  只藏在编辑弹窗里的话用户无从判断自己是不是撞了上限。 */}
                              <span className="model-out" title={outputBudgetTitle(model.maxOutputTokens)}>
                                {model.maxOutputTokens > 0
                                  ? `${model.maxOutputTokens.toLocaleString()}`
                                  : '默认'}
                              </span>
                              <span className="model-reasoning">
                                {model.reasoning ? (
                                  <Tag bordered={false} style={{ fontSize: 10, marginInlineEnd: 0 }}>
                                    {REASONING_LABELS[model.reasoning] ?? model.reasoning}
                                  </Tag>
                                ) : (
                                  '—'
                                )}
                              </span>
                              {/* 模态必须回到列表里：它是界面上唯一能看见「已开启读图/读视频」的地方，
                                  只存在库里等于用户选完看不出区别。 */}
                              <span className="model-caps" title={capabilityTitle(model.capabilities)}>
                                {parseCapabilities(model.capabilities)
                                  .filter((item) => item !== 'text')
                                  .map((item) => CAPABILITY_LABELS[item] ?? item)
                                  .join('·') || '文本'}
                              </span>
                              <span className="model-actions">
                                <Tooltip title="详情">
                                  <Button
                                    size="small"
                                    type="text"
                                    icon={<InfoCircleOutlined />}
                                    onClick={() => handleModelDetail(model, provider.name)}
                                  />
                                </Tooltip>
                                <Tooltip title="编辑">
                                  <Button
                                    size="small"
                                    type="text"
                                    icon={<EditOutlined />}
                                    onClick={() => handleEditModel(model, provider)}
                                  />
                                </Tooltip>
                                <Tooltip title="删除">
                                  <Button
                                    size="small"
                                    type="text"
                                    danger
                                    icon={<DeleteOutlined />}
                                    onClick={() => handleDeleteModel(model)}
                                  />
                                </Tooltip>
                              </span>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  ) : null}
                </section>
              )
            })}
          </>
        )}
      </div>

      <Modal
        open={remote !== null}
        title={`导入「${remote?.provider.name ?? ''}」的模型`}
        width={560}
        okText={`导入${picked.length ? ` ${picked.length} 个` : ''}`}
        cancelText="取消"
        confirmLoading={busy}
        onCancel={() => {
          setRemote(null)
          setPicked([])
        }}
        onOk={() => void commitRemoteSelection()}
      >
        <Space direction="vertical" style={{ width: '100%' }}>
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            远端共返回 {remote?.names.length ?? 0} 个模型。已在本地的不重复导入，勾选后只同步选中项。
          </Text>
          <div className="remote-model-list">
            {(remote?.names ?? []).map((name) => {
              const exists = remoteLocal.has(name)
              return (
                <Checkbox
                  key={name}
                  checked={exists || picked.includes(name)}
                  disabled={exists}
                  onChange={(e) =>
                    setPicked((prev) =>
                      e.target.checked ? [...prev, name] : prev.filter((item) => item !== name),
                    )
                  }
                >
                  <span className="remote-model-name">{name}</span>
                  {exists ? (
                    <Tag bordered={false} style={{ fontSize: 10, marginInlineStart: 6 }}>
                      已在本地
                    </Tag>
                  ) : null}
                </Checkbox>
              )
            })}
          </div>
        </Space>
      </Modal>
    </div>
  )
}
