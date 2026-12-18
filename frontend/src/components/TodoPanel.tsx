import { useState } from 'react'
import {
  CaretDownOutlined,
  CaretRightOutlined,
  CheckCircleFilled,
  LoadingOutlined,
  MinusCircleOutlined,
} from '@ant-design/icons'
import type { TodoItem } from '../api/events'

interface Props {
  items: TodoItem[]
  /** 点击某一项时跳到对话里对应的位置；未提供时面板只做展示。 */
  onJump?: (item: TodoItem) => void
}

/**
 * 待办清单：展示模型当前的多步任务进度。
 *
 * 三层折叠，各自解决一个具体问题：
 *  1. 全部完成 → 整块隐藏，不再占输入区上方的空间；
 *  2. 已完成项 → 收进「已完成 N 项」，否则做完的条目会把未做的挤出视野；
 *  3. 整块可收起 → 用户想专心写消息时可以关掉。
 *
 * 每一项都可点击：待办是模型自己写的进度，用户看到「第 3 项卡住」时
 * 最想要的是跳到那一步的上下文，而不是在一长串消息里手翻。
 */
export default function TodoPanel({ items, onJump }: Props) {
  const doneItems = items.filter((item) => item.status === 'completed')
  const openItems = items.filter((item) => item.status !== 'completed')
  const allDone = items.length > 0 && doneItems.length === items.length
  const [open, setOpen] = useState(true)
  // 已完成项默认折叠：清单是进度表，不是记账本，
  // 做完的事留在视野里只会把「还没做的」推出去。
  const [showDone, setShowDone] = useState(false)

  // 全部完成就不再占位：此时清单已无待办信息，留一行「全部完成」
  // 既点不开（展开只保留未完成项）也没有可操作内容，纯属挡在输入区上方。
  // 模型下一次 todo_write 提新清单时面板会重新出现。
  if (items.length === 0 || allDone) {
    return null
  }

  return (
    <div className="todo-panel">
      <div className="todo-card">
        <button type="button" className="todo-head" onClick={() => setOpen((v) => !v)}>
          <span style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            {open ? (
              <CaretDownOutlined style={{ fontSize: 10 }} />
            ) : (
              <CaretRightOutlined style={{ fontSize: 10 }} />
            )}
            待办 {doneItems.length}/{items.length}
          </span>
          <span>进行中</span>
        </button>
        {open ? (
          <div>
            {openItems.map((item) => (
              <TodoRow key={item.id} item={item} onJump={onJump} />
            ))}
            {doneItems.length > 0 ? (
              <>
                <button
                  type="button"
                  className="todo-more"
                  onClick={() => setShowDone((v) => !v)}
                >
                  {showDone ? <CaretDownOutlined /> : <CaretRightOutlined />}
                  已完成 {doneItems.length} 项
                </button>
                {showDone
                  ? doneItems.map((item) => (
                      <TodoRow key={item.id} item={item} onJump={onJump} />
                    ))
                  : null}
              </>
            ) : null}
          </div>
        ) : null}
      </div>
    </div>
  )
}

/** 单条待办：状态图标 + 文案；可跳转时是真正的按钮（键盘可达）。 */
function TodoRow({ item, onJump }: { item: TodoItem; onJump?: (item: TodoItem) => void }) {
  const content = (
    <>
      <span className="todo-row-icon">
        {item.status === 'completed' ? (
          <CheckCircleFilled style={{ color: 'var(--success)', fontSize: 12 }} />
        ) : item.status === 'in_progress' ? (
          <LoadingOutlined className="spin" style={{ color: 'var(--accent)', fontSize: 12 }} />
        ) : (
          <MinusCircleOutlined style={{ color: 'var(--text-muted)', fontSize: 12 }} />
        )}
      </span>
      <span className="todo-row-label">{item.status === 'in_progress' ? item.activeForm || item.content : item.content}</span>
    </>
  )
  // 可跳转时用真正的按钮：div 加 onClick 键盘不可达，也无法被读屏识别为可操作。
  return onJump ? (
    <button
      type="button"
      className={`todo-row ${item.status} actionable`}
      title="跳到相关内容"
      onClick={() => onJump(item)}
    >
      {content}
    </button>
  ) : (
    <div className={`todo-row ${item.status}`}>{content}</div>
  )
}