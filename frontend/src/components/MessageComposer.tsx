import { useRef, type ComponentProps, type MutableRefObject, type ReactNode } from 'react'
import { Input, Tooltip } from 'antd'
import { ArrowUpOutlined, PictureOutlined } from '@ant-design/icons'
import { DraftAttachments } from './AttachmentPreview'
import type { useAttachmentInput } from './useAttachmentInput'
import type { AttachmentDraft } from '../types/chat'

type AttachmentInput = ReturnType<typeof useAttachmentInput>
type TextAreaProps = Pick<ComponentProps<typeof Input.TextArea>,
  'aria-label' | 'value' | 'placeholder' | 'readOnly' | 'maxLength' | 'onChange' | 'onBlur' | 'onSelect'>

interface Props extends TextAreaProps {
  inputRef?: MutableRefObject<HTMLTextAreaElement | null>
  drafts: AttachmentDraft[]
  onRemove: (id: string) => void
  importFiles?: AttachmentInput['importFiles']
  dropHandlers?: ReturnType<AttachmentInput['dropTarget']>
  attachmentLabel?: string
  hideAttachment?: boolean
  onCompletionKey?: (key: string) => boolean | undefined
  onEnter?: (modified: boolean) => void
  hint: ReactNode
  tools?: ReactNode
  children: ReactNode
}

// 只共享编辑和附件交互。草稿归属、补全、发送方式和运行状态由各自页面决定。
export default function MessageComposer({
  inputRef, drafts, onRemove, importFiles, dropHandlers, attachmentLabel = '添加附件', hideAttachment,
  onCompletionKey, onEnter, hint, tools, children, ...textArea
}: Props) {
  const fileInput = useRef<HTMLInputElement>(null)
  return <div className="composer" {...dropHandlers}>
    <DraftAttachments drafts={drafts} onRemove={onRemove} />
    <Input.TextArea
      {...textArea}
      ref={node => { if (inputRef) inputRef.current = node?.resizableTextArea?.textArea ?? null }}
      autoSize={{ minRows: 1, maxRows: 10 }}
      variant="borderless"
      style={{ padding: 0, background: 'transparent', fontSize: 14 }}
      onPaste={importFiles}
      onKeyDown={e => {
        if (e.nativeEvent.isComposing || e.keyCode === 229 || e.shiftKey) return
        const enter = e.key === 'Enter'
        if (enter && !onEnter) return
        if (enter && e.repeat) { e.preventDefault(); return }
        if (enter && e.altKey) return
        const modified = enter && (e.metaKey || e.ctrlKey)
        if (!modified && onCompletionKey?.(e.key)) {
          e.preventDefault()
          e.stopPropagation()
          return
        }
        if (enter) {
          e.preventDefault()
          e.stopPropagation()
          onEnter?.(modified)
        }
      }}
    />
    <div className="composer-bar">
      <span className="composer-hint">{hint}</span>
      <div className="composer-actions">
        {tools}
        <input ref={fileInput} type="file" multiple hidden disabled={!importFiles} onChange={event => {
          const files = Array.from(event.target.files ?? [])
          // 允许连续选择同一个文件。
          event.target.value = ''
          void importFiles?.(files)
        }} />
        {!hideAttachment && <Tooltip title={attachmentLabel}>
          <button type="button" className="composer-icon-btn" aria-label={attachmentLabel} disabled={!importFiles}
            onClick={() => fileInput.current?.click()}>
            <PictureOutlined />
          </button>
        </Tooltip>}
        {children}
      </div>
    </div>
  </div>
}

export function ComposerSendButton({ label, disabled, onClick, hint = '发送 (Enter)' }: {
  label?: string; disabled: boolean; onClick: () => void; hint?: string
}) {
  return <Tooltip title={hint}>
    <button type="button" className="send-btn" aria-label={label} disabled={disabled} onClick={onClick}>
      <ArrowUpOutlined />
    </button>
  </Tooltip>
}
