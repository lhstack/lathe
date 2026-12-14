// MCP 与技能管理页共用的文案与输入解析。

/** 作用域标签。 */
export const SCOPE_LABELS: Record<string, string> = {
  global: '全局',
  project: '项目',
}

/** 传输方式标签。 */
export const TRANSPORT_LABELS: Record<string, string> = {
  stdio: '子进程 (stdio)',
  http: '远程 (http)',
}

/**
 * 把多行凭据文本解析成 map。
 *
 * 支持三种写法（逐行混用也允许）：
 *   - `KEY=VALUE`
 *   - `KEY: VALUE`（YAML/JSON 习惯，值里可以带冒号）
 *   - 整段 JSON 对象：`{"Authorization": "Bearer xxx"}`
 *
 * 返回 null 表示「这一栏没填，保持原值」：界面从不回传已存的凭据明文，
 * 因此不能把空输入当成「清空」，否则改一个命令行参数就会顺手删掉用户的密钥。
 */
export function parsePairs(raw: string): Record<string, string> | null {
  const text = raw.trim()
  if (!text) return null

  // 整段 JSON 对象：直接解析，不再按行拆（值里可能有换行）。
  if (text.startsWith('{') || text.startsWith('[')) {
    let parsed: unknown
    try {
      parsed = JSON.parse(text)
    } catch (err) {
      throw new Error(`JSON 格式有误：${(err as Error).message}`)
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      throw new Error('需要是一个 JSON 对象，例如 {"KEY":"VALUE"}')
    }
    const out: Record<string, string> = {}
    for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
      // JSON 允许多层嵌套，但环境变量与请求头只能是字符串。
      if (typeof value !== 'string') {
        throw new Error(`键「${key}」的值必须是字符串`)
      }
      out[key] = value
    }
    return Object.keys(out).length > 0 ? out : null
  }

  const lines = text
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
  const out: Record<string, string> = {}
  for (const line of lines) {
    // 取最先出现的分隔符：`Authorization: Bearer a=b` 应拆在冒号上。
    const eq = line.indexOf('=')
    const colon = line.indexOf(':')
    let index = -1
    if (eq >= 0 && colon >= 0) {
      index = Math.min(eq, colon)
    } else {
      index = eq >= 0 ? eq : colon
    }
    if (index <= 0) {
      throw new Error(`「${line}」不是 KEY=VALUE 或 KEY: VALUE 形式`)
    }
    const key = line.slice(0, index).trim()
    const value = line.slice(index + 1).trim()
    if (!key) {
      throw new Error(`「${line}」缺少键名`)
    }
    out[key] = value
  }
  return Object.keys(out).length > 0 ? out : null
}

/**
 * 解析命令行参数。
 *
 * 支持三种写法：
 *   - 一行一个（默认，命令行参数里经常会带空格，不能按空格切）；
 *   - 单行 JSON 数组：`["-jar", "D:/a b/x.jar"]`；
 *   - 单行逗号分隔（仅当全部参数都不含空格时才启用，避免把带空格的路径切坏）。
 */
export function parseArgs(raw: string): string[] | null {
  const text = raw.trim()
  if (!text) return null

  if (text.startsWith('[')) {
    let parsed: unknown
    try {
      parsed = JSON.parse(text)
    } catch (err) {
      throw new Error(`参数数组 JSON 格式有误：${(err as Error).message}`)
    }
    if (!Array.isArray(parsed) || parsed.some((item) => typeof item !== 'string')) {
      throw new Error('参数必须是字符串数组')
    }
    const items = (parsed as string[]).map((item) => item.trim()).filter(Boolean)
    return items.length === 0 ? null : items
  }

  const lines = text
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
  if (lines.length === 1) {
    const parts = lines[0]
      .split(',')
      .map((item) => item.trim())
      .filter(Boolean)
    // 只在「每一项都不含空格」时才按逗号拆：
    // `C:/Program Files/x.jar` 被拆成两半比不拆更糟。
    if (parts.length > 1 && parts.every((item) => !item.includes(' '))) {
      return parts
    }
  }
  return lines
}
