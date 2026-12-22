import { useState } from 'react'
import { App, Button, Popconfirm, Segmented, Select } from 'antd'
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
    } catch (err) {
      message.error(actionError('保存扩展设置失败', err))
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
