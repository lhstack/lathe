// 统一语法高亮模块：Markdown 代码块与文件预览弹窗共用。
//
// 引入的是 highlight.js 的**整包**（`lib/index` 注册全部 193 种语言），
// 不是 `lib/common` 的三十来种：用户要求「尽量支持全部文件格式」，
// 少注册一种语言的代价是那个文件在预览里一行颜色都没有。
//
// 体积代价由 vite 的 manualChunks 承担（整包固定落在 `markdown` 块里），
// 不再拆小包，也不做「按需加载语言」的复杂度——桌面端从本地磁盘读。
import hljs from 'highlight.js'

/**
 * 自动探测的输入上限（实测：整包 `highlightAuto` 跑 200 KiB 需 5.4 秒，
 * 每 10 KiB 约 0.3 秒）。超过上限且没有已知语言时只做转义渲染：
 * 上色是附加值，卡住弹窗不是。
 */
const MAX_AUTO_DETECT_CHARS = 10_000

/** 无扩展名但有固定名字的文件（大小写不敏感）。 */
const FILENAME_LANGUAGES: Record<string, string> = {
  dockerfile: 'dockerfile',
  makefile: 'makefile',
  gnumakefile: 'makefile',
  'cmakelists.txt': 'cmake',
  rakefile: 'ruby',
  gemfile: 'ruby',
  vagrantfile: 'ruby',
  'nginx.conf': 'nginx',
}

/**
 * 扩展名 → highlight.js 语言 id。
 *
 * 表里的值**必须**是 hljs 认识的名字（大小写与别名都行），
 * 写错不会崩：`resolveLanguage` 会把它收敛成空串，退化为自动探测/纯文本。
 * 因此这张表可以放心扩充，新增语言不需要改别处。
 *
 * 刻意不收录的扩展名：`.txt` `.log` `.lock` `.csv`（纯数据，上色只会误导），
 * 以及 hljs 整包也没有的语言（zig / vue / svelte / solidity 等）。
 */
const EXTENSION_LANGUAGES: Record<string, string> = {
  go: 'go',
  rs: 'rust',
  kt: 'kotlin',
  kts: 'kotlin',
  swift: 'swift',
  ts: 'typescript',
  tsx: 'typescript',
  mts: 'typescript',
  cts: 'typescript',
  js: 'javascript',
  jsx: 'javascript',
  mjs: 'javascript',
  cjs: 'javascript',
  py: 'python',
  pyw: 'python',
  rb: 'ruby',
  java: 'java',
  c: 'c',
  h: 'c',
  cc: 'cpp',
  cpp: 'cpp',
  cxx: 'cpp',
  hpp: 'cpp',
  hh: 'cpp',
  hxx: 'cpp',
  cs: 'csharp',
  fs: 'fsharp',
  fsx: 'fsharp',
  fsi: 'fsharp',
  vb: 'vbnet',
  vbs: 'vbscript',
  php: 'php',
  sql: 'sql',
  pgsql: 'pgsql',
  sh: 'bash',
  bash: 'bash',
  zsh: 'bash',
  ksh: 'bash',
  ps1: 'powershell',
  psm1: 'powershell',
  psd1: 'powershell',
  bat: 'dos',
  cmd: 'dos',
  html: 'xml',
  htm: 'xml',
  xhtml: 'xml',
  xml: 'xml',
  svg: 'xml',
  xsl: 'xml',
  xslt: 'xml',
  plist: 'xml',
  csproj: 'xml',
  vcxproj: 'xml',
  props: 'xml',
  targets: 'xml',
  css: 'css',
  scss: 'scss',
  sass: 'scss',
  less: 'less',
  styl: 'stylus',
  stylus: 'stylus',
  json: 'json',
  jsonc: 'json',
  json5: 'json',
  webmanifest: 'json',
  yaml: 'yaml',
  yml: 'yaml',
  toml: 'ini',
  ini: 'ini',
  cfg: 'ini',
  conf: 'ini',
  properties: 'properties',
  md: 'markdown',
  markdown: 'markdown',
  lua: 'lua',
  dart: 'dart',
  ex: 'elixir',
  exs: 'elixir',
  erl: 'erlang',
  hrl: 'erlang',
  hs: 'haskell',
  lhs: 'haskell',
  ml: 'ocaml',
  mli: 'ocaml',
  clj: 'clojure',
  cljs: 'clojure',
  cljc: 'clojure',
  edn: 'clojure',
  r: 'r',
  jl: 'julia',
  nim: 'nim',
  v: 'verilog',
  sv: 'verilog',
  svh: 'verilog',
  vh: 'verilog',
  vhd: 'vhdl',
  vhdl: 'vhdl',
  asm: 'x86asm',
  s: 'x86asm',
  f: 'fortran',
  f90: 'fortran',
  f95: 'fortran',
  for: 'fortran',
  proto: 'protobuf',
  graphql: 'graphql',
  gql: 'graphql',
  diff: 'diff',
  patch: 'diff',
  tex: 'latex',
  latex: 'latex',
  gradle: 'gradle',
  groovy: 'groovy',
  pl: 'perl',
  pm: 'perl',
  tcl: 'tcl',
  awk: 'awk',
  vim: 'vim',
  nix: 'nix',
  elm: 'elm',
  coffee: 'coffeescript',
  lisp: 'lisp',
  lsp: 'lisp',
  el: 'lisp',
  scm: 'scheme',
  ss: 'scheme',
  cr: 'crystal',
  d: 'd',
  vala: 'vala',
  ada: 'ada',
  adb: 'ada',
  ads: 'ada',
  pas: 'delphi',
  pp: 'delphi',
  dpr: 'delphi',
  m: 'objectivec',
  mm: 'objectivec',
  matlab: 'matlab',
  qml: 'qml',
  wasm: 'wasm',
  wat: 'wasm',
  ino: 'arduino',
  thrift: 'thrift',
  capnp: 'capnp',
  erb: 'erb',
  haml: 'haml',
  hbs: 'handlebars',
  handlebars: 'handlebars',
  twig: 'twig',
  cmake: 'cmake',
  mk: 'makefile',
  nginx: 'nginx',
  http: 'http',
}

/**
 * 把任意语言标签收敛成 highlight.js 认识的语言 id；不认识返回空串。
 *
 * 模型写 ```go / ```Go / ```language-go 都很常见，这里统一归一化。
 */
export function resolveLanguage(name: string): string {
  const raw = name.trim().toLowerCase().replace(/^language-/, '')
  if (!raw) return ''
  return hljs.getLanguage(raw) ? raw : ''
}

/** 按文件名推断 highlight.js 语言 id；推断不出返回空串。 */
export function languageForPath(path: string): string {
  // 去掉 query / fragment：`a.go#L22` 与 `a.go?x=1` 仍按 .go 处理。
  const clean = path.split(/[?#]/)[0]
  const base = clean.split(/[\\/]/).pop() ?? ''
  const byName = FILENAME_LANGUAGES[base.toLowerCase()]
  if (byName) return resolveLanguage(byName)
  const dot = base.lastIndexOf('.')
  // 点开头的名字（`.gitignore`）不当扩展名。
  if (dot <= 0) return ''
  const byExt = EXTENSION_LANGUAGES[base.slice(dot + 1).toLowerCase()]
  return byExt ? resolveLanguage(byExt) : ''
}

/** 高亮一段代码，返回可直接塞进 innerHTML 的 HTML。 */
export function highlightToHtml(code: string, language: string): string {
  const id = resolveLanguage(language)
  if (id) return hljs.highlight(code, { language: id, ignoreIllegals: true }).value
  if (code.length > MAX_AUTO_DETECT_CHARS) return escapeHtml(code)
  return hljs.highlightAuto(code).value
}

/** 开/闭合 span 标签：highlight.js 的唯一输出形态。 */
const SPAN_TAG = /<(\/?)span([^>]*)>/g

/**
 * 把整块高亮结果按行切开，并补齐跨行的 `<span>`。
 *
 * 为什么需要补：注释、多行字符串、模板字面量会跨越换行，
 * 高亮结果里那是一个跨行的 `<span>`。直接按 `\n` 切开后，
 * 后续每一行都不带标签（浏览器会在片段尾部自动闭合），于是
 * 「第 300 行的注释有颜色、第 301 行又变白」这种斑马纹。
 * 这里逐行维护未闭合标签栈，行首续上、行尾补齐。
 */
function splitHighlightedLines(html: string): string[] {
  const rows: string[] = []
  // 仍然打开的开标签，顺序即嵌套顺序。
  const opening: string[] = []

  for (const row of html.split('\n')) {
    const prefix = opening.join('')
    let buffer = ''
    let cursor = 0
    SPAN_TAG.lastIndex = 0
    let match: RegExpExecArray | null
    while ((match = SPAN_TAG.exec(row)) !== null) {
      buffer += row.slice(cursor, match.index)
      cursor = match.index + match[0].length
      buffer += match[0]
      if (match[1] === '/') opening.pop()
      else opening.push(match[0])
    }
    buffer += row.slice(cursor)
    const suffix = opening
      .map(() => '</span>')
      .reverse()
      .join('')
    rows.push(prefix + buffer + suffix)
  }
  return rows
}

/** 原文行数：末尾换行不额外算一行，与行号列、后端 `totalLines` 一致。 */
export function countContentLines(code: string): number {
  if (!code) return 0
  return code.split('\n').length - (code.endsWith('\n') ? 1 : 0)
}

/**
 * 逐行高亮：返回每行的 HTML，行数与原文一致（末尾换行不额外算一行）。
 *
 * 为什么按行切而不是整块渲染：预览弹窗要给行号列与目标行高亮，
 * 每一行必须是独立元素，不能是一个 `<pre>` 里的大块 HTML。
 */
export function highlightLines(code: string, language: string): string[] {
  if (!code) return []
  const html = highlightToHtml(code, language)
  const rows = splitHighlightedLines(html)
  if (rows.length > 1 && rows[rows.length - 1] === '') rows.pop()
  // 行数对不上时（理论上不该发生）退出高亮，宁可用纯文本也不能让行号错位。
  const expected = countContentLines(code)
  if (rows.length !== expected) return escapeHtml(code).split('\n').slice(0, expected)
  return rows
}

/** 最小 HTML 转义：不参与高亮时也不能把内容当标签渲染。 */
function escapeHtml(code: string): string {
  return code
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
}