// 错误文案收口：把后端 Go error 转成用户能读懂的一句话。
//
// 这里只做「展示层」该做的事：剥掉协议前缀、本地化已知技术措辞、压平换行。
// 业务语义（例如「还没有配置供应商」）由后端在源头给出中文，不在这里二次翻译，
// 否则同一句话会散落在前后端两处维护。

/** 后端错误里可以本地化的技术措辞 → 面向用户的说明。 */
const PATTERNS: Array<{ match: RegExp; text: string }> = [
  {
    match: /exceeds max iterations/i,
    text: '本轮已达到最大迭代次数。可发送「继续」接着处理，或在「设置」中调高「最大迭代次数」。',
  },
  {
    // 写库时目标消息不存在：多为消息已被重新生成、删除或分支截断。
    match: /record not found|message .+ not found/i,
    text: '这条消息已经不在了，可能刚被重新生成或删除，刷新一下看看',
  },
  {
    // 审批/提问已失效：多为这一轮已被停止或已结束（卡片是陈状态）。
    // 不换成中文的话，用户会看到「approval request "..." not found」这种内部诊断。
    match: /approval request .+ not found|ask request .+ not found|pending approval not found/i,
    text: '这个待处理请求已经失效了（本轮可能已被停止或已结束），刷新一下看看',
  },
  {
    match: /no such file or directory|系统找不到指定的(文件|路径)|cannot find the (file|path)/i,
    text: '找不到这个文件或目录，可能已被移动或删除',
  },
  { match: /permission denied|access is denied|拒绝访问/i, text: '没有访问权限' },
  { match: /is a directory/i, text: '这是一个目录，不是文件' },
  {
    match: /connection refused|actively refused|连接被拒绝/i,
    text: '连不上服务地址，请检查供应商的 Base URL 与服务是否在运行',
  },
  {
    match: /no such host|name resolution|dns/i,
    text: '无法解析这个域名，请检查网络或 Base URL 拼写',
  },
  {
    match: /timeout|timed out|deadline exceeded|超时/i,
    text: '请求超时，服务没有在预期时间内响应',
  },
  { match: /context canceled|context cancelled/i, text: '操作已取消' },
  { match: /certificate|x509|tls/i, text: 'TLS 握手失败，请检查证书或代理设置' },
  { match: /401|unauthorized|invalid api key|incorrect api key/i, text: 'API Key 无效或已过期' },
  { match: /403|forbidden/i, text: '该密钥没有访问这个模型的权限' },
  { match: /404|not found/i, text: '接口或模型不存在，请检查 Base URL 与模型名' },
  { match: /429|rate limit|too many requests/i, text: '请求过于频繁，已被限流，稍后再试' },
  { match: /\b5\d\d\b|internal server error|bad gateway|service unavailable/i, text: '服务端出错了，稍后再试' },
  {
    match: /database is locked|database table is locked/i,
    text: '本地数据库正被占用，请稍后再试',
  },
  { match: /no space left|disk full|磁盘空间不足/i, text: '磁盘空间不足' },
]

/** 去掉 Go/Wails 传过来的包装前缀，避免出现「失败：Error: Error: ...」。 */
function stripPrefix(text: string): string {
  let out = text.trim()
  // Wails 会把 Go error 包成 "Error: xxx"，也可能是重复包装。
  for (;;) {
    const next = out.replace(/^(Error|Go|error|go)\s*:\s*/i, '')
    if (next === out) return out
    out = next
  }
}

/** 把多行错误压成一行：堆栈与换行在气泡里只会变成噪音。 */
function flatten(text: string): string {
  return text.replace(/\s*\r?\n\s*/g, ' ').replace(/\s{2,}/g, ' ').trim()
}

/**
 * 把任意抛出物转成一句可展示的话。
 *
 * fallback 用于空错误或纯粹的空对象——此时宁可显示「操作失败」，
 * 也不要把 `[object Object]` 或空串摆到用户面前。
 */
export function humanizeError(err: unknown, fallback = '操作失败'): string {
  const raw =
    err instanceof Error
      ? err.message
      : typeof err === 'string'
        ? err
        : err && typeof err === 'object' && 'message' in err
          ? String((err as { message: unknown }).message)
          : ''

  const text = flatten(stripPrefix(raw))
  if (!text) return fallback
  if (text === '等待 ChatGPT 授权超时，请重试') return text

  // 优先保留后端给出的实际压缩时限，避免被通用超时提示覆盖。
  const summaryTimeout = text.match(/压缩摘要超时（\d+ 分钟），已保留原始历史/)
  if (summaryTimeout) return summaryTimeout[0]

  for (const { match, text: replacement } of PATTERNS) {
    if (match.test(text)) {
      // 已经带了中文说明的错误不再套一层，避免「A：B」叠成一长串。
      return text === replacement ? replacement : `${replacement}`
    }
  }
  return text
}

/**
 * 组装「动作失败：原因」形式的提示。
 *
 * 原因本身若是已知技术错误，会被换成可读说明；
 * 未知错误保留原文，便于用户把具体报错贴出来定位。
 */
export function actionError(action: string, err: unknown): string {
  const reason = humanizeError(err, '')
  return reason ? `${action}：${reason}` : action
}
