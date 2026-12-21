import type { Element, ElementContent, Root } from 'hast'
import type { SearchRecord } from '../api/events'

// 完整标记与打字机当前帧末尾的半个标记。绝不跨行吞掉后面的正文。
const markers = /\uE200cite\uE202([^\uE200\uE201\r\n]*)\uE201|\uE200(?:c|ci|cit|cite(?:\uE202[\w-]*)*)?$/g

export function hideCitations(text: string) {
  return text.replace(markers, '')
}

// 每个回复段独立匹配。一个 ID 有多个不同的目标时保持隐藏，不能按 searchN 的数字猜下标。
function citationURLs(records: SearchRecord[]) {
  const urls = new Map<string, string>()
  for (const record of records) {
    if (record.status !== 'ok' && record.status !== 'running') continue
    for (const link of [...(record.citations ?? []), ...(record.pages ?? [])]) {
      if (!link.refIds?.length || !/^https?:\/\//i.test(link.url)) continue
      let url: URL
      try {
        url = new URL(link.url)
      } catch {
        continue
      }
      if (url.username || url.password) continue
      for (const id of link.refIds) {
        if (!/^turn\d+[a-z]+\d+$/.test(id)) continue
        urls.set(id, urls.has(id) && urls.get(id) !== url.href ? '' : url.href)
      }
    }
  }
  return urls
}

// 在 Markdown 已分出代码、链接后只处理正文文本。构造普通 a 节点，沿用 HTML 清洗与 WebLink。
export function renderCitations(records: SearchRecord[] = []) {
  return (root: Root) => {
    const urls = citationURLs(records)
    const numbers = new Map<string, number>()
    function visit(parent: Root | Element, inLink = false) {
      for (let i = 0; i < parent.children.length; i++) {
        const node = parent.children[i]
        if (node.type === 'element' && node.tagName !== 'pre' && node.tagName !== 'code') {
          visit(node, inLink || node.tagName === 'a')
        }
        if (node.type !== 'text' || !node.value.includes('\uE200')) continue
        if (!urls.size || inLink) {
          node.value = hideCitations(node.value)
          continue
        }
        const parts: ElementContent[] = []
        let start = 0
        for (const match of node.value.matchAll(markers)) {
          const offset = match.index!
          if (start < offset) parts.push({ type: 'text', value: node.value.slice(start, offset) })
          start = offset + match[0].length
          const seen = new Set<string>()
          for (const id of match[1]?.split('\uE202') ?? []) {
            const href = urls.get(id)
            if (!href || seen.has(href)) continue
            seen.add(href)
            if (!numbers.has(href)) numbers.set(href, numbers.size + 1)
            parts.push({ type: 'element', tagName: 'a', properties: { href },
              children: [{ type: 'text', value: `[${numbers.get(href)}]` }] })
          }
        }
        if (start < node.value.length) parts.push({ type: 'text', value: node.value.slice(start) })
        parent.children.splice(i, 1, ...parts)
        i += parts.length - 1
      }
    }
    visit(root)
  }
}
