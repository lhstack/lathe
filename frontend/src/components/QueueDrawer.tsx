import { useState } from 'react'
import {
  CaretDownOutlined,
  CaretRightOutlined,
  CloseOutlined,
  EditOutlined,
  FileImageOutlined,
  PaperClipOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons'
import type { QueuedItem } from '../api/events'
import { formatBytes, kindOf } from '../lib/images'

interface Props {
  items: QueuedItem[]
  /** 点某一项的「引导」：把它提到队头并打断当前回合。 */
  onSteer: (item: QueuedItem) => void
  /** 点某一项的「编辑」：打开编辑器原地改正文与附件。 */
  onEdit: (item: QueuedItem) => void
  /** 点某一项的「取消」：把它从队列里撤掉。 */
  onCancel: (item: QueuedItem) => void
}

/**
 * 排队消息抽屉。
 *
 * 默认收起，只显示一行「排队 N 条」；展开后铺平列出每一条，
 * 右侧带「引导 / 编辑 / 取消」。
 *
 * 这是发送的唯一去处：发送永远只是入队，空闲时后端立即开始，忙时排到队尾。
 * 「引导」是对已排队消息的独立动作，而不是发送时的一个开关——
 * 否则用户会以为「发送」有两条互斥的路径，而实际上只是想改一下顺序。
 *
 * 队列里的**每一条都是等待态**，包括队头：正在执行的那条不在这个列表里
 * （后端 finishRun 已经把它取走了）。因此每条都可以取消、编辑。
 */
export default function QueueDrawer({ items, onSteer, onEdit, onCancel }: Props) {
  const [open, setOpen] = useState(false)
  // 每条排队项的附件展开状态，按 localId 记。
  //
  // 默认全部收起：附件多的项平铺时会把抽屉撑得很长，
  // 正文反而被挤到看不见。这里只维护「展开过的那些」，
  // 没记录的一律视为收起。
  const [expandedFiles, setExpandedFiles] = useState<Record<string, boolean>>({})

  const fileKeyOf = (localId: string | undefined, index: number) => localId || `#${index}`

  const toggleFiles = (key: string) => {
    setExpandedFiles((prev) => ({ ...prev, [key]: !prev[key] }))
  }

  if (items.length === 0) {
    return null
  }

  return (
    <div className="queue-drawer">
      <button type="button" className="queue-head" onClick={() => setOpen((v) => !v)}>
        <span style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          {open ? (
            <CaretDownOutlined style={{ fontSize: 10 }} />
          ) : (
            <CaretRightOutlined style={{ fontSize: 10 }} />
          )}
          排队 {items.length} 条
        </span>
        <span className="queue-head-hint">{open ? '收起' : '展开'}</span>
      </button>
      {open ? (
        <div className="queue-list">
          {items.map((item, index) => {
            const attachments = item.attachments ?? []
            const fileKey = fileKeyOf(item.localId, index)
            const filesOpen = Boolean(expandedFiles[fileKey])
            return (
              <div
                key={item.localId || `${index}-${item.content.slice(0, 12)}`}
                className="queue-row"
              >
                <span className="queue-index">{index + 1}</span>
                <span className="queue-body">
                  <span className="queue-content" title={item.content}>
                    {/* 只有附件时正文是空的：给一句占位，不要留一个空行。 */}
                    {item.content || (attachments.length > 0 ? '（仅附件）' : '（空消息）')}
                  </span>
                  {attachments.length > 0 ? (
                    <>
                      {/* 汇总行：默认收起，只给出条数与展开入口。 */}
                      <button
                        type="button"
                        className={filesOpen ? 'queue-files-toggle open' : 'queue-files-toggle'}
                        title={filesOpen ? '收起附件' : '展开附件'}
                        onClick={() => toggleFiles(fileKey)}
                      >
                        {filesOpen ? <CaretDownOutlined /> : <CaretRightOutlined />}
                        <PaperClipOutlined /> 附件 {attachments.length}
                      </button>
                      {filesOpen ? (
                        <span className="queue-files">
                          {attachments.map((file, fileIndex) => (
                            <span
                              key={`${file.name || file.mimeType}-${fileIndex}`}
                              className="queue-attachment"
                              title={`${file.name || file.mimeType}${
                                file.bytes ? ` · ${formatBytes(file.bytes)}` : ''
                              }`}
                            >
                              {/* 图片用图钉，其它模态用文字：抽屉很窄，不放大图。 */}
                              {kindOf(file.mimeType) === 'image' ? <FileImageOutlined /> : null}
                              {file.name || file.mimeType}
                            </span>
                          ))}
                        </span>
                      ) : null}
                    </>
                  ) : null}
                </span>
                {/*
                 * 每一条都能「引导」：队头那条同样需要立刻打断当前回合。
                 * （早前我误以为队头不需引导而只给 index>0 渲染，是错的。）
                 */}
                <button
                  type="button"
                  className="queue-steer"
                  title="插到队头并打断当前回合"
                  onClick={() => onSteer(item)}
                >
                  <ThunderboltOutlined /> 引导
                </button>
                <button
                  type="button"
                  className="queue-edit"
                  title="编辑这条消息（保持排队位置）"
                  onClick={() => onEdit(item)}
                >
                  <EditOutlined /> 编辑
                </button>
                <button
                  type="button"
                  className="queue-cancel"
                  title="取消这条排队消息"
                  onClick={() => onCancel(item)}
                >
                  <CloseOutlined /> 取消
                </button>
                {index === 0 ? <span className="queue-next">下一条</span> : null}
              </div>
            )
          })}
        </div>
      ) : null}
    </div>
  )
}
