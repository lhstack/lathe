import type { ApprovalRecord, BackgroundTaskView, ControlRecord, GenerationCaps, GenerationModel, GenerationView, Message, MessageToolCall, ProviderView, RuntimeInfo, Session, SubAgentView } from '../src/api/backend'
import type { SearchRecord, SubagentRun, TaskNotice } from '../src/api/events'

type FixtureApp = Record<string, (...args: unknown[]) => Promise<unknown>>
const workDir = '/workspace/lathe-demo'

/** 只为 README 提供演示快照；普通 E2E 继续使用原有夹具。 */
export async function installReadmeDemo() {
  const app = (window as typeof window & { __e2eHandlers: FixtureApp }).__e2eHandlers
  const [base] = await app.ListSessions() as Session[]
  const [provider] = await app.ListProviders() as ProviderView[]
  const now = Date.now()
  const params = new URLSearchParams(location.search)
  const web = params.get('transport') === 'web'
  localStorage.setItem('lathe.control.model', base.modelId)
  const tasks = { ...base, title: '后台回归测试', workDir }
  const search = { ...tasks, id: 'demo-search', title: '查阅 Go 官方文档', webSearch: true, lastReplyAt: now - 60_000, updatedAt: now - 60_000 }
  const codex = { ...tasks, id: 'demo-codex', title: '追加测试范围', providerId: 'codex', modelId: 'codex-code', contextUsed: 23840 }
  const docs = { ...tasks, id: 'demo-docs', title: '整理发布说明', running: true }
  const layout = { ...tasks, id: 'demo-layout', title: '核对移动端布局', running: true }
  const sessions = [tasks, search, codex, docs, layout].map((s, i) => ({
    ...s, createdAt: now - (i + 1) * 3_600_000, updatedAt: now - i * 60_000, lastReplyAt: now - i * 60_000,
  }))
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
  const settings = app.GetSettings
  const skills = app.SkillStatus
  const history = (id: string) => id === codex.id ? codexHistory(codex.id, now) : id === search.id ? searchHistory : id === tasks.id ? taskHistory : []
  const usage = sessions.map(({ id, title, updatedAt }, i) => ({
    sessionId: id, title, updatedAt, messages: history(id).length || 2,
    promptTokens: [12460, 3160, 22180, 8600, 4820][i], completionTokens: [3540, 540, 4960, 2150, 1070][i],
    cachedTokens: [4096, 0, 12288, 4096, 1024][i], cacheInputTokens: [12460, 3160, 22180, 8600, 4820][i],
    ...(id === search.id ? { webSearchRequests: 1, webFetchRequests: 2 } : {}),
  }))
  const totals = usage.reduce((sum, item) => ({ promptTokens: sum.promptTokens + item.promptTokens,
    completionTokens: sum.completionTokens + item.completionTokens, cachedTokens: sum.cachedTokens + item.cachedTokens,
    cacheInputTokens: sum.cacheInputTokens + item.cacheInputTokens }), { promptTokens: 0, completionTokens: 0, cachedTokens: 0, cacheInputTokens: 0 })
  installControlDemo(app, now, docs.id, layout.id, review, params.has('history'))
  installLibraryDemo(app, now, provider, web)
  installFileDemo(app, now)
  Object.assign(app, {
    ListSessions: async () => sessions.map(session => ({ ...session })),
    GetSession: async (id: string) => sessions.find(session => session.id === id),
    GetSettings: async () => ({ ...await settings() as object, workDir }),
    GetDefaultSessionModel: async () => ({ modelId: base.modelId, reasoning: 'medium' }),
    RuntimeInfo: async (id: string) => ({
      ...await runtime(id) as RuntimeInfo, workDir, dataDir: '/home/demo/.lathe', workDirSource: id ? 'session' : 'settings',
      agentsMDPath: `${workDir}/AGENTS.md`,
      ...(id === codex.id ? { codexSandbox: { providerId: codex.providerId, enabled: true }, contextTokens: 272000, compactionThreshold: 0 } : {}),
    }),
    SkillStatus: async () => {
      const data = await skills('') as { skills: { name: string }[] }
      const globalDir = '/home/demo/.lathe/skills'
      return { ...data, globalDir, skills: data.skills.map(item => ({ ...item, directory: item.name, path: `${globalDir}/${item.name}/SKILL.md` })) }
    },
    ListMessages: async (id: string) => history(id),
    ListMessagePage: async (id: string, beforeSeq: number) => ({
      messages: history(id).filter(row => !beforeSeq || row.seq < beforeSeq),
      hasMore: false, earlierTurns: 0, nextBeforeSeq: 1,
    }),
    SessionRunState: async (id: string) => ({ ...(await runState(id) as object), subagents: id === tasks.id ? [review] : [] }),
    SessionSubAgents: async (id: string) => ({ agents: [reviewer], enabled: id === tasks.id ? [reviewer.id] : [] }),
    BackgroundTasks: async (id: string) => id === tasks.id ? [commandView] : [],
    ListApprovals: async (id: string) => id && id !== tasks.id ? [] : [approval, {
      ...approval, id: 'approve-note', toolName: 'edit', policy: 'write', arguments: '{"path":"docs/checklist.md"}', createdAt: now - 180_000,
    }],
    SessionTodos: async (id: string) => id === tasks.id ? [
      { id: 'test', content: '运行存储与会话模块的回归测试', status: 'completed' },
      { id: 'review', content: '由子代理核对回归覆盖范围', activeForm: '正在核对回归覆盖范围', status: 'in_progress' },
    ] : [],
    UsageBySession: async () => usage,
    UsageTotals: async () => ({ ...totals, webSearchRequests: 1, webFetchRequests: 2 }),
    SessionUsage: async (id: string) => usage.find(row => row.sessionId === id),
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

function codexHistory(sessionId: string, now: number) {
  const row = messageBuilder(sessionId, now - 120_000)
  const before = '已定位到安装后的版本检查。先验证正常安装，再检查失败提示。'
  const native = { sessionId, userSeq: 1, status: 'ok' }
  return [
    row(1, 'user', '检查安装后的版本检测，跑一下相关测试。', { nativeItems: [
      { ...native, index: 0, callId: 'codex:cli:read', toolName: 'codex_command', durationMs: 86,
        arguments: JSON.stringify({ command: 'cat internal/cli/version.go' }), content: '读取版本探测逻辑。' },
      { ...native, index: 1, callId: 'codex:cli:test', toolName: 'codex_command', durationMs: 1350,
        arguments: JSON.stringify({ command: 'go test ./internal/cli ./internal/shell' }), content: 'ok  lathe/internal/cli\nok  lathe/internal/shell' },
    ] }),
    row(2, 'assistant', before),
    row(3, 'steer', '也覆盖没有 #! 的 pnpm 入口，不要修改系统配置。', {
      steeringBefore: { content: before.length, reasoning: 0, tools: 1, searches: 0 },
    }),
    row(4, 'assistant', '**两组测试通过。** 临时目录里的 pnpm 入口能通过所选 Shell 返回版本。全局目录不在 PATH 时，版本仍可见，目录提示单独显示。'),
  ]
}

function installControlDemo(app: FixtureApp, now: number, docs: string, layout: string, review: SubagentRun, history: boolean) {
  const approvals = [{ sessionId: docs, requestId: 'release', toolName: 'bash', policy: 'exec', arguments: '{"command":"git diff --stat"}' }]
  const asks = [{ sessionId: layout, requestId: 'sizes', question: '这轮需要检查哪些屏幕？', multiple: true,
    options: ['桌面与宽屏浏览器', '平板横屏和竖屏', '手机窄屏与横屏'] }]
  const tool = { callId: 'check', index: 0, name: 'bash', arguments: '{"command":"go test ./internal/cli ./internal/shell"}',
    content: 'ok  lathe/internal/cli    1.32s\nok  lathe/internal/shell  0.09s', durationMs: 1450, error: '', status: 'ok' as const }
  const records: ControlRecord[] = [{
    seq: 1, id: 'brief', status: 'ok', created: now - 450_000, question: '帮我把这份发布清单拆成几项工作。',
    attachments: [{ id: 'plan', path: 'attachments/release.md', name: '发布清单.md', mimeType: 'text/markdown', bytes: 826 }],
    answer: '把工作分成三项：验证命令行工具、检查移动端布局、整理发布说明。各项目的执行进度可以在运行概览里查看。',
  }, {
    seq: 2, id: 'check', status: 'ok', created: now - 60_000, question: '先跑 CLI 和 Shell 的相关测试，告诉我还需要确认什么。',
    answer: '两组测试都通过了。发布说明还在等待命令审批，移动端会话需要你选择测试尺寸。',
    receipts: [{ name: tool.name, callId: tool.callId, status: 'ok', target: '', summary: '', tool }],
  }]
  Object.assign(app, {
    ControlHistory: async (before: number) => history && !before ? records : [],
    ControlMemories: async () => [
      { id: 'a', kind: 'preference', topic: '回归测试范围', content: '优先运行改动涉及的模块，分别列出通过项和未验证项。', pinned: true, source: 2 },
      { id: 'b', kind: 'procedure', topic: '发布说明格式', content: '按用户可见变化、升级步骤和已知限制分组。', pinned: false, source: 0 },
      { id: 'c', kind: 'fact', topic: '移动端验收', content: '覆盖窄屏、横屏和竖屏，检查输入框、会话抽屉和底部导航。', pinned: false, source: 0 },
    ].map(item => ({ ...item, scope: 'personal', updated: now - 60_000 })),
    ControlMemorySource: async () => records[1].question,
    ControlVoiceInfo: async () => ({ native: true, onDevice: true }),
    ControlMicrophoneInfo: async () => ({ platform: 'darwin', native: true }),
    ControlPolishModel: async () => 'model-1',
    PolishControlDraft: async () => [
      '请按会话汇总本次回归进展，分别列出已完成的测试、仍在运行的任务和需要我确认的事项。',
      '哪些回归测试已经完成？请把需要我审批或回答的事项单独列出。',
      '请用三栏表整理本次回归：会话、当前状态、下一步操作。',
      '先告诉我有哪些操作需要确认，再概括各会话的测试进度。',
      '请按优先级汇报回归任务，把阻塞项和待确认事项放在最前面。',
    ],
    ControlStatus: async () => ({
      tasks: [{ sessionId: review.sessionId, id: review.id, kind: 'subagent', startedAt: review.startedAt },
        { sessionId: layout, kind: 'command', id: 'viewport', startedAt: now - 42000 }],
      approvals: approvals.map(({ sessionId, requestId, toolName }) => ({ sessionId, requestId, toolName })),
      asks: asks.map(({ sessionId, requestId }) => ({ sessionId, requestId })), running: 2, queued: 1, queuedBySession: { [layout]: 1 },
    }),
    PendingInteractions: async (id: string) => ({ sessionId: id, approvals: approvals.filter(a => a.sessionId === id), asks: asks.filter(a => a.sessionId === id) }),
  })
}

function installLibraryDemo(app: FixtureApp, now: number, provider: ProviderView, web: boolean) {
  const presets = [
    ['gpt-6.3-astra', 'Astra · 代码', 'text,image,audio', 'low,medium,high,max,persistent', 'codex-cli'],
    ['atlas', 'Atlas · 通用', 'text,image,audio', 'low,medium,high', 'openai-responses'],
    ['lumen-vision', 'Lumen · 视觉', 'text,image,video', 'low,high', 'gemini'],
    ['scribe', 'Scribe · 文档', 'text,image', 'low,medium,high', 'anthropic'],
    ['atlas-mini', 'Atlas · 轻量', 'text', 'low,medium', 'openai-responses'],
  ].map(([modelId, label, capabilities, reasoningLevels, protocol], index) => ({
    modelId, label, aliases: '', contextWindow: index === 0 ? 272000 : 128000, maxOutputTokens: 16384,
    capabilities, reasoningLevels, webSearchProtocol: '', nativeTools: { [protocol]: ['web_search'] },
  }))
  const accounts = [{ id: 'team', email: 't***@example.test', plan: 'team', workspace: '示例团队' },
    { id: 'personal', email: 'd***@example.test', plan: 'plus', workspace: '个人工作区' }]
  const providers = presets.slice(0, 4).map((preset, index): ProviderView => {
    const id = ['codex', provider.id, 'vision', 'writing'][index]
    const protocol = Object.keys(preset.nativeTools)[0]
    return {
      ...provider, id, name: ['代码助手', '通用助手', '视觉分析', '文档审阅'][index], protocol,
      baseURL: index ? provider.baseURL : '', hasAPIKey: !!index, apiKeyPreview: index ? '••••••••' : '',
      responses: index === 0 ? { transport: 'sse', cacheTTL: '', diagnostics: false, cliAuth: 'official', codexAccountId: 'team' }
        : index === 1 ? { transport: 'ws', cacheTTL: '30m', diagnostics: true, instructionMode: 'developer' } : undefined,
      models: [{ ...provider.models![0], id: ['codex-code', 'model-1', 'vision-model', 'writing-model'][index], providerId: id,
        label: preset.label, name: preset.modelId, contextWindow: preset.contextWindow, maxOutputTokens: preset.maxOutputTokens,
        reasoning: index === 2 ? 'low' : 'medium', reasoningLevels: preset.reasoningLevels.split(','),
        capabilities: preset.capabilities + ',web_search', supportedNativeTools: ['web_search'] }],
    }
  })
  const prompts = [
    ['变更审查', '先列出影响用户的行为变化，再按严重程度说明风险，每项标注文件、证据和验证方法。'],
    ['测试计划', '按正常流程、失败路径与边界条件分组，每个用例写清输入、操作和可观察的预期结果。'],
    ['界面验收', '同时检查宽屏、平板和手机。关注导航、弹窗、滚动区域与键盘弹出后的输入框。'],
    ['发布说明', '面向使用者整理新增功能、修复和升级注意事项，避免直接罗列提交记录。'],
    ['交接摘要', '说明已完成的工作、剩余问题、验证结果和继续所需的最少上下文。'],
  ].map(([name, content], i) => ({ id: `prompt-${i}`, name, content, createdAt: now, updatedAt: now - 60_000 * i }))
  const installed = (version: string) => ({ installed: version, latest: version, missing: false, update: false })
  Object.assign(app, {
    ListProviders: async () => providers,
    GenerationSettings: async (sessionId: string) => generationDemo(sessionId),
    ProtocolReasoningLevels: async () => Object.fromEntries(providers.map(p => [p.protocol, p.models![0].reasoningLevels])),
    ListModelCapabilityPresets: async () => presets,
    ListPrompts: async () => ({ items: prompts, total: prompts.length }),
    ListPromptPreviews: async () => ({ total: prompts.length, items: prompts.map(({ content, ...p }) => ({ ...p, excerpt: content, charCount: content.length })) }),
    PromptOptions: async () => prompts.map(({ id, name }) => ({ id, name })),
    ListCodexAccounts: async () => accounts,
    CheckCodexAccount: async (id: string) => ({ loggedIn: true, account: accounts.find(item => item.id === id) }),
    CLIStatus: async () => ({ shell: 'Bash', checkedAt: now - 600_000,
      clients: [{ protocol: 'codex-cli', ...installed('0.180.0') }],
      managers: [{ name: 'npm', ...installed('12.2.3') }, web
        ? { name: 'pnpm', missing: true, update: false, installer: 'npm', command: 'npm install -g pnpm@latest' }
        : { name: 'pnpm', ...installed('12.31.0'), pnpmDir: 'error', hint: 'pnpm 全局命令目录未加入 PATH，请检查运行账号的 PNPM_HOME 和登录 Shell 配置' },
      { name: 'bun', missing: true, update: false, installer: 'npm', command: 'npm install -g bun@latest' }],
    }),
  })
}

function generationDemo(sessionId: string): GenerationView {
  const defaults: GenerationCaps = {
    tools: [], references: 0, count: 1, mask: false, sizes: null, quality: null, formats: null, backgrounds: null,
    ratios: null, resolutions: null, voices: null, speed: false, pitch: false, duration: 0, loop: false, influence: false,
    async: false, keyframes: false,
  }
  const presets: GenerationModel[] = [
    { id: 'preset-image', providerId: '', kind: 'image', protocol: 'openai-images', name: 'canvas', label: '画布 · 插图',
      caps: { ...defaults, tools: ['generate_image', 'edit_image'], references: 4, count: 3, mask: true, formats: ['png', 'jpeg', 'webp'] } },
    { id: 'preset-audio', providerId: '', kind: 'audio', protocol: 'minimax-speech', name: 'narrator', label: '旁白 · 配音',
      caps: { ...defaults, tools: ['generate_speech'], voices: ['English_expressive_narrator', 'male-qn-qingse'], formats: ['mp3', 'wav'], speed: true } },
    { id: 'preset-video', providerId: '', kind: 'video', protocol: 'gemini-omni', name: 'motion', label: '镜头 · 短片',
      caps: { ...defaults, tools: ['generate_video', 'edit_video'], references: 2, resolutions: ['720p', '1080p'], duration: 10, async: true, keyframes: true } },
  ]
  const models = presets.map(p => ({ ...p, id: p.name, providerId: 'studio' }))
  const global = { image: 'canvas', audio: 'narrator', video: 'motion' }
  const local = sessionId ? { audio: '', video: 'motion' } : {}
  return {
    providers: [{ id: 'studio', name: '演示工作室', baseURL: 'https://media.example.test/v1', hasAPIKey: true,
      protocols: models.map(m => m.protocol), listAPIs: ['openai', 'gemini'] }],
    models, presets, limits: presets, global, local, effective: { ...global, ...local }, issues: {},
  }
}

function installFileDemo(app: FixtureApp, now: number) {
  const content = `# 发布检查清单

## 运行环境

- 确认当前分支和目标平台
- 在独立的工作目录运行测试

## 命令行工具

1. 检查版本和安装路径
2. 验证安装结束后的自动复检
3. 单独检查 pnpm 的全局目录

## 界面

| 布局 | 重点 |
| --- | --- |
| 桌面 | 会话状态栏 |
| 平板 | 运行详情 |
| 手机 | 更多功能与抽屉 |`
  const entries = ['build', 'docs', 'frontend', 'internal', 'AGENTS.md', 'app.go', 'go.mod', 'go.sum', 'LICENSE', 'README.md', '发布清单.md']
    .map((name, i) => ({ name, path: `${workDir}/${name}`, isDir: i < 4, editable: i >= 4, isSymlink: false,
      size: [0, 0, 0, 0, 2136, 5980, 4680, 27810, 11357, 14832, new TextEncoder().encode(content).length][i], modTime: now - (i + 1) * 60_000 }))
  const output = [`$ pwd`, workDir, '$ ls', 'AGENTS.md  LICENSE  README.md  app.go  build  docs  frontend  go.mod  go.sum  internal  发布清单.md', '',
    '$ go test ./internal/cli ./internal/shell', '\x1b[32mok\x1b[0m  lathe/internal/cli    1.32s', '\x1b[32mok\x1b[0m  lathe/internal/shell  0.09s', '', '$ '].join('\r\n')
  const terminal = { id: 'demo-terminal', shellId: 'bash', workDir, exited: false, outputTruncated: false }
  Object.assign(app, {
    FileSystemList: async () => ({ path: workDir, parent: '/workspace', entries, truncated: false }),
    FileSystemPreview: async (path: string) => ({ ...entries.find(e => e.path === path), content, mimeType: 'text/markdown', totalLines: content.split('\n').length,
      revision: 'r1', dataUrl: '', binary: false, truncated: false }),
    StartTerminal: async () => ({ ...terminal, output, offset: output.length }),
    PollTerminal: async (_id: string, offset: number) => ({ ...terminal, output: '', offset }),
  })
}
