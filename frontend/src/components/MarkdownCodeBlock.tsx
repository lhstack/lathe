import { memo, useEffect, useState, type ReactNode } from 'react'
import { CheckOutlined, CopyOutlined, ZoomInOutlined, ZoomOutOutlined } from '@ant-design/icons'
import { Button, Image, Space } from 'antd'
import type { ExtraProps } from 'react-markdown'
import { highlightToHtml } from '../lib/highlight'
import { focusPreviewTrigger, imagePreviewTrigger } from '../lib/imagePreviewTrigger'
import { useThemeMode } from '../theme'

interface CodeBlockProps {
  language: string
  code: string
  action?: ReactNode
  children?: ReactNode
}

/** 代码块共用语言标签和复制按钮；图表复制的是原始定义。 */
export const CodeBlock = memo(function CodeBlock({ language, code, action, children }: CodeBlockProps) {
  const [copied, setCopied] = useState(false)
  const label = language || 'text'

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(code)
      setCopied(true)
      window.setTimeout(() => setCopied(false), 1500)
    } catch {
      // 剪贴板不可用时保持原状，不伪造成功。
      setCopied(false)
    }
  }

  return (
    <div className="code-block">
      <div className="code-block-head">
        <span>{label}</span>
        {action}
        <button type="button" onClick={handleCopy}>
          {copied ? <CheckOutlined /> : <CopyOutlined />} {copied ? '已复制' : '复制'}
        </button>
      </div>
      {children ?? (
        <pre>
          <code
            className={`hljs language-${label}`}
            dangerouslySetInnerHTML={{ __html: highlightToHtml(code, language) }}
          />
        </pre>
      )}
    </div>
  )
})

/** 只接管 pre > code.language-mermaid，不改变两个入口各自的普通代码和行内代码。 */
export function renderMermaid(node: ExtraProps['node']) {
  const block = node?.children[0]
  if (node?.children.length !== 1 || block?.type !== 'element' || block.tagName !== 'code') return null
  const classes = block.properties.className
  if (!Array.isArray(classes) || !classes.some(name => String(name).toLowerCase() === 'language-mermaid')) return null
  const source = block.children[0]
  if (source?.type !== 'text' || block.children.length !== 1) return null
  const code = source.value.replace(/\n$/, '')
  return <MermaidDiagram code={code} />
}

type DiagramResult = { src: string; width: number; height: number } | { error: string }

function MermaidDiagram({ code }: { code: string }) {
  const { mode } = useThemeMode()
  const [result, setResult] = useState<DiagramResult>()
  const [zoomed, setZoomed] = useState(false)

  useEffect(() => {
    let active = true
    setResult(undefined)
    setZoomed(false)
    // 流式追加时等源码短暂稳定再解析；已经开始的旧渲染不能覆盖新内容。
    const timer = window.setTimeout(async () => {
      try {
        const { render } = await import('mermaid')
        if (!active) return
        const { svg, width, height } = await render('diagram', code, {
          config: {
            securityLevel: 'stricter',
            theme: mode === 'dark' ? 'dark' : 'default',
            output: { cssVariables: false },
          },
        })
        // 每张图是独立的图片文档，不把模型或工作区生成的 SVG 注入应用 DOM。
        if (active) setResult({ src: `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`, width, height })
      } catch (err) {
        if (active) setResult({ error: err instanceof Error ? err.message : String(err) })
      }
    }, 200)
    return () => {
      active = false
      window.clearTimeout(timer)
    }
  }, [code, mode])

  const canPreview = result && 'src' in result
  const action = canPreview && (
    <button type="button" onClickCapture={focusPreviewTrigger} onClick={() => setZoomed(true)}>
      <ZoomInOutlined /> 查看大图
    </button>
  )
  return (
    <CodeBlock language="mermaid" code={code} action={action}>
      {!result && <div className="mermaid-status">图表渲染中…</div>}
      {result && 'error' in result && (
        <>
          <div className="mermaid-status" role="alert">Mermaid 图表渲染失败：{result.error}</div>
          <pre><code className="language-mermaid">{code}</code></pre>
        </>
      )}
      {canPreview && (
        <div className="mermaid-diagram">
          <Image
            {...imagePreviewTrigger}
            alt="Mermaid 图表" src={result.src} draggable={false}
            width={result.width} style={{ aspectRatio: `${result.width} / ${result.height}` }}
            onError={() => setResult({ error: '浏览器无法显示生成的 SVG' })}
            preview={{
              rootClassName: 'mermaid-preview', mask: false, zIndex: 1200,
              visible: zoomed, onVisibleChange: setZoomed, destroyOnHidden: true,
              toolbarRender: (_, { actions, transform }) => (
                <Space.Compact>
                  <Button icon={<ZoomOutOutlined />} aria-label="缩小" title="缩小"
                    disabled={transform.scale <= 1} onClick={actions.onZoomOut} />
                  <Button onClick={actions.onReset}>适应窗口</Button>
                  <Button icon={<ZoomInOutlined />} aria-label="放大" title="放大" onClick={actions.onZoomIn} />
                </Space.Compact>
              ),
            }}
          />
        </div>
      )}
    </CodeBlock>
  )
}
