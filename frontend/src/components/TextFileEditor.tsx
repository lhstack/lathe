import { useEffect, useState } from 'react'
import { App as AntApp, Input, Modal } from 'antd'
import { SaveOutlined } from '@ant-design/icons'
import { actionError } from '../lib/errors'

export interface EditableTextFile {
  path: string
  content: string
  revision: string
}

interface Props {
  file: EditableTextFile | null
  onClose: () => void
  onSave: (path: string, content: string, expectedRevision: string) => Promise<string>
  onSaved?: (content: string, revision: string) => void
}

export default function TextFileEditor({ file, onClose, onSave, onSaved }: Props) {
  const { message, modal } = AntApp.useApp()
  const [content, setContent] = useState(file?.content ?? '')
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    setContent(file?.content ?? '')
  }, [file?.path, file?.revision, file?.content])

  if (!file) return null

  const close = () => {
    if (content === file.content) {
      onClose()
      return
    }
    modal.confirm({
      title: '放弃未保存的修改？',
      content: '关闭后本次编辑内容将丢失。',
      okText: '放弃修改',
      okButtonProps: { danger: true },
      cancelText: '继续编辑',
      onOk: onClose,
    })
  }

  const save = async () => {
    setSaving(true)
    try {
      const revision = await onSave(file.path, content, file.revision)
      onSaved?.(content, revision)
      onClose()
    } catch (err) {
      message.error(actionError('保存文本失败', err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal
      className="text-file-editor-modal"
      title={`编辑 ${file.path.split(/[\\/]/).pop() || file.path}`}
      open
      centered
      width={860}
      okText="保存"
      cancelText="取消"
      okButtonProps={{ disabled: content === file.content, icon: <SaveOutlined /> }}
      confirmLoading={saving}
      onCancel={close}
      onOk={() => void save()}
      destroyOnClose
    >
      <div className="text-file-editor">
        <div className="text-file-editor-path" title={file.path}>{file.path}</div>
        <Input.TextArea
          aria-label="文本文件内容"
          autoFocus
          spellCheck={false}
          value={content}
          onChange={(event) => setContent(event.target.value)}
          autoSize={{ minRows: 14, maxRows: 28 }}
        />
        <div className="text-file-editor-note">UTF-8 文本 · 最大 200 KiB · 保存前检查文件是否被外部修改</div>
      </div>
    </Modal>
  )
}
