// 模型输入模态多选。
//
// 取值直接决定注册哪些读取工具：勾了「图片」才存在 read_img。
// 「文本」是基座能力，始终勾选且不可取消，避免出现一个什么都不支持的模型。
// 声明能力不等于强制发图：附件始终只发元数据，内容由模型主动调用工具读取。

import { useState } from 'react'
import { Checkbox, Space, Typography } from 'antd'
import { CAPABILITY_HINTS, CAPABILITY_LABELS } from './labels'

interface Props {
  value: string[]
  onChange: (next: string[]) => void
}

const OPTIONS = ['image', 'video', 'audio'] as const

/** 能力选择器：文本常开，其余可选。 */
export default function CapabilityPicker({ value, onChange }: Props) {
  const toggle = (name: string, checked: boolean) => {
    if (checked) {
      onChange([...value, name])
      return
    }
    onChange(value.filter((item) => item !== name))
  }

  return (
    <Space direction="vertical" size={4} style={{ width: '100%' }}>
      <Typography.Text style={{ fontSize: 12.5 }}>输入模态</Typography.Text>
      <Checkbox checked disabled>
        {CAPABILITY_LABELS.text}
      </Checkbox>
      {OPTIONS.map((name) => (
        <Checkbox
          key={name}
          checked={value.includes(name)}
          onChange={(event) => toggle(name, event.target.checked)}
        >
          {CAPABILITY_LABELS[name]}
          <Typography.Text type="secondary" style={{ fontSize: 11.5, marginLeft: 6 }}>
            {CAPABILITY_HINTS[name]}
          </Typography.Text>
        </Checkbox>
      ))}
      <Typography.Text style={{ fontSize: 12.5 }}>内置工具</Typography.Text>
      <Checkbox checked={value.includes('web_search')} onChange={(event) => toggle('web_search', event.target.checked)}>
        {CAPABILITY_LABELS.web_search}
        <Typography.Text type="secondary" style={{ fontSize: 11.5, marginLeft: 6 }}>
          {CAPABILITY_HINTS.web_search}
        </Typography.Text>
      </Checkbox>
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
  initialValue,
  onChange,
}: {
  initialValue: string[]
  onChange: (next: string[]) => void
}) {
  const [value, setValue] = useState<string[]>(initialValue)
  return (
    <CapabilityPicker
      value={value}
      onChange={(next) => {
        setValue(next)
        onChange(next)
      }}
    />
  )
}
