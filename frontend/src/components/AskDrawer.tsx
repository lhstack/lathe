import { useState } from 'react'
import { Button, Input } from 'antd'
import { CaretDownOutlined, CaretRightOutlined, QuestionCircleOutlined } from '@ant-design/icons'
import type { AskPayload } from '../api/events'

interface Props {
  asks: AskPayload[]
  /** 回答某一个提问；成功后这一条从列表消失（确认一个少一个）。 */
  onAnswer: (request: AskPayload, answer: string) => Promise<void>
}

/**
 * 提问抽屉：模型可以在一轮里多次 ask_user，因此这里按住一串而不是一个。
 *
 * 默认展开，收起时保留每张卡片的输入和提交状态。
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
      <div className="ask-drawer-list" style={open ? undefined : { display: 'none' }}>
        {asks.map((request) => (
          <AskCard key={request.requestId} request={request} onAnswer={onAnswer} />
        ))}
      </div>
    </div>
  )
}

/** 选项、自定义输入和跳过都通过同一个回答接口提交。 */
function AskCard({
  request,
  onAnswer,
}: {
  request: AskPayload
  onAnswer: Props['onAnswer']
}) {
  const [custom, setCustom] = useState('')
  const options = request.options ?? []
  const [selected, setSelected] = useState<string[]>([])
  const answers = options.filter(option => selected.includes(option))
  if (custom.trim()) answers.push(custom.trim())
  const answer = request.multiple && answers.length ? JSON.stringify(answers) : custom.trim()
  const toggle = (option: string) => setSelected(prev => prev.includes(option)
    ? prev.filter(item => item !== option) : [...prev, option])
  const [sending, setSending] = useState(false)
  const submit = async (answer: string) => {
    if (sending || !answer.trim()) return
    setSending(true)
    try {
      await onAnswer(request, answer.trim())
    } finally {
      setSending(false)
    }
  }

  return (
    <div className="ask-inline">
      <div className="ask-head">
        <span className="ask-question">{request.question}</span>
        {request.multiple && <span>可多选</span>}
      </div>
      {options.length > 0 && (
        <div className="ask-options">
          {options.map((option) => (
            <button
              key={option}
              type="button"
              className="ask-option"
              disabled={sending}
              aria-pressed={request.multiple ? selected.includes(option) : undefined}
              onClick={() => request.multiple ? toggle(option) : void submit(option)}
            >
              {option}
            </button>
          ))}
        </div>
      )}
      <Input.TextArea
        autoSize={{ minRows: 1, maxRows: 4 }}
        placeholder={request.multiple ? '可补充自己的答案…' : options.length ? '或者输入自己的答案…' : '输入你的回答'}
        value={custom}
        disabled={sending}
        onChange={e => setCustom(e.target.value)}
        onPressEnter={e => {
          if (e.shiftKey || e.nativeEvent.isComposing || e.keyCode === 229) return
          e.preventDefault()
          void submit(answer)
        }}
      />
      <div className="ask-actions">
        <Button type="text" autoInsertSpace={false} disabled={sending} onClick={() => void submit('用户跳过此回答')}>跳过</Button>
        <Button type="primary" autoInsertSpace={false} disabled={sending || !answer} onClick={() => void submit(answer)}>回答</Button>
      </div>
    </div>
  )
}
