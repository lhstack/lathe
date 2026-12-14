/**
 * Markdown 目标解析：只处理 `[]()` 与 `![]()` 里的地址。
 *
 * 关键约定：**行内代码（`` `...` ``）永远不参与解析**。
 * 正文里大量出现 `internal/wire/wire.go:22:2` 这类引用是靠反引号包起来的，
 * 把它们变成蓝色可点击链接会同时破坏「可复制」与「一眼看出这是代码」两件事。
 * 只有真正的链接/图片语法才走这里。
 */

/** 解析结果：要么是可直接交给浏览器的外链，要么是工作区内的路径。 */
export interface MarkdownTarget {
  /** external：原样交给浏览器；path：交给预览弹层；anchor：页内锚点，无动作。 */
  kind: 'external' | 'path' | 'anchor'
  /** path 时是可喂给后端的工作区路径；external 时是原地址。 */
  value: string
  /** path 时附带的起始行号（来自 `#L22` / `#L22-L27`），没有则为 0。 */
  line: number
}

/** 是否是可以直接交给浏览器的地址（http/https/data/blob）。 */
export function isExternalURL(value: string): boolean {
  return /^(https?:|data:|blob:)/i.test(value.trim())
}

/** 去掉 `file:///D:/x` 这类前缀，得到本地路径。 */
function stripFileProtocol(value: string): string {
  // file:///D:/a/b → D:/a/b；file:///home/a/b → /home/a/b
  return value.replace(/^file:\/\/\//i, '').replace(/^file:\/\//i, '')
}

/**
 * 从地址里拆出行号锚点。
 *
 * 只认 GitHub 风格：`#L22` 与 `#L22-L27`（大小写不敏感）。
 * 其它 fragment（`#section`）一律当页内锚点丢弃，不当文件名的一部分——
 * 否则后端会去读一个名叫 `wire.go#L22` 的文件，必然报「不存在」。
 */
function splitLineAnchor(value: string): { path: string; line: number; anchor: boolean } {
  const hashIndex = value.indexOf('#')
  if (hashIndex < 0) return { path: value, line: 0, anchor: false }
  const path = value.slice(0, hashIndex)
  const fragment = value.slice(hashIndex + 1)
  const match = /^L(\d+)(?:-L(\d+))?$/i.exec(fragment)
  if (!match) {
    // 不是行号锚点：纯锚点（path 为空）当页内跳转，否则丢掉 fragment。
    return { path, line: 0, anchor: path === '' }
  }
  return { path, line: Number.parseInt(match[1], 10), anchor: false }
}

/**
 * 解析一个 Markdown 链接/图片目标。
 *
 * 顺序很重要：先判外链，再剥 `file:///`，最后拆行号锚点。
 * 反过来会把 `https://x#L1` 误当本地文件。
 */
export function parseMarkdownTarget(raw: string): MarkdownTarget {
  const value = raw.trim()
  if (!value) return { kind: 'path', value: '', line: 0 }

  if (isExternalURL(value)) {
    return { kind: 'external', value, line: 0 }
  }

  const local = /^file:/i.test(value) ? stripFileProtocol(value) : value
  const { path, line, anchor } = splitLineAnchor(local)
  if (anchor) {
    return { kind: 'anchor', value: path, line: 0 }
  }
  return { kind: 'path', value: path.trim(), line }
}