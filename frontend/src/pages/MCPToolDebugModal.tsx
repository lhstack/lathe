import { useState } from 'react'
import { Button, Input, Modal, Tag } from 'antd'
import { PlayCircleOutlined } from '@ant-design/icons'
import { backend, type MCPDebugResult, type MCPToolView } from '../api/backend'
import { humanizeError } from '../lib/errors'
import { mcpInputExample } from '../lib/mcpExample'

interface Props {
  workDir: string
  tool: MCPToolView
  onClose: () => void
}

/** 每次打开独立挂载，已关闭窗口的迟到结果不会写入另一个工具。 */
export default function MCPToolDebugModal({ workDir, tool, onClose }: Props) {
  const [example] = useState(() => mcpInputExample(tool.inputSchema))
  const [draft, setDraft] = useState(example ?? '{}')
  const [inputError, setInputError] = useState('')
  const [running, setRunning] = useState(false)
  const [result, setResult] = useState<MCPDebugResult | null>(null)

  const edit = (value: string) => {
    setDraft(value)
    setInputError('')
    setResult(null)
  }

  const execute = async () => {
    if (running || !tool.enabled) return
    const error = validateArguments(draft)
    if (error) {
      setInputError(error)
      return
    }
    setRunning(true)
    setResult(null)
    try {
      setResult(await backend.debugMCPTool(workDir, {
        configId: tool.configId, server: tool.server, name: tool.name, arguments: draft,
      }))
    } catch (err) {
      setResult({ isError: true, content: humanizeError(err) })
    } finally {
      setRunning(false)
    }
  }

  return (
    <Modal open centered className="mcp-debug-modal" width={680} title="调试 MCP 工具"
      okText="执行" cancelText="关闭" onCancel={onClose} onOk={() => void execute()}
      okButtonProps={{ icon: <PlayCircleOutlined />, disabled: !tool.enabled || running, loading: running }}>
      <div className="mcp-debug-target">
        <code>{tool.server} / {tool.name}</code>
        {tool.description && <div className="mcp-form-hint">{tool.description}</div>}
      </div>
      {example !== null && <>
        <div className="mcp-debug-label">
          <span>输入参数（JSON）</span>
          <Button size="small" type="link" disabled={running || draft === example} onClick={() => edit(example)}>恢复示例</Button>
        </div>
        <Input.TextArea className="mcp-debug-input" aria-label="输入参数（JSON）" value={draft}
          spellCheck={false} readOnly={running} onChange={event => edit(event.target.value)}
          status={inputError ? 'error' : undefined} />
        {inputError && <div className="mcp-debug-error" role="alert">{inputError}</div>}
      </>}
      <div className="mcp-debug-label" aria-live="polite">
        <span>执行结果</span>
        {result && <Tag color={result.isError ? 'error' : 'success'}>{result.isError ? '执行失败' : '执行成功'}</Tag>}
      </div>
      <pre className="mcp-debug-output" aria-label="执行结果" aria-busy={running}>
        {result ? result.content : running ? '正在执行…' : '尚未执行'}
      </pre>
      <div className="mcp-form-hint">
        {!tool.enabled ? '此工具已停用，请先启用再执行。' : running ? '关闭窗口不会中止已发出的调用。' : '点击「执行」会实际调用此工具，可能修改数据。调试结果不写入对话。'}
      </div>
    </Modal>
  )
}

function validateArguments(draft: string): string {
  try {
    const value: unknown = JSON.parse(draft)
    return value !== null && typeof value === 'object' && !Array.isArray(value) ? '' : '输入参数必须是 JSON 对象。'
  } catch {
    return '输入参数不是有效的 JSON，请检查引号、逗号和括号。'
  }
}
