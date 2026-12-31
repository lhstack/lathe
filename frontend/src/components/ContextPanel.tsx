import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { App, Empty, Modal, Switch, Tag, Tooltip } from 'antd'
import {
  ClockCircleOutlined,
  FolderOutlined,
  CheckCircleOutlined,
  DoubleLeftOutlined,
  DoubleRightOutlined,
  LoadingOutlined,
  MinusCircleOutlined,
} from '@ant-design/icons'
import { backend, type ApprovalRecord, type RuntimeInfo, type Session } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'
import { formatRelativeTime, formatTokens, type ChatContextState } from '../types/chat'
import { APPROVAL_LABELS } from './labels'
import PersistentReasoningCard from './PersistentReasoningCard'
import SessionPromptPicker from './SessionPromptPicker'
import type { ProviderView } from '../api/backend'
import { SessionExtras, TokenDetails, useSessionPreferences } from './SessionExtras'

interface Props {
  session: Session | null
  providers: ProviderView[]
  onPromptChanged: () => void
  context: ChatContextState
  workDir: string
  /** 运行期生效参数：压缩阈值与 AGENTS.md 注入情况。 */
  runtime: RuntimeInfo | null
  /** 会话切换或审批完成后的刷新计数，变化时重拉审批记录。 */
  refreshKey: number
  /** 收起时只留一条窄栏，把宽度让给对话。 */
  collapsed: boolean
  onToggle: () => void
  /** 展开后追加的会话级配置（压缩模型、子代理、后台任务）。 */
  children?: ReactNode
}

/** 右侧上下文面板：本轮用量、上下文占用、工作区信息与最近审批。 */
export default function ContextPanel({
  session,
  providers,
  onPromptChanged,
  context,
  workDir,
  runtime,
  refreshKey,
  collapsed,
  onToggle,
  children,
}: Props) {
  const [approvals, setApprovals] = useState<ApprovalRecord[]>([])
  const preferences = useSessionPreferences(session?.id, runtime?.preferences, onPromptChanged)

  useEffect(() => {
    if (!session) {
      setApprovals([])
      return
    }
    let cancelled = false
    void backend
      .listApprovals(session.id, 5)
      .then((list) => {
        if (!cancelled) setApprovals(list)
      })
      .catch(() => {
        if (!cancelled) setApprovals([])
      })
    return () => {
      cancelled = true
    }
  }, [session, refreshKey])

  const done = context.todos.filter((todo) => todo.status === 'completed').length
  const total = context.todos.length
  const tokens = context.promptTokens + context.completionTokens
  // 水位由后端按压缩计数口径推送，流式估算会在拿到真实用量时校准。
  const used = context.contextUsed
  const nativeCodex = providers.find(p => p.id === session?.providerId)?.protocol === 'codex-cli'
  // Codex 实时上报的是扣除预留后的可用量，不能覆盖传给它的模型配置总量。
  const limit = runtime?.contextTokens ?? 0
  const reasoning = context.reasoningTokens ?? (context.modelContextWindow == null ? runtime?.reasoningTokens : 0) ?? 0
  const ratio = limit > 0 ? Math.min(used / limit, 1) : 0

  return (
    <aside className={collapsed ? 'context-panel collapsed' : 'context-panel'}>
      <div className="context-panel-head">
        {collapsed ? null : <span className="context-panel-title">会话状态</span>}
        <Tooltip title={collapsed ? '展开会话状态栏' : '收起会话状态栏'} placement="left">
          <button
            type="button"
            className="context-toggle-btn"
            aria-label={collapsed ? '展开会话状态栏' : '收起会话状态栏'}
            onClick={onToggle}
          >
            {collapsed ? <DoubleLeftOutlined /> : <DoubleRightOutlined />}
          </button>
        </Tooltip>
      </div>

      {collapsed ? null : (
        <div className="context-panel-body">
          <section className="context-section">
            <div className="context-head">本轮状态</div>
        <div className="context-kv">
          <span>运行状态</span>
          <span className={context.running ? 'context-value accent' : 'context-value'}>
            {context.running ? '执行中' : '空闲'}
          </span>
        </div>
        <div className="context-kv">
          <span>待办进度</span>
          <span className="context-value">
            {total ? `${done}/${total}` : '—'}
          </span>
        </div>
        <div className="context-kv">
          <span>上下文占用{session && !nativeCodex && <TokenDetails key={session.id} id={session.id} used={used} />}</span>
          <span className="context-value">
            {used ? formatTokens(used) : '—'}
            {limit > 0 ? ` / ${formatTokens(limit)}` : ''}
          </span>
        </div>
        {limit > 0 ? (
          <div className="context-meter" title={nativeCodex ? `最近一次请求占用 ${used.toLocaleString()} tokens，模型配置总量 ${limit.toLocaleString()} tokens。实际可用量和自动压缩由 Codex 管理。` : `当前占用约 ${used.toLocaleString()} tokens，达到 ${runtime?.compactionThreshold?.toLocaleString()} tokens（95%）自动压缩`}>
            <span
              className={`context-meter-fill${ratio > 0.85 ? ' warn' : ''}`}
              style={{ width: `${Math.max(ratio * 100, used > 0 ? 2 : 0)}%` }}
            />
          </div>
        ) : null}
        <div className="context-kv">
          <span>累计 token</span>
          <span className="context-value">{tokens ? formatTokens(tokens) : '—'}</span>
        </div>
        {nativeCodex && context.cachedTokens != null && <div className="context-kv">
          <span>累计缓存命中</span><span className="context-value">{formatTokens(context.cachedTokens)}</span>
        </div>}
        {nativeCodex && reasoning > 0 && <div className="context-kv">
          <span>本轮推理（含在输出中）</span><span className="context-value">{formatTokens(reasoning)}</span>
        </div>}
        <div className="context-kv">
          <span>审批模式</span>
          <span className="context-value">
            {session ? (APPROVAL_LABELS[session.approval] ?? session.approval) : '—'}
          </span>
        </div>
        {nativeCodex && session && runtime?.codexSandbox?.providerId === session.providerId && (
          <CodexSandboxSwitch key={`${session.id}:${session.providerId}`} session={session}
            enabled={runtime.codexSandbox.enabled} onChanged={onPromptChanged} />
        )}
      </section>

      {session && context.persistent?.sessionId === session.id ? (
        <PersistentReasoningCard key={`${session.id}:${context.persistent.clock?.runId ?? 'idle'}`} clock={context.persistent.clock} />
      ) : null}

      <section className="context-section">
        <div className="context-head">
          待办清单
          {total ? <span className="context-count">{done}/{total}</span> : null}
        </div>
        {total === 0 ? (
          <div className="context-hint">暂无待办，多步骤任务时助手会自动拆分</div>
        ) : (
          <ul className="context-todos">
            {context.todos.slice(0, 8).map((todo) => (
              <li key={todo.id} className={`context-todo ${todo.status}`}>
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

      <section className="context-section">
        <div className="context-head">工作目录</div>
        <Tooltip title={workDir} placement="left">
          <div className="context-path">
            <FolderOutlined />
            <span>{shortenPath(workDir)}</span>
          </div>
        </Tooltip>
        <div className="context-kv">
          <span>目录来源</span>
          <span className="context-value">{workDirSourceLabel(runtime?.workDirSource)}</span>
        </div>
        {session && <SessionPromptPicker key={`prompt:${session.id}`} session={session} onChanged={onPromptChanged} />}
        {session && runtime?.preferences ? <SessionExtras key={`${session.id}:${nativeCodex}`} nativeCodex={nativeCodex} id={session.id} providers={providers} info={runtime} preferences={preferences} /> : (
        <div className="context-kv">
          <span>AGENTS.md</span>
          <span className="context-value">
            {runtime?.agentsMDInjected ? `已注入 ${formatTokens(runtime.agentsMDRunes)} 字符` : '未注入'}
          </span>
        </div>
        )}
        {session ? (
          <div className="context-kv">
            <span>最后更新</span>
            <span className="context-value">{formatRelativeTime(session.updatedAt)}</span>
          </div>
        ) : null}
      </section>

      <section className="context-section">
        <div className="context-head">最近审批</div>
        {approvals.length === 0 ? (
          <div className="context-hint">本次会话还没有需要裁决的工具调用</div>
        ) : (
          <div className="context-approvals">
            {approvals.map((record) => (
              <div key={record.id} className="context-approval">
                <div className="context-approval-head">
                  <span className="context-approval-tool">{record.toolName}</span>
                  <Tag
                    bordered={false}
                    color={record.approved ? 'success' : 'error'}
                    style={{ marginInlineEnd: 0, fontSize: 10.5, lineHeight: '16px' }}
                  >
                    {record.approved ? '放行' : '拒绝'}
                  </Tag>
                </div>
                <div className="context-approval-meta">
                  <ClockCircleOutlined /> {formatRelativeTime(record.createdAt)}
                  {record.alwaysAllow ? ' · 总是允许' : ''}
                </div>
              </div>
            ))}
          </div>
        )}
      </section>

      {session ? null : (
        <div style={{ padding: '4px 14px' }}>
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={<span style={{ fontSize: 12 }}>未选中会话</span>}
          />
        </div>
      )}

          {/* 会话级配置：压缩模型、子代理、后台任务 */}
          {children}
        </div>
      )}
    </aside>
  )
}

function CodexSandboxSwitch({ session, enabled, onChanged }: {
  session: Session
  enabled: boolean
  onChanged: () => void
}) {
  const { message } = App.useApp()
  const [checked, setChecked] = useState(enabled)
  const [confirming, setConfirming] = useState(false)
  const [saving, setSaving] = useState(false)
  useEffect(() => { setChecked(enabled); setConfirming(false) }, [enabled])

  async function save(value: boolean) {
    if (saving) return
    setSaving(true)
    try {
      await backend.setCodexSandbox(session.id, session.providerId, value)
      setChecked(value)
      setConfirming(false)
      onChanged()
    } catch (err) {
      message.error(actionError('保存 Codex 沙箱设置失败', err))
    } finally {
      setSaving(false)
    }
  }

  return <>
    <div className="context-kv">
      <Tooltip title="仅当前会话的此 Codex 供应商生效，重启后保留。下轮生效，不改变审批模式。">
        <span>Codex 沙箱</span>
      </Tooltip>
      <Switch aria-label="Codex 沙箱" checkedChildren="开" unCheckedChildren="关" checked={checked}
        loading={saving} onChange={next => next ? void save(true) : setConfirming(true)} />
    </div>
    {!checked && <div className="context-hint">沙箱已关闭，Codex 可访问{isWeb ? '服务器' : '本机'}工作区外的文件和网络。</div>}
    <Modal title="关闭 Codex 沙箱？" open={confirming} okText="关闭沙箱" okButtonProps={{ danger: true }}
      cancelText="取消" confirmLoading={saving} onCancel={() => !saving && setConfirming(false)} onOk={() => save(false)}>
      <p>{isWeb ? 'Web 版操作的是运行 Lathe 的服务器，不是浏览器所在电脑。' : '此设置作用于运行 Lathe 的本机。'}
        Codex 原生命令将能以运行账号的权限访问工作区外的文件和网络。</p>
      <p>仅对当前会话的此供应商生效，重启后保留。下轮生效，不改变审批模式。</p>
    </Modal>
  </>
}

/** 路径过长时保留尾部两级目录，避免撑破面板宽度。 */
function shortenPath(path: string): string {
  if (!path) return '未配置'
  const parts = path.split(/[\\/]/).filter(Boolean)
  if (parts.length <= 3) return path
  return `…/${parts.slice(-2).join('/')}`
}

/** 目录来源的展示文案：会话自身的目录优先于全局默认。 */
function workDirSourceLabel(source?: string): string {
  if (source === 'session') return '本会话'
  if (source === 'settings') return '设置'
  if (source === 'env') return '启动参数'
  if (source === 'default') return '应用默认'
  return '—'
}
