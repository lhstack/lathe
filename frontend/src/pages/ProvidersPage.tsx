import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import {
  Input,
  Checkbox,
  Button,
  Dropdown,
  Space,
  Select,
  Segmented,
  InputNumber,
  Empty,
  Typography,
  Spin,
  Tooltip,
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
  MoreOutlined,
} from '@ant-design/icons'
import { backend, type NativeToolRule, type ProviderModel, type ProviderView, type ResponsesOptions } from '../api/backend'
import { isWeb } from '../api/web'
import { matchingTools, modelCapabilities, modelTools, supportedCapabilities } from '../lib/nativeTools'
import { actionError } from '../lib/errors'
import {
  REASONING_LABELS,
  CAPABILITY_LABELS,
  PROTOCOL_HINTS,
  PROTOCOL_LABELS,
  isCLI,
  protocolLabel,
  reasoningHint,
} from '../components/labels'
import CapabilityPicker, { CapabilityField } from '../components/CapabilityPicker'
import { ProviderModelTable, RemoteModelModal, type ModelChoice } from './ProviderModels'
import { GenerationPage, GenerationTabs } from './GenerationPage'

const { Text } = Typography

// confirm 的 content 是静态节点。ID 和工具必须由同一个子组件维护，避免改 ID 后仍提交隐藏的权限。
function NewModelFields({ providerId, protocol, gateway, rules, onChange, children }: {
  providerId: string
  gateway: boolean
  protocol: string
  rules: NativeToolRule[]
  onChange: (names: string[], caps: string[]) => void
  children: ReactNode
}) {
  const [ids, setIds] = useState<string[]>([])
  const [caps, setCaps] = useState(['text'])
  const [codexAudio, setCodexAudio] = useState(false)
  const { message } = AntApp.useApp()
  useEffect(() => {
    if (protocol !== 'codex-cli' || !ids.length) return
    let current = true
    const timer = window.setTimeout(() => {
      void backend.codexAudioSupported(providerId, ids).then(enabled => {
        if (current) setCodexAudio(enabled)
      }).catch(err => {
        if (current) message.error(actionError('读取 Codex 音频能力失败', err))
      })
    }, 180)
    return () => { current = false; window.clearTimeout(timer) }
  }, [providerId, protocol, ids, message])
  const update = (names: string[], values: string[]) => {
    const changed = protocol === 'codex-cli' && names !== ids
    if (changed) setCodexAudio(false)
    const next = supportedCapabilities(changed ? values.filter(v => v !== 'audio') : values, matchingTools(rules, protocol, names, gateway))
    setIds(names)
    setCaps(next)
    onChange(names, next)
  }
  return <Space direction="vertical" style={{ width: '100%' }} size={8}>
    <Input.TextArea autoFocus rows={4} aria-label="模型 ID"
      placeholder={isCLI(protocol) ? '客户端支持的模型 ID，一行一个' : '模型 ID，一行一个，例如\ngpt-4o-mini\ngpt-4o'}
      onChange={e => update(e.target.value.split('\n').map(name => name.trim()).filter(Boolean), caps)} />
    {children}
    {ids.length > 1 && <Text type="secondary">仅列出所有输入模型都支持的原生工具。</Text>}
    {gateway && <Text type="secondary">自定义 ID 使用 DeepSeek Flash 工具格式，请仅勾选网关支持的工具。</Text>}
    <CapabilityPicker protocol={protocol} codexAudio={codexAudio} value={caps} tools={matchingTools(rules, protocol, ids, gateway)} onChange={next => update(ids, next)} />
  </Space>
}

const protocolURLs: Record<string, string> = {
  'openai-chat': 'https://api.openai.com/v1',
  'openai-responses': 'https://api.openai.com/v1',
  'deepseek-responses': 'https://api.deepseek.com',
  anthropic: 'https://api.anthropic.com',
  gemini: 'https://generativelanguage.googleapis.com',
  'codex-cli': 'https://api.openai.com/v1',
  'claude-cli': 'https://api.anthropic.com',
}

const defaultResponses: ResponsesOptions = { instructionMode: 'native', transport: 'sse', cacheTTL: '', diagnostics: false }

const cliSources = { official: '官方登录', key: 'API Key', local: '本地配置' }
const needsKey = (p: ProviderView) => !isCLI(p.protocol) || p.responses?.cliAuth === 'key'
const sourceLabel = (p: ProviderView) => cliSources[p.responses?.cliAuth ?? 'official']
const providerHost = (p: ProviderView) => needsKey(p) ? hostOf(p.baseURL) : sourceLabel(p)

function isResponsesProtocol(protocol: string) {
  return protocol === 'openai-responses' || protocol === 'deepseek-responses'
}

// 表单不是警告确认，标题和输入区使用完整宽度。
const providerFormDialog = { className: 'provider-form-dialog', icon: null, centered: true }

function CodexLogin() {
  const { message } = AntApp.useApp()
  const current = useRef<string | null>(null)
  const cancelling = useRef<string | null>(null)
  const [state, setState] = useState<'idle' | 'waiting' | 'cancelling' | 'success'>('idle')
  const pending = state === 'waiting' || state === 'cancelling'

  useEffect(() => () => {
    const id = current.current
    current.current = null
    if (id) void backend.cancelCodexLogin(id).catch(err => message.error(actionError('停止授权失败', err)))
  }, [message])

  async function login() {
    if (current.current) return
    const id = crypto.randomUUID()
    current.current = id
    setState('waiting')
    try {
      await backend.loginCodex(id)
      if (current.current === id) setState(cancelling.current === id ? 'idle' : 'success')
    } catch (err) {
      if (current.current !== id) return
      setState('idle')
      if (cancelling.current !== id) message.error(actionError('ChatGPT 授权失败', err))
    } finally {
      if (current.current === id) current.current = null
    }
  }

  async function cancel() {
    const id = current.current
    if (!id || cancelling.current === id) return
    cancelling.current = id
    setState('cancelling')
    try {
      await backend.cancelCodexLogin(id)
      // Keep the attempt locked until the original RPC reaps its process.
    } catch (err) {
      if (current.current !== id) return
      cancelling.current = null
      setState('waiting')
      message.error(actionError('停止授权失败', err))
    }
  }

  return <Space wrap>
    <Button icon={<KeyOutlined />} disabled={pending} loading={pending} onClick={() => void login()}>使用 ChatGPT 授权</Button>
    {pending && <Button disabled={state === 'cancelling'} onClick={() => void cancel()}>取消授权</Button>}
    <Text type="secondary" role="status">{state === 'success' ? '已确认 Codex 登录，供应商尚未保存' :
      pending ? '请在系统浏览器中完成授权' : '登录状态由本机 Codex 保存，与供应商表单的保存无关。'}</Text>
  </Space>
}

// 静态 confirm 弹窗不会随外层变量变化重绘，协议说明和地址提示由表单自己维护。
function ProtocolFields({ initial, creating, url, hasKey, onKey, onProtocol, onURL, responses, onResponses }: {
  creating?: boolean
  hasKey?: boolean
  onKey: (value: string) => void
  responses: ResponsesOptions
  onResponses: (value: ResponsesOptions) => void
  initial: string
  url?: string
  onProtocol: (value: string) => void
  onURL: (value: string) => void
}) {
  const [protocol, setProtocol] = useState(initial)
  const [options, setOptions] = useState(responses)
  const [endpoint, setEndpoint] = useState(url ?? '')
  const [key, setKey] = useState('')
  const cli = isCLI(protocol)
  const source = options.cliAuth ?? 'official'
  const resetCredentials = () => {
    setEndpoint(''); onURL('')
    setKey(''); onKey('')
  }
  const drafts = useRef(new Map<string, ResponsesOptions>())
  const isResponses = isResponsesProtocol(protocol)
  const updateOptions = (next: ResponsesOptions) => {
    setOptions(next)
    onResponses(next)
  }
  const changeOptions = (patch: Partial<ResponsesOptions>) => updateOptions({ ...options, ...patch })
  return (
    <Space direction="vertical" style={{ width: '100%' }} size={6}>
      <Select
        aria-label="请求协议"
        virtual={false}
        style={{ width: '100%' }}
        value={protocol}
        options={Object.entries(PROTOCOL_LABELS).filter(([value]) => !isWeb || !isCLI(value)).map(([value, label]) => ({ value, label }))}
        onChange={(value) => {
          if (value === protocol) return
          const nextCLI = isCLI(value)
          if (cli || nextCLI) resetCredentials()
          // 切回 HTTP 协议恢复手选值；CLI 不复用授权来源、凭据或 Responses 隐藏选项。
          if (!cli) drafts.current.set(protocol, options)
          const mode = creating && isResponsesProtocol(value) ? 'developer' : options.instructionMode
          const instructionMode = mode === 'developer' && !isResponsesProtocol(value) ? 'native' : mode
          updateOptions(nextCLI
            ? { ...defaultResponses, instructionMode, cliAuth: 'official' }
            : drafts.current.get(value) ?? { ...defaultResponses, instructionMode })
          setProtocol(value)
          onProtocol(value)
        }}
      />
      <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
        {PROTOCOL_HINTS[protocol]}。
        {url && protocol !== initial && !cli && !isCLI(initial) && '切换协议不会自动更改地址或密钥。联网工具按协议独立设置，请核对端点、模型能力和推理档位。'}
      </Text>
      {cli && <>
        <Segmented<NonNullable<ResponsesOptions['cliAuth']>> block aria-label="CLI 授权来源" value={source}
          options={(Object.keys(cliSources) as (keyof typeof cliSources)[]).map(value => ({ value, label: cliSources[value] }))}
          onChange={cliAuth => { resetCredentials(); changeOptions({ cliAuth }) }} />
        {!isWeb && source === 'official' && protocol === 'codex-cli' && <CodexLogin />}
        <Text type="secondary" style={{ fontSize: 12 }}>
          {source === 'official' ? `${protocol === 'codex-cli' ? '已有登录可直接使用，也可在终端运行 codex login。' : '请先在终端运行 claude auth login 登录官方账号。'}权益和额度由客户端决定，不回退到 API Key。`
            : source === 'local' ? `仅在检查、获取模型列表和调用时读取${protocol === 'codex-cli' ? ' config.toml 中所选提供商的 base_url 和唯一静态来源（推荐 env_key，也支持 experimental_bearer_token 或 api_key）' : ' settings.json 的 env.ANTHROPIC_BASE_URL 与 ANTHROPIC_API_KEY'}，按 API 计费，不读取登录凭据或运行凭据助手。`
              : '使用 API Key 计费，不使用官方账号权益。切换协议、地址或授权来源需重新填写密钥。'}
          {hasKey && source !== 'key' && '保存将清除原密钥和地址。'}
        </Text>
      </>}
      {(!cli || source === 'key') && <>
        <Input value={endpoint} aria-label="Base URL"
          placeholder={`Base URL，${cli ? '必填，例如' : url ? '例如' : '留空用'} ${protocolURLs[protocol]}`}
          onChange={e => { setEndpoint(e.target.value); onURL(e.target.value) }} />
        <Input.Password value={key} autoComplete="new-password" aria-label="API Key"
          placeholder={hasKey && (cli ? protocol === initial && url === endpoint : !isCLI(initial)) ? '留空则保留原密钥' : 'API Key'}
          onChange={e => { setKey(e.target.value); onKey(e.target.value) }} />
      </>}
      <div className="responses-options">
        <Text>系统指令</Text>
        <Segmented<NonNullable<ResponsesOptions['instructionMode']>>
          block aria-label="系统指令传递方式" value={options.instructionMode || 'native'}
          options={isResponses
            ? [{ value: 'native', label: '原生' }, { value: 'developer', label: 'Developer' }, { value: 'compat', label: '兼容' }]
            : [{ value: 'native', label: '原生' }, { value: 'compat', label: '兼容' }]}
          onChange={instructionMode => changeOptions({ instructionMode })}
        />
      </div>
      <Text type="secondary" style={{ fontSize: 11.5 }}>
        {isResponses
          ? '原生使用 instructions 字段。Developer 和兼容分别将指令作为首条 developer 或 user 消息发送。'
          : cli ? `原生模式交给客户端处理系统指令，兼容模式作为会话历史传入。客户端可能补充提示并重复发送图片${protocol === 'codex-cli' ? '或音频' : ''}。`
            : '原生模式使用协议的系统指令字段。兼容模式不发送系统字段，只把指令作为独立的首条用户消息发送，不修改对话记录。'}
      </Text>
      {protocol === 'openai-responses' && (
        <>
          <div className="responses-options">
            <Text>传输方式</Text>
            <Segmented<ResponsesOptions['transport']>
              block aria-label="传输方式" value={options.transport}
              options={[{ value: 'sse', label: 'SSE（默认）' }, { value: 'ws', label: 'WebSocket' }]}
              onChange={(transport) => changeOptions({ transport })}
            />
            <Text>提示词前缀缓存</Text>
            <Select
              virtual={false} aria-label="提示词前缀缓存" value={options.cacheTTL}
              options={[{ value: '', label: '服务端默认' }, { value: '30m', label: '整段 · 30 分钟' }, { value: '12h', label: '整段 · 12 小时' }]}
              onChange={(cacheTTL) => changeOptions({ cacheTTL })}
            />
            <Checkbox checked={options.diagnostics} onChange={(e) => changeOptions({ diagnostics: e.target.checked })}>
              请求缓存诊断（在用量页查看）
            </Checkbox>
          </div>
          <Text type="secondary" style={{ fontSize: 11.5 }}>
            WebSocket 也填 HTTPS 地址。整段缓存复用相同的输入前缀，不缓存回答；写入可能另行计费。仅在供应商支持时开启。
          </Text>
        </>
      )}
    </Space>
  )
}

interface Props {
  /** 供应商列表变化时通知外层刷新选择器。 */
  onChanged: (updated?: ProviderView[]) => void
}

/** 供应商行的第二列摘要：只显示 host，完整 URL 走 title。 */
function hostOf(baseURL: string): string {
  if (!baseURL) return '默认端点'
  return baseURL.replace(/^https?:\/\//, '').replace(/\/+$/, '')
}

function outputBudgetHint(protocol: string): string {
  if (isCLI(protocol)) return '输出预算由客户端管理，请保持为 0。'
  if (protocol === 'anthropic') return '填 0 时默认使用 32768 tokens，输出预算不超过模型上下文窗口。'
  if (protocol === 'gemini') return '填 0 时默认使用 32768 tokens。'
  return '填 0 时使用供应商默认值。'
}

/** 时间戳按本地时区展示，用于详情弹窗。 */
function formatTime(seconds: number): string {
  if (!seconds) return '—'
  return new Date(seconds * 1000).toLocaleString('zh-CN', { hour12: false })
}

/**
 * 供应商页：可展开的列表式 CRUD。
 *
 * 桌面保留行内操作；窄屏把管理动作收进菜单，不挤压供应商名或模型 ID。
 *
 * 为什么是展开列表而不是左右两栏：模型数量差异极大（1~几十个），
 * 两栏会让右侧详情在只有一个模型时留出大片空白，而列表式能按需展开，
 * 也天然表达「先有供应商，供应商下面才是模型」的从属关系。
 */
export default function ProvidersPage({ onChanged }: Props) {
  const [generation, setGeneration] = useState(false)
  const [providers, setProviders] = useState<ProviderView[]>([])
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  // 展开的供应商 id；默认展开第一个，其余按需点开。
  const [expanded, setExpanded] = useState<string[]>([])
  // 只做一次默认展开，用户手动收起后不再强行展开。
  const initialExpandDone = useRef(false)
  // 远端模型导入弹窗。
  const [remote, setRemote] = useState<{ provider: ProviderView; models: ModelChoice[] } | null>(null)
  const [probe, setProbe] = useState<{ id: string; action: 'check' | 'models' }>()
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
      return list
    } catch (err) {
      message.error(actionError('加载供应商失败', err))
    } finally {
      setLoading(false)
    }
  }, [message])

  useEffect(() => {
    void refresh()
  }, [refresh])

  const toggleExpand = (providerId: string) => {
    setExpanded((prev) =>
      prev.includes(providerId) ? prev.filter((id) => id !== providerId) : [...prev, providerId],
    )
  }

  // ---------- 供应商写操作 ----------

  /**
   * 新建供应商。
   *
   * 只建供应商本身，**不自动落模型**：模型由用户在展开区里
   * 「获取远端模型」或「手动添加」。表单文案如实写明，
   * 避免用户建完发现模型列表是空的而不知道下一步。
   */
  const handleCreateProvider = () => {
    let name = ''
    let baseURL = ''
    let apiKey = ''
    let protocol = 'openai-chat'
    let responses = defaultResponses
    modal.confirm({
      ...providerFormDialog,
      title: '新建供应商',
      width: 540,
      content: (
        <Space direction="vertical" style={{ width: '100%' }} size={8}>
          <Input
            autoFocus
            placeholder="名称，例如 DeepSeek / OpenAI / Gemini / Anthropic"
            onChange={(e) => {
              name = e.target.value
            }}
          />
          <ProtocolFields creating initial={protocol} responses={responses} onResponses={v => { responses = v }} onProtocol={v => { protocol = v }} onURL={v => { baseURL = v }} onKey={v => { apiKey = v }} />
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            创建后可获取模型列表并选择导入，或手动添加模型 ID。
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
        if ((!isCLI(protocol) || responses.cliAuth === 'key') && !apiKey.trim()) {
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
            responses,
          )
          await refresh()
          // 新建后直接展开，用户马上能看到空模型列表与「获取远端模型」入口。
          setExpanded((prev) => (prev.includes(created.id) ? prev : [...prev, created.id]))
          onChanged()
          message.success('供应商已创建，接下来为它添加模型')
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
    let responses = provider.responses ?? defaultResponses
    modal.confirm({
      ...providerFormDialog,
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
          <ProtocolFields initial={protocol} responses={responses} onResponses={v => { responses = v }} url={provider.baseURL} hasKey={provider.hasAPIKey} onProtocol={v => { protocol = v }} onURL={v => { baseURL = v }} onKey={v => { apiKey = v }} />
        </Space>
      ),
      okText: '保存',
      cancelText: '取消',
      onOk: async () => {
        try {
          await backend.updateProvider(provider.id, name.trim(), baseURL.trim(), apiKey, protocol, responses)
          onChanged(await refresh())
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
      ...providerFormDialog,
      title: `更换「${provider.name}」的 API 密钥`,
      width: 520,
      content: (
        <Space direction="vertical" style={{ width: '100%' }}>
          <Text style={{ color: 'var(--text-muted)', fontSize: 11.5 }}>
            当前密钥：{provider.apiKeyPreview || (provider.hasAPIKey ? '已设置' : '未设置')}。已保存的密钥不能查看或局部编辑，只能整体替换。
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
          {provider.protocol === 'openai-responses' && (
            <div className="detail-row">
              <span className="detail-key">传输与缓存</span>
              <span className="detail-value">
                {provider.responses?.transport === 'ws' ? 'WebSocket' : 'SSE'} · {provider.responses?.cacheTTL ? `整段 ${provider.responses.cacheTTL}` : '服务端默认'} · 诊断{provider.responses?.diagnostics ? '已开启' : '已关闭'}
              </span>
            </div>
          )}
          <div className="detail-row">
            <span className="detail-key">Base URL</span>
            <code className="detail-value">{needsKey(provider) ? provider.baseURL || '（默认端点）' : '由客户端管理'}</code>
          </div>
          <div className="detail-row">
            <span className="detail-key">{isCLI(provider.protocol) ? '授权来源' : 'API 密钥'}</span>
            <span className="detail-value">
              {isCLI(provider.protocol) ? sourceLabel(provider) : provider.hasAPIKey ? `已设置 · ${provider.apiKeyPreview}` : '未设置'}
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
  const handleAddModels = async (provider: ProviderView) => {
    let rules: NativeToolRule[]
    try {
      rules = await backend.nativeToolRules()
    } catch (err) {
      message.error(actionError('加载原生工具选项失败', err))
      return
    }
    let names: string[] = []
    let label = ''
    let contextWindow = 64000
    // 保留 0，由后端根据协议选择默认预算。
    let maxOutputTokens = 0
    // 只支持文本：新建模型默认不声明图片能力，避免把图发给不支持的端点。
    let capabilities: string[] = ['text']
    modal.confirm({
      ...providerFormDialog,
      title: `为「${provider.name}」添加模型`,
      width: 540,
      content: (
        <NewModelFields providerId={provider.id} protocol={provider.protocol} gateway={!!provider.nativeToolGateway} rules={rules} onChange={(ids, next) => {
          names = ids
          capabilities = next
        }}>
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
            disabled={isCLI(provider.protocol)}
            style={{ width: '100%' }}
            defaultValue={0}
            min={0}
            addonBefore="最大输出 tokens"
            placeholder={outputBudgetHint(provider.protocol)}
            onChange={(value) => {
              maxOutputTokens = value ?? 0
            }}
          />
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            {outputBudgetHint(provider.protocol)}输出预算是思考、正文与工具参数共享的总额。
          </Text>
        </NewModelFields>
      ),
      okText: '添加',
      cancelText: '取消',
      onOk: async () => {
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
    let maxOutputTokens = isCLI(provider.protocol) ? 0 : model.maxOutputTokens
    let reasoning = model.reasoning
    let capabilities = modelCapabilities(model)
    const levels = model.reasoningLevels
    const invalidReasoning = !!reasoning && !levels.includes(reasoning)
    modal.confirm({
      ...providerFormDialog,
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
            disabled={isCLI(provider.protocol)}
            style={{ width: '100%' }}
            defaultValue={maxOutputTokens}
            min={0}
            addonBefore="最大输出 tokens"
            placeholder={outputBudgetHint(provider.protocol)}
            onChange={(value) => {
              maxOutputTokens = value ?? 0
            }}
          />
          <Text style={{ fontSize: 11.5, color: 'var(--text-muted)' }}>
            {outputBudgetHint(provider.protocol)}输出预算是思考、正文与工具参数共享的总额。
          </Text>
          <Select
            aria-label="默认推理级别"
            virtual={false}
            style={{ width: '100%' }}
            defaultValue={invalidReasoning ? undefined : model.reasoning}
            placeholder="原推理级别已不可用，请重新选择"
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
          {provider.nativeToolGateway && <Text type="secondary">自定义 ID 使用 DeepSeek Flash 工具格式，请仅勾选网关支持的工具。</Text>}
          {!isCLI(provider.protocol) && <Text type="secondary">联网工具的勾选只对当前协议生效，切换协议后可分别配置。</Text>}
          <CapabilityField
            protocol={provider.protocol}
            codexAudio={model.codexAudio}
            tools={modelTools(model)}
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
        if (reasoning && !levels.includes(reasoning)) {
          message.warning('原推理级别已不可用，请重新选择或跟随默认')
          throw new Error('请选择可用的推理级别')
        }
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

  const handleDeleteModels = (provider: ProviderView, targets: ProviderModel | ProviderModel[]) => {
    const batch = Array.isArray(targets)
    modal.confirm({
      title: batch
        ? `删除「${provider.name}」下选中的 ${targets.length} 个模型？`
        : `删除模型「${targets.label || targets.name}」？`,
      content: (
        <>
          {batch && (
            <div className="model-delete-list">
              {targets.map((model) => (
                <div key={model.id}>
                  <code>{model.name}</code>
                  {model.label && model.label !== model.name && ` · ${model.label}`}
                </div>
              ))}
            </div>
          )}
          只删除本地模型配置，不删除历史消息。使用这些模型的会话需要重新选择模型。
        </>
      ),
      okText: '删除',
      okButtonProps: { danger: true },
      cancelText: '取消',
      onOk: async () => {
        try {
          if (batch) await backend.deleteModels(provider.id, targets.map((model) => model.id))
          else await backend.deleteModel(targets.id)
          await refresh()
          onChanged()
          message.success(batch ? `已删除 ${targets.length} 个模型` : '已删除')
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
            <span className="detail-key">模型能力</span>
            <span className="detail-value">
              {modelCapabilities(model)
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

  const checkClient = async (provider: ProviderView) => {
    setProbe({ id: provider.id, action: 'check' })
    setBusy(true)
    try {
      await backend.testProvider(provider.id)
      message.success('已检查本机客户端与授权来源，未请求模型。')
    } catch (err) {
      message.error(actionError('检查客户端失败', err))
    } finally {
      setProbe(undefined)
      setBusy(false)
    }
  }

  /**
   * 探测远端模型后让用户挑选要导入的条目。
   *
   * 不直接全量同步：一个 OpenAI 兼容端点常返回几十个模型，
   * 全导进来会把模型选择器变成垃圾场。
   */
  const handleProbeRemote = async (provider: ProviderView) => {
    setProbe({ id: provider.id, action: 'models' })
    setBusy(true)
    try {
      const names = isCLI(provider.protocol)
        ? await backend.listCLIModels(provider.id)
        : await backend.testProvider(provider.id)
      if (provider.protocol === 'codex-cli' && provider.responses?.cliAuth === 'official') {
        // A successful directory refresh can change options even without an import.
        onChanged(await refresh())
      }
      const ids = new Set(names.map((name) => name.trim()).filter(Boolean))
      if (ids.size === 0) {
        message.warning('连接成功，但该供应商未返回任何模型')
        return
      }
      const local = new Set((provider.models ?? []).map((m) => m.name))
      const models = Array.from(ids, (name) => ({ id: name, name, disabled: local.has(name) }))
      if (models.every((m) => m.disabled)) {
        message.info(`返回 ${models.length} 个模型，全部已在本地`)
        return
      }
      setRemote({ provider, models })
    } catch (err) {
      message.error(actionError(isCLI(provider.protocol) ? '获取模型列表失败' : '获取远端模型失败', err))
    } finally {
      setProbe(undefined)
      setBusy(false)
    }
  }

  const commitRemoteSelection = async (picked: string[]) => {
    if (!remote || busy || picked.length === 0) return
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
    } catch (err) {
      message.error(actionError('导入模型失败', err))
    } finally {
      setBusy(false)
    }
  }

  const totalModels = providers.reduce((sum, p) => sum + (p.models?.length ?? 0), 0)

  if (generation) return <GenerationPage back={() => setGeneration(false)} />
  return (
    <div className="page-pane providers-page">
      <div className="page-head">
        <div>
          <div className="page-title">供应商</div>
          <div className="page-sub">
            先建供应商，再添加模型；可选推理级别由协议和模型能力库共同决定
          </div>
        </div>
        <Space size={6} wrap className="providers-page-actions">
          <Button size="small" className="providers-refresh" aria-label="刷新供应商" icon={<ReloadOutlined />} loading={loading} onClick={() => void refresh()}>
            <span>刷新</span>
          </Button>
          <Button
            size="small"
            icon={<ExperimentOutlined />}
            loading={busy}
            onClick={() => void handleCreateMockProvider()}
          >
            离线 Mock
          </Button>
          <Button size="small" className="providers-create" type="primary" icon={<PlusOutlined />} onClick={handleCreateProvider}>
            新建供应商
          </Button>
        </Space>
      </div>
      <GenerationTabs active={false} change={setGeneration} />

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
            <Space wrap>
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
                      aria-expanded={isOpen}
                      onClick={() => toggleExpand(provider.id)}
                    >
                      <ApiOutlined className="provider-icon" />
                      <span className="provider-name" title={provider.name}>{provider.name}</span>
                      <span className="provider-meta">
                        <span
                          className={`provider-protocol${provider.protocol === 'anthropic' ? ' anthropic' : ''}`}
                          title={PROTOCOL_HINTS[provider.protocol] ?? ''}
                        >
                          {provider.protocol === 'openai-chat' ? 'OpenAI 兼容' : protocolLabel(provider.protocol)}
                          {provider.protocol === 'openai-responses' && (provider.responses?.transport === 'ws' ? ' · WS' : ' · SSE')}
                        </span>
                        <span className="provider-count">{models.length} 个模型</span>
                        {!needsKey(provider) ? <span className="provider-flag">{sourceLabel(provider)}</span> : (
                        <span
                          className={`provider-flag${provider.hasAPIKey ? '' : ' missing'}`}
                          title={provider.hasAPIKey ? provider.apiKeyPreview || '已配置密钥' : '未设置密钥'}
                        >
                          {provider.hasAPIKey ? <KeyOutlined /> : <CloseCircleOutlined />}
                          {provider.hasAPIKey ? '已配置密钥' : '无密钥'}
                        </span>
                        )}
                      </span>
                    </button>
                    <button type="button" className="provider-host" title={provider.baseURL}
                      aria-label={`展开 ${provider.name} 模型：${providerHost(provider)}`}
                      onClick={() => toggleExpand(provider.id)}>
                      {providerHost(provider)}
                    </button>
                    <Space size={2} className="provider-row-actions providers-wide-only">
                      <Tooltip title="详情">
                        <Button
                          size="small"
                          type="text"
                          aria-label="供应商详情"
                          icon={<InfoCircleOutlined />}
                          onClick={() => handleProviderDetail(provider)}
                        />
                      </Tooltip>
                      <Tooltip title="编辑">
                        <Button
                          size="small"
                          type="text"
                          aria-label="编辑供应商"
                          icon={<EditOutlined />}
                          disabled={busy}
                          onClick={() => handleEditProvider(provider)}
                        />
                      </Tooltip>
                      <Tooltip title="添加模型">
                        <Button
                          size="small"
                          type="text"
                          aria-label="添加模型"
                          icon={<PlusOutlined />}
                          disabled={busy}
                          onClick={() => handleAddModels(provider)}
                        />
                      </Tooltip>
                      <Tooltip title="删除供应商">
                        <Button
                          size="small"
                          type="text"
                          aria-label="删除供应商"
                          danger
                          icon={<DeleteOutlined />}
                          onClick={() => handleDeleteProvider(provider)}
                        />
                      </Tooltip>
                    </Space>
                    <div className="provider-row-menu providers-compact-only">
                      <Dropdown trigger={['click']} menu={{ items: [
                        { key: 'detail', label: '供应商详情', icon: <InfoCircleOutlined />, onClick: () => handleProviderDetail(provider) },
                        { key: 'edit', label: '编辑供应商', icon: <EditOutlined />, disabled: busy, onClick: () => handleEditProvider(provider) },
                        ...(needsKey(provider) ? [{ key: 'key', label: '更换密钥', icon: <KeyOutlined />, onClick: () => handleReplaceKey(provider) }] : []),
                        ...(provider.hasAPIKey ? [{ key: 'clear', label: '清除密钥', icon: <CloseCircleOutlined />,
                          danger: true, onClick: () => handleClearKey(provider) }] : []),
                        { type: 'divider' },
                        { key: 'delete', label: '删除供应商', icon: <DeleteOutlined />, danger: true, onClick: () => handleDeleteProvider(provider) },
                      ] }}>
                        <Button type="text" className="provider-touch-menu" icon={<MoreOutlined />} aria-label="供应商操作" />
                      </Dropdown>
                    </div>
                  </div>

                  {isOpen ? (
                    <div className="provider-row-body">
                      <div className="provider-models-head">
                        <span className="provider-models-title">模型 ({models.length})</span>
                        {needsKey(provider) && (
                        <Space size={4} className="provider-key-actions providers-wide-only">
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
                        </Space>
                        )}
                        <div className="provider-model-add-actions">
                          {isCLI(provider.protocol) && (
                            <Button size="small" type="text" loading={probe?.id === provider.id && probe.action === 'check'}
                              disabled={busy} onClick={() => void checkClient(provider)}>
                              检查客户端
                            </Button>
                          )}
                          <Button
                            size="small"
                            type="text"
                            className="provider-remote-models"
                            icon={<CloudDownloadOutlined />}
                            disabled={busy}
                            loading={probe?.id === provider.id && probe.action === 'models'}
                            onClick={() => void handleProbeRemote(provider)}
                          >
                            {isCLI(provider.protocol) ? '获取模型列表' : '获取远端模型'}
                          </Button>
                          <Button
                            size="small"
                            type="text"
                            className="provider-manual-models"
                            icon={<PlusOutlined />}
                            disabled={busy}
                            onClick={() => handleAddModels(provider)}
                          >
                            手动添加
                          </Button>
                        </div>
                      </div>

                      {models.length === 0 ? (
                        <div className="model-empty">
                          {isCLI(provider.protocol) ? '按当前授权来源获取候选模型，或手动添加模型 ID。检查和获取列表都不会发起推理。' : '这个供应商还没有模型。点「获取远端模型」按端点声明导入，或「手动添加」逐个填。'}
                        </div>
                      ) : (
                        <ProviderModelTable
                          models={models}
                          defaultOutputHint={outputBudgetHint(provider.protocol)}
                          onDetail={(model) => handleModelDetail(model, provider.name)}
                          onEdit={(model) => handleEditModel(model, provider)}
                          onDelete={(targets) => handleDeleteModels(provider, targets)}
                        />
                      )}
                    </div>
                  ) : null}
                </section>
              )
            })}
          </>
        )}
      </div>

      {remote && (
        <RemoteModelModal
          providerName={remote.provider.name}
          cli={isCLI(remote.provider.protocol)}
          models={remote.models}
          busy={busy}
          onCancel={() => setRemote(null)}
          onImport={commitRemoteSelection}
        />
      )}
    </div>
  )
}
