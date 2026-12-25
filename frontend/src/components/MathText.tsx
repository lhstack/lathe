import { memo } from 'react'
import katex from 'katex'
import 'katex/dist/katex.min.css'

// Match code before TeX. In particular an indented code block is parsed as raw
// text by Markdown, so putting a formula placeholder in it changes copied code.
const code = /^ {0,3}(`{3,}|~{3,})[^\n]*\n[\s\S]*?(?:^ {0,3}\1[`~]*[ \t]*(?=\n|$)|(?![\s\S]))|^(?: {4}| {0,3}\t)[^\n]*|(?<!`)(`+)(?!`)[\s\S]*?(?<!`)\2(?!`)/
const math = /\\\\|\\\$|\$\$(?<block>[\s\S]+?)\$\$|\\\[(?<brackets>[\s\S]+?)\\\]|\\\((?<parens>[^\n]+?)\\\)|(?<![\d$])\$(?![\s$])(?<inline>(?:\\.|[^$\n\\])+?)(?<!\s)\$(?![\d$])/
const tokens = new RegExp(`${code.source}|${math.source}`, 'gm')

type Formula = { tex: string; display: boolean; source: string }

export const Equation = memo(function Equation({ value }: { value: Formula }) {
  try {
    const html = katex.renderToString(value.tex, {
      displayMode: value.display, trust: false, throwOnError: true, maxExpand: 500, maxSize: 20,
    })
    return <span className={value.display ? 'chat-equation block' : 'chat-equation'} dangerouslySetInnerHTML={{ __html: html }} />
  } catch (error) {
    if (error instanceof katex.ParseError) return <span title={error.message}>{value.source}</span>
    throw error
  }
})

function splitMath(text: string): (Formula | string)[] {
  const chunks: (Formula | string)[] = []
  let start = 0
  for (const m of text.matchAll(tokens)) {
    const { block, brackets, parens, inline } = m.groups!
    const tex = block ?? brackets ?? parens ?? inline
    if (tex === undefined) continue
    chunks.push(text.slice(start, m.index), { source: m[0], tex, display: block !== undefined || brackets !== undefined })
    start = m.index! + m[0].length
  }
  chunks.push(text.slice(start))
  return chunks
}

export function MathText({ text }: { text: string }) {
  return <>{splitMath(text).map((part, i) => typeof part === 'string' ? part : <Equation key={i} value={part} />)}</>
}

export function mathMarkdown(content: string) {
  const formulas = new Map<string, Formula>()
  let prefix = 'lathe-equation-'
  while (content.includes(prefix)) prefix += '-'
  const text = splitMath(content).map(part => {
    if (typeof part === 'string') return part
    const key = prefix + formulas.size
    formulas.set(key, part)
    return '`' + key + '`'
  }).join('')
  return { text, formulas }
}
