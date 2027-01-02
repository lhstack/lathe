// 界面共用的枚举中文标签，取值与后端 config 常量一致。
//
// 单独成文件是为了让多个页面共享同一份文案，避免各页自行硬编码后漂移。

import type { TodoView } from '../types/chat'

export function todoLabel(todo: TodoView): string {
  return todo.status === 'in_progress' ? todo.activeForm || todo.content : todo.content
}

/** 审批模式：suggest | auto-edit | full-auto。 */
export const APPROVAL_LABELS: Record<string, string> = {
  suggest: '逐次确认',
  'auto-edit': '自动改文件',
  'full-auto': '全部放行',
}

/** 审批模式的补充说明，用于设置页与提示文案。 */
export const APPROVAL_HINTS: Record<string, string> = {
  suggest: '写文件与执行命令都需要你确认',
  'auto-edit': '写文件自动放行，执行命令仍需确认',
  'full-auto': '全部放行，不再弹确认（风险最高）',
}

export function isCLI(protocol: string) {
  return protocol === 'codex-cli'
}

/** 供应商协议：取值与后端 config.Protocol* 一致。 */
export const PROTOCOL_LABELS: Record<string, string> = {
  'openai-chat': 'OpenAI 兼容（chat completions）',
  'openai-responses': 'OpenAI Responses',
  'deepseek-responses': 'DeepSeek Responses',
  gemini: 'Google Gemini',
  anthropic: 'Anthropic Messages',
  'codex-cli': 'Codex CLI',
}

/** 协议的补充说明，用于供应商表单。 */
export const PROTOCOL_HINTS: Record<string, string> = {
  'openai-chat': '适配 OpenAI 与绝大多数兼容网关，推理用 reasoning_effort',
  'openai-responses': '使用 /responses，推理用 reasoning.effort，历史由本地管理',
  'deepseek-responses': '官方或兼容网关的 /responses（SSE）。第三方自定义模型 ID 可按 Flash 格式配置联网工具，请先确认网关支持',
  gemini: '原生 Gemini API（默认 v1beta），使用 API Key，不是 OpenAI 兼容端点',
  anthropic: '官方 Anthropic 端点，推理是「thinking 开关 + output_config.effort」',
  'codex-cli': '普通会话由 Codex 执行前台工具、计划与上下文压缩；Lathe 负责审批、提问、后台任务、子代理、生成工具和 MCP。需支持 App Server 动态工具与技能扩展',
}

/** 推理级别：空串表示跟随模型默认；取值与后端 config.ReasoningLevels() 一致。 */
export const REASONING_LABELS: Record<string, string> = {
  '': '跟随默认',
  none: '关闭',
  minimal: '最少',
  low: '低',
  medium: '中',
  high: '高',
  xhigh: '超高',
  max: '最高',
  persistent: '持久化推理',
}

/** 推理级别的作用说明，供设置页与选择器提示。 */
export const REASONING_HINTS: Record<string, string> = {
  '': '不指定，由供应商决定',
  none: '不做推理，响应最快，适合纯格式化与简单问答',
  minimal: '极少推理，速度与质量之间偏向速度',
  low: '少量推理，适合确定性强的机械任务',
  medium: '平衡档，多数任务的默认选择',
  high: '充分推理，适合复杂重构与多步排查',
  xhigh: '比高更高的推理预算，仅部分模型支持',
  max: '最高推理预算，仅部分模型支持，耗时与费用最高',
  persistent: '实验功能，仅限支持的 Responses 模型。客户端提供读时和等待工具，使用 24 小时滚动预算，满 12 小时后在下次请求前自动刷新。可在「会话状态」手动刷新或停止推理。可能增加费用。',
}

/**
 * Anthropic 下各档位的实际含义。
 *
 * 与 OpenAI 兼容协议不是同一套参数：none 是关 thinking，其余发送 output_config.effort。
 * 也没有 minimal 这个档位，后端会直接拒绝。
 */
export const ANTHROPIC_REASONING_HINTS: Record<string, string> = {
  '': '不指定，等同于关闭 thinking',
  none: 'thinking = disabled，不发 effort',
  minimal: 'Anthropic 没有这个档位，会被拒绝',
  low: 'thinking = adaptive，effort = low',
  medium: 'thinking = adaptive，effort = medium',
  high: 'thinking = adaptive，effort = high',
  xhigh: 'thinking = adaptive，effort = xhigh',
  max: 'thinking = adaptive，effort = max',
}

/** 工具执行策略：read | write | exec。 */
export const POLICY_LABELS: Record<string, string> = {
  read: '只读',
  write: '写文件',
  exec: '执行命令',
}

/** 模型输入模态：取值与后端 config.Capability* 一致。 */
export const CAPABILITY_LABELS: Record<string, string> = {
  text: '文本',
  image: '图片',
  video: '视频',
  audio: '音频',
  web_search: '联网搜索',
  read_url: '读取链接',
}

/** 模态的功能说明，供模型弹窗提示。 */
export const CAPABILITY_HINTS: Record<string, string> = {
  text: '纯文本输入，所有模型都具备',
  image: 'read_img：按需查看附件或工作区图片',
  video: 'read_video：Responses 会临时上传 MP4，单独计费，分析后请求删除',
  web_search: '允许模型按需搜索网页，需在会话中另行开启',
  read_url: '允许模型读取消息中的链接，需在会话中另行开启',
  audio: 'read_audio：按需收听附件或工作区音频',
}

/** 把逗号分隔的 capabilities 拆成数组，供选择器使用。 */
export function parseCapabilities(raw: string): string[] {
  return raw
    .split(',')
    .map((item) => item.trim())
    .filter(Boolean)
}

/** 命令 shell 的稳定 ID 到显示名：取值与后端 internal/shell 常量一致。 */
export const SHELL_LABELS: Record<string, string> = {
  'windows-powershell': 'PowerShell 5.1',
  'windows-pwsh': 'PowerShell 7',
  cmd: 'cmd',
  'git-bash': 'Git Bash',
  bash: 'bash',
  zsh: 'zsh',
  sh: 'sh (POSIX)',
}

/** 返回审批模式标签，未知值原样展示。 */
export function approvalLabel(mode: string): string {
  return APPROVAL_LABELS[mode] ?? mode
}

/** 返回推理级别标签，未知值原样展示。 */
export function reasoningLabel(level: string): string {
  return REASONING_LABELS[level] ?? level
}

/** 返回命令 shell 标签，未知值原样展示。 */
export function shellLabel(id: string): string {
  return SHELL_LABELS[id] ?? id
}

/** 返回协议标签，未知值原样展示。 */
export function protocolLabel(protocol: string): string {
  return PROTOCOL_LABELS[protocol] ?? protocol
}

/** 返回某个协议下推理级别的说明。 */
export function reasoningHint(protocol: string, level: string): string {
  if (protocol === 'codex-cli' && level === 'persistent') return '持续推理（persistent），由 Codex 管理本轮推理预算，可能增加耗时和费用。仅适用于支持该档位的模型。'
  if (protocol === 'codex-cli' && level === 'max') return '最高推理预算（max），仅适用于支持该档位的模型。'
  if (protocol === 'deepseek-responses' && !level) return '不指定，由 DeepSeek 决定（默认开启推理）'
  if (protocol === 'gemini' && level) {
    const budgets: Record<string, number> = { minimal: 128, low: 1024, medium: 4096, high: 8192, xhigh: 16384, max: 24576 }
    if (level === 'xhigh' || level === 'max') {
      const budget = level === 'max' ? 'Pro 32768 / Flash 24576' : '16384'
      return `Gemini 2.5：${budget} tokens；其他模型仅支持扩展档的网关可用（${level.toUpperCase()}），原生最高为 HIGH`
    }
    return `Gemini 2.5：${budgets[level]} tokens；其他模型：thinkingLevel = ${level.toUpperCase()}，支持档位因模型而异`
  }
  const table = protocol === 'anthropic' ? ANTHROPIC_REASONING_HINTS : REASONING_HINTS
  return table[level] ?? ''
}
