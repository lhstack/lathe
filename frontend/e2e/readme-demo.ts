import type { ApprovalRecord, BackgroundTaskView, Message, MessageToolCall, ProviderView, RuntimeInfo, Session, SessionUsageRow, SubAgentView } from '../src/api/backend'
import type { SearchRecord, SubagentRun, TaskNotice } from '../src/api/events'

type FixtureApp = Record<string, (...args: unknown[]) => Promise<unknown>>
const workDir = '/workspace/lathe-demo'

/** 只为 README 提供演示快照；普通 E2E 继续使用原有夹具。 */
export async function installReadmeDemo() {
  const app = (window as typeof window & { __e2eHandlers: FixtureApp }).__e2eHandlers
  const [base] = await app.ListSessions() as Session[]
  const [provider] = await app.ListProviders() as ProviderView[]
  const now = Date.now()
  const tasks = { ...base, title: '后台回归测试', workDir }
  const search = { ...tasks, id: 'demo-search', title: '查阅 Go 官方文档', webSearch: true, lastReplyAt: now - 60_000, updatedAt: now - 60_000 }
  const sessions = [tasks, search]
  const originId = `${tasks.id}-1`
  const command = 'go test ./internal/store ./internal/chat'
  const commandOutput = 'ok  \tlathe/internal/store\t0.781s\nok  \tlathe/internal/chat\t8.316s'
  const review: SubagentRun = {
    sessionId: tasks.id, originId, id: 'demo-review', name: '回归审查',
    status: 'running', revision: 1, startedAt: now - 14_000,
    prompt: '核对会话排队、任务回执和历史恢复的测试覆盖。',
    content: '正在对照任务回执和历史恢复的回归用例。',
  }
  const receipt: TaskNotice = {
    id: 'demo-tests', originId, kind: 'command', name: command, status: 'success', exitCode: 0,
    startedAt: now - 16_000, finishedAt: now - 7_460,
  }
  const calls: MessageToolCall[] = [
    { id: 'start-tests', name: 'run_command_background', arguments: JSON.stringify({ command }) },
    { id: 'start-review', name: 'run_subagent', arguments: JSON.stringify({ name: review.name, prompt: review.prompt, background: true }) },
  ]
  const commandView: BackgroundTaskView = {
    ...receipt, sessionId: tasks.id, originId, revision: 2, command, exitCode: 0, shellId: 'bash', output: commandOutput,
  }
  const reviewer: SubAgentView = {
    id: 'demo-reviewer', name: review.name, description: '只读审查回归覆盖范围',
    providerId: tasks.providerId, modelId: tasks.modelId, instruction: '按测试用例核对覆盖范围。',
    allowBash: false, createdAt: base.createdAt, updatedAt: base.createdAt,
  }
  const approval: ApprovalRecord = {
    id: 'demo-test-approval', sessionId: tasks.id, requestId: 'demo-test-request',
    toolName: calls[0].name, policy: 'exec', arguments: calls[0].arguments,
    approved: true, alwaysAllow: false, reason: '', createdAt: receipt.startedAt - 1000,
  }
  const taskMessage = messageBuilder(tasks.id, now - 17_000)
  const taskHistory = [
    taskMessage(1, 'user', '在后台运行存储和会话模块的回归测试，再请子代理核对覆盖范围。测试结果出来后直接汇总到这个会话。'),
    taskMessage(2, 'assistant', '', { toolCalls: calls, promptTokens: 1280 }),
    taskMessage(3, 'tool', `已启动后台命令，任务 ID：${receipt.id}`, { toolName: calls[0].name, toolCallId: calls[0].id }),
    taskMessage(4, 'tool', `已启动子代理，任务 ID：${review.id}`, { toolName: calls[1].name, toolCallId: calls[1].id }),
    taskMessage(5, 'assistant', '已启动回归测试，并把覆盖范围交给「回归审查」子代理。任务完成后会自动把结果送回这个会话。', { completionTokens: 184 }),
    taskMessage(6, 'task', commandOutput, { task: receipt }),
    taskMessage(7, 'assistant', '**回归测试通过。** `internal/store` 和 `internal/chat` 均正常退出。子代理仍在核对覆盖范围，完成后会另行回报。', { promptTokens: 1624, completionTokens: 126 }),
  ]
  const subtests = { title: 'Using Subtests and Sub-benchmarks', url: 'https://go.dev/blog/subtests' }
  const testFlags = { title: 'Go command · Testing flags', url: 'https://pkg.go.dev/cmd/go#hdr-Testing_flags' }
  const record: SearchRecord = {
    id: 'demo-go-docs', revision: 1, status: 'ok',
    steps: [
      { kind: 'search', query: 'Go 官方文档 go test -run 子测试' },
      { kind: 'open_page', url: subtests.url },
      { kind: 'find_in_page', query: 'regular expression', url: subtests.url },
    ],
    pages: [subtests], citations: [subtests, testFlags],
  }
  const searchMessage = messageBuilder(search.id, now - 60_000)
  const searchHistory = [
    searchMessage(1, 'user', '查一下 Go 官方文档：怎么只运行一个指定的子测试？请给出命令和引用来源。'),
    searchMessage(2, 'assistant', [
      '`go test -run` 会按 `/` 分段匹配测试名称。只运行 `TestParser` 下的 `valid` 子测试：',
      "```sh\ngo test ./... -run '^TestParser$/^valid$'\n```",
      '父测试仍会执行以发现匹配的子测试。上方搜索卡片可展开查看查询步骤和对应的官方文档。',
    ].join('\n\n'), { searches: [record], promptTokens: 1168, completionTokens: 278 }),
  ]

  const runState = app.SessionRunState
  const runtime = app.RuntimeInfo
  const usage = app.UsageBySession
  const approvals = app.ListApprovals
  const history = (id: string) => id === search.id ? searchHistory : taskHistory
  Object.assign(app, {
    ListSessions: async () => sessions.map(session => ({ ...session })),
    GetSession: async (id: string) => sessions.find(session => session.id === id),
    ListProviders: async () => [{
      ...provider, name: '示例供应商', protocol: 'openai-responses',
      models: provider.models?.map(model => ({ ...model, name: 'demo-model', label: '示例模型', capabilities: 'text,image,web_search' })),
    }],
    RuntimeInfo: async (id: string) => ({ ...(await runtime(id) as RuntimeInfo), workDir, agentsMDPath: `${workDir}/AGENTS.md` }),
    ListMessages: async (id: string) => history(id),
    ListMessagePage: async (id: string, beforeSeq: number) => ({
      messages: history(id).filter(row => !beforeSeq || row.seq < beforeSeq),
      hasMore: false, earlierTurns: 0, nextBeforeSeq: 1,
    }),
    SessionRunState: async (id: string) => ({ ...(await runState(id) as object), subagents: id === tasks.id ? [review] : [] }),
    SessionSubAgents: async (id: string) => ({ agents: [reviewer], enabled: id === tasks.id ? [reviewer.id] : [] }),
    BackgroundTasks: async (id: string) => id === tasks.id ? [commandView] : [],
    ListApprovals: async (id: string) => id === tasks.id ? [approval] : id === search.id ? [] : approvals(id),
    SessionTodos: async (id: string) => id === tasks.id ? [
      { id: 'test', content: '运行存储与会话模块的回归测试', status: 'completed' },
      { id: 'review', content: '由子代理核对回归覆盖范围', status: 'in_progress' },
    ] : [],
    UsageBySession: async () => (await usage() as SessionUsageRow[]).map(row => ({ ...row, title: tasks.title, messages: taskHistory.length })),
  })
}

function messageBuilder(sessionId: string, createdAt: number) {
  return (seq: number, role: string, content: string, details: Partial<Message> = {}): Message => ({
    id: `${sessionId}-${seq}`, sessionId, seq, role, content, reasoning: '', toolName: '', toolCallId: '',
    toolCalls: [], attachments: [], feedback: '', stopped: false, continued: false,
    promptTokens: 0, completionTokens: 0, createdAt: createdAt + seq * 1000,
    ...details,
  })
}
