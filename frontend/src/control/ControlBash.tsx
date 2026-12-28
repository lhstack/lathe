import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { App } from 'antd'
import { backend, type ControlBashGrant } from '../api/backend'
import { isWeb } from '../api/web'
import { actionError } from '../lib/errors'

// 授权不写入偏好。模型、供应商或窗口改变时，连仍在途中的授权也作废。
export function useControlBash(modelId?: string, contextKey?: string) {
  const { message, modal } = App.useApp()
  const [grant, setGrant] = useState<ControlBashGrant>()
  const [changing, setChanging] = useState(false)
  const current = useRef<ControlBashGrant>()
  const revision = useRef(0)
  const release = useCallback(async (id: string) => {
    try { await backend.disableControlBash(id) }
    catch (err) { message.error(actionError('无法确认主控 Bash 已停止，请退出应用', err)) }
  }, [message])
  const disable = useCallback(async () => {
    const version = ++revision.current
    const old = current.current
    current.current = undefined
    setGrant(undefined)
    setChanging(!!old)
    if (old) await release(old.id)
    if (version === revision.current) setChanging(false)
  }, [release])
  useLayoutEffect(() => {
    if (isWeb) return
    const close = () => { void disable() }
    window.addEventListener('pagehide', close)
    return () => { window.removeEventListener('pagehide', close); close() }
  }, [contextKey, disable])

  function toggle(enabled: boolean) {
    if (!enabled) return void disable()
    if (isWeb || !modelId || !contextKey || changing || current.current) return
    const version = ++revision.current
    modal.confirm({
      title: '在当前窗口开启主控 Bash？',
      content: <div className="control-dialog">
        <p>所选模型可直接执行命令，无需逐条审批。命令以宿主系统账户运行，默认工作目录只是起点，不是沙箱。命令可读写文件或访问网络。</p>
        <p>命令输出会返回给所选模型。关闭授权会中止当前请求，已产生的更改不会撤回。普通会话审批不变。</p>
      </div>,
      okText: '开启免审批 Bash', okButtonProps: { danger: true }, cancelText: '取消',
      onCancel: () => { if (version === revision.current) void disable() },
      onOk: async () => {
        if (version !== revision.current) return
        setChanging(true)
        try {
          const next = await backend.enableControlBash(modelId)
          if (revision.current !== version) return await release(next.id)
          current.current = next
          setGrant(next)
        } catch (err) { message.error(actionError('开启主控 Bash 失败', err)) }
        finally { if (revision.current === version) setChanging(false) }
      },
    })
  }
  return { grant, changing, toggle, disable }
}
