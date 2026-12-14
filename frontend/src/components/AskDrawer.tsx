import { useState } from 'react'
import { Button, Input, Space } from 'antd'
import { CaretDownOutlined, CaretRightOutlined, QuestionCircleOutlined } from '@ant-design/icons'
import type { AskPayload } from '../api/events'

interface Props {
  asks: AskPayload[]
  /** 回答某一个提问；成功后这一条从列表消失（确认一个少一个）。 */
  onAnswer: (request: AskPayload, answer: string) => void
}

/**
 * 提问抽屉：模型可以在一轮里多次 ask_user，因此这里按住一串而不是一个。
 *
 * 默认收起，标题显示「待回答 N 个」；展开后铺平渲染，答完一个就少一个。
 *
 * 早期这里是单槽 state + 卡片直接占满输入区，第二个提问会覆盖第一个，
 * 前一个 ask_user 因此永远收不到回答、整轮卡死。
 */
export default function AskDrawer({ asks, onAnswer }: Props) {
  const [open, setOpen] = useState(true)

  if (asks.length === 0) {
    return null
  }

  return (
    <div className="ask-drawer">
      <button type="button" className="ask-drawer-head" onClick={() => setOpen((v) => !v)}>
        <span style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          {open ? (
            <CaretDownOutlined style={{ fontSize: 10 }} />
          ) : (
            <CaretRightOutlined style={{ fontSize: 10 }} />
          )}
          <QuestionCircleOutlined />
          待回答 {asks.length} 个
        </span>
        <span className="queue-head-hint">{open ? '收起' : '展开'}</span>
      </button>
      {open ? (
        <div className="ask-drawer-list">
          {asks.map((request) => (
            <AskCard key={request.requestId} request={request} onAnswer={onAnswer} />
          ))}
        </div>
      ) : null}
    </div>
  )
}

/** 单个提问：有选项就列选项，没有选项就给自由输入。 */
function AskCard({
  request,
  onAnswer,
}: {
  request: AskPayload
  onAnswer: Props['onAnswer']
}) {
  const [custom, setCustom] = useState('')
  const options = request.options ?? []
  const freeform = options.length === 0

  return (
    <div className="ask-inline">
      <div className="ask-head">
        <span className="ask-question">{request.question}</span>
      </div>
      {freeform ? (
        <Space.Compact style={{ width: '100%' }}>
          <Input
            placeholder="输入你的回答"
            value={custom}
            onChange={(e) => setCustom(e.target.value)}
            onPressEnter={() => {
              if (custom.trim()) onAnswer(request, custom.trim())
            }}
          />
          <Button
            type="primary"
            disabled={!custom.trim()}
            onClick={() => onAnswer(request, custom.trim())}
          >
            回答
          </Button>
        </Space.Compact>
      ) : (
        <div className="ask-options">
          {options.map((option) => (
            <button
              key={option}
              type="button"
              className="ask-option"
              onClick={() => onAnswer(request, option)}
            >
              {option}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}
