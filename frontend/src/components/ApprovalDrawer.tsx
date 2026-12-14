import { useState } from 'react'
import { CaretDownOutlined, CaretRightOutlined, SafetyOutlined } from '@ant-design/icons'
import type { ApprovalPayload } from '../api/events'
import InlineApproval from './InlineApproval'

interface Props {
  approvals: ApprovalPayload[]
  /** 裁决某一个请求；成功后这一条从列表消失。 */
  onDecide: (request: ApprovalPayload, approved: boolean, alwaysAllow: boolean, reason: string) => void
}

/**
 * 审批抽屉：并行工具调用会同时产生多个待裁决请求，必须全部可见。
 *
 * 早期是单槽 state，第二个并行审批覆盖第一个，
 * 第一个永远收不到裁决 → 它所在的分支被收尾成「已中断」。
 *
 * 与 ask 的抽屉一致：默认展开（审批会阻塞执行，藏起来最危险），
 * 裁决一个少一个；收起只用于暂时让出屏幕空间。
 */
export default function ApprovalDrawer({ approvals, onDecide }: Props) {
  const [open, setOpen] = useState(true)

  if (approvals.length === 0) {
    return null
  }

  return (
    <div className="approval-drawer">
      <button type="button" className="approval-drawer-head" onClick={() => setOpen((v) => !v)}>
        <span style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          {open ? (
            <CaretDownOutlined style={{ fontSize: 10 }} />
          ) : (
            <CaretRightOutlined style={{ fontSize: 10 }} />
          )}
          <SafetyOutlined />
          待审批 {approvals.length} 个
        </span>
        <span className="queue-head-hint">{open ? '收起' : '展开'}</span>
      </button>
      {open ? (
        <div className="approval-drawer-list">
          {approvals.map((request) => (
            <InlineApproval
              key={request.requestId}
              request={request}
              onDecide={(approved, alwaysAllow, reason) =>
                onDecide(request, approved, alwaysAllow, reason)
              }
            />
          ))}
        </div>
      ) : null}
    </div>
  )
}
