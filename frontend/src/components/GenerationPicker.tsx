import { useEffect, useState } from 'react'
import { Alert, App, Button, Modal, Radio, Select, Spin } from 'antd'
import { backend, type GenerationKind, type GenerationSelection, type GenerationView } from '../api/backend'
import { actionError } from '../lib/errors'
import { toolLabel } from '../types/chat'
import './Generation.css'

export const kinds: GenerationKind[] = ['image', 'audio', 'video']
export const kindLabel = { image: '图片', audio: '音频', video: '视频' }

export default function GenerationPicker({ sessionId = '' }: { sessionId?: string }) {
  const [open, setOpen] = useState(false)
  return <>
    <Button type={sessionId ? 'link' : 'default'} size={sessionId ? 'small' : 'middle'} onClick={() => setOpen(true)}>
      {sessionId ? '会话生成模型' : '配置生成模型'}
    </Button>
    {open && <PickerModal key={sessionId} sessionId={sessionId} close={() => setOpen(false)} />}
  </>
}

// Absent = inherit, empty = explicitly disabled. A pending choice is never serialized.
const choosing = ':choose'
function PickerModal({ sessionId, close }: { sessionId: string; close: () => void }) {
  const { message } = App.useApp()
  const [view, setView] = useState<GenerationView>()
  const [selected, setSelected] = useState<GenerationSelection>({})
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    let live = true
    backend.generationSettings(sessionId).then(data => {
      if (!live) return
      setView(data)
      setSelected(sessionId ? data.local : data.global)
    }).catch(e => { if (live) setError(actionError('读取生成配置失败', e)) })
    return () => { live = false }
  }, [sessionId])
  async function save() {
    setSaving(true)
    try {
      await backend.saveGenerationSelection(sessionId, selected)
      message.success('生成模型已保存，下轮对话生效')
      close()
    } catch (e) { message.error(actionError('保存生成配置失败', e)) }
    finally { setSaving(false) }
  }
  function unavailable(providerId: string, protocol: string) {
    const p = view?.providers.find(p => p.id === providerId)
    if (!p || !p.protocols.includes(protocol)) return '供应商或协议不可用'
    return !p.hasAPIKey && p.baseURL.startsWith('https:') ? '缺少密钥' : ''
  }
  const invalid = kinds.some(kind => selected[kind] && !view?.models.some(m => m.kind === kind && m.id === selected[kind] && !unavailable(m.providerId, m.protocol)))
  return <Modal open title={sessionId ? '会话生成模型' : '全局生成模型'} onCancel={close} onOk={save} okText="保存"
    confirmLoading={saving} okButtonProps={{ disabled: !view || invalid }} className="gen-modal" width={560}>
    {error ? <Alert type="error" message={error} /> : !view ? <Spin /> : <>
      <div className="gen-hint">提示词和指定素材会发送给所选供应商，可能收费。完全自动模式下无需再次确认。上传的视频和异步任务会在远端留存。文件按类型存入工作区 .lathe/generated/。</div>
      {!view.models.length && <Alert type="info" message="请先到「供应商 → 生成供应商」添加模型。" />}
      {kinds.map(kind => {
        const value = selected[kind]
        const mode = value === undefined && sessionId ? 'inherit' : value ? 'on' : 'off'
        const options = view.models.filter(m => m.kind === kind).map(m => {
          const problem = unavailable(m.providerId, m.protocol)
          const title = `${view.providers.find(p => p.id === m.providerId)?.name} / ${m.label || m.name}`
          return { value: m.id, label: problem ? `${title}（${problem}）` : title, disabled: !!problem }
        })
        const id = mode === 'inherit' ? view.global[kind] : value
        const current = view.models.find(m => m.id === id && m.kind === kind)
        const issue = (sessionId ? view.local : view.global)[kind] === value ? view.issues[kind] : ''
        return <section className="gen-choice" key={kind}>
          <div className="gen-line"><strong>{kindLabel[kind]}生成</strong>
            <Radio.Group aria-label={`${kindLabel[kind]}状态`} size="small" optionType="button" value={mode}
              options={[...(sessionId ? [{ value: 'inherit', label: '继承全局' }] : []), { value: 'off', label: '关闭' }, { value: 'on', label: '开启' }]}
              onChange={e => {
                const next = { ...selected }
                if (e.target.value === 'inherit') delete next[kind]
                else next[kind] = e.target.value === 'off' ? '' : choosing
                setSelected(next)
              }} />
          </div>
          {mode === 'on' && <Select aria-label={`${kindLabel[kind]}生成模型`} style={{ width: '100%' }} showSearch optionFilterProp="label"
            value={current?.id} placeholder="请选择模型" options={options} notFoundContent="请先添加对应的生成模型"
            onChange={id => setSelected({ ...selected, [kind]: id })} />}
          {id && id !== choosing && !current ? <span role="alert">模型不可用，请重选或关闭</span> : issue ? <span role="alert">{issue}</span> :
            <div className="gen-hint">{mode === 'inherit' ? `全局：${options.find(o => o.value === id)?.label ?? '未启用'} ` : ''}
              {current ? current.caps.tools.map(toolLabel).join(' · ') : mode === 'off' ? '不注册此类工具' : ''}</div>}
        </section>
      })}
    </>}
  </Modal>
}
