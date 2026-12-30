// 模型输入模态多选。
//
// 取值直接决定注册哪些读取工具：勾了「图片」才存在 read_img。
// 「文本」是基座能力，始终勾选且不可取消，避免出现一个什么都不支持的模型。
// 声明能力不等于强制发图：附件始终只发元数据，内容由模型主动调用工具读取。

import { useState } from 'react'
import { Checkbox, Space, Typography } from 'antd'
import type { NativeTool } from '../api/backend'
import { CAPABILITY_HINTS, CAPABILITY_LABELS, isCLI } from './labels'

interface Props {
  protocol: string
  codexAudio?: boolean
  value: string[]
  tools: NativeTool[]
  onChange: (next: string[]) => void
}

const OPTIONS = ['image', 'video', 'audio'] as const

/** 能力选择器：文本常开，其余可选。 */
export default function CapabilityPicker({ value, tools, onChange, protocol, codexAudio }: Props) {
  const cli = isCLI(protocol)
  const codex = protocol === 'codex-cli'
  const staleAudio = codex && !codexAudio && value.includes('audio')
  const native = cli ? tools.filter(name => codex && name === 'web_search') : tools
  const toggle = (name: string, checked: boolean) => {
    if (checked) {
      onChange([...value, name])
      return
    }
    onChange(value.filter((item) => item !== name))
  }

  const option = (name: string) => (
    <Checkbox
      className="capability-option"
      key={name}
      checked={value.includes(name)}
      onChange={(event) => toggle(name, event.target.checked)}
    >
      <span className="capability-label">{CAPABILITY_LABELS[name]}</span>
      <span className="capability-hint">{CAPABILITY_HINTS[name]}</span>
    </Checkbox>
  )

  return (
    <Space direction="vertical" size={4} style={{ width: '100%' }}>
      <Typography.Text style={{ fontSize: 12.5 }}>输入模态</Typography.Text>
      <Checkbox checked disabled>
        {CAPABILITY_LABELS.text}
      </Checkbox>
      {OPTIONS.filter(name => !cli || name === 'image' || (codex && name === 'audio' && (codexAudio || staleAudio))).map(option)}
      {staleAudio && <Typography.Text type="warning">已保存的音频声明与当前能力不符。请刷新模型列表，或取消勾选音频后保存。</Typography.Text>}
      {cli && <Typography.Text type="secondary">仅普通会话可读取图片{codexAudio && '和音频'}，客户端可能在后续请求中重复发送。主控不接收私密附件或录音。</Typography.Text>}
      {native.length > 0 && <Typography.Text style={{ fontSize: 12.5 }}>供应商原生工具</Typography.Text>}
      {native.map(option)}
      {codex && native.length > 0 && <Typography.Text type="secondary">使用 Codex 原生搜索。若客户端无法确认本地工具隔离，将在发送前停止，请关闭会话搜索后重试。</Typography.Text>}
    </Space>
  )
}

/**
 * 弹窗内使用的自持状态版本。
 *
 * antd 的 `modal.confirm` 只渲染一次 content，调用方传进来的受控 value
 * 之后再变也不会触发重渲染，所以勾选后看不到回显。
 * 这里让选择器自己持有勾选状态，只把结果回传给调用方用于提交。
 */
export function CapabilityField({
  protocol,
  codexAudio,
  initialValue,
  tools,
  onChange,
}: Omit<Props, 'value'> & {
  initialValue: string[]
}) {
  const [value, setValue] = useState<string[]>(initialValue)
  return (
    <CapabilityPicker
      protocol={protocol}
      codexAudio={codexAudio}
      tools={tools}
      value={value}
      onChange={(next) => {
        setValue(next)
        onChange(next)
      }}
    />
  )
}
