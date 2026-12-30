import { useState } from 'react'
import { Popover, Select } from 'antd'
import { DownOutlined, ThunderboltOutlined } from '@ant-design/icons'
import type { ProviderView } from '../api/backend'
import { reasoningHint, reasoningLabel, REASONING_HINTS } from '../components/labels'
import type { modelOptions } from './actions'

type Model = ReturnType<typeof modelOptions>[number]
interface Props {
  providers: ProviderView[]
  selected?: Model
  reasoning: string
  disabled: boolean
  change: (id: string, level: string) => void
}

export function invalidControlLevel(selected: Model | undefined, reasoning: string) {
  if (!selected) return false
  const level = reasoning || selected.model.reasoning
  return !!level && !selected.levels.includes(level)
}

// 只复用会话的展示和档位契约；主控不持有 Session，也不加载或修改审批方式。
export default function ControlModelPicker({ providers, selected, reasoning, disabled, change }: Props) {
  const [open, setOpen] = useState(false)
  const options = providers.filter(p => p.models?.length)
  const provider = options.find(p => p.id === selected?.providerId) ?? options[0]
  const levels = selected?.levels ?? []
  const invalid = invalidControlLevel(selected, reasoning)
  const effective = reasoning || selected?.model.reasoning || ''
  const label = invalid ? '档位不可用' : reasoningLabel(effective)
  const hint = selected?.protocol === 'openai-responses' && effective === 'persistent' ? '本轮可读时与等待，使用 24 小时预算，满 12 小时后在下次请求前刷新。可在主控停止，长时间运行可能增加费用。'
    : reasoningHint(selected?.protocol || '', effective) || REASONING_HINTS[effective]
  const content = <div className="model-picker-panel cc-picker">
    <div className="model-picker-section">
      <div className="picker-label">供应商</div>
      <Select size="small" aria-label="主控供应商" value={provider?.id} disabled={disabled}
        options={options.map(p => ({ value: p.id, label: p.name }))} onChange={id => {
          const model = options.find(p => p.id === id)?.models?.[0]
          if (model) change(model.id, reasoning)
        }} />
    </div>
    <div className="model-picker-section">
      <div className="picker-label">模型</div>
      <Select size="small" aria-label="主控对话模型" placeholder="选择主控模型" showSearch optionFilterProp="label"
        value={selected?.value} disabled={disabled} options={provider?.models?.map(m => ({
          value: m.id, label: m.label && m.label !== m.name ? `${m.label} (${m.name})` : m.name,
        }))} onChange={id => change(id, reasoning)} />
    </div>
    <div className="model-picker-section">
      <div className="picker-label">推理级别</div>
      <Select size="small" aria-label="主控推理级别" virtual={false} disabled={disabled || !selected}
        value={invalid && reasoning ? undefined : reasoning} placeholder="原档位已不可用" status={invalid ? 'error' : undefined}
        options={['', ...levels].map(level => ({ value: level, label: reasoningLabel(level) }))}
        onChange={level => { if (selected) change(selected.value, level) }} />
      {invalid ? <small role="alert">{reasoning ? '原推理级别已不可用，请重新选择。' : '模型默认推理级别已不可用，请选择其他档位或修改模型默认值。'}</small>
        : selected && <small>{!reasoning && effective ? `当前默认：${label}。` : ''}{hint}</small>}
    </div>
  </div>
  return <Popover content={content} trigger="click" placement="bottom" arrow={false} open={open && !disabled} onOpenChange={setOpen}>
    <button type="button" className={`model-trigger cc-model${invalid ? ' blocked' : ''}`} aria-expanded={open && !disabled}
      disabled={disabled} title="切换主控供应商、模型与推理级别">
      <ThunderboltOutlined style={{ fontSize: 11 }} />
      <span className="model-trigger-name">{selected ? selected.model.label || selected.model.name : '选择主控模型'}</span>
      {selected && <><span className="model-trigger-sep">·</span><span>{label}</span></>}
      <DownOutlined style={{ fontSize: 9, opacity: 0.7 }} />
    </button>
  </Popover>
}
