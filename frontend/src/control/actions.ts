import { VIEW_LABELS, type ViewKey } from '../types/chat'
import type { ControlAudioTarget, ProviderView } from '../api/backend'
import { isVoiceEndpoint } from './voiceEndpoint'

export const actions = {
  ...VIEW_LABELS,
  status: '运行状态', sessions: '切换会话', create: '新建对话', approvals: '待审批',
  questions: '待回答',
  command: '执行命令',
  stop: '停止后台任务', model: '切换会话模型', tools: '管理会话工具', delete: '删除会话', voice: '语音设置',
}
export type Action = keyof typeof actions
export type Panel = Exclude<Action, ViewKey | 'create' | 'voice'>
export function isAction(name: string): name is Action {
  return Object.prototype.hasOwnProperty.call(actions, name)
}
export function isMenu(action: Action): action is ViewKey {
  return Object.prototype.hasOwnProperty.call(VIEW_LABELS, action)
}

// 仅处理用户主动发送的明确指令。回答、工具输出、历史和听写中间结果不进入此解析器。
const aliases = new Map<string, Action>([
  ['首页', 'control'], ['会话列表', 'chat'], ['聊天', 'chat'], ['模型管理', 'providers'], ['模型', 'providers'],
  ['能力库', 'model-catalog'], ['提示词', 'prompts'], ['mcp', 'mcp'], ['技能', 'skills'], ['任务', 'tasks'],
  ['后台任务', 'stop'], ['审批', 'approvals'], ['待审批事项', 'approvals'], ['文件管理', 'files'],
  ['待回答问题', 'questions'], ['待处理问题', 'questions'],
  ['状态', 'status'], ['查看状态', 'status'], ['查询运行状态', 'status'], ['新建会话', 'create'], ['创建会话', 'create'],
  ['切换对话', 'sessions'], ['删除对话', 'delete'], ['停止任务', 'stop'], ['终止任务', 'stop'],
  ['切换模型', 'model'], ['工具管理', 'tools'], ['系统工具', 'tools'], ['管理工具', 'tools'], ['语音', 'voice'],
])
for (const [name, text] of Object.entries(actions)) if (isAction(name)) aliases.set(text.toLowerCase(), name)

export function localAction(text: string): Action | undefined {
  const key = text.toLowerCase().replace(/[\s。！!？?，、]/g, '').replace(/^(?:请)?(?:帮我)?(?:打开|进入|前往|转到|切换到|查看|显示)?/, '')
  if (commandPrefix.test(text.trim())) return 'command'
  return aliases.get(key)
}

// 命令只解析用户输入框的原文，绝不解析建议、模型正文或工具输出。
export const commandPrefix = /^(?:请)?(?:帮我)?(?:运行|执行)(?:后台)?(?:命令|脚本)\s*[:：]?\s*/

export function modelOptions(providers: ProviderView[]) {
  return providers.flatMap(p => (p.models ?? []).map(m => ({
    label: `${p.name} · ${m.label || m.name}`, value: m.id, providerId: p.id, model: m, protocol: p.protocol,
    levels: p.name === 'mock' ? m.reasoningLevels.filter(level => level !== 'persistent') : m.reasoningLevels,
    contextKey: JSON.stringify([p.id, p.name, p.protocol, p.baseURL, m.id, m.name]),
    audioIssue: audioIssue(p, m.capabilities),
    audioTarget: audioTarget(p, m.name, m.capabilities),
  })))
}

function audioTarget(p: ProviderView, modelName: string, capabilities: string): ControlAudioTarget | undefined {
  if (audioIssue(p, capabilities)) return
  return { providerId: p.id, providerName: p.name, modelName, protocol: p.protocol, baseURL: p.baseURL }
}

function audioIssue(p: ProviderView, capabilities: string) {
  if (p.protocol === 'codex-cli') return ''
  if (p.name === 'mock' || !['openai-chat', 'openai-responses', 'gemini'].includes(p.protocol)) return '当前供应商协议不支持音频直发，请切换模型或选择听写。'
  if (!capabilities?.split(',').some(cap => cap.trim() === 'audio')) return '当前模型未声明音频输入能力，请选择支持音频输入的模型或改用听写。'
  if (!isVoiceEndpoint(p.baseURL)) return '供应商地址须为 HTTPS 或本机回环 HTTP，不含凭据或查询参数。'
  return ''
}
