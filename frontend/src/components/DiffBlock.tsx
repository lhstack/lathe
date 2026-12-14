/**
 * 统一 diff 渲染：apply_patch 与 write_file 的结果按行着色。
 *
 * 只做逐行分类，不做语义理解——文本不是 diff 时由调用方走普通文本分支。
 */

/** 判断文本是否像一段统一 diff。 */
export function looksLikeDiff(text: string): boolean {
  const head = text.slice(0, 4000).split('\n')
  let hits = 0
  for (const line of head) {
    if (
      line.startsWith('@@') ||
      line.startsWith('+++ ') ||
      line.startsWith('--- ') ||
      line.startsWith('diff --git')
    ) {
      hits += 1
      if (hits >= 2) return true
    }
  }
  return false
}

/** 单行归属，决定着色。 */
type LineKind = 'add' | 'del' | 'meta' | 'context'

function classify(line: string): LineKind {
  if (line.startsWith('@@') || line.startsWith('diff --git')) return 'meta'
  if (line.startsWith('+++') || line.startsWith('---')) return 'meta'
  if (line.startsWith('+')) return 'add'
  if (line.startsWith('-')) return 'del'
  return 'context'
}

interface Props {
  text: string
}

/** 以等宽字体逐行渲染 diff，增删行带底色。 */
export default function DiffBlock({ text }: Props) {
  const lines = text.split('\n')
  return (
    <div className="diff-block">
      {lines.map((line, i) => (
        <div key={i} className={`diff-line ${classify(line)}`}>
          {line || ' '}
        </div>
      ))}
    </div>
  )
}
