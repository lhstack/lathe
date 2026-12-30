import { useState } from 'react'
import {
  CaretDownOutlined,
  CaretRightOutlined,
  CheckCircleFilled,
  CloseCircleFilled,
  LoadingOutlined,
  StopOutlined,
} from '@ant-design/icons'
import {
  formatDuration,
  prettyArguments,
  prettyToolContent,
  summarizeEditOps,
  summarizeToolArguments,
  toolLabel,
  type ToolCallView,
  type ToolStatus,
} from '../types/chat'

/** 从 edit 参数里取出 ops 摘要；参数损坏时返回空串（细则交给展开区）。 */
function opsSummaryOf(raw: string): string {
  if (!raw) return ''
  try {
    const parsed = JSON.parse(raw) as { ops?: unknown }
    return typeof parsed.ops === 'string' ? summarizeEditOps(parsed.ops) : ''
  } catch {
    return ''
  }
}
import DiffBlock, { looksLikeDiff } from './DiffBlock'

/** 状态对应的徽标文案。 */
const STATUS_TEXT: Record<ToolStatus, string> = {
  running: '运行中',
  ok: '完成',
  denied: '已拒绝',
  error: '失败',
  interrupted: '已中断',
  cancelled: '已取消',
}

/** 状态对应的徽标图标。 */
function StatusIcon({ status }: { status: ToolStatus }) {
  switch (status) {
    case 'running':
      return <LoadingOutlined className="spin" style={{ fontSize: 11 }} />
    case 'ok':
      return <CheckCircleFilled style={{ fontSize: 11 }} />
    case 'denied':
    case 'interrupted':
    case 'cancelled':
      return <StopOutlined style={{ fontSize: 11 }} />
    case 'error':
      return <CloseCircleFilled style={{ fontSize: 11 }} />
  }
}

interface Props {
  tool: ToolCallView
  /**
   * 取消这一次调用；不传时按钮不渲染。
   *
   * 只在 running 时生效：已结束的调用无法取消，留着按钮只会误导。
   */
  onCancel?: (tool: ToolCallView) => Promise<boolean>
  onStopCodexTurn?: (turnId: string, callId: string) => void
}

/**
 * 单次工具调用卡片。
 *
 * 运行中就展示参数摘要，结束时展示输出、耗时与结局，
 * 与 Codex 一致：先让人看出「在做什么」，再决定是否展开细节。
 */
export default function ToolCard({ tool, onCancel, onStopCodexTurn }: Props) {
  const [requested, setRequested] = useState(false)
  // 失败、被拒、已中断与已取消默认展开：这是用户最需要马上看到的信息。
  const [open, setOpen] = useState(
    tool.status === 'error' ||
      tool.status === 'denied' ||
      tool.status === 'interrupted' ||
      tool.status === 'cancelled',
  )

  const summary = summarizeToolArguments(tool.arguments)
  // edit 的核心信息是「改了哪几行」而非路径：ops 表头比 path 更能说明影响面。
  const editOps = tool.name === 'edit' ? opsSummaryOf(tool.arguments) : ''
  const duration = formatDuration(tool.durationMs)
  const hasDetail =
    Boolean(tool.arguments || tool.content || tool.error) || tool.status === 'interrupted'
  // 取消按钮只在运行中出现，而且后端必须给了 callId：
  // 没有 callId 就指名不了要取消哪一次，按钮只能是装饰。
  const native = tool.callId.startsWith('codex:')
  const running = tool.status === 'running' && Boolean(tool.callId)
  const control = native && running ? tool.codex : undefined
  const action = control?.action
  const cancellable = running && onCancel && (!native || action === 'cancel' || action === 'cancelling')
  const cancelling = cancellable && (action === 'cancelling' || (action === 'cancel' && requested))
  const cancel = async () => {
    if (!onCancel || cancelling) return
    if (native) setRequested(true)
    if (!await onCancel(tool)) setRequested(false)
  }

  return (
    <div className={`tool-card ${tool.status}`}>
      {/*
        取消按钮不能套在 .tool-head 里面：<button> 不能嵌套，
        浏览器会把它拆到外面，点击行为也变得不可预料。
      */}
      <div className="tool-head-row">
        <button type="button" className="tool-head" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
          {open ? <CaretDownOutlined style={{ fontSize: 10 }} /> : <CaretRightOutlined style={{ fontSize: 10 }} />}
          <span className="tool-name">{native ? toolLabel(tool.name) : tool.name}</span>
          <span className="tool-arg">
            {editOps ? `· ${editOps}` : summary ? `· ${summary}` : native ? '' : toolLabel(tool.name)}
          </span>
          {duration ? <span className="tool-duration">{duration}</span> : null}
          {!cancelling && <span className={`tool-badge ${tool.status}`}>
            <StatusIcon status={tool.status} /> {STATUS_TEXT[tool.status]}
          </span>}
        </button>
        {cancellable ? (
          <button
            type="button"
            className="tool-cancel"
            title="只取消这一次工具调用，本回合继续"
            disabled={cancelling}
            onClick={() => void cancel()}
          >
            {cancelling ? <><StatusIcon status="running" /> 正在取消</> : <><StopOutlined style={{ fontSize: 10 }} /> 取消</>}
          </button>
        ) : null}
        {control?.action === 'stopTurn' && onStopCodexTurn ? (
          <button type="button" className="tool-stop-turn" title="这项 Codex 操作不能单独取消，需确认停止整个回合"
            onClick={() => onStopCodexTurn(control.turnId, tool.callId)}>停止本轮</button>
        ) : null}
      </div>

      {open && hasDetail ? (
        <div className="tool-body">
          {tool.arguments ? (
            <div style={{ marginBottom: tool.content || tool.error ? 10 : 0 }}>
              <div className="tool-section-label">参数</div>
              {prettyArguments(tool.arguments)}
            </div>
          ) : null}
          {tool.error ? (
            <div className="tool-body-error">
              <div className="tool-section-label">错误</div>
              {tool.error}
            </div>
          ) : null}
          {tool.content ? (
            <div>
              <div className="tool-section-label">输出</div>
              {looksLikeDiff(tool.content) ? (
                <DiffBlock text={tool.content} />
              ) : (
                <pre className="tool-output">{prettyToolContent(tool.content)}</pre>
              )}
            </div>
          ) : null}
          {tool.status === 'running' ? (
            <div style={{ color: 'var(--text-muted)' }}>{cancelling ? '正在等待 Codex 确认命令终止…' : '执行中…'}</div>
          ) : null}
          {/*
            已中断（整轮被停止）与已取消（单次取消）在实时事件里往往没有正文：
            前者是回合被中止，后者已经有固定文案落库。
            不给一句说明的话，展开后是一片空白，看起来像渲染出错。
          */}
          {tool.status === 'interrupted' && !tool.content ? (
            <div style={{ color: 'var(--text-muted)' }}>
              本轮已被停止，这次调用随之终止，没有拿到结果。
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}
