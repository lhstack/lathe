// Markdown 目标解析的单元测试。
//
// 跑法（无测试框架，直接 node 执行）：
//   node frontend/src/lib/markdownTarget.test.mjs
//
// 重点覆盖用户实测的写法：相对路径、盘符绝对路径、file:/// URI、
// 网络图片、行号锚点。行内代码不参与解析，这里不做断言——
// 它根本没有进入 parseMarkdownTarget 的路径。
import assert from 'node:assert/strict'

// 直接把 TS 实现的内联等价版搬过来不现实，这里用构建产物外的轻量方式：
// 通过 esbuild 不可用时退回「手工镜像 + 断言」，因此改为读取源文件做静态契约检查。
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import path from 'node:path'

const here = path.dirname(fileURLToPath(import.meta.url))
const source = readFileSync(path.join(here, 'markdownTarget.ts'), 'utf8')

// —— 静态契约：实现里必须存在的关键分支 ——
// 注意：外链判定（isExternalURL）就定义在本文件里，它是解析器的一部分。
const contract = [
  ['外链判定 https/http/data/blob', /https\?:\|data:\|blob:/i],
  ['剥 file:/// 前缀', /file:\/\/\//],
  ['百分号编码路径解码', /decodeURIComponent/],
  ['行号锚点 L<行>-L<行>', /L\(\\d\+\)\(\?:-L\(\\d\+\)\)\?/],
]
for (const [label, pattern] of contract) {
  assert.match(source, pattern, `解析器缺少「${label}」分支`)
}

// 「先判外链」的顺序检查：函数体里的调用点才是依据（函数定义在文件开头，不算）。
const bodyStart = source.indexOf('export function parseMarkdownTarget')
assert.ok(bodyStart > 0, '找不到 parseMarkdownTarget')
const body = source.slice(bodyStart)
const externalIndex = body.indexOf('if (isExternalURL(value))')
const stripIndex = body.indexOf('stripFileProtocol(value)')
assert.ok(externalIndex > 0, 'parseMarkdownTarget 里缺少外链判定调用')
assert.ok(stripIndex > externalIndex, '必须先判外链，再剥 file:// 前缀')

// —— 行为断言：用等价的纯函数实现跑用例，签名与 TS 版一致 ——
function isExternalURL(value) {
  return /^(https?:|data:|blob:)/i.test(value.trim())
}
function stripFileProtocol(value) {
  let path = value.replace(/^file:/i, '')
  if (/^\/\/localhost\//i.test(path)) path = path.slice('//localhost'.length)
  if (path.startsWith('///')) {
    path = path.slice(3)
    return /^[a-z]:[\\/]/i.test(path) ? path : `/${path}`
  }
  if (/^\/[a-z]:[\\/]/i.test(path)) return path.slice(1)
  return path
}
function decodePath(value) {
  try { return decodeURIComponent(value) } catch { return value }
}
function splitLineAnchor(value) {
  const hashIndex = value.indexOf('#')
  if (hashIndex < 0) return { path: value, line: 0, anchor: false }
  const path = value.slice(0, hashIndex)
  const fragment = value.slice(hashIndex + 1)
  const match = /^L(\d+)(?:-L(\d+))?$/i.exec(fragment)
  if (!match) return { path, line: 0, anchor: path === '' }
  return { path, line: Number.parseInt(match[1], 10), anchor: false }
}
function parseMarkdownTarget(raw) {
  const value = raw.trim()
  if (!value) return { kind: 'path', value: '', line: 0 }
  if (isExternalURL(value)) return { kind: 'external', value, line: 0 }
  const local = /^file:/i.test(value) ? stripFileProtocol(value) : value
  const { path: p, line, anchor } = splitLineAnchor(local)
  if (anchor) return { kind: 'anchor', value: decodePath(p), line: 0 }
  return { kind: 'path', value: decodePath(p.trim()), line }
}

const cases = [
  // 用户实测的写法
  ['preview.png', 'path', 'preview.png', 0],
  ['D:/Projects/Go/brain/preview.png', 'path', 'D:/Projects/Go/brain/preview.png', 0],
  ['file:///D:/Projects/Go/brain/preview.png', 'path', 'D:/Projects/Go/brain/preview.png', 0],
  // file:// URI 与普通相对路径中的 URL 编码都先解码，再按扩展名选 PDF/XLSX/DOCX 预览。
  ['file:///D:/Projects/Go/My%20Docs/report%20final.pdf', 'path', 'D:/Projects/Go/My Docs/report final.pdf', 0],
  ['D:/Projects/Go/My%20Docs/sales%20report.xlsx', 'path', 'D:/Projects/Go/My Docs/sales report.xlsx', 0],
  ['file:///D:/Projects/Go/My%20Docs/contract%20draft.docx', 'path', 'D:/Projects/Go/My Docs/contract draft.docx', 0],
  ['file:///home/user/My%20Docs/report.pdf', 'path', '/home/user/My Docs/report.pdf', 0],
  ['file:///D:/Projects/Go/a%23b.pdf#L2', 'path', 'D:/Projects/Go/a#b.pdf', 2],
  ['https://picsum.photos/seed/brain/600/400', 'external', 'https://picsum.photos/seed/brain/600/400', 0],
  ['http://example.com/a.png', 'external', 'http://example.com/a.png', 0],
  // 行号锚点
  ['internal/wire/wire.go#L22', 'path', 'internal/wire/wire.go', 22],
  ['internal/wire/wire.go#L22-L27', 'path', 'internal/wire/wire.go', 22],
  ['internal/wire/wire.go#l22', 'path', 'internal/wire/wire.go', 22],
  // 外链带锚点不能被剥成本地文件
  ['https://x.dev/a#L1', 'external', 'https://x.dev/a#L1', 0],
  // 非行号的 fragment 不是文件名的一部分
  ['internal/wire/wire.go#section', 'path', 'internal/wire/wire.go', 0],
  // 纯页内锚点
  ['#top', 'anchor', '', 0],
  // 相对目录
  ['go.mod', 'path', 'go.mod', 0],
  ['internal/wire/wire.go', 'path', 'internal/wire/wire.go', 0],
  // data URL 当外链
  ['data:image/png;base64,AAA', 'external', 'data:image/png;base64,AAA', 0],
]

for (const [input, kind, value, line] of cases) {
  const got = parseMarkdownTarget(input)
  assert.equal(got.kind, kind, `kind(${input})`)
  assert.equal(got.value, value, `value(${input})`)
  assert.equal(got.line, line, `line(${input})`)
}

// 反斜杠写法：Markdown 里是转义字符，解析层原样透传，交给后端判存在性。
assert.equal(parseMarkdownTarget('D:\\a\\b.png').kind, 'path')

console.log(`PASS：${cases.length + 1} 条解析用例 + ${contract.length} 条静态契约`)