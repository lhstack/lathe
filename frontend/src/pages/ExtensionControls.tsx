import { useCallback, useEffect, useMemo, useState, type ReactNode } from 'react'
import { App, Button, Checkbox, Popconfirm, Segmented, Select } from 'antd'
import { backend, type ExtensionChange, type ExtensionMode, type ExtensionState } from '../api/backend'
import { actionError } from '../lib/errors'

interface PanelOptions {
  workDir: string
  scope: 'global' | 'project'
  section: 'mcp' | 'skills'
  disabled: boolean
  setBusy: (busy: boolean) => void
  refresh: () => Promise<void>
}

/** 切换分区只改变资源来源，不改变写入的作用域。 */
export function useExtensionControls({ workDir, scope, section, disabled, setBusy, refresh }: PanelOptions) {
  const { message } = App.useApp()
  const [inherited, setInherited] = useState(false)
  const title = section === 'mcp' ? 'MCP' : '技能'
  const source = inherited ? 'global' : scope
  const save = async (change?: Omit<ExtensionChange, 'scope' | 'source'>) => {
    setBusy(true)
    try {
      if (change) await backend.setExtensionPreference(workDir, { ...change, scope, source })
      else await backend.resetProjectOverrides(workDir, section)
      await refresh()
      message.success('已保存，下一轮对话生效')
      return true
    } catch (err) {
      message.error(actionError('保存扩展设置失败', err))
      return false
    } finally {
      setBusy(false)
    }
  }
  const tabs = scope === 'project' && (
    <div className="extension-tabs">
      <Segmented disabled={disabled} value={source} options={[
        { value: 'project', label: `项目${title}` },
        { value: 'global', label: `全局${title}` },
      ]} onChange={value => setInherited(value === 'global')} />
      {inherited && <>
        <span>仅影响本项目，不修改全局配置。{section === 'mcp' && '全局服务器总开关优先。'}</span>
        <Popconfirm title={`恢复本项目所有全局${title}的默认设置？`} onConfirm={() => save()}
          okText="恢复" cancelText="取消" disabled={disabled}>
          <Button type="link" size="small" disabled={disabled}>恢复全部跟随全局</Button>
        </Popconfirm>
      </>}
    </div>
  )
  return { source, inherited, tabs, save }
}

export interface ExtensionSelectionItem {
  name: string
}

export interface ExtensionBatchFailure {
  name: string
  reason: string
}

/** 顺序执行逐项 RPC，保留失败项以便用户修复后重试。 */
export async function runExtensionBatch<T extends ExtensionSelectionItem>(
  targets: readonly T[],
  label: string,
  action: (item: T) => Promise<void>,
  setBusy: (busy: boolean) => void,
  refresh: () => Promise<void>,
): Promise<ExtensionBatchFailure[]> {
  if (!targets.length) return []
  setBusy(true)
  const failed: ExtensionBatchFailure[] = []
  try {
    for (const item of targets) {
      try {
        await action(item)
      } catch (err) {
        failed.push({ name: item.name, reason: actionError(`${label}失败`, err) })
      }
    }
    await refresh()
  } finally {
    setBusy(false)
  }
  return failed
}

export function useExtensionSelection<T extends ExtensionSelectionItem>(
  items: T[],
  resetKey: string,
  canSelect: (item: T) => boolean = () => true,
) {
  const [selectedNames, setSelectedNames] = useState<string[]>([])
  const itemKey = useMemo(() => items.map(item => item.name).sort().join('\u0000'), [items])
  const available = useMemo(() => items.filter(canSelect), [items, canSelect])
  const availableNames = useMemo(() => new Set(available.map(item => item.name)), [available])
  useEffect(() => {
    setSelectedNames(previous => {
      const next = previous.filter(name => availableNames.has(name))
      return next.length === previous.length ? previous : next
    })
  }, [availableNames, itemKey, resetKey])

  const selected = useMemo(
    () => available.filter(item => selectedNames.includes(item.name)),
    [available, selectedNames],
  )
  const checked = useMemo(() => new Set(selectedNames), [selectedNames])
  const choose = useCallback((names: string[], value: boolean) => {
    setSelectedNames(previous => {
      const next = new Set(previous)
      for (const name of names) {
        if (!availableNames.has(name)) continue
        if (value) next.add(name)
        else next.delete(name)
      }
      return [...next]
    })
  }, [availableNames])
  const replace = useCallback((names: string[]) => {
    setSelectedNames([...new Set(names)].filter(name => availableNames.has(name)))
  }, [availableNames])
  return { selected, checked, choose, replace, available, total: available.length, isSelectable: (item: T) => availableNames.has(item.name) }
}

export function ExtensionSelectionBar({ total, selected, disabled, onAll, onClear, children }: {
  total: number
  selected: number
  disabled: boolean
  onAll: (checked: boolean) => void
  onClear: () => void
  children?: ReactNode
}) {
  if (!total) return null
  return (
    <div className="extension-selection-bar">
      <Checkbox checked={selected > 0 && selected === total} indeterminate={selected > 0 && selected < total}
        disabled={disabled} onChange={event => onAll(event.target.checked)}>
        全选
      </Checkbox>
      <Button type="text" size="small" disabled={disabled || selected === 0} onClick={onClear}>全不选</Button>
      <span className="extension-selection-count" aria-live="polite">已选 {selected} 个</span>
      {children ? <div className="extension-selection-actions">{children}</div> : null}
    </div>
  )
}

interface OverrideProps {
  label: string
  state: ExtensionState
  disabled: boolean
  onChange: (mode: ExtensionMode) => void
}

export function OverrideSelect({ label, state, disabled, onChange }: OverrideProps) {
  return <Select<ExtensionMode> size="small" aria-label={label} virtual={false}
    style={{ width: 154 }} value={state.mode} disabled={disabled} onChange={onChange}
    options={[
      { value: 'inherit', label: `跟随全局 · ${state.defaultEnabled ? '开启' : '关闭'}` },
      { value: 'on', label: '仅本项目开启' },
      { value: 'off', label: '仅本项目关闭' },
    ]} />
}
