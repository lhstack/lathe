import { useState } from 'react'
import { CaretDownOutlined, CaretRightOutlined, SyncOutlined } from '@ant-design/icons'
import type { RetryPayload } from '../api/events'

interface Props {
  /** 本轮已发生的全部重试，按 attempt 升序。 */
  items: RetryPayload[]
  /** 是否仍在重试中（false 表示已成功或最终失败）。 */
  active: boolean
}

/**
 * 重试抽屉：折叠展示「当前这一轮」每次请求失败的信息。
 *
 * 语义边界（与后端 events.Retry 一致）：
 *   - 只描述当前这一轮的重试，成功后整个抽屉销毁；
 *   - 下一次重试属于新的一轮，抽屉会重新出现且只含新异常。
 * 因此这里不保存历史，也不与上一轮合并。
 */
export default function RetryDrawer({ items, active }: Props) {
  const [open, setOpen] = useState(false)

  if (items.length === 0) {
    return null
  }

  const latest = items[items.length - 1]
  const max = latest.maxAttempts

  return (
    <div className={active ? 'retry-drawer active' : 'retry-drawer'}>
      <button
        type="button"
        className="retry-head"
        onClick={() => setOpen((v) => !v)}
        title={open ? '收起重试详情' : '展开重试详情'}
      >
        {open ? <CaretDownOutlined /> : <CaretRightOutlined />}
        <SyncOutlined spin={active} className="retry-icon" />
        <span className="retry-title">
          {active ? '请求失败，正在重试' : '本轮重试记录'}
        </span>
        <span className="retry-count">
          {latest.attempt} / {max}
        </span>
      </button>
      {open ? (
        <div className="retry-list">
          {items.map((item) => (
            <div key={`${item.attempt}-${item.at}`} className="retry-row">
              <div className="retry-row-head">
                <span className="retry-attempt">第 {item.attempt} 次重试</span>
                <span className="retry-delay">等待 {item.delayMs} ms</span>
              </div>
              <pre className="retry-error">{item.error}</pre>
            </div>
          ))}
        </div>
      ) : null}
    </div>
  )
}
