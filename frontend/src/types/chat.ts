// 工具调用与消息的数据形状：与 internal/events 一一对应。
//
// 这里只做类型与纯函数，不依赖 React，方便在组件之间共享。
import type { CommandCard, PersistentReasoning, ScheduleSource, SearchRecord, SteeringBoundary, SubagentRun, TaskNotice, ToolPayload } from '../api/events'

/** 工具调用状态，与后端 events.ToolStatus* 一致。 */
export type ToolStatus = 'running' | 'ok' | 'denied' | 'error' | 'interrupted' | 'cancelled'

/** 一次工具调用在界面上的完整状态。 */
export interface ToolCallView {
  /**
   * 模型给出的调用标识，与 toolCalls[].id 同源。
   *
   * **卡片配对只认它**：index 是后端分配顺序，重挂载后会从 0 重算，
   * 拿它去对历史里的调用会把一次调用画成两张卡。
   * 空串表示后端未提供，此时只能退回 index。
   */
  callId: string
  codex?: ToolPayload['codex']
  /** 同一轮内的分配序号，仅用于排序与兜底配对。 */
  index: number
  name: string
  arguments: string
  content: string
  status: ToolStatus
  durationMs: number
  error: string
}

export function toolCallView(payload: ToolPayload): ToolCallView {
  const status = payload.status
  return {
    callId: payload.callId ?? '', index: payload.index, name: payload.toolName,
    codex: payload.codex,
    arguments: payload.arguments ?? '', content: payload.content ?? '',
    status: status === 'ok' || status === 'denied' || status === 'error' || status === 'interrupted' || status === 'cancelled'
      ? status : 'running',
    durationMs: payload.durationMs ?? 0, error: payload.error ?? '',
  }
}

/** 消息角色。 */
export type ChatRole = 'user' | 'task' | 'assistant' | 'system'

export function isTurnInput(role: string): role is 'user' | 'task' {
  return role === 'user' || role === 'task'
}

/** 展示轮次只按普通用户消息计数；后台续跑有独立执行边界，但沿用当前编号。 */
export function startsDisplayTurn(role: string): role is 'user' {
  return role === 'user'
}

export const TASK_STATUS_LABELS = {
  running: '运行中', success: '已完成', failed: '执行失败', stopped: '已停止',
}

export function taskLabel(task: TaskNotice | SubagentRun | CommandCard): string {
  const label = 'kind' in task && task.kind === 'command' ? '后台命令' : '子代理'
  return `${label}${TASK_STATUS_LABELS[task.status]}`
}

/** 对话卡片与状态栏共用同一份运行摘要，不展示工具参数或思考内容。 */
export function subagentActivity(run: SubagentRun): string {
  if (run.retry) return `第 ${run.retry} 次重试`
  const activeTool = run.tools?.find(tool => tool.status === 'running')
  if (activeTool) return `正在调用 ${activeTool.toolName}`
  return run.content ? '正在输出' : '等待输出'
}

/** 用户对一条回复的评价。 */
export type MessageFeedback = '' | 'good' | 'bad'

/** 轮次状态：决定消息尾部展示「完成 / 已停止 / 失败」。 */
export type TurnStatus = 'completed' | 'stopped' | 'error' | 'continued'

/** 一个随消息发送的附件在界面上的形态。 */
export interface AttachmentView {
  id: string
  /** 原始文件名；本地未落库时取草稿里的名字。 */
  name: string
  mimeType: string
  /** 相对数据目录的存储路径；本地未落库时为空串。 */
  path: string
  bytes: number
  /** 已在前端持有的 data URL；为空时按 path 向后端读取。 */
  dataUrl?: string
}

/** 待发送附件的编辑副本，持久化时只存独立文件和元数据。 */
export interface AttachmentDraft {
  id: string
  mimeType: string
  bytes: number
  /** FileReader 结果，带 data: 前缀。 */
  dataUrl: string
  /** 原始文件名，粘贴的图片可能为空串。 */
  name: string
}

/**
 * 回合被停止时，后端为没拿到结果的 tool_call 补写的占位正文前缀。
 *
 * 与 internal/chat 的 interruptedToolMarker 必须完全一致：历史回放时靠它
 * 区分「真的执行完了」与「被停止」了」，否则界面会把中止的调用画成「完成」。
 * 后端正文在后面还跟一句给模型的提示，因此这里用前缀匹配而不是全等。
 */
export const INTERRUPTED_TOOL_RESULT = '本轮已停止，正在进行中的工具调用被一并终止。'

/**
 * 用户单独取消一次工具调用时，后端固定回传的文本。
 *
 * 与 internal/agent 的 CancelledOutput 必须完全一致：历史回放时靠它把这次调用
 * 画成「已取消」而不是「完成」——否则重启一次，被取消的工具看上去就执行成功了。
 */
export const CANCELLED_TOOL_RESULT = '用户手动取消'

/** 审批拒绝时 internal/agent 写入工具结果的前缀。 */
export const DENIED_TOOL_RESULT = '用户拒绝执行工具 "'

/**
 * 工具自身失败时，后端回传给模型的固定文本前缀。
 *
 * 与 internal/agent 的 ToolFailureMarker 必须完全一致：工具失败不再中断整轮，
 * 失败文本会作为工具结果落库，历史回放靠这个前缀把该次调用重新画成「失败」
 * 而不是「完成」（否则重启一次，失败的调用看上去就执行成功了）。
 */
export const TOOL_FAILURE_RESULT = '工具执行失败：'

/** 引导是轮内分隔点。只记各序列的结束位置，工具和搜索的状态始终读同一份快照。 */
export interface SteeringInput {
  scheduleSources?: ScheduleSource[]
  id: string
  seq: number
  createdAt: number
  content: string
  attachments: AttachmentView[]
  before: SteeringBoundary
}

/** 消息在界面上的统一形态。 */
export interface ChatItem {
  scheduleSources?: ScheduleSource[]
  id: string
  /** 持久化消息的序号，0 表示尚未落库（流式占位）。 */
  seq: number
  role: ChatRole
  task?: TaskNotice
  /** 只挂在轮首；不参与轮次编号或独立操作。 */
  steering?: SteeringInput[]
  /** 轮内工具边界及批量续跑的其余回执只属于本轮，不参与轮次编号。 */
  taskResults?: { id: string; seq: number; task: TaskNotice; content: string; initial: boolean }[]
  content: string
  reasoning: string
  /** 已发生的工具调用，按发生顺序排列。 */
  tools: ToolCallView[]
  searches?: SearchRecord[]
  /** 随这条消息发送的图片附件。 */
  attachments: AttachmentView[]
  /** 流式进行中。 */
  pending: boolean
  /** replace 已给出整轮前缀，重挂载时不能再给预览补上历史文字。 */
  fullPreview?: boolean
  /** 本轮错误文案。 */
  error: string
  /** 产生时间（毫秒），0 表示未知。 */
  createdAt: number
  /** 该条助手消息的 token 用量，0 表示未回报。 */
  promptTokens: number
  completionTokens: number
  /** 用户评价：good / bad / 空串。 */
  feedback: MessageFeedback
  /** 本轮从发出到结束的耗时（毫秒），0 表示未知。 */
  durationMs: number
  /** 本轮是被用户主动停止的（与自然完成、出错区分）。 */
  stopped: boolean
  /** 持久化用户消息序号；流式助手项据此锚定到其所属轮次。 */
  turnUserSeq?: number
  /**
   * 本段后面还有下一轮排队输入。
   *
   * 有它时这一条只是「被打断的上一段」，不能标「已停止」也不能标「完成」，
   * 否则用户看到的就是「先完成了，然后又冒出回复」。
   */
  continued: boolean
}

/** 把工具参数 JSON 压成一行摘要，用于折叠态展示。 */
export function summarizeToolArguments(raw: string): string {
  const text = raw.trim()
  if (!text) return ''
  try {
    const parsed = JSON.parse(text) as Record<string, unknown>
    // 优先展示最能说明影响面的字段。
    //
    // pattern 排在 path 前面：glob / grep 的核心信息是「搜什么」，
    // 只显示 path 会看起来像在搜整个目录。其余工具没有 pattern，不受影响。
    for (const key of ['pattern', 'command', 'path', 'include', 'query', 'glob']) {
      const value = parsed[key]
      if (typeof value === 'string' && value.trim()) {
        return `${key}: ${value}`
      }
    }
    const first = Object.entries(parsed)[0]
    if (first) {
      const [key, value] = first
      return `${key}: ${typeof value === 'string' ? value : JSON.stringify(value)}`
    }
  } catch {
    // 参数不是合法 JSON 时退回原文，不做猜测。
  }
  return text
}

/**
 * 把 edit 的 ops 压成一行摘要。
 *
 * ops 是多行补丁语言（`PUT 2.=2:` + `+内容`），原样塞进折叠行会把整张
 * 工具卡撑成十几行。这里只取操作表头，让人一眼看到「改了哪几行」。
 */
export function summarizeEditOps(raw: string): string {
  const text = raw.trim()
  if (!text) return ''
  const headers = text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line && !line.startsWith('+') && !line.startsWith('['))
  if (headers.length === 0) return ''
  const head = headers.slice(0, 3).join(' · ')
  return headers.length > 3 ? `${head} …（共 ${headers.length} 条）` : head
}

/** 把 JSON 参数格式化为可读的多行文本。 */
export function prettyArguments(raw: string): string {
  const text = raw.trim()
  if (!text) return ''
  try {
    return JSON.stringify(JSON.parse(text), null, 2)
  } catch {
    return text
  }
}

/**
 * 把工具输出里的 JSON 重新缩进，非 JSON 文本原样返回。
 *
 * glob / grep 的输出是单行 JSON：直接塞进 `<pre>` 会折成一屏乱麻，
 * 看不出哪些字段是命中行。这里只做缩进，不改内容也不做语义解释——
 * 解析失败（纯文本、diff、报错文案）一律走原样分支。
 */
export function prettyToolContent(raw: string): string {
  const text = raw.trim()
  if (!text || (text[0] !== '{' && text[0] !== '[')) return raw
  try {
    return JSON.stringify(JSON.parse(text), null, 2)
  } catch {
    return raw
  }
}

export const GENERATION_TOOLS: Record<string, string> = {
  generate_image: '生成图片', edit_image: '编辑图片', generate_speech: '合成语音',
  generate_sound: '生成音效', generate_video: '生成视频', edit_video: '编辑视频',
}

/** 工具名到中文动词的映射，未知工具直接显示原名。 */
const TOOL_LABELS: Record<string, string> = {
  control_attachments: '主控历史附件', control_memory: '主控记忆', control_admin: '管理应用', control_background_list: '主控后台任务',
  session_list: '查找会话', session_inspect: '查看会话状态', session_history: '读取会话时间线',
  session_search: '搜索消息', session_append: '追加消息', session_enqueue: '排队消息',
  session_answer: '回答会话提问', session_approve: '处理会话审批', session_queue: '管理消息队列',
  session_cancel: '取消执行项', session_stop: '停止会话', session_resume: '恢复会话',
  codex_command: 'Codex · 前台命令',
  codex_patch: 'Codex · 文件修改',
  codex_diff: 'Codex · 本轮变更',
  codex_view_image: 'Codex · 查看图片',
  codex_plan: 'Codex · 执行计划',
  codex_compact: 'Codex · 压缩上下文',
  codex_wait: 'Codex · 等待',
  codex_permissions: 'Codex · 临时权限',
  ...GENERATION_TOOLS,
  read: '读取文件',
  write: '写入文件',
  edit: '编辑文件',
  glob: '查找文件',
  grep: '搜索内容',
  bash: '执行命令',
  todo_write: '更新待办',
  read_skill: '读取技能',
  skill_list: '列出技能', skill_save: '保存技能', skill_import: '导入技能', skill_delete: '删除技能',
  mcp_list: '列出 MCP', mcp_save: '保存 MCP', mcp_import: '导入 MCP', mcp_delete: '删除 MCP',
  ask_user: '询问用户',
  clock_curr_time: '读取当前时间',
  clock_sleep: '等待指定时长',
  read_img: '读取图片',
  read_video: '读取视频',
  read_audio: '读取音频',
  run_command_background: '后台执行',
  run_subagent: '调用子代理',
  list_subagents: '列出子代理',
  stop_subagent_task: '停止子代理',
  stop_background_task: '停止后台任务',
}

/** 返回工具的中文标签。 */
export function toolLabel(name: string): string {
  return TOOL_LABELS[name] ?? name
}

/** 把毫秒耗时格式化为人类可读文本。 */
export function formatDuration(ms: number): string {
  if (ms <= 0) return ''
  if (ms < 1000) return `${ms}ms`
  return `${(ms / 1000).toFixed(1)}s`
}

/** 把时间戳格式化为相对时间，用于会话列表。 */
export function formatRelativeTime(timestamp: number): string {
  if (!timestamp) return ''
  const diff = Date.now() - timestamp
  if (diff < 60_000) return '刚刚'
  if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} 分钟前`
  if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} 小时前`
  const days = Math.floor(diff / 86_400_000)
  if (days === 1) return '昨天'
  if (days < 30) return `${days} 天前`
  return new Date(timestamp).toLocaleDateString('zh-CN')
}

/** 主导航视图。 */
export type ViewKey =
  | 'control'
  | 'chat'
  | 'providers'
  | 'model-catalog'
  | 'prompts'
  | 'mcp'
  | 'skills'
  | 'tasks'
  | 'schedules'
  | 'usage'
  | 'terminal'
  | 'files'
  | 'settings'

/** 导航项文案。 */
export const VIEW_LABELS: Record<ViewKey, string> = {
  control: '主控中心',
  chat: '对话',
  providers: '供应商',
  'model-catalog': '模型能力库',
  prompts: '提示词管理',
  mcp: 'MCP（全局）',
  skills: '技能（全局）',
  tasks: '任务与审批',
  schedules: '定时任务',
  usage: '用量',
  terminal: '终端',
  files: '文件',
  settings: '设置',
}

/** 待办项在界面上的形态，status 已归一化。 */
export interface TodoView {
  id: string
  content: string
  activeForm: string
  status: 'pending' | 'in_progress' | 'completed'
}

/** 右栏仅展示运行中的子代理；活跃工具变化时更新轻量摘要，不传每段正文。 */
export type SubagentLink = Pick<SubagentRun, 'sessionId' | 'id' | 'name' | 'prompt' | 'startedAt'> & { activity: string }

/** 对话面板向框架层回报的实时状态，供右侧上下文面板与底部状态条使用。 */
export interface ChatContextState {
  persistent?: { sessionId: string; clock?: PersistentReasoning }
  subagents?: SubagentLink[]
  openSubagent?: (id: string) => void
  todos: TodoView[]
  running: boolean
  /** 会话累计 token，均在未回报时为 0。 */
  promptTokens: number
  completionTokens: number
  /**
   * 当前上下文占用：最近一次有效请求的用量加增量估算。
   *
   * 与累计值分开：累计值是历史总和，用它算占比会让压缩看起来没生效。
   */
  contextUsed: number
  modelContextWindow?: number
  cachedTokens?: number
  reasoningTokens?: number
}

/** 把字节数格式化为便于阅读的形式。 */
export function formatBytes(bytes: number): string {
  if (!bytes) return '0 B'
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`
}

/** 把数字按所在档位换算成 k / M / B，小数值保留一位有效小数。
 *
 * 千位以下直接容易读；大于等于 1000 时升档，避免界面上出现 `1378264` 这种长串。
 * 单位用大写 M/B（与常见用量面板一致），k 保持小写与既有风格一致。
 */
function scaleUnit(value: number, units: readonly string[], base: number): string {
  let scaled = value
  let step = 0
  while (scaled >= base && step < units.length - 1) {
    scaled /= base
    step += 1
  }
  const label = units[step]
  if (!label) return String(value)
  // 整数档位不摆出 `.0`：`128k` 比 `128.0k` 干净。
  const text = scaled >= 100 ? String(Math.round(scaled)) : scaled.toFixed(1).replace(/\.0$/, '')
  return `${text}${label}`
}

/** 把 token 数格式化为 k / M / B。 */
export function formatTokens(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0'
  return scaleUnit(value, ['', 'k', 'M', 'B'], 1000)
}

/** 导航仅定位到用户提问，不能跳到同一轮中的某次后台续跑。 */
export function turnStarts(items: ChatItem[]): number[] {
  const starts: number[] = []
  items.forEach((item, index) => {
    if (startsDisplayTurn(item.role)) starts.push(index)
  })
  return starts
}

/** 判断一条助手消息所属的轮次序号（从 1 开始）；没有用户消息时返回 0。 */
export function turnNumberOf(items: ChatItem[], index: number): number {
  let turn = 0
  for (let i = 0; i <= index && i < items.length; i += 1) {
    if (startsDisplayTurn(items[i].role)) turn += 1
  }
  return turn
}

/** 一轮的展示状态：出错优先，其次「已转到下一轮」，再次停止，否则视为完成。 */
export function turnStatus(item: ChatItem): TurnStatus {
  if (item.error) return 'error'
  if (item.continued) return 'continued'
  if (item.stopped) return 'stopped'
  return 'completed'
}

/** 轮次状态文案。 */
export const TURN_STATUS_LABELS: Record<TurnStatus, string> = {
  completed: '完成',
  stopped: '已停止',
  error: '失败',
  // 排队接力：这一段已结束，但整段对话还在继续。
  continued: '已转到下一轮',
}
