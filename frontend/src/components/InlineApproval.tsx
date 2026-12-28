import { useEffect, useState } from 'react'
import { Input, Tag, Tooltip } from 'antd'
import { SafetyOutlined, StopOutlined, CheckOutlined } from '@ant-design/icons'
import { GENERATION_TOOLS, prettyArguments } from '../types/chat'
import { POLICY_LABELS } from './labels'
import type { ApprovalPayload } from '../api/events'

interface Props {
  request: ApprovalPayload | null
  onDecide: (approved: boolean, alwaysAllow: boolean, reason: string) => void
}

/**
 * 内联审批卡：待裁决期间占据 composer 的位置。
 *
 * 与模态弹窗的区别：不遮挡上下文，用户能一边看工具参数一边看历史；
 * 判决后立刻消失，把输入区还给用户。
 */
export default function InlineApproval({ request, onDecide }: Props) {
  const [reason, setReason] = useState('')
  const [showReason, setShowReason] = useState(false)

  // 换一条审批请求时清空上一条的拒绝理由，避免串台。
  useEffect(() => {
    setReason('')
    setShowReason(false)
  }, [request?.requestId])

  if (!request) return null
  const generating = Object.prototype.hasOwnProperty.call(GENERATION_TOOLS, request.toolName)

  const decide = (approved: boolean, alwaysAllow: boolean) => {
    onDecide(approved, alwaysAllow, approved ? '' : reason.trim())
    setReason('')
    setShowReason(false)
  }

  return (
    <div className="approval-inline">
      <div className="approval-inline-head">
        <SafetyOutlined style={{ color: 'var(--accent)' }} />
        <span className="approval-inline-title">等待确认</span>
        <span className="approval-inline-tool">{request.toolName}</span>
        <Tag bordered={false} color={request.policy === 'exec' ? 'red' : 'gold'}>
          {generating ? '付费生成' : POLICY_LABELS[request.policy] ?? request.policy}
        </Tag>
      </div>

      <div className="approval-inline-body">
        <div className="approval-inline-desc">
          {request.subagentName && <strong style={{ overflowWrap: 'anywhere' }}>子代理「{request.subagentName}」请求执行命令。 </strong>}
          {generating ? '将提示词和指定素材发送至下列供应商并写入工作区，可能产生费用。取消不保证退款，异步视频会在远端保留任务。' : request.policy === 'exec'
            ? '该命令将以当前用户身份在你的机器上执行，请确认内容无误。'
            : '该操作会修改工作区内的文件，请确认路径与改动范围。'}
        </div>
        <pre className="approval-inline-code">{prettyArguments(request.arguments) || '（无参数）'}</pre>
        {showReason ? (
          <Input.TextArea
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            autoSize={{ minRows: 1, maxRows: 3 }}
            placeholder="拒绝原因（会作为工具结果回传给模型）"
            style={{ marginTop: 8 }}
          />
        ) : null}
      </div>

      <div className="approval-inline-actions">
        {!request.once && <Tooltip title={request.subagentName ? '仅在本会话内允许此子代理使用该工具，不影响主助手或其他子代理' : '本会话内不再询问该工具'}>
          <button
            type="button"
            className="btn-ghost"
            onClick={() => decide(true, true)}
          >
            本会话总是允许
          </button>
        </Tooltip>}
        <button
          type="button"
          className="btn-ghost"
          onClick={() => {
            if (!showReason) {
              setShowReason(true)
              return
            }
            decide(false, false)
          }}
        >
          <StopOutlined /> {showReason ? '确认拒绝' : '拒绝'}
        </button>
        <button type="button" className="send-btn approval-allow" onClick={() => decide(true, false)}>
          <CheckOutlined /> 允许一次
        </button>
      </div>
    </div>
  )
}
