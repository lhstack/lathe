import { expect, test, type Locator, type Page } from '@playwright/test'
import { serveWebDownloads } from './downloads'
import type { ProviderView, RuntimeInfo } from '../src/api/backend'

declare global {
  interface Window {
    __seedQueue: (items: Array<{ localId?: string; content: string; attachments?: { name: string; mimeType: string }[] }>) => void
    __queueHandlers: Record<string, (...args: unknown[]) => Promise<unknown>>
    __releaseQueueRequest?: () => void
    __e2eHandlers: Record<string, (...args: unknown[]) => Promise<unknown>>
    __e2eCalls: Array<{ method: string; args: unknown[] }>
    __e2eExternalModify: (kind: 'workspace' | 'external') => void
    __e2eEmit: (name: string, payload: unknown) => void
  }
}

const navigation = [
  { label: '对话', heading: 'chat' },
  { label: '提示词管理', heading: '提示词管理' },
  { label: '供应商', heading: '供应商' },
  { label: '模型能力库', heading: '模型能力库' },
  { label: 'MCP（全局）', heading: 'MCP（全局）' },
  { label: '技能（全局）', heading: '技能（全局）' },
  { label: '任务与审批', heading: '任务与审批' },
  { label: '用量', heading: '用量' },
  { label: '终端', heading: '终端' },
  { label: '文件', heading: '文件' },
  { label: '设置', heading: '设置' },
]

async function openApp(page: Page, viewport = { width: 1440, height: 1000 }, transport: 'wails' | 'web' = 'wails') {
  await page.setViewportSize(viewport)
  await page.goto(`/e2e/app.html${transport === 'web' ? '?transport=web' : ''}`)
  await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
  await expect.poll(async () => {
    const label = await page.locator('.chat-turn-label').textContent()
    return Number(label?.match(/第 (\d+) \/ (\d+) 轮/)?.[1] ?? 0)
  }).toBeGreaterThan(80)
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
}

for (const transport of ['wails', 'web']) {
  test(`${transport}: Codex 进行中待办在对话、右栏和任务与审批中显示一致`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?nativeTools=codex&switchSessions&fourTurns=1&transport=${transport}`)
    const current = page.locator('.todo-row.in_progress .todo-row-label')
    await expect(current).toHaveText('正在检查文件浏览与编辑流程')
    if (await page.locator('.shell.context-collapsed').count()) await page.locator('.context-toggle-btn').click()
    const sidebar = page.locator('.context-todo.in_progress')
    await expect(sidebar).toHaveText('正在检查文件浏览与编辑流程')
    await expect(page.locator('.context-todo.completed')).toHaveText('梳理项目目录和入口')
    await expect(page.locator('.context-todo.pending')).toHaveText('整理实现与验证结果')

    await page.evaluate(() => {
      const step = { id: '1', content: '梳理仓库结构', activeForm: '', status: 'in_progress' }
      const sessionTodos = window.__e2eHandlers.SessionTodos
      window.__e2eHandlers.SessionTodos = async id => id === 'second-session'
        ? [{ ...step, content: '检查项目依赖' }] : sessionTodos(id)
      window.__e2eEmit('agent:todos', { sessionId: 'e2e-session', items: [step] })
    })
    await expect(current).toHaveText('梳理仓库结构')
    await expect.soft(sidebar).toHaveText('梳理仓库结构')
    await page.getByRole('button', { name: '任务与审批', exact: true }).click()
    await expect(page.locator('.tasks-todo.in_progress')).toHaveText('梳理仓库结构')

    await page.getByRole('button', { name: '对话', exact: true }).click()
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await expect(current).toHaveText('检查项目依赖')
    await expect(sidebar).toHaveText('检查项目依赖')
    await page.getByRole('button', { name: '任务与审批', exact: true }).click()
    await expect(page.locator('.tasks-todo.in_progress')).toHaveText('检查项目依赖')
  })

  test(`${transport}: session handoff keeps the finished reply settled while a task starts`, async ({ page }) => {
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const handlers = window.__e2eHandlers
      const state = handlers.SessionRunState
      handlers.SessionRunState = async (id) => id === 'second-session'
        ? { running: true, activeUserSeq: 0, queueRevision: 5, pending: 0 }
        : state(id)
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const replies = page.locator('.msg-assistant[data-turn="4"]')
    const previous = replies.first()
    await expect(page.locator('.composer-actions .stop-btn').filter({ hasText: '停止' })).toBeVisible()
    await expect(previous).toBeVisible()
    await page.evaluate(() => {
      const sessionId = 'second-session'
      const task = { id: 'cmd-5', kind: 'command', name: 'test', status: 'ok', exitCode: 0, startedAt: 1000, finishedAt: 2000 }
      window.__e2eEmit('agent:task', { sessionId, seq: 9, messageId: 'task-9', task, content: '任务结果' })
      window.__e2eEmit('agent:queued', { sessionId, running: true, activeUserSeq: 9, pending: 0, queueRevision: 6 })
      window.__e2eEmit('agent:delta', { sessionId, userSeq: 9, content: '正在分析' })
    })
    await expect(replies).toHaveCount(2)
    const next = replies.nth(1)
    await expect(next).toContainText('正在分析')
    await page.evaluate(() => {
      const sessionId = 'second-session'
      window.__e2eEmit('agent:done', { sessionId, userSeq: 9, seq: 10, messageId: 'a10', content: '分析完成', queueRevision: 7 })
      window.__e2eEmit('agent:queued', { sessionId, running: false, activeUserSeq: 0, pending: 0, queueRevision: 8 })
    })
    await expect(next).toContainText('分析完成')
    await expect(previous.locator('.msg-actions')).toHaveCount(1)
    await expect(previous.locator('.caret')).toHaveCount(0)
  })

  test(`${transport}: restoring an active task appends to its existing reply`, async ({ page }) => {
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&running&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      api.ListMessagePage = async (...args) => {
        const history = await list(...args) as { messages: Record<string, unknown>[] }
        if (args[0] !== 'second-session') return history
        const task = { id: 'restore-task', kind: 'command', status: 'ok', name: 'test', exitCode: 0, startedAt: 1000, finishedAt: 2000 }
        history.messages = history.messages.map((row) => {
          if (row.seq === 7) return { ...row, role: 'task', task, content: '任务已完成' }
          if (row.seq === 8) return { ...row, content: '已记录的分析' }
          return row
        })
        return history
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const reply = page.locator('.msg-task + .msg-assistant[data-turn="3"]')
    await expect(page.locator('.chat-turn-label')).toContainText('/ 3 轮')
    await expect(page.locator('.msg-task')).toHaveCount(1)
    await expect(reply.locator('.caret')).toHaveCount(1)
    const turn = { sessionId: 'second-session', userSeq: 7 }
    await page.evaluate((turn) => window.__e2eEmit('agent:delta', { ...turn, content: '，继续分析' }), turn)
    await expect(reply).toHaveCount(1)
    await expect(reply).toContainText('已记录的分析，继续分析')
    await page.evaluate((turn) => window.__e2eEmit('agent:done', {
      ...turn, queueRevision: 2, seq: 9, messageId: 'a9', content: '已记录的分析，继续分析。',
    }), turn)
    await expect(reply.locator('.msg-actions')).toHaveCount(1)
    await expect(page.locator('.caret')).toHaveCount(0)
    await expect(reply).toHaveCount(1)
  })

  test(`${transport}: background task notifications stay in their own conversation and start a separate reply`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', (error) => errors.push(error.message))
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const sessionId = 'e2e-session'
    const task = { kind: 'command', id: 'cmd-1', name: 'npm run build', status: 'failed', exitCode: 7, startedAt: 1767225600000, finishedAt: 1767225603000 }
    const notice = { sessionId, task, seq: 9, messageId: 'notice-9', content: 'build failed <b>literal</b>' }
    await page.evaluate((notice) => {
      window.__e2eEmit('agent:task', { ...notice, sessionId: 'second-session', content: 'another session' })
      window.__e2eEmit('agent:queued', { sessionId: notice.sessionId, running: true, pending: 0, queueRevision: 2, tasks: [notice.task] })
    }, notice)
    const card = page.locator('.msg-task')
    await expect(card).toHaveCount(1)
    await expect(card).toContainText('等待处理')
    await expect(page.locator('.queue-head')).toHaveCount(0)
    await expect(page.locator('.session-row').filter({ hasText: '另一段长对话' }).locator('.session-state')).toHaveText('进行中')
    await page.evaluate((notice) => {
      const { sessionId, seq } = notice
      window.__e2eEmit('agent:task', notice)
      window.__e2eEmit('agent:queued', { sessionId, running: true, pending: 0, queueRevision: 3 })
      window.__e2eEmit('agent:delta', { sessionId, userSeq: seq, content: '分析中' })
    }, notice)
    await expect(page.locator('.composer-actions .stop-btn').filter({ hasText: '停止' })).toBeVisible()
    await expect(card).toHaveCount(1)
    await expect(card).not.toContainText('等待处理')
    await expect(card).toContainText('后台命令执行失败')
    await expect(card).toContainText('退出码 7')
    await expect(card.locator('pre')).toHaveCount(0)
    await card.getByRole('button').click()
    await expect(card.locator('pre')).toHaveText(notice.content)
    await expect(card.locator('b')).toHaveCount(0)
    await page.evaluate((sessionId) => {
      window.__e2eEmit('agent:done', { sessionId, userSeq: 9, seq: 10, messageId: 'a10', content: '构建失败，已确认原因。', queueRevision: 4 })
    }, sessionId)
    await expect(page.locator('.msg-task + .msg-assistant')).toContainText('构建失败，已确认原因。')
    await expect(page.locator('.msg-user')).toHaveCount(4)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toHaveCount(2)
    await expect(page.locator('.composer-actions .stop-btn')).toHaveCount(0)
    await page.locator('.thread-virtual').press('End')
    await expect(page.locator('.msg-task + .msg-assistant')).toBeInViewport()
    await checkLayout(page)
    await page.screenshot({ path: testInfo.outputPath('task-notice.png') })

    // 切走后从历史恢复通知：前后助手回复不能合并，也不能变成用户消息。
    await page.evaluate(() => {
      const handlers = window.__e2eHandlers
      const list = handlers.ListMessagePage
      handlers.ListMessagePage = async (...args) => {
        const page = await list(...args) as { messages: Array<Record<string, unknown>> }
        if (args[0] === 'second-session') {
          const task = { kind: 'subagent', id: 'sub-2', name: 'reviewer', status: 'success', startedAt: 1000, finishedAt: 2000 }
          page.messages.push({ ...page.messages[0], role: 'task', id: 'nt', seq: 9, task, content: '仅检查了两个文件' },
            { ...page.messages[1], role: 'assistant', id: 'na', seq: 10, content: '审查结束。' })
        }
        return page
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await expect(card).toHaveCount(1)
    await expect(card).toContainText('子代理已完成')
    await expect(card).toContainText('reviewer')
    await expect(page.locator('.msg-assistant')).toHaveCount(5)
    await expect(page.locator('.msg-task + .msg-assistant[data-turn="4"]')).toContainText('审查结束。')
    await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
    await card.getByRole('button').click()
    await expect(card.locator('pre')).toHaveText('仅检查了两个文件')
    expect(errors).toEqual([])
  })
}

for (const transport of ['wails', 'web']) {
  test(`${transport}: subagent output, waiting and failure share the same expanded card`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', (error) => errors.push(error.message))
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const sessionId = 'e2e-session'
    const run = { sessionId, id: 'job-1', originId: 'message-7', name: 'test', prompt: '检查会话切换时的输出',
      revision: 2, status: 'running', startedAt: Date.now() - 1500, content: '**第一段**', reasoning: '等待工具',
      tools: [{ sessionId, callId: 'r', index: 0, toolName: 'read', arguments: '{"path":"main.go"}', status: 'running' }] }
    await page.evaluate((run) => {
      window.__e2eEmit('agent:subagent', run)
      window.__e2eEmit('agent:subagent', { ...run, id: 'job-2', prompt: '并行任务', content: '另一项内容' })
      window.__e2eEmit('agent:subagent', { ...run, id: 'job-3', sessionId: 'second-session', content: '跨会话' })
    }, run)
    const cards = page.locator('.msg-task')
    const card = page.locator('[data-task-id="job-1"]')
    await expect(cards).toHaveCount(2)
    await expect(card).toContainText('正在调用 read')
    await expect(card.locator('.subagent-transcript')).toHaveCount(0)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
    await expect(page.locator('.composer-actions .stop-btn')).toHaveCount(0)
    await page.locator('.chat-head').getByText('轨迹', { exact: true }).click()
    await page.locator('.context-toggle-btn').click()
    await expect(page.locator('.subagent-link')).toHaveCount(2)
    await page.locator('.subagent-link').filter({ hasText: run.prompt }).click()
    await expect(card.locator('.msg-task-head')).toBeInViewport({ ratio: 1 })
    await expect(card.locator('.md-body strong')).toBeInViewport({ ratio: 1 })
    await expect(card.locator('.md-body strong')).toHaveText('第一段')
    await expect(card).not.toContainText('另一项内容')
    await card.locator('.reasoning-toggle').click()
    await card.locator('.tool-group-head').click()
    await card.locator('.tool-head').click()
    await expect(card.locator('.tool-cancel')).toHaveCount(0)
    const node = await card.elementHandle()
    const result = { ...run, tools: [{ ...run.tools[0], status: 'ok', content: '工具输出' }],
      content: '**第一段**\n\n部分输出', reasoning: '已读取文件' }
    await page.evaluate((run) => {
      window.__e2eEmit('agent:subagent', { ...run, revision: 3, content: '应撤回' })
      window.__e2eEmit('agent:subagent', { ...run, revision: 4, retry: 1 })
      window.__e2eEmit('agent:subagent', { ...run, revision: 3, content: '乱序旧内容' })
      window.__e2eEmit('agent:subagent', { ...run, id: 'job-2', revision: 5, removed: true })
      window.__e2eEmit('agent:subagent', { ...run, id: 'job-2', revision: 4 })
    }, result)
    await expect(card).toContainText('第 1 次重试')
    await expect(card.locator('.reasoning-body')).toHaveText('已读取文件')
    await expect(card.locator('.tool-output')).toHaveText('工具输出')
    await expect(card.locator('.md-body')).toContainText('部分输出')
    await expect(cards).toHaveCount(1)
    const task = { id: run.id, name: run.name, kind: 'subagent', startedAt: run.startedAt, status: 'failed', finishedAt: Date.now() }
    await page.evaluate(({ task, result }) => {
      window.__e2eEmit('agent:subagent', { ...result, status: task.status, finishedAt: task.finishedAt, revision: 5, error: '子代理请求失败' })
      window.__e2eEmit('agent:queued', { sessionId: result.sessionId, queueRevision: 2, running: true, pending: 0, tasks: [task] })
    }, { task, result })
    await expect(cards).toHaveCount(1)
    await expect(card).toContainText('等待处理')
    await expect(card.locator('.msg-error')).toHaveText('子代理请求失败')
    await expect(page.locator('.subagent-link')).toHaveCount(0)
    await page.evaluate(({ task, sessionId }) => {
      window.__e2eEmit('agent:task', { sessionId, task, messageId: 'task-9', seq: 9, content: '子代理请求失败' })
      window.__e2eEmit('agent:queued', { sessionId, queueRevision: 3, running: true, pending: 0 })
      window.__e2eEmit('agent:delta', { sessionId, userSeq: 9, content: '主助手继续' })
      window.__e2eEmit('agent:done', { sessionId, queueRevision: 4, userSeq: 9, messageId: 'a10', seq: 10, content: '主助手继续' })
    }, { task, sessionId })
    await expect(card).not.toContainText('等待处理')
    await expect(page.locator('.msg-task + .msg-assistant[data-turn="4"]')).toContainText('主助手继续')
    await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
    await expect(cards).toHaveCount(1)
    await expect(card.getByText('子代理执行失败', { exact: true })).toHaveCount(1)
    expect(await card.evaluate((current, old) => current === old, node)).toBe(true)
    await expect(card.locator('.msg-task-head')).toHaveAttribute('aria-expanded', 'true')
    await expect(card.locator('.tool-output')).toHaveText('工具输出')
    await expect(card.locator('.reasoning-body')).toHaveText('已读取文件')
    await expect(card.locator('.msg-error')).toHaveCount(1)
    await expect(card.locator('.md-body')).not.toContainText('工具输出')
    await expect(page.locator('.msg-assistant').last()).not.toContainText('部分输出')
    await page.locator('.thread-virtual').press('End')
    await expect(card.locator('.msg-error')).toBeInViewport({ ratio: 1 })
    await expect(card.locator('.msg-task-meta')).toBeInViewport({ ratio: 1 })
    await checkLayout(page)
    await page.screenshot({ path: testInfo.outputPath('subagent-failure-in-place.png') })
    expect(errors).toEqual([])
  })

  test(`${transport}: subagent snapshots recover on switch and never overwrite newer output`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', (error) => errors.push(error.message))
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const handlers = window.__e2eHandlers
      const state = handlers.SessionRunState
      handlers.SessionRunState = async (sessionId) => {
        const base = await state(sessionId) as object
        if (sessionId !== 'second-session') return base
        const run = { sessionId, id: 'restore', originId: 'second-message-7', name: 'reviewer', status: 'running',
          startedAt: Date.now(), revision: 3, prompt: '恢复任务', content: '延迟的旧快照' }
        window.__e2eEmit('agent:subagent', { ...run, content: '实时内容', revision: 5 })
        return { ...base, subagents: [run, { ...run, id: 'other', content: '快照恢复的内容' }] }
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const card = page.locator('[data-task-id="restore"]')
    const other = page.locator('[data-task-id="other"]')
    await expect(page.locator('.msg-task')).toHaveCount(2)
    await card.locator('.msg-task-head').click()
    await other.locator('.msg-task-head').click()
    await expect(card.locator('.md-body')).toHaveText('实时内容')
    await expect(other.locator('.md-body')).toHaveText('快照恢复的内容')
    await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
    await expect(page.locator('.msg-task')).toHaveCount(0)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await expect(page.locator('.msg-task')).toHaveCount(2)
    await page.setViewportSize({ width: 390, height: 844 })
    await page.getByRole('button', { name: '打开会话状态面板' }).click()
    await page.locator('.subagent-link').first().click()
    await expect(page.locator('.subagent-transcript')).toBeInViewport()
    await expect(page.locator('.ant-drawer-content-wrapper:visible')).toHaveCount(0)
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    expect(overflow).toBeLessThanOrEqual(1)
    expect(errors).toEqual([])
  })
}

async function currentTurn(page: Page) {
  return page.locator('.chat-turn-label').evaluate((element) => Number(element.textContent?.match(/第 (\d+) \/ (\d+) 轮/)?.[1] ?? 0))
}

async function visibleTurn(page: Page) {
  return page.locator('.msg-assistant').evaluateAll((messages) => {
    const scroller = document.querySelector<HTMLElement>('.thread-virtual')!
    const scrollerBounds = scroller.getBoundingClientRect()
    const top = scrollerBounds.top + scroller.clientTop
    const bottom = top + scroller.clientHeight
    const first = messages
      .map((element) => ({ element, bounds: element.getBoundingClientRect() }))
      .filter(({ bounds }) => bounds.bottom > top && bounds.top < bottom)
      .sort((left, right) => left.bounds.top - right.bounds.top)[0]
    return Number(first?.element.getAttribute('data-turn') ?? 0)
  })
}

async function expectVisibleTurnCurrent(page: Page) {
  await expect.poll(async () => (await currentTurn(page)) === (await visibleTurn(page))).toBe(true)
}

async function checkLayout(page: Page) {
  const layout = await page.evaluate(() => {
    const shell = document.querySelector<HTMLElement>('.shell')!
    const rail = document.querySelector<HTMLElement>('.rail')!
    const pane = document.querySelector<HTMLElement>('.page-pane, .main-pane')!
    const heading = pane.querySelector<HTMLElement>('.page-head, .chat-head')!
    const bounds = (element: HTMLElement) => {
      const rect = element.getBoundingClientRect()
      return { left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom, width: rect.width, height: rect.height }
    }
    return {
      viewportWidth: window.innerWidth,
      viewportHeight: window.innerHeight,
      documentWidth: document.documentElement.scrollWidth,
      shell: bounds(shell),
      rail: bounds(rail),
      pane: bounds(pane),
      heading: bounds(heading),
      shellClientWidth: shell.clientWidth,
      shellScrollWidth: shell.scrollWidth,
    }
  })
  expect(layout.documentWidth, 'page must not cause horizontal document overflow').toBeLessThanOrEqual(layout.viewportWidth)
  expect(layout.shellScrollWidth, 'app grid must not overflow horizontally').toBeLessThanOrEqual(layout.shellClientWidth + 1)
  expect(layout.pane.width).toBeGreaterThan(500)
  expect(layout.pane.height).toBeGreaterThan(500)
  expect(layout.pane.left).toBeGreaterThanOrEqual(layout.rail.right - 1)
  expect(layout.pane.right).toBeLessThanOrEqual(layout.viewportWidth + 1)
  expect(layout.heading.left).toBeGreaterThanOrEqual(layout.pane.left - 1)
  expect(layout.heading.right).toBeLessThanOrEqual(layout.pane.right + 1)
  expect(layout.heading.top).toBeGreaterThanOrEqual(layout.pane.top - 1)
  expect(layout.heading.bottom).toBeLessThanOrEqual(layout.pane.bottom + 1)
}

test('queued user messages keep their replies paired in order on desktop, mobile, and Web transports', async ({ page }) => {
  for (const scenario of [
    { viewport: { width: 1440, height: 1000 }, transport: 'wails' as const },
    { viewport: { width: 390, height: 844 }, transport: 'wails' as const },
    { viewport: { width: 1440, height: 1000 }, transport: 'web' as const },
    { viewport: { width: 390, height: 844 }, transport: 'web' as const },
  ]) {
    await openApp(page, scenario.viewport, scenario.transport)
    const initialSeq = await page.evaluate(() => window.__e2eNextSeq as number)
    const localIds: string[] = []

    for (const text of ['concurrent prompt one', 'concurrent prompt two', 'concurrent prompt three']) {
      await page.locator('.composer textarea').fill(text)
      await page.keyboard.press('Enter')
      await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter((call) => call.method === 'SendTrackedMessage').length)).toBe(localIds.length + 1)
      localIds.push(await page.evaluate(() => String(window.__e2eCalls.filter((call) => call.method === 'SendTrackedMessage').at(-1)?.args[3])))
    }

    for (let index = 0; index < localIds.length; index += 1) {
      const userSeq = initialSeq + index * 2
      await page.evaluate(({ localId, index, userSeq }) => {
        window.__e2eEmit('agent:user', { sessionId: 'e2e-session', messageId: `live-user-${index}`, seq: userSeq, localId })
      }, { localId: localIds[index], index, userSeq })
    }

    // 模拟多个回合事件在宿主/浏览器任务队列中交错到达，旧的单一 streamId 会把这些增量串到同一个气泡。
    for (const index of [0, 1, 2]) {
      const userSeq = initialSeq + index * 2
      await page.evaluate(({ index, userSeq }) => {
        window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', userSeq, content: `live reply ${index + 1}` })
      }, { index, userSeq })
    }
    for (const index of [1, 2, 0]) {
      const userSeq = initialSeq + index * 2
      await page.evaluate(({ index, userSeq }) => {
        window.__e2eEmit('agent:done', { sessionId: 'e2e-session', userSeq, messageId: `live-assistant-${index}`, seq: userSeq + 1, more: index < 2 })
      }, { index, userSeq })
    }

    await expect.poll(() => page.evaluate(() => {
      const items = Array.from(document.querySelectorAll('.thread-inner .msg-user, .thread-inner .msg-assistant'))
      return items.filter((element) => /concurrent prompt|live reply/.test(element.textContent ?? '')).map((element) => ({
        role: element.classList.contains('msg-user') ? 'user' : 'assistant',
        content: element.querySelector('.msg-user-bubble, .md-body')?.textContent?.trim(),
      }))
    })).toEqual([
      { role: 'user', content: 'concurrent prompt one' }, { role: 'assistant', content: 'live reply 1' },
      { role: 'user', content: 'concurrent prompt two' }, { role: 'assistant', content: 'live reply 2' },
      { role: 'user', content: 'concurrent prompt three' }, { role: 'assistant', content: 'live reply 3' },
    ])
  }
})

test('queued and stop buttons stay intact on a narrow screen while a message is queued', async ({ page }) => {
  await openApp(page, { width: 390, height: 844 })
  await page.locator('.composer textarea').fill('先发送一条消息建立运行状态')
  await page.keyboard.press('Enter')

  const composerActions = page.locator('.composer-actions')
  const queuedButton = composerActions.getByRole('button', { name: /排队/ })
  const stopButton = composerActions.getByRole('button', { name: /停止/ })
  await expect(stopButton).toBeVisible()
  await page.locator('.composer textarea').fill('这条消息等待当前回合结束后执行')
  await page.evaluate(() => {
    window.__e2eEmit('agent:queued', {
      sessionId: 'e2e-session', pending: 1, steer: false,
      items: [{ localId: 'queued-mobile-1', content: '请继续处理这条排队消息' }],
    })
  })
  await expect(queuedButton).toBeVisible()
  await expect(page.locator('.composer-hint')).toContainText('Ctrl+Enter 引导')

  const geometry = await page.locator('.composer').evaluate((composer) => {
    const composerBounds = composer.getBoundingClientRect()
    const buttons = Array.from(composer.querySelectorAll<HTMLButtonElement>('.composer-actions .stop-btn'))
    return {
      composer: { left: composerBounds.left, right: composerBounds.right },
      buttons: buttons.map((button) => {
        const bounds = button.getBoundingClientRect()
        const text = document.createTreeWalker(button, NodeFilter.SHOW_TEXT)
        const lineTops = new Set<number>()
        while (text.nextNode()) {
          const node = text.currentNode
          if (!node.textContent?.trim()) continue
          const range = document.createRange()
          range.selectNodeContents(node)
          for (const rect of Array.from(range.getClientRects())) lineTops.add(Math.round(rect.top))
        }
        return {
          left: bounds.left,
          right: bounds.right,
          height: bounds.height,
          clientWidth: button.clientWidth,
          scrollWidth: button.scrollWidth,
          whiteSpace: getComputedStyle(button).whiteSpace,
          textLines: lineTops.size,
        }
      }),
    }
  })

  expect(geometry.buttons).toHaveLength(2)
  for (const button of geometry.buttons) {
    expect(button.left).toBeGreaterThanOrEqual(geometry.composer.left)
    expect(button.right).toBeLessThanOrEqual(geometry.composer.right)
    expect(button.whiteSpace).toBe('nowrap')
    expect(button.textLines).toBe(1)
    expect(button.height).toBeLessThanOrEqual(30)
    expect(button.scrollWidth).toBeLessThanOrEqual(button.clientWidth + 1)
  }
})

test('all application pages render within the viewport with aligned content and working navigation', async ({ page }, testInfo) => {
  const errors: string[] = []
  page.on('pageerror', (error) => errors.push(error.message))
  await openApp(page)

  for (const view of navigation) {
    await page.getByRole('button', { name: view.label, exact: true }).click()
    if (view.heading === 'chat') {
      await expect(page.locator('.chat-head-title')).toHaveText('E2E 会话')
      await expect(page.locator('.msg-user, .msg-assistant').first()).toBeVisible()
      await expectVisibleTurnCurrent(page)
    } else {
      await expect(page.locator('.page-title')).toHaveText(view.heading)
    }
    await checkLayout(page)
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur())
    await page.mouse.move(1430, 990)
    await page.screenshot({ path: testInfo.outputPath(`page-${view.label.replace(/[（）]/g, '')}.png`) })
  }

  expect(errors, 'page navigation must not produce uncaught runtime errors').toEqual([])
})

async function scrollToHistoryStart(page: Page) {
  const thread = page.locator('.thread-virtual')
  await thread.hover({ position: { x: 6, y: 10 } })
  await page.mouse.wheel(0, -await thread.evaluate(el => el.scrollHeight))
  await expect.poll(() => thread.evaluate(el => el.scrollTop)).toBeLessThanOrEqual(1)
}

// 「回到底部」在收到滚轮输入时就会出现。等本次位移走完，再记录阅读位置。
async function wheelThreadUp(page: Page, pixels: number) {
  const thread = page.locator('.thread-virtual')
  await thread.hover()
  const start = await thread.evaluate(el => el.scrollTop)
  await page.mouse.wheel(0, -pixels)
  await expect.poll(() => thread.evaluate(el => el.scrollTop)).toBeCloseTo(start - pixels, 0)
}

async function expectThreadBottom(page: Page) {
  const thread = page.locator('.thread-virtual')
  await expect.poll(() => thread.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThanOrEqual(4)
  await expect(page.locator('.scroll-bottom')).toBeHidden()
}

for (const tail of ['long', 'short']) {
  test(`wheel scrolling and next turn work from 2/4 with a ${tail} tail`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', (err) => errors.push(err.message))
    await page.setViewportSize({ width: 1215, height: 825 })
    await page.goto(`/e2e/app.html?fourTurns=${tail}`)
    const thread = page.locator('.thread-virtual')
    await expect(thread.locator('.msg-assistant[data-turn="4"] .turn-status')).toBeInViewport()
    await expectThreadBottom(page)
    if (tail === 'long') {
      await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', content: '生成中\n\n'.repeat(80) }))
      await expect(thread.locator('.caret')).toBeInViewport()
    }
    // 追加的回复仍在逐字渲染。用真实滚轮上翻，验证用户输入优先于同帧的滚动补偿。
    await thread.hover()
    await page.mouse.wheel(0, -await thread.evaluate((el) => el.scrollHeight))
    await expect(page.locator('.scroll-bottom')).toBeVisible()
    await expect(page.locator('.chat-turn-label')).toContainText('第 1 / 4 轮')
    const next = page.getByTitle('下一轮', { exact: true })
    await next.click()
    await expect(thread.getByText('问题 2', { exact: true })).toBeInViewport()
    const top = await thread.evaluate((el) => el.scrollTop)
    await thread.hover()
    await page.mouse.wheel(0, 380)
    await expect.poll(() => thread.evaluate((el) => el.scrollTop)).toBeGreaterThan(top + 250)
    await expect(page.locator('.chat-turn-label')).toContainText('第 2 / 4 轮')
    for (const turn of [3, 4]) {
      await next.click()
      await expect(thread.getByText(`问题 ${turn}`, { exact: true })).toBeInViewport({ ratio: 0.98 })
      await expect(page.locator('.chat-turn-label')).toContainText(`第 ${turn} / 4 轮`)
    }
    await page.getByTitle('上一轮', { exact: true }).click()
    await expect(thread.getByText('问题 3', { exact: true })).toBeInViewport({ ratio: 0.98 })
    await expect(page.locator('.chat-turn-label')).toContainText('第 3 / 4 轮')
    if (tail === 'long') {
      await page.locator('.scroll-bottom').click()
      await expect(thread.locator('.caret')).toBeInViewport()
      await expectThreadBottom(page)
    }
    expect(errors).toEqual([])
  })
}

// 刚追加的回复还在跟随到底部，滚动事件会收起已经弹出的右键菜单。
async function waitForThreadToSettle(page: Page) {
  await expect.poll(() => page.locator('.thread-virtual').evaluate(async el => {
    const top = el.scrollTop
    for (let frame = 0; frame < 5; frame++) {
      await new Promise(requestAnimationFrame)
      if (el.scrollTop !== top || Math.abs(el.scrollHeight - el.clientHeight - top) > 1) return false
    }
    return true
  })).toBe(true)
}

async function expectMermaid(scope: Locator, label: string) {
  const image = scope.getByRole('img', { name: 'Mermaid 图表' })
  await expect(image).toBeVisible()
  await image.evaluate(node => (node as HTMLImageElement).decode())
  const source = await image.getAttribute('src')
  expect(source).toMatch(/^data:image\/svg\+xml/)
  expect(decodeURIComponent(source!)).toContain(label)
}

async function expectFittedMermaid(page: Page, inline: Locator) {
  const preview = page.locator('.mermaid-preview .ant-image-preview-img')
  await expect(preview).toBeVisible()
  await expect(page.locator('.mermaid-preview .ant-image-preview')).not.toHaveClass(/ant-zoom-/)
  await preview.evaluate((el: HTMLImageElement) => el.decode())
  expect(await preview.getAttribute('src')).toBe(await inline.getAttribute('src'))
  await expect(preview).toBeInViewport({ ratio: 0.999 })
  const bounds = await preview.boundingBox()
  const toolbar = await page.getByRole('button', { name: '适应窗口' }).boundingBox()
  if (!bounds || !toolbar) throw new Error('Mermaid preview is missing its image or toolbar')
  expect(bounds.y + bounds.height).toBeLessThan(toolbar.y)
  const ratio = await inline.evaluate(el => el.clientWidth / el.clientHeight)
  expect(bounds.width / bounds.height).toBeCloseTo(ratio, 1)
  return preview
}

test('Mermaid fits chat width and opens a zoomable, draggable preview', async ({ page }) => {
  await openApp(page, { width: 1100, height: 780 })
  const sequence = `sequenceDiagram
    actor U as 用户
    participant F as 飞书
    participant C as 主控中心
    participant S as 定时任务
    participant B as 代码审查 Bot
    participant A as Agent Runtime
    participant DB as SQLite
    participant N as 通知中心
    U->>F: 创建每日代码检查
    F->>C: 经过身份校验的请求
    C->>S: 创建任务
    S->>DB: 保存调度规则`
  await page.evaluate(code => {
    let copied = ''
    Object.defineProperty(navigator, 'clipboard', { value: {
      writeText: async (text: string) => { copied = text }, readText: async () => copied,
    } })
    window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', replace: true,
      content: ['`mermaid`', '```mermaid', code, '```', '```js', 'const x = 1', '```'].join('\n') })
  }, sequence)
  const body = page.locator('.thread-virtual .md-body').filter({ has: page.locator('code.language-js') })
  await expectMermaid(body, '保存调度规则')
  const inline = body.locator('.mermaid-diagram img')
  expect(await body.locator('.mermaid-diagram').evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  expect(await inline.evaluate(el => el.clientWidth < Number(el.getAttribute('width')))).toBe(true)
  await expect(body.locator('p code')).toHaveText('mermaid')
  await expect(body.locator('code.language-js .hljs-keyword')).toHaveText('const')
  const block = body.locator('.code-block').filter({ has: page.locator('.mermaid-diagram') })
  await block.getByRole('button', { name: '复制' }).click()
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(sequence)

  await block.getByRole('button', { name: '查看大图' }).click()
  const preview = await expectFittedMermaid(page, inline)
  const geometry = () => preview.evaluate(el => {
    const rect = el.getBoundingClientRect()
    return { width: Math.round(rect.width), center: Math.round(rect.x + rect.width / 2) }
  })
  const initial = await geometry()
  expect(initial.width).toBeGreaterThan(await inline.evaluate(el => el.clientWidth))
  expect(initial.center).toBe(550)
  await page.getByRole('button', { name: '放大', exact: true }).click()
  await expect.poll(async () => (await geometry()).width).toBeGreaterThan(1100)
  await page.mouse.move(550, 390)
  await page.mouse.down()
  await page.mouse.move(620, 390, { steps: 5 })
  await page.mouse.up()
  await expect.poll(async () => (await geometry()).center).toBe(620)
  await page.getByRole('button', { name: '适应窗口' }).click()
  await expect.poll(geometry).toEqual(initial)
  await preview.hover()
  await page.mouse.wheel(0, -100)
  await expect.poll(async () => (await geometry()).width).toBeGreaterThan(1100)
  await page.keyboard.press('Escape')
  await expect(preview).toHaveCount(0)
  await expect(block.getByRole('button', { name: '查看大图' })).toBeFocused()
  await inline.click()
  await expectFittedMermaid(page, inline)
  expect(await geometry()).toEqual(initial)
  await page.locator('.mermaid-preview .ant-image-preview-close').click()
  await expect(preview).toBeHidden()
  await expect(block.locator('.mermaid-diagram .ant-image')).toBeFocused()
})

test('Mermaid preserves invalid source and renders it once the stream completes', async ({ page }) => {
  await openApp(page, { width: 1280, height: 800 }, 'web')
  const partial = 'flowchart LR\nA[开始] --> B[结束'
  await page.evaluate(code => window.__e2eEmit('agent:delta', {
    sessionId: 'e2e-session', replace: true, content: '```Mermaid\n' + code,
  }), partial)
  const thread = page.locator('.thread-virtual')
  await expect(thread.getByRole('alert')).toContainText('Mermaid 图表渲染失败')
  await expect(thread.locator('code.language-mermaid')).toHaveText(partial)
  await expect(thread.getByRole('button', { name: '查看大图' })).toHaveCount(0)
  await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', content: ']\n```' }))
  await expectMermaid(thread, '结束')
  await expect(thread.getByRole('alert')).toHaveCount(0)
})

test('Markdown file reading mode renders Mermaid without changing source mode', async ({ page }) => {
  await openApp(page)
  await page.evaluate(() => {
    const steps = Array.from({ length: 12 }, (_, i) => `A${i}[检查${i}]`).join(' --> ')
    const content = '```mermaid\nflowchart TD\n' + steps + ' --> B[通过]\n```\n\n```txt\n普通代码\n```'
    window.__e2eHandlers.ReadWorkspaceFile = async (_, path) => ({ path, content, binary: false, size: content.length })
    window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', replace: true, content: '[流程图](README.md)' })
  })
  await page.locator('.thread-virtual').getByText('流程图', { exact: true }).click()
  const dialog = page.getByRole('dialog')
  await expectMermaid(dialog, '通过')
  await expect(dialog.locator('pre > code.language-txt')).toHaveText('普通代码')
  const inline = dialog.locator('.mermaid-diagram img')
  expect(await inline.evaluate(el => el.clientHeight > innerHeight)).toBe(true)
  await dialog.getByRole('button', { name: '查看大图' }).click()
  const preview = await expectFittedMermaid(page, inline)
  await page.setViewportSize({ width: 1000, height: 550 })
  await expect(preview).toBeInViewport({ ratio: 0.999 })
  await page.getByRole('button', { name: '放大', exact: true }).click()
  await expect.poll(() => preview.evaluate(el => el.getBoundingClientRect().height)).toBeGreaterThan(550)
  await page.getByRole('button', { name: '缩小', exact: true }).click()
  await expect(preview).toBeInViewport({ ratio: 0.999 })
  await page.keyboard.press('Escape')
  await expect(preview).toHaveCount(0)
  await expect(dialog.locator('.preview-markdown')).toBeVisible()
  await dialog.getByRole('button', { name: '源码' }).click()
  await expect(dialog.locator('.preview-code')).toContainText('```mermaid')
  await expect(dialog.locator('.mermaid-diagram')).toHaveCount(0)
  await dialog.getByRole('button', { name: '阅读' }).click()
  await expectMermaid(dialog, '检查')
})

for (const transport of ['wails', 'web'] as const) {
  test(`Markdown directories use open directory and files still preview (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', (err) => errors.push(err.message))
    await openApp(page, { width: 1440, height: 780 }, transport)
    await page.evaluate(() => window.__e2eEmit('agent:delta', {
      sessionId: 'e2e-session', replace: true,
      content: '[源码目录](file:///workspace/src) [说明文件](README.md#L1) [失效链接](missing)',
    }))
    const links = page.locator('.thread-virtual .md-body')
    const calls = (method: string) => page.evaluate((name) => window.__e2eCalls.filter((c) => c.method === name).map((c) => c.args), method)
    const directory = links.getByText('源码目录', { exact: true })
    await directory.click()
    if (transport === 'wails') {
      await expect.poll(() => calls('RevealWorkspace')).toEqual([['e2e-session', '/workspace/src']])
      await waitForThreadToSettle(page)
      await directory.click({ button: 'right' })
      await page.getByText('打开目录', { exact: true }).click()
      await expect.poll(() => calls('RevealWorkspace')).toEqual([['e2e-session', '/workspace/src'], ['e2e-session', '/workspace/src']])
    } else {
      await expect(page.getByText('目录仅支持在桌面端打开')).toBeVisible()
      expect(await calls('RevealWorkspace')).toEqual([])
    }
    await links.getByText('失效链接', { exact: true }).click()
    await expect(page.getByText('引用的文件或目录不存在或不可访问')).toBeVisible()
    expect(await calls('ReadWorkspaceFile')).toEqual([])
    expect(await calls('ReadWorkspaceBinary')).toEqual([])
    await links.getByText('说明文件', { exact: true }).click()
    await expect(page.getByRole('dialog')).toContainText('会话文件初始内容')
    await expect(page.locator('.preview-code-line.focused')).toContainText('会话文件初始内容')
    expect(await calls('ReadWorkspaceFile')).toEqual([['e2e-session', 'README.md']])
    expect(errors).toEqual([])
  })
}

for (const transport of ['wails', 'web'] as const) {
  test(`Markdown package links use the file context menu action only on desktop (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1440, height: 780 }, transport)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      api.WorkspacePathInfo = async () => ({ exists: true, isDir: false, size: 200 * 1024 * 1024 + 1 })
      api.ReadWorkspaceFile = async (_, path) => ({ path, size: 120, content: '', binary: true })
      window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', replace: true,
        content: '[安装包](file:///workspace/Lathe%20arm64.DMG) [压缩包](out/app.tar.gz) [大视频](movie.mp4) [可执行文件](out/lathe)' })
    })
    const reveal = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'RevealWorkspace').map(c => c.args))
    const link = (name: string) => page.locator('.md-path-link').filter({ hasText: name })
    const dmg = page.locator('.md-path-link').filter({ hasText: '安装包' })
    await dmg.click()
    if (transport === 'web') {
      await expect(page.getByRole('dialog')).toContainText('暂不支持预览')
      expect(await reveal()).toEqual([])
      return
    }
    const args = ['e2e-session', '/workspace/Lathe arm64.DMG']
    await expect.poll(reveal).toEqual([args])
    await waitForThreadToSettle(page)
    await dmg.click({ button: 'right' })
    await page.getByText('在系统中打开所在目录', { exact: true }).click()
    await expect.poll(reveal).toEqual([args, args])
    for (const name of ['压缩包', '大视频', '可执行文件']) await link(name).click()
    await expect.poll(reveal).toEqual([args, args, ['e2e-session', 'out/app.tar.gz'], ['e2e-session', 'movie.mp4'], ['e2e-session', 'out/lathe']])
    await expect(page.getByRole('dialog')).toHaveCount(0)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('ReadWorkspace')).map(c => c.args))).toEqual([['e2e-session', 'out/lathe']])
  })
}

async function expectPreviewImage(container: Locator) {
  const image = container.locator('img.preview-image')
  await expect(container.locator('.preview-actions')).toContainText('972 × 652')
  await expect(image).toBeInViewport({ ratio: 0.99 })
  await expect(container.locator('.preview-actions button')).toBeInViewport({ ratio: 0.99 })
  await expect.poll(() => image.evaluate(async (node: HTMLImageElement) => {
    await node.decode()
    const rect = node.getBoundingClientRect()
    const canvas = node.closest('.preview-canvas')!.getBoundingClientRect()
    return rect.width > 100 && rect.height > 60 && rect.left >= canvas.left && rect.top >= canvas.top &&
      rect.right <= canvas.right && rect.bottom <= canvas.bottom && document.documentElement.scrollWidth <= innerWidth
  })).toBe(true)
}

test('closing an image preview restores the thumbnail instead of outlining the running thread', async ({ page }) => {
  // 两个缩略图都在可见区内，避免自动点击时的滚动干扰对焦点恢复的检查。
  await page.setViewportSize({ width: 1280, height: 960 })
  await page.goto('/e2e/app.html?fourTurns=1')
  await expect(page.locator('.msg-assistant')).toHaveCount(4)
  await page.evaluate(() => {
    const sessionId = 'e2e-session'
    const dataUrl = document.createElement('canvas').toDataURL('image/png')
    window.__e2eHandlers.ReadAttachment = async () => dataUrl
    window.__e2eHandlers.ReadWorkspaceBinary = async (_, path) => ({ path, dataUrl, mimeType: 'image/png', truncated: false })
    window.__e2eEmit('agent:user', {
      sessionId, seq: 9, messageId: 'picture', content: '图片',
      attachments: [{ id: 'img', name: 'shot.png', path: 'attachments/shot.png', mimeType: 'image/png', bytes: 80 }],
    })
    window.__e2eEmit('agent:queued', { sessionId, running: true, activeUserSeq: 9, pending: 0, queueRevision: 1 })
    window.__e2eEmit('agent:delta', { sessionId, userSeq: 9, content: '![截图](screen.png)\n\n第五轮回复' })
  })
  const thread = page.locator('.thread-virtual')
  const preview = page.locator('.ant-image-preview-img:visible')
  await expect(page.locator('.thread-virtual + .thread-inner')).toContainText('正在生成')
  await expect(thread.locator('.md-media-image')).toBeVisible()
  await waitForThreadToSettle(page)
  for (const selector of ['.msg-attachments .ant-image', '.md-media-image-frame .ant-image']) {
    const thumbnail = thread.locator(selector)
    await expect(thumbnail).toBeInViewport({ ratio: 0.999 })
    for (const action of ['click', 'Enter', 'Space']) {
      const top = await thread.evaluate(el => el.scrollTop)
      if (action === 'click') await thumbnail.click()
      else await page.keyboard.press(action)
      await expect(preview).toBeVisible()
      await expect(page.locator('.ant-image-preview:visible')).not.toHaveClass(/ant-zoom-/)
      if (action === 'Enter') await page.locator('.ant-image-preview-close:visible').click()
      else await page.keyboard.press('Escape')
      await expect(preview).toHaveCount(0)
      await expect(thumbnail).toBeFocused()
      await expect(thread).toHaveCSS('outline-style', 'none')
      expect(await thread.evaluate(el => el.scrollTop)).toBe(top)
    }
  }
  await thread.focus()
  const bottom = await thread.evaluate(el => el.scrollTop)
  await page.keyboard.press('PageUp')
  await expect.poll(() => thread.evaluate(el => el.scrollTop)).toBeLessThan(bottom)
  await page.keyboard.press('End')
  await expect.poll(() => thread.evaluate(el => el.scrollTop)).toBe(bottom)
})

for (const transport of ['wails', 'web'] as const) {
  test(`chat image preview follows the mouse on drag and reversal before and after zoom (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1200, height: 800 }, transport)
    await page.evaluate(() => {
      const canvas = document.createElement('canvas')
      canvas.width = 1600
      canvas.height = 1000
      canvas.getContext('2d')!.fillRect(0, 0, canvas.width, canvas.height)
      const dataUrl = canvas.toDataURL()
      window.__e2eHandlers.ReadWorkspaceBinary = async (_, path) => ({ path, dataUrl, mimeType: 'image/png', truncated: false })
      window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', replace: true, content: '![终端截图](terminal.png)' })
    })
    await page.locator('.md-media-image-frame').click()
    const image = page.locator('img.ant-image-preview-img')
    await image.evaluate((el: HTMLImageElement) => el.decode())
    await expect(page.locator('.ant-image-preview')).not.toHaveClass(/ant-zoom-/)
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'ReadWorkspaceBinary')?.args))
      .toEqual(['e2e-session', 'terminal.png'])
    const center = () => image.evaluate(async el => {
      // rc-image 在下一帧更新位置。再给 React 一帧提交，不能轮询到缓动结束才检查。
      await new Promise(requestAnimationFrame)
      await new Promise(requestAnimationFrame)
      const box = el.getBoundingClientRect()
      return [Math.round(box.x + box.width / 2), Math.round(box.y + box.height / 2)]
    })
    for (const zoomed of [false, true]) {
      if (zoomed) {
        await image.dblclick()
        await expect.poll(() => image.evaluate(el => el.getBoundingClientRect().width)).toBeGreaterThan(1200)
      }
      await image.hover()
      await page.mouse.down()
      await expect(image).toHaveCSS('transition-duration', '0s')
      await page.mouse.move(720, 460, { steps: 6 })
      expect(await center()).toEqual([720, 460])
      await page.mouse.move(552, 384, { steps: 6 })
      expect(await center()).toEqual([552, 384])
      await page.mouse.up()
      await expect(image).not.toHaveCSS('transition-duration', '0s')
      if (!zoomed) await expect.poll(center).toEqual([600, 400])
    }
    await page.locator('.ant-image-preview-close').click()
    await expect(image).toBeHidden()
  })

  test(`chat links open large images directly and file preview fits the canvas (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openApp(page, { width: 1044, height: 613 }, transport)
    const dataUrl = await page.evaluate(() => {
      const canvas = document.createElement('canvas')
      canvas.width = 972
      canvas.height = 652
      const context = canvas.getContext('2d')!
      context.fillStyle = '#f09a17'
      context.fillRect(0, 0, 972, 652)
      context.fillStyle = '#009bd3'
      context.fillRect(72, 72, 828, 508)
      const dataUrl = canvas.toDataURL('image/png')
      const api = window.__e2eHandlers
      api.WorkspacePathInfo = async () => ({ exists: true, isDir: false, size: 16000 })
      api.ReadWorkspaceBinary = async (_, path) => ({ path, size: 16000, mimeType: 'image/png', truncated: false, dataUrl })
      const file = { path: '/workspace/photo.png', name: 'photo.png', isDir: false, size: 16000, modTime: Date.now() }
      api.FileSystemList = async () => ({ path: '/workspace', parent: '', entries: [file], truncated: false })
      api.FileSystemPreview = async () => ({ ...file, mimeType: 'image/png', truncated: false, dataUrl })
      window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', replace: true, content: '[布局回归图片](preview/layout.png)' })
      return dataUrl
    })
    await page.locator('.md-path-link').filter({ hasText: '布局回归图片' }).click()
    const dialog = page.getByRole('dialog')
    const large = page.locator('.ant-image-preview-img')
    await expect(large).toBeVisible()
    await expect(dialog).toHaveCount(1)
    await expect(page.locator('.ant-modal')).toHaveCount(0)
    await large.evaluate(async (node: HTMLImageElement) => node.decode())
    expect(await large.getAttribute('src')).toBe(dataUrl)
    for (const size of [{ width: 844, height: 390 }, { width: 390, height: 844 }]) {
      await page.setViewportSize(size)
      await expect(large).toBeInViewport({ ratio: 0.99 })
    }
    await page.locator('.ant-image-preview-close').click()
    await expect(large).toBeHidden()
    await page.locator('.md-path-link').filter({ hasText: '布局回归图片' }).click()
    await expect(large).toBeVisible()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ReadWorkspaceBinary').map(c => c.args)))
      .toEqual([['e2e-session', 'preview/layout.png']])
    await page.locator('.ant-image-preview-close').click()
    await expect(large).toBeHidden()

    await page.locator('.composer input[type=file]').setInputFiles({
      name: 'draft.png', mimeType: 'image/png', buffer: Buffer.from(dataUrl.split(',')[1], 'base64'),
    })
    await page.getByRole('button', { name: '预览 draft.png' }).click()
    await expectPreviewImage(dialog)
    await dialog.locator('.ant-modal-close').click()
    await expect(dialog).toBeHidden()
    await page.setViewportSize({ width: 1440, height: 650 })
    await page.locator('.chat-head-actions .composer-icon-btn').first().click()
    await page.locator('.files-row').filter({ hasText: 'image.png' }).click()
    await expectPreviewImage(page.locator('.files-view'))
    await page.locator('.ant-drawer-close').click()
    await page.getByRole('button', { name: '文件', exact: true }).click()
    await page.locator('tr[data-row-key="/workspace/photo.png"]').dblclick()
    await expectPreviewImage(page.locator('.filesystem-preview'))
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'FileSystemPreview').map(c => c.args)))
      .toEqual([['/workspace/photo.png']])
    expect(errors).toEqual([])
  })
}

test('a late binary result cannot reveal a file after another link has been opened', async ({ page }) => {
  await openApp(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    api.WorkspacePathInfo = async () => ({ exists: true, isDir: false, size: 128 })
    api.ReadWorkspaceFile = async () => {
      await new Promise(resolve => window.addEventListener('release-binary', resolve, { once: true }))
      return { binary: true, size: 128, content: '', path: 'slow.dat' }
    }
    api.ReadWorkspaceBinary = async () => ({ path: 'photo.svg', size: 128, mimeType: 'image/svg+xml', truncated: false,
      dataUrl: 'data:image/svg+xml;base64,' + btoa('<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>') })
    window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', replace: true, content: '[慢文件](slow.dat) [图示](photo.svg)' })
  })
  await page.locator('.md-path-link').filter({ hasText: '慢文件' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.some(c => c.method === 'ReadWorkspaceFile'))).toBe(true)
  await page.locator('.md-path-link').filter({ hasText: '图示' }).click()
  await expect(page.locator('.ant-image-preview-img')).toBeVisible()
  await page.evaluate(() => window.dispatchEvent(new Event('release-binary')))
  await expect(page.locator('.ant-image-preview-img')).toHaveAttribute('src', /^data:image\/svg/)
  await expect(page.locator('.ant-modal')).toHaveCount(0)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['ReadWorkspaceBinary', 'RevealWorkspace'].includes(c.method)))).toEqual([
    { method: 'ReadWorkspaceBinary', args: ['e2e-session', 'photo.svg'] },
  ])
})

test('sending resumes follow but later receipts, reasoning, tools and completion respect reading history', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(err.message))
  await openApp(page, { width: 1440, height: 720 })
  const thread = page.locator('.thread-virtual')
  const readHistory = async () => {
    await scrollToHistoryStart(page)
    await expect(page.locator('.scroll-bottom')).toBeVisible()
  }
  await readHistory()
  const input = page.locator('.composer textarea')
  await input.fill('查看最新进展')
  await input.press('Enter')
  await expectThreadBottom(page)
  await readHistory()
  await page.evaluate(() => {
    const other = { sessionId: 'other-session', userSeq: 2001 }
    window.__e2eEmit('agent:delta', { ...other, content: '其他会话的回复', reasoning: '其他推理' })
    window.__e2eEmit('agent:tool', { ...other, toolName: 'read', index: 0, status: 'running' })
    window.__e2eEmit('agent:done', { ...other, messageId: 'other-reply' })
  })
  await expect(thread.getByRole('button', { name: '加载更早消息' })).toBeInViewport()
  await expect(page.locator('.scroll-bottom')).toBeVisible()
  await page.evaluate(() => {
    const localId = window.__e2eCalls.find((c) => c.method === 'SendTrackedMessage')?.args[3]
    window.__e2eEmit('agent:user', { sessionId: 'e2e-session', messageId: 'new-user', seq: 2001, localId })
  })
  const back = page.locator('.scroll-bottom')
  await expect(back).toHaveText('有新内容')
  const expectReading = async () => {
    await expect(thread.getByRole('button', { name: '加载更早消息' })).toBeInViewport()
    expect(await thread.evaluate((el) => el.scrollTop)).toBeLessThanOrEqual(1)
    await expect(back).toBeVisible()
  }
  await expectReading()
  const tool = { toolName: 'glob', index: 0, callId: 'glob-current' }
  const events = [
    { name: 'agent:delta', payload: { reasoning: '思路' }, marker: '.reasoning-toggle' },
    { name: 'agent:delta', payload: { reasoning: '继续推理' }, marker: '.reasoning-toggle' },
    { name: 'agent:tool', payload: { ...tool, status: 'running' }, marker: '.tool-group-head' },
    { name: 'agent:tool', payload: { ...tool, status: 'ok' }, marker: '.tool-group-head' },
    { name: 'agent:delta', payload: { content: '最新答复', replace: true }, marker: '.md-body' },
    { name: 'agent:done', payload: { messageId: 'finished', seq: 2002 }, marker: '.turn-status' },
  ]
  for (const { name, payload, marker } of events) {
    await page.evaluate(({ name, payload }) => {
      window.__e2eEmit(name, { sessionId: 'e2e-session', userSeq: 2001, ...payload })
    }, { name, payload })
    await expect(thread.locator(`.msg-assistant[data-turn="101"] ${marker}`)).toBeAttached()
    await expectReading()
  }
  await back.click()
  await expectThreadBottom(page)
  await expect(thread.getByText('查看最新进展', { exact: true })).toBeInViewport()
  await expect(thread.getByText('最新答复', { exact: true })).toBeInViewport()
  expect(errors).toEqual([])
})

for (const transport of ['wails', 'web'] as const) {
  test(`web search follows the session and is sent after switching back (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', (err) => errors.push(err.message))
    await page.setViewportSize({ width: 1440, height: 780 })
    await page.goto(`/e2e/app.html?switchSessions&webSearch&transport=${transport}`)
    const toggle = page.getByRole('button', { name: '联网搜索', exact: true })
    const select = async (title: string, expected: boolean) => {
      await page.locator('.session-row-title').filter({ hasText: title }).click()
      await expect(toggle).toHaveAttribute('aria-pressed', String(expected))
    }
    await expect(toggle).toHaveAttribute('aria-pressed', 'false')
    await toggle.click()
    await expect(toggle).toHaveAttribute('aria-pressed', 'true')
    await toggle.hover()
    await expect(page.getByRole('tooltip')).toHaveText('关闭联网搜索。由模型按需调用，可能额外计费。')
    await select('另一段长对话', false)
    await select('E2E 会话', true)
    const input = page.locator('.composer textarea')
    await input.fill('查一下最新版本')
    await input.press('Enter')
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find((c) => c.method === 'SendTrackedMessageWithOptions')?.args))
      .toEqual(['e2e-session', '查一下最新版本', '', expect.any(String), expect.anything(), { webSearch: true }])
    await toggle.click()
    await expect(toggle).toHaveAttribute('aria-pressed', 'false')
    await select('另一段长对话', false)
    await select('E2E 会话', false)
    expect(await page.evaluate(() => window.__e2eCalls.filter((c) => c.method === 'SetSessionWebSearch').map((c) => c.args)))
      .toEqual([['e2e-session', true], ['e2e-session', false]])
    expect(errors).toEqual([])
  })
}

test('a failed web search save restores the previous setting', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(err.message))
  await page.setViewportSize({ width: 1440, height: 780 })
  await page.goto('/e2e/app.html?webSearch&failSearchSave')
  const toggle = page.getByRole('button', { name: '联网搜索', exact: true })
  await toggle.click()
  await expect(page.getByText('保存联网搜索设置失败：无法写入会话')).toBeVisible()
  await expect(toggle).toHaveAttribute('aria-pressed', 'false')
  await expect(toggle).toBeEnabled()
  expect(errors).toEqual([])
})

async function scrollUpBeforeSwitch(page: Page) {
  const thread = page.locator('.thread-virtual')
  await expectThreadBottom(page)
  // 首次测量时末条消息可能已经可见。用真实滚轮上翻，确认已离开底部后再切换。
  await thread.hover()
  await page.mouse.wheel(0, -480)
  await expect.poll(() => thread.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeGreaterThan(100)
  await expect(page.locator('.scroll-bottom')).toBeVisible()
}

// 分页加载后高度补偿也会触发 scroll。没有主动输入时，末行和操作栏都应保持可见。
for (const transport of ['wails', 'web'] as const) {
  test(`late virtual scroll correction keeps the final answer in view (${transport})`, async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 860 })
    await page.goto(`/e2e/app.html?switchSessions&unevenHistory&transport=${transport}`)
    await expectThreadBottom(page)
    const thread = page.locator('.thread-virtual')
    const tail = thread.locator('.msg-assistant[data-turn="18"]')
    for (let pass = 0; pass < 2; pass++) {
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      await expect(tail.locator('.msg-actions')).toBeInViewport()
      const gap = await thread.evaluate(async (el) => {
        for (let i = 0; i < 5; i++) await new Promise(requestAnimationFrame)
        // 模拟虚拟列表在初次定位后补偿位置，总高度保持不变。
        el.scrollBy(0, -Math.min(3278, el.scrollTop / 2))
        return el.scrollHeight - el.scrollTop - el.clientHeight
      })
      expect(gap).toBeGreaterThan(100)
      await expect(tail.getByText('末行 18', { exact: true })).toBeInViewport()
      await expect(tail.locator('.msg-actions')).toBeInViewport()
      await expectThreadBottom(page)
      await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
      await expect(thread.locator('.msg-assistant[data-turn="100"] .msg-actions')).toBeInViewport()
    }
  })
}

test('a wheel delivered after reaching the top still pauses follow during reflow', async ({ page }) => {
  await openApp(page, { width: 1215, height: 825 })
  const thread = page.locator('.thread-virtual')
  await expectThreadBottom(page)
  await thread.evaluate((el) => {
    // 浏览器先滚动，随后分发 wheel；两者之间尾部内容增长，旧的高度判断已失效。
    el.scrollTop = 0
    const tail = el.querySelector<HTMLElement>('.msg-assistant[data-turn="100"]')!
    tail.style.paddingBottom = '64px'
    el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -el.scrollHeight }))
  })
  const back = page.locator('.scroll-bottom')
  await expect(back).toBeVisible()
  const header = thread.getByRole('button', { name: '加载更早消息' })
  await expect(header).toBeInViewport()
  await page.evaluate(() => window.__e2eEmit('agent:delta', {
    sessionId: 'e2e-session', replace: true, content: '继续输出\n\n'.repeat(60) + '输出末尾',
  }))
  await expect(back).toHaveText('有新内容')
  await expect(header).toBeInViewport()
  await back.click()
  await expect(thread.getByText('输出末尾', { exact: true })).toBeInViewport()
  await expectThreadBottom(page)
})

test('opening waits for delayed history and merges live output before showing the latest reply', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 892 })
  await page.goto('/e2e/app.html?switchSessions&running&unevenHistory&holdHistory')
  await expectThreadBottom(page)
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.some(call =>
    call.method === 'ListMessagePage' && call.args[0] === 'second-session',
  ))).toBe(true)
  await page.evaluate(async () => {
    window.__e2eEmit('agent:delta', {
      sessionId: 'second-session', userSeq: 35, replace: true, content: '历史返回前收到的段落',
    })
    // 保持请求挂起，给实时事件一次实际渲染机会。
    await new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve())))
  })
  await expect(page.locator('.thread')).toContainText('正在加载')
  const thread = page.locator('.thread-virtual')
  await expect(thread).toHaveCount(0)
  await page.evaluate(() => window.dispatchEvent(new Event('release-history')))
  const last = thread.locator('.msg-assistant[data-turn="18"]')
  await expect(last).toHaveCount(1)
  await expect(last).toContainText('末行 18')
  await expect(last.getByText('历史返回前收到的段落', { exact: true })).toBeInViewport()
  await expect(last.locator('.caret')).toBeInViewport()
  await expectThreadBottom(page)
})

test('session opening ignores transient height changes while restoring a running turn', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 892 })
  await page.goto('/e2e/app.html?switchSessions&running&unevenHistory')
  const thread = page.locator('.thread-virtual')
  await expectThreadBottom(page)
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  const last = thread.locator('.msg-assistant[data-turn="18"]')
  await expect(last.locator('.caret')).toBeInViewport()
  // 模拟测量期间同一帧内的高度收缩与恢复：scrollTop 被浏览器截断，
  // 但 ResizeObserver 看到的最终高度与开始时相同。全程没有滚动输入。
  const shift = await last.evaluate((reply) => {
    const el = reply.closest<HTMLElement>('.thread-virtual')!
    const start = el.scrollTop
    reply.style.display = 'none'
    const clamped = el.scrollTop
    reply.style.removeProperty('display')
    return { shift: start - clamped, gap: el.scrollHeight - el.clientHeight - el.scrollTop }
  })
  expect(shift.shift).toBeGreaterThan(100)
  expect(shift.gap).toBeGreaterThan(100)
  await expectThreadBottom(page)
  await expect(thread.getByText('末行 18', { exact: true })).toBeInViewport()
  await expect(page.locator('.chat-turn-label')).toHaveText('第 18 / 18 轮')
  await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'second-session', content: '\n\n切换后继续生成' }))
  await expect(thread.getByText('切换后继续生成', { exact: true })).toBeInViewport()
  await expectThreadBottom(page)
})

for (const [transport, history, turn] of [['wails', 'shortTail', 18], ['web', 'fullPage', 50]] as const) {
  test(`first small upward wheel after switching keeps the reading position (${transport}, ${history})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width: 1280, height: 892 })
    await page.goto(`/e2e/app.html?switchSessions&running&unevenHistory&${history}&transport=${transport}`)
    const thread = page.locator('.thread-virtual')
    await expectThreadBottom(page)
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const marker = thread.getByText(`末行 ${turn}`, { exact: true })
    await expect(thread.locator('.caret')).toBeInViewport()
    await expectThreadBottom(page)
    await expect(marker).toBeInViewport()
    await thread.hover({ position: { x: 12, y: 200 } })
    // 比较同一条消息在视口内的位置。虚拟行高度变化会改变 scrollTop，最终值也可能掩盖中途跳屏。
    const position = () => marker.evaluate(node => node.getBoundingClientRect().top - node.closest('.thread-virtual')!.getBoundingClientRect().top)
    const start = await position()
    const trace = await marker.evaluateHandle(node => {
      const viewport = node.closest('.thread-virtual')!
      const samples = new Promise<number[]>(resolve => {
        const positions: number[] = []
        const sample = () => {
          positions.push(node.getBoundingClientRect().top - viewport.getBoundingClientRect().top)
          if (positions.length < 15) requestAnimationFrame(sample)
          else resolve(positions)
        }
        viewport.addEventListener('wheel', () => requestAnimationFrame(sample), { once: true })
      })
      return { samples }
    })
    await page.mouse.wheel(0, -64)
    const samples = await trace.evaluate(({ samples }) => samples)
    await trace.dispose()
    const offsets = samples.map(y => y - start)
    expect(Math.min(...offsets)).toBeGreaterThanOrEqual(-2)
    expect(Math.max(...offsets)).toBeLessThanOrEqual(66)
    expect(Math.abs(offsets.at(-1)! - 64)).toBeLessThanOrEqual(2)
    await expect(thread.getByText('加载更早消息', { exact: true })).not.toBeInViewport()
    await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'second-session', content: '\n\n继续回复' }))
    await expect(thread.getByText('继续回复', { exact: true })).toBeAttached()
    expect(Math.abs(await position() - start - 64)).toBeLessThanOrEqual(2)
    await page.locator('.scroll-bottom').click()
    await expectThreadBottom(page)
    expect(errors).toEqual([])
  })
}

for (const transport of ['wails', 'web'] as const) {
  test(`repeated wheel reversals keep the same paragraph under the pointer (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width: 1280, height: 892 })
    await page.goto(`/e2e/app.html?switchSessions&running&unevenHistory&fullPage&transport=${transport}`)
    const thread = page.locator('.thread-virtual')
    await expectThreadBottom(page)
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await expect(thread.locator('.caret')).toBeInViewport()
    await expectThreadBottom(page)
    await thread.hover({ position: { x: 12, y: 220 } })
    // 连续跨过未测量的长回复，再沿原路返回。按帧检查段落，不能让相反的两次跳动抵消。
    for (const delta of [-220, -220, -220, 220, -220, 220, -220, 220, 220, 220]) {
      const trace = await thread.evaluateHandle(el => {
        const top = el.getBoundingClientRect().top
        const marker = Array.from(el.querySelectorAll('.md-body p')).find(node => {
          const y = node.getBoundingClientRect().top - top
          return y >= 230 && y <= el.clientHeight - 230
        })!
        const start = marker.getBoundingClientRect().top
        const samples = new Promise<number[]>(resolve => {
          const offsets: number[] = []
          const sample = () => {
            offsets.push(start - marker.getBoundingClientRect().top)
            if (offsets.length < 8) requestAnimationFrame(sample)
            else resolve(offsets)
          }
          el.addEventListener('wheel', () => requestAnimationFrame(sample), { once: true })
        })
        return { samples }
      })
      await page.mouse.wheel(0, delta)
      const offsets = await trace.evaluate(({ samples }) => samples)
      await trace.dispose()
      const steps = offsets.map(offset => offset * Math.sign(delta))
      for (let i = 0; i < steps.length; i++) {
        expect(steps[i], `delta=${delta} offsets=${offsets}`).toBeGreaterThanOrEqual((steps[i - 1] ?? 0) - 2)
      }
      expect(Math.abs(offsets.at(-1)! - delta)).toBeLessThanOrEqual(2)
    }
    await expectThreadBottom(page)
    expect(errors).toEqual([])
  })
}

test('switching to an active session opens the end of its multi-screen live reply', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(err.message))
  await page.setViewportSize({ width: 1440, height: 720 })
  await page.goto('/e2e/app.html?switchSessions&running')
  const thread = page.locator('.thread-virtual')
  await expect(thread.getByText('回答 100。', { exact: false })).toBeInViewport()
  await scrollUpBeforeSwitch(page)
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect(thread.locator('.caret')).toBeInViewport()
  await expect(thread.getByText('第二个会话的最后一行', { exact: true })).toBeInViewport()
  await expectThreadBottom(page)
  await wheelThreadUp(page, 250)
  const back = page.locator('.scroll-bottom')
  await expect(back).toHaveText('回到底部')
  const line = thread.getByText('第二个会话的最后一行', { exact: true })
  const position = () => line.evaluate((node) => node.getBoundingClientRect().top)
  const before = await position()
  await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'second-session', content: '\n\n追加一段\n\n继续输出' }))
  await expect(thread.getByText('继续输出', { exact: true })).toBeAttached()
  await expect(back).toHaveText('有新内容')
  expect(Math.abs(await position() - before)).toBeLessThan(2)
  await page.evaluate(() => window.__e2eEmit('agent:done', { sessionId: 'second-session', messageId: 'finished' }))
  await expect(thread.locator('.caret')).toHaveCount(0)
  await expect(back).toBeVisible()
  expect(Math.abs(await position() - before)).toBeLessThan(2)
  await back.click()
  await expectThreadBottom(page)
  expect(errors).toEqual([])
})

test('finishing a long reply never scrolls backwards through the conversation', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(err.message))
  await page.setViewportSize({ width: 1260, height: 810 })
  await page.goto('/e2e/app.html?switchSessions&running')
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  const thread = page.locator('.thread-virtual')
  await expect(thread.locator('.caret')).toBeInViewport()
  await expectThreadBottom(page)
  await page.evaluate(() => window.__e2eEmit('agent:delta', {
    sessionId: 'second-session', content: '\n\n' + '- 继续\n'.repeat(24) + '\n已追加',
  }))
  await expect(thread.getByText('已追加', { exact: true })).toBeInViewport()
  await expectThreadBottom(page)
  // done 会一次性补齐打字机缓冲。只检查最终 scrollTop 会漏掉中间一帧退回数屏的跳动。
  const positions = await thread.evaluate(async (el) => {
    const samples = [el.scrollTop]
    const sessionId = 'second-session'
    window.__e2eEmit('agent:delta', { sessionId, content: '\n\n' + '补齐正文\n\n'.repeat(48) + '长回复结束' })
    window.__e2eEmit('agent:done', { sessionId, messageId: 'long-complete' })
    for (let i = 0; i < 12; i += 1) {
      await new Promise(requestAnimationFrame)
      samples.push(el.scrollTop)
    }
    return samples
  })
  await expect(thread.getByText('长回复结束', { exact: true })).toBeInViewport()
  await expectThreadBottom(page)
  for (let i = 1; i < positions.length; i += 1) {
    expect(positions[i], 'scrollTop: ' + positions.join(', ')).toBeGreaterThanOrEqual(positions[i - 1] - 4)
  }
  expect(errors).toEqual([])
})

test('switching sessions opens the end of the latest reply, including a multi-screen reply', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (error) => errors.push(error.message))
  await page.setViewportSize({ width: 1440, height: 720 })
  await page.goto('/e2e/app.html?switchSessions')
  const thread = page.locator('.thread-virtual')
  const firstReply = thread.getByText('回答 100。', { exact: false })
  await expect(firstReply).toBeInViewport()
  for (const title of ['另一段长对话', 'E2E 会话']) {
    await scrollUpBeforeSwitch(page)
    await page.locator('.session-row-title').filter({ hasText: title }).click()
    const lastLine = title === 'E2E 会话' ? firstReply : thread.getByText('第二个会话的最后一行', { exact: true })
    await expect(lastLine).toBeInViewport({ ratio: 1 })
    await expectThreadBottom(page)
  }
  await expect(thread.locator('.tool-group-preview-status')).toHaveText('已拒绝')
  // 切回后从分页历史重建，包含多条 assistant + tool 合并成的同一轮。
  for (const [turn, status] of [[100, '完成'], [99, '已转到下一轮'], [98, '已转到下一轮'], [97, '失败'], [96, '已停止']] as const) {
    await expect(thread.locator(`.msg-assistant[data-turn="${turn}"] .turn-status`)).toHaveText(status)
  }
  expect(errors).toEqual([])
})

test('failed turn with no assistant output stays on its own question across session changes', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (e) => errors.push(e.message))
  await page.setViewportSize({ width: 1440, height: 780 })
  await page.goto('/e2e/app.html?switchSessions&emptyTurn')
  const question = page.locator('.msg-user').filter({ hasText: '问题 100' })
  await expect(question.locator('.turn-status')).toHaveText('失败')
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect(page.getByText('第二个会话的最后一行', { exact: true })).toBeInViewport()
  await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
  await expect(question.locator('.msg-error')).toHaveText('首字前失败')
  await expect(page.locator('.msg-assistant[data-turn="100"]')).toHaveCount(0)
  await expect(page.locator('.msg-assistant[data-turn="99"] .turn-status')).toHaveText('已转到下一轮')
  expect(errors).toEqual([])
})

test('streaming follows reflow but waits for the reader to return to the bottom', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (error) => errors.push(error.message))
  await openApp(page, { width: 1640, height: 640 })
  const thread = page.locator('.thread-virtual')
  const back = page.locator('.scroll-bottom')
  const body = thread.locator('.msg-assistant:has(.caret) .md-body')
  const append = async (content: string, ending: string) => {
    await page.evaluate((content) => window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', content }), content)
    await expect(body).toContainText(ending)
  }

  await append('连续内容'.repeat(36) + '\n\n开始', '开始')
  await expectThreadBottom(page)
  // 两次增量之间窗口变窄，同一条回复重新换行，期间没有滚动输入。
  await page.waitForTimeout(250) // 模拟输出暂停，避开最后一次打字更新时的自动定位。
  const height = await body.evaluate((el) => el.clientHeight)
  await page.setViewportSize({ width: 1060, height: 640 })
  await expect.poll(() => body.evaluate((el) => el.clientHeight)).toBeGreaterThan(height)
  await expectThreadBottom(page)
  await append('\n\n换行后继续', '换行后继续')
  await expectThreadBottom(page)

  await wheelThreadUp(page, 180)
  await expect(back).toBeVisible()
  const readingTop = await thread.evaluate((el) => el.scrollTop)
  await append('\n\n第一行\n\n第二行\n\n第三行', '第三行')
  await expect(back).toHaveText('有新内容')
  expect(await thread.evaluate((el) => el.scrollTop)).toBeCloseTo(readingTop, 0)

  // 用户自行滚到底部也应恢复跟随。
  await page.mouse.wheel(0, 700)
  await expectThreadBottom(page)
  await append('\n\n恢复跟随', '恢复跟随')
  await expectThreadBottom(page)
  await page.evaluate(() => window.__e2eEmit('agent:done', { sessionId: 'e2e-session', messageId: 'finished' }))
  await expect(thread.locator('.caret')).toHaveCount(0)
  await expectThreadBottom(page)
  expect(errors).toEqual([])
})

for (const transport of ['wails', 'web'] as const) {
  test(`a pinned conversation tracks every new screen of streamed text (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1280, height: 760 }, transport)
    const thread = page.locator('.thread-virtual')
    await expectThreadBottom(page)
    const input = page.locator('.composer textarea')
    await input.fill('请分段回答')
    await input.press('Enter')
    await page.evaluate(() => {
      const localId = window.__e2eCalls.find(c => c.method === 'SendTrackedMessage')?.args[3]
      window.__e2eEmit('agent:user', { sessionId: 'e2e-session', messageId: 'stream-user', seq: 2001, localId })
    })
    await expect(thread.getByText('请分段回答', { exact: true })).toBeInViewport()
    const reply = thread.locator('.msg-assistant[data-turn="101"]')
    for (let i = 1; i <= 4; i++) {
      const marker = `本段结束 ${i}`
      // 在文字提交的当下读位置；只等最终可见会漏掉先露出一行、下一帧才追上的情况。
      const gaps = await thread.evaluate((el, marker) => new Promise<number[]>(resolve => {
        const gaps: number[] = []
        const observer = new MutationObserver(() => {
          const body = el.querySelector('.msg-assistant[data-turn="101"] .md-body')
          if (!body) return
          gaps.push(el.scrollHeight - el.clientHeight - el.scrollTop)
          if (body.textContent?.includes(marker)) {
            observer.disconnect()
            resolve(gaps)
          }
        })
        observer.observe(el, { childList: true, characterData: true, subtree: true })
        window.__e2eEmit('agent:delta', {
          sessionId: 'e2e-session', userSeq: 2001, content: '\n\n' + '模型回复正文\n\n'.repeat(18) + marker,
        })
      }), marker)
      expect(Math.max(...gaps), `正文增长时距底：${gaps.join(', ')}`).toBeLessThanOrEqual(2)
      await expect(reply.getByText(marker, { exact: true })).toBeInViewport({ ratio: 1 })
      await expect(reply.locator('.caret')).toBeInViewport()
      await expectThreadBottom(page)
    }
    await page.evaluate(() => window.__e2eEmit('agent:done', {
      sessionId: 'e2e-session', userSeq: 2001, messageId: 'stream-answer', seq: 2002,
    }))
    await expect(reply.locator('.msg-actions')).toBeInViewport()
    await expectThreadBottom(page)
  })
}

test('reaching the wheel target resumes follow even if the reply grows before scroll is delivered', async ({ page }) => {
  await openApp(page, { width: 1280, height: 760 })
  const thread = page.locator('.thread-virtual')
  await expectThreadBottom(page)
  await thread.hover()
  await page.mouse.wheel(0, -360)
  const gap = () => thread.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)
  await expect.poll(gap).toBeGreaterThan(300)
  // 同一帧：先滚动到目标位置，浏览器派发 scroll 前正文又长高。只滚一部分不能拉到底。
  for (const reachEnd of [false, true]) {
    const top = await thread.evaluate((el, reachEnd) => {
      const deltaY = reachEnd ? el.scrollHeight - el.clientHeight - el.scrollTop : 90
      el.dispatchEvent(new WheelEvent('wheel', { deltaY, bubbles: true }))
      el.scrollTop += deltaY
      const reply = el.querySelector<HTMLElement>('.msg-assistant[data-turn="100"]')!
      reply.style.paddingBottom = reachEnd ? '160px' : '80px'
      return el.scrollTop
    }, reachEnd)
    if (!reachEnd) {
      await expect(page.locator('.scroll-bottom')).toBeVisible()
      await expect.poll(gap).toBeGreaterThan(250)
      expect(await thread.evaluate(el => el.scrollTop)).toBeCloseTo(top, 0)
    }
  }
  await expectThreadBottom(page)
  await page.evaluate(() => window.__e2eEmit('agent:delta', {
    sessionId: 'e2e-session', content: '后续输出\n\n'.repeat(16) + '滚回后末行',
  }))
  await expect(thread.getByText('滚回后末行', { exact: true })).toBeInViewport()
  await expectThreadBottom(page)
})

test('a delayed wheel recognizes the previous bottom when the reply has already grown', async ({ page }) => {
  await openApp(page, { width: 1280, height: 860 })
  const thread = page.locator('.thread-virtual')
  await expectThreadBottom(page)
  await thread.hover()
  await page.mouse.wheel(0, -330)
  await expect(page.locator('.scroll-bottom')).toBeVisible()
  const gap = () => thread.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)
  await expect.poll(gap).toBeGreaterThan(300)
  // Chrome 可先合成滚动，再在主线程提交新正文，最后才派发 wheel 和 scroll。
  // 前一屏的底部在连续输出中也会更新，只滚到旧位置不能恢复跟随。
  await thread.evaluate(async el => {
    const reply = el.querySelector<HTMLElement>('.msg-assistant[data-turn="100"]')!
    const oldBottom = el.scrollHeight - el.clientHeight
    reply.style.paddingBottom = '140px'
    await new Promise(requestAnimationFrame)
    await new Promise(requestAnimationFrame)
    el.scrollTop = oldBottom
    el.dispatchEvent(new WheelEvent('wheel', { deltaY: 330, bubbles: true }))
    await new Promise(requestAnimationFrame)
  })
  await expect(page.locator('.scroll-bottom')).toBeVisible()
  expect(await gap()).toBeGreaterThan(130)
  await thread.evaluate(el => {
    el.scrollTop = el.scrollHeight
    el.querySelector<HTMLElement>('.msg-assistant[data-turn="100"]')!.style.paddingBottom = '176px'
    el.dispatchEvent(new WheelEvent('wheel', { deltaY: 20000, bubbles: true }))
  })
  await expectThreadBottom(page)
})

test('returning to the bottom accepts End and late wheel input, but not a layout correction', async ({ page }) => {
  await openApp(page, { width: 1280, height: 760 })
  const thread = page.locator('.thread-virtual')
  const back = page.locator('.scroll-bottom')
  await expectThreadBottom(page)
  await thread.hover()
  await page.mouse.wheel(0, -240)
  await expect.poll(() => thread.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeGreaterThan(100)
  await thread.evaluate(async el => {
    el.scrollTop = el.scrollHeight
    await new Promise(requestAnimationFrame)
    await new Promise(requestAnimationFrame)
  })
  await expect(back).toBeVisible()
  await page.mouse.wheel(0, 250)
  await expectThreadBottom(page)
  await thread.focus()
  await page.keyboard.press('PageUp')
  await expect.poll(() => thread.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeGreaterThan(100)
  await expect(back).toBeVisible()
  await page.evaluate(() => window.__e2eEmit('agent:delta', {
    sessionId: 'e2e-session', replace: true, content: '新增段落\n\n'.repeat(36) + '最新末行',
  }))
  await expect(back).toHaveText('有新内容')
  await page.keyboard.press('End')
  await expectThreadBottom(page)
  await expect(thread.getByText('最新末行', { exact: true })).toBeInViewport()
  await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', content: '\n\n接着输出' }))
  await expect(thread.getByText('接着输出', { exact: true })).toBeInViewport()
  await expectThreadBottom(page)
})

test('current turn follows the visible message after loading earlier history', async ({ page }) => {
  await openApp(page)
  const initialTurn = await currentTurn(page)
  await expectVisibleTurnCurrent(page)
  const scroller = page.locator('.thread-virtual')
  await scrollToHistoryStart(page)
  await expect(page.getByRole('button', { name: '加载更早消息' })).toBeVisible()
  await expect.poll(async () => currentTurn(page)).toBeLessThan(initialTurn)
  await expectVisibleTurnCurrent(page)
  const anchor = scroller.getByText('问题 91', { exact: true })
  const position = () => anchor.evaluate(node => node.getBoundingClientRect().top - node.closest('.thread-virtual')!.getBoundingClientRect().top)
  const before = await position()
  await page.getByRole('button', { name: '加载更早消息' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter((call) => call.method === 'ListMessagePage').length)).toBeGreaterThan(1)
  await expect(scroller.getByText('问题 81', { exact: true })).toBeAttached()
  expect(Math.abs(await position() - before)).toBeLessThanOrEqual(1)
  await expectVisibleTurnCurrent(page)

  // 新页插入后列表会保留原视口锚点；再滚到已加载历史的顶部，轮次应反映新的可见消息。
  await scrollToHistoryStart(page)
  await expect.poll(async () => currentTurn(page)).toBeLessThan(initialTurn)
  await expectVisibleTurnCurrent(page)
  await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
  await checkLayout(page)
})

for (const protocol of ['anthropic', 'gemini'] as const) {
  test(`provider output default is visible for ${protocol}`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openApp(page)
    await page.evaluate((protocol) => {
      const h = window.__e2eHandlers
      const list = h.ListProviders
      h.ListProviders = async () => (await list() as object[]).map(p => ({ ...p, protocol }))
    }, protocol)
    await page.getByRole('button', { name: '供应商', exact: true }).click()
    await page.locator('.provider-row').first().getByText('手动添加', { exact: true }).click()
    await expect(page.locator('.ant-modal')).toContainText('填 0 时默认使用 32768 tokens')
    if (protocol === 'anthropic') await expect(page.locator('.ant-modal')).toContainText('不超过模型上下文窗口')
    expect(errors).toEqual([])
  })
}

test('provider model section expands and keeps table columns aligned', async ({ page }) => {
  await openApp(page)
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  await expect(page.locator('.page-title')).toHaveText('供应商')
  const provider = page.locator('.provider-row').first()
  await expect(provider.locator('.model-row').first()).toBeVisible()
  await provider.locator('.provider-toggle').click()
  await expect(provider.locator('.model-table')).toBeHidden()
  await provider.locator('.provider-toggle').click()
  await expect(provider.locator('.model-table')).toBeVisible()
  const geometry = await provider.evaluate((row) => {
    const head = row.querySelector('.provider-row-head')!.getBoundingClientRect()
    const body = row.querySelector('.provider-row-body')!.getBoundingClientRect()
    const table = row.querySelector('.model-table')!.getBoundingClientRect()
    const modelHead = row.querySelector('.model-head')!.getBoundingClientRect()
    const modelRow = row.querySelector('.model-row:not(.model-head)')!.getBoundingClientRect()
    return { head, body, table, modelHead, modelRow }
  })
  expect(Math.abs(geometry.head.left - geometry.body.left)).toBeLessThanOrEqual(1)
  expect(Math.abs(geometry.head.right - geometry.body.right)).toBeLessThanOrEqual(1)
  expect(Math.abs(geometry.modelHead.width - geometry.modelRow.width)).toBeLessThanOrEqual(1)
  await checkLayout(page)
})

test('provider model deletion keeps selections per provider and confirms the complete filtered batch', async ({ page }, testInfo) => {
  const errors: string[] = []
  page.on('pageerror', error => errors.push(error.message))
  await openApp(page, { width: 1280, height: 800 })
  await page.evaluate(async () => {
    const api = window.__e2eHandlers
    const [provider] = await api.ListProviders() as ProviderView[]
    const base = provider.models![0]
    let models = [base,
      { ...base, id: 'a', name: 'family-alpha', label: '写作助手' },
      { ...base, id: 'b', name: 'Family-beta', label: '翻译助手' },
      ...Array.from({ length: 60 }, (_, i) => ({ ...base, id: `id-${i}`, name: `other-${i}`, label: `其他 ${i}` })),
    ]
    api.ListProviders = async () => [
      { ...provider, models },
      { ...provider, id: 'p2', name: '其他供应商', models: [{ ...base, providerId: 'p2', id: 'c' }] },
    ]
    api.DeleteModels = async (_, ids) => { models = models.filter(m => !(ids as string[]).includes(m.id)) }
  })
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  const row = page.locator('.provider-row').first()
  const remove = row.getByRole('button', { name: /批量删除/ })
  const search = row.getByRole('textbox', { name: '搜索本地模型' })
  await expect(remove).toBeDisabled()
  const body = page.locator('.providers-body')
  await body.evaluate(el => { el.scrollTop = 600 })
  await expect(remove).toBeInViewport()
  await search.fill('other-')
  await expect(row.locator('.model-name').first()).toBeInViewport()
  await body.evaluate(el => { el.scrollTop = 0 })
  await search.fill('写作')
  await expect(row.locator('.model-name')).toHaveText(['family-alpha'])
  await row.getByRole('checkbox', { name: 'family-alpha' }).check()
  await search.fill(' FAMILY- ')
  const all = row.getByRole('checkbox', { name: '全选结果' })
  await expect(all).toHaveJSProperty('indeterminate', true)
  await all.check()
  await search.fill('E2E-model')
  await expect(row.locator('.model-selection-count')).toContainText('已选 2 个（含 2 个未显示）')
  const other = page.locator('.provider-row').last()
  await other.locator('.provider-toggle').click()
  await expect(other.getByRole('textbox')).toHaveValue('')
  await expect(other.getByRole('button', { name: /批量删除/ })).toBeDisabled()
  await search.fill('family')
  await checkLayout(page)
  await page.screenshot({ path: testInfo.outputPath('provider-models.png'), animations: 'disabled' })
  await remove.click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('.model-delete-list code')).toHaveText(['family-alpha', 'Family-beta'])
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await expect(dialog).toBeHidden()
  await remove.click()
  await dialog.getByRole('button', { name: /删\s*除/ }).click()
  await expect(row.getByText('没有匹配的模型')).toBeVisible()
  await expect(remove).toBeDisabled()
  await search.fill('')
  await expect(row.locator('.model-name')).toHaveCount(61)
  await expect(other.locator('.model-name')).toHaveText('e2e-model')
  await page.setViewportSize({ width: 768, height: 900 })
  const rightGap = await row.evaluate(el => el.getBoundingClientRect().right - el.querySelector('.model-actions')!.getBoundingClientRect().right)
  expect(rightGap).toBeGreaterThanOrEqual(0)
  await checkLayout(page)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'DeleteModels').map(c => c.args)))
    .toEqual([['provider-1', ['a', 'b']]])
  expect(errors).toEqual([])
})

test('provider remote model search selects only new models and preserves choices across filters', async ({ page }, testInfo) => {
  const errors: string[] = []
  page.on('pageerror', error => errors.push(error.message))
  await openApp(page, { width: 1280, height: 800 })
  await page.evaluate(async () => {
    const api = window.__e2eHandlers
    const [provider] = await api.ListProviders() as ProviderView[]
    const base = provider.models![0]
    api.TestProvider = async () => ['e2e-model', 'e2e-large', 'e2e-small', ' e2e-large ', ' ',
      ...Array.from({ length: 50 }, (_, i) => `other-${i}`)]
    api.SyncModels = async (_, names) => {
      provider.models = [base, ...(names as string[]).map(name => ({ ...base, id: name, name, label: name }))]
      return provider.models
    }
  })
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  const probe = page.getByRole('button', { name: /获取远端模型/ })
  await probe.click()
  const dialog = page.getByRole('dialog')
  const search = dialog.getByRole('textbox', { name: '搜索远端模型' })
  const sync = dialog.getByRole('button', { name: /导入/ })
  await expect(sync).toHaveText('导入 52 个')
  await dialog.getByRole('button', { name: '全不选' }).click()
  await expect(sync).toBeDisabled()
  await expect(dialog.getByRole('checkbox', { name: /已在本地/ })).toBeDisabled()
  await dialog.getByRole('checkbox', { name: '全选' }).check()
  await expect(sync).toHaveText('导入 52 个')
  await search.fill('不存在')
  await expect(dialog.getByText('没有匹配的模型')).toBeVisible()
  await expect(dialog.getByRole('checkbox', { name: '全选结果' })).toBeDisabled()
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await probe.click()
  await expect(search).toHaveValue('')
  await dialog.getByRole('button', { name: '全不选' }).click()
  await search.fill(' E2E- ')
  await dialog.getByRole('checkbox', { name: '全选结果' }).check()
  await expect(sync).toHaveText('导入 2 个')
  await search.fill('other-')
  await expect(dialog.locator('.model-selection-count')).toContainText('含 2 个未显示')
  await dialog.getByRole('checkbox', { name: 'other-3', exact: true }).check()
  await dialog.locator('.remote-model-list').evaluate(el => { el.scrollTop = 500 })
  await search.fill('')
  await expect(dialog.locator('.remote-model-name').first()).toBeInViewport()
  await expect(dialog.getByRole('checkbox', { name: 'e2e-large' })).toBeChecked()
  await expect(sync).toHaveText('导入 3 个')
  await dialog.screenshot({ path: testInfo.outputPath('remote-models.png'), animations: 'disabled' })
  await sync.click()
  await expect(dialog).toBeHidden()
  await expect(page.locator('.model-name')).toHaveText(['e2e-model', 'e2e-large', 'e2e-small', 'other-3'])
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SyncModels').map(c => c.args)))
    .toEqual([['provider-1', ['e2e-large', 'e2e-small', 'other-3']]])
  expect(errors).toEqual([])
})

test('provider menus, model cards and bulk actions fit on a phone', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', error => errors.push(error.message))
  await openApp(page, { width: 390, height: 844 }, 'web')
  await page.evaluate(async () => {
    const api = window.__e2eHandlers
    const [provider] = await api.ListProviders() as ProviderView[]
    const base = provider.models![0]
    const long = 'model-' + 'm'.repeat(120)
    Object.assign(provider, { name: 'Provider-' + 'p'.repeat(62), baseURL: 'https://example.test/' + 'v'.repeat(80) })
    provider.models = [base, { ...base, id: 'long', name: long, label: long }]
    api.DeleteModels = async () => { provider.models = [] }
    api.TestProvider = async () => [long, base.name]
  })
  await page.getByRole('button', { name: /更多/ }).click()
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  const row = page.locator('.provider-row').first()
  const dialog = page.getByRole('dialog')
  const overflow = () => page.evaluate(() => Array.from(document.querySelectorAll(
    'html, .shell, .page-pane, .page-head, .provider-row, .provider-row-head, .model-selection-bar, .model-row, .ant-modal-body, .remote-model-list',
  )).filter(el => el.scrollWidth > el.clientWidth + 1).map(el => el.className))
  await expect(row.locator('.model-head')).toBeHidden()
  for (const width of [390, 320]) {
    await page.setViewportSize({ width, height: 844 })
    const geometry = await row.evaluate(el => {
      const host = el.querySelector('.provider-host')!.getBoundingClientRect()
      const name = el.querySelector('.provider-name')!.getBoundingClientRect()
      const menu = el.querySelector('.provider-row-menu button')!.getBoundingClientRect()
      const search = el.querySelector('.model-search')!.getBoundingClientRect()
      const toolbar = el.querySelector('.model-selection-bar')!.getBoundingClientRect()
      const model = el.querySelector('.model-row:not(.model-head) .model-name')!.getBoundingClientRect()
      const modelMenu = el.querySelector('.model-actions .provider-touch-menu')!.getBoundingClientRect()
      return { host, name, menu, search, toolbar, model, modelMenu }
    })
    expect(geometry.name.right).toBeLessThan(geometry.menu.left)
    expect(geometry.host.top).toBeGreaterThan(geometry.name.bottom)
    expect(geometry.menu.height).toBeGreaterThanOrEqual(40)
    expect(geometry.modelMenu.height).toBeGreaterThanOrEqual(40)
    expect(geometry.model.right).toBeLessThan(geometry.modelMenu.left)
    expect(geometry.search.width).toBeCloseTo(geometry.toolbar.width, 0)
    const heights = await row.locator('.provider-model-add-actions button, .model-batch-delete').evaluateAll(nodes => nodes.map(el => el.getBoundingClientRect().height))
    expect(heights).toHaveLength(3)
    expect(heights.every(h => h >= 28 && h <= 34)).toBe(true)
    expect(await overflow()).toEqual([])
  }
  await row.getByRole('button', { name: '供应商操作' }).click()
  await expect(page.getByRole('menuitem', { name: '更换密钥' })).toBeVisible()
  await page.getByRole('menuitem', { name: '供应商详情' }).click()
  await expect(dialog).toContainText('Base URL')
  await dialog.getByRole('button', { name: /关\s*闭/ }).click()
  await row.getByRole('button', { name: 'e2e-model 操作' }).click()
  await page.getByRole('menuitem', { name: '编辑模型' }).click()
  await expect(dialog).toContainText('编辑模型 e2e-model')
  expect(await overflow()).toEqual([])
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await row.getByRole('button', { name: '手动添加' }).click()
  await expect(dialog.getByRole('textbox', { name: '模型 ID', exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await row.getByRole('checkbox', { name: '全选' }).check()
  await expect(row.locator('.model-selection-count')).toHaveText('已选 2 个')
  await row.getByRole('button', { name: /批量删除/ }).click()
  await expect(dialog).toContainText('选中的 2 个模型')
  expect(await overflow()).toEqual([])
  await dialog.getByRole('button', { name: /删\s*除/ }).click()
  await expect(row).toContainText('这个供应商还没有模型')
  expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'DeleteModels')?.args))
    .toEqual(['provider-1', ['model-1', 'long']])
  await row.getByRole('button', { name: /获取远端模型/ }).click()
  await dialog.getByRole('textbox').fill('E2E')
  await expect(dialog.locator('.remote-model-name')).toHaveText('e2e-model')
  await dialog.getByRole('textbox').fill('')
  await expect(dialog.locator('.remote-model-name')).toHaveCount(2)
  expect(await overflow()).toEqual([])
  expect(errors).toEqual([])
})

test('MCP and skills pages expose their create forms without breaking layout', async ({ page }) => {
  await openApp(page)
  await page.getByRole('button', { name: 'MCP（全局）', exact: true }).click()
  await page.getByRole('button', { name: /添加服务器/ }).click()
  await expect(page.getByRole('dialog')).toContainText('添加 MCP 服务器')
  await page.locator('.ant-modal-footer button').first().click()
  await checkLayout(page)

  await page.getByRole('button', { name: '技能（全局）', exact: true }).click()
  await page.getByRole('button', { name: /新建技能/ }).click()
  await expect(page.getByRole('dialog')).toContainText('新建技能')
  await page.locator('.ant-modal-footer button').first().click()
  await checkLayout(page)
})

test('MCP and skill switches persist through their management APIs', async ({ page }) => {
  await openApp(page)
  await page.getByRole('button', { name: 'MCP（全局）', exact: true }).click()
  const mcpSwitch = page.getByRole('switch', { name: '启用 MCP 服务器 project-tools' })
  await expect(mcpSwitch).toBeChecked()
  await mcpSwitch.click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter((call) => call.method === 'SetMCPServerEnabled').at(-1)?.args)).toEqual([
    '', 'global', 'project-tools', false,
  ])

  await page.getByRole('button', { name: '技能（全局）', exact: true }).click()
  const skillSwitch = page.getByRole('switch', { name: '启用技能 code-review' })
  await expect(skillSwitch).toBeChecked()
  await skillSwitch.click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter((call) => call.method === 'SetSkillEnabled').at(-1)?.args)).toEqual([
    '', 'global', 'code-review', false,
  ])
})

test('mobile editor modal stays centered, scrollable, and the top bar starts at the viewport edge', async ({ page }, testInfo) => {
  await openApp(page, { width: 390, height: 844 })
  const geometry = await page.evaluate(() => {
    const shell = document.querySelector<HTMLElement>('.shell')!.getBoundingClientRect()
    const topbar = document.querySelector<HTMLElement>('.mobile-topbar')!.getBoundingClientRect()
    return { shellTop: shell.top, topbarTop: topbar.top, topbarBottom: topbar.bottom }
  })
  expect(Math.abs(geometry.topbarTop - geometry.shellTop)).toBeLessThanOrEqual(1)
  expect(geometry.topbarBottom).toBeLessThanOrEqual(47)

  await page.locator('.chat-head-actions .composer-icon-btn').first().click()
  await expect(page.getByText('本会话文件', { exact: true })).toBeVisible()
  await page.locator('.files-row').filter({ hasText: 'README.md' }).click({ button: 'right' })
  await page.getByRole('menuitem', { name: '编辑文本' }).click()
  const editor = page.locator('.text-file-editor-modal')
  await expect(editor).toBeVisible()
  await expect(editor.getByRole('textbox', { name: '文本文件内容' })).toBeVisible()

  await page.setViewportSize({ width: 390, height: 380 })
  await expect.poll(() => page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--app-viewport-height').trim())).toBe('380px')
  const modalGeometry = await editor.evaluate((element) => {
    const rect = element.getBoundingClientRect()
    const body = element.querySelector<HTMLElement>('.ant-modal-body')!
    const wrap = element.closest<HTMLElement>('.ant-modal-wrap')!.getBoundingClientRect()
    return {
      left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom,
      wrapTop: wrap.top, wrapBottom: wrap.bottom,
      bodyHeight: body.clientHeight, bodyScrollHeight: body.scrollHeight,
    }
  })
  expect(modalGeometry.left).toBeGreaterThanOrEqual(0)
  expect(modalGeometry.right).toBeLessThanOrEqual(390)
  expect(modalGeometry.top).toBeGreaterThanOrEqual(0)
  expect(modalGeometry.bottom).toBeLessThanOrEqual(380)
  expect(modalGeometry.wrapTop).toBeLessThanOrEqual(modalGeometry.top + 1)
  expect(modalGeometry.wrapBottom).toBeGreaterThanOrEqual(modalGeometry.bottom - 1)
  expect(modalGeometry.bodyScrollHeight).toBeGreaterThan(modalGeometry.bodyHeight)
  await editor.locator('.ant-modal-body').evaluate((element) => { element.scrollTop = element.scrollHeight })
  await page.evaluate(() => document.activeElement instanceof HTMLElement && document.activeElement.blur())
  await page.screenshot({ path: testInfo.outputPath('mobile-text-editor.png') })
})

test('mobile expanded tool calls are capped and release scrolling to the conversation', async ({ page }) => {
  await openApp(page, { width: 390, height: 844 })
  const group = page.locator('.tool-group-head').filter({ hasText: '12 次工具调用' })
  await expect(group).toBeVisible()
  await expectThreadBottom(page)
  // 会话首次打开时待办栏和虚拟列表都在调整高度。等工具组与对话视口稳定后再展开，
  // 避免把首屏的自动定位算作内层滚动传递给外层的距离。
  await expect.poll(() => group.evaluate(async head => {
    const el = head.closest<HTMLElement>('.thread-virtual')!
    const position = () => [el.scrollTop, el.scrollHeight, el.clientHeight, head.getBoundingClientRect().top].join(',')
    const start = position()
    for (let i = 0; i < 4; i++) {
      await new Promise(requestAnimationFrame)
      if (start !== position()) return false
    }
    return true
  })).toBe(true)
  await expect(group).toBeInViewport()
  await group.click()
  const tools = page.locator('.msg-tools').filter({ has: page.locator('.tool-card') }).first()
  await expect(tools.locator('.tool-card')).toHaveCount(12)
  const metrics = await tools.evaluate((element) => ({ height: element.clientHeight, scrollHeight: element.scrollHeight }))
  const rows = await tools.evaluate(el => el.clientHeight / (el.children[1].getBoundingClientRect().top - el.children[0].getBoundingClientRect().top))
  expect(rows).toBeGreaterThanOrEqual(9)
  expect(rows).toBeLessThan(11.5)
  expect(metrics.scrollHeight).toBeGreaterThan(metrics.height)

  const conversation = page.locator('.thread-virtual')
  // 展开本身不退出跟随。先在工具组外上翻，给内层到底后的滚动接力留出距离。
  await expectThreadBottom(page)
  await conversation.hover({ position: { x: 5, y: 60 } })
  await page.mouse.wheel(0, -80)
  await expect.poll(() => conversation.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeGreaterThan(60)
  await tools.evaluate((element) => { element.scrollTop = 0 })
  const beforeTop = await conversation.evaluate((element) => element.scrollTop)
  const hoverVisibleTools = async () => {
    const point = await tools.evaluate(el => {
      const frame = el.closest('.thread-virtual')!.getBoundingClientRect()
      const rect = el.getBoundingClientRect()
      const x = rect.left + rect.width / 2, y = (Math.max(frame.top, rect.top) + Math.min(frame.bottom, rect.bottom)) / 2
      return { x, y, hit: el.contains(document.elementFromPoint(x, y)) }
    })
    expect(point.hit).toBe(true)
    await page.mouse.move(point.x, point.y)
  }
  await hoverVisibleTools()
  await page.mouse.wheel(0, -180)
  await expect.poll(() => conversation.evaluate((element) => element.scrollTop)).toBeLessThan(beforeTop)

  await tools.evaluate((element) => { element.scrollTop = element.scrollHeight })
  const beforeBottom = await conversation.evaluate((element) => element.scrollTop)
  await hoverVisibleTools()
  await page.mouse.wheel(0, 180)
  await expect.poll(() => conversation.evaluate((element) => element.scrollTop)).toBeGreaterThan(beforeBottom)
})

test('file page shows one empty state and keeps directory read failures distinct', async ({ page }) => {
  await openApp(page)
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const pathInput = page.getByPlaceholder('输入任意绝对目录路径')
  await pathInput.fill('/workspace/empty')
  await pathInput.press('Enter')
  await expect(page.locator('.filesystem-empty')).toContainText('此文件夹为空')
  await expect(page.locator('.filesystem-empty')).toHaveCount(1)
  await expect(page.locator('.filesystem-table .ant-empty-description')).toHaveCount(0)
  await expect(page.getByText('暂无数据', { exact: true })).toHaveCount(0)

  await pathInput.fill('/workspace/unreadable')
  await pathInput.press('Enter')
  await expect(page.locator('.ant-message')).toContainText('读取目录失败')
  await expect(page.locator('.filesystem-empty')).toHaveCount(0)
})

async function openWorkspaceDrawer(page: Page, transport: 'wails' | 'web') {
  await openApp(page, { width: transport === 'wails' ? 1440 : 390, height: 844 }, transport)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const rows = new Map<string, { name: string; path: string; isDir: boolean }[]>([['.', []]])
    const create = (parent: string, name: string, isDir: boolean) => {
      const entries = rows.get(parent)!
      if (entries.some(e => e.name === name)) throw new Error('名称已存在')
      const path = parent === '.' ? name : `${parent}/${name}`
      entries.push({ path, name, isDir })
      if (isDir) rows.set(path, [])
      return path
    }
    create('.', 'src', true)
    create('src', '项目 资料', true)
    create('src', '说明 文件.md', false)
    api.BrowseDir = async (_, path) => ({
      path, parent: path === '.' ? '' : String(path).split('/').slice(0, -1).join('/') || '.', truncated: false,
      entries: rows.get(String(path))!.map(e => ({ ...e, editable: !e.isDir, size: 0, modTime: 1700000000000 })),
    })
    api.CreateWorkspaceDirectory = async (_, parent, name) => create(String(parent), String(name), true)
    api.CreateWorkspaceFile = async (_, parent, name) => create(String(parent), String(name), false)
    api.RevealWorkspaceEntry = async () => {}
  })
  await page.locator('.chat-head-actions .composer-icon-btn').first().click()
  await expect(page.locator('.files-row')).toHaveText('src')
}

for (const transport of ['wails', 'web'] as const) {
  test(`workspace streams media up to 200 MiB (${transport})`, async ({ page }) => {
    await openWorkspaceDrawer(page, transport)
    const wav = Buffer.concat([Buffer.from('UklGRqQ+AABXQVZFZm10IBAAAAABAAEAQB8AAEAfAAABAAgAZGF0YYA+AAA=', 'base64'), Buffer.alloc(16000, 128)])
    await page.route('**/api/media/clip', route => route.fulfill({ contentType: 'audio/wav', body: wav }))
    await page.evaluate(() => {
      const limit = 200 * 1024 * 1024
      window.__e2eHandlers.BrowseDir = async () => ({
        path: 'src', parent: '.', truncated: false,
        entries: ['clip.wav', 'large.mp4'].map((name, i) => ({ name, path: `src/${name}`, size: limit + i, isDir: false, modTime: 1700000000000 })),
      })
      window.__e2eHandlers.OpenMediaPreview = async () => ({ path: 'src/clip.wav', streamUrl: '/api/media/clip', mimeType: 'audio/wav', size: limit })
    })
    await page.locator('.files-row').click()
    await page.locator('.files-row').filter({ hasText: 'clip.wav' }).click()
    const audio = page.locator('.files-view audio')
    await expect(audio).toHaveAttribute('src', '/api/media/clip')
    await expect(audio).toHaveJSProperty('duration', 2)
    const playing = await audio.elementHandle()
    await audio.evaluate(el => (el as HTMLAudioElement).play())
    await expect.poll(() => audio.evaluate(el => (el as HTMLAudioElement).currentTime)).toBeGreaterThan(0)
    await page.locator('.files-row').filter({ hasText: 'large.mp4' }).click()
    await expect(page.locator('.files-view')).toContainText('超过 200 MB')
    await expect(audio).toHaveCount(0)
    expect(await playing!.evaluate(el => (el as HTMLAudioElement).paused && !el.hasAttribute('src'))).toBe(true)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['ReadWorkspaceBinary', 'OpenMediaPreview'].includes(c.method))))
      .toEqual([{ method: 'OpenMediaPreview', args: [{ scope: 'workspace', sessionId: 'e2e-session', path: 'src/clip.wav' }] }])
  })

  test(`workspace icons create folders and files in the displayed directory (${transport})`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openWorkspaceDrawer(page, transport)
    const header = page.locator('.files-head')
    const folder = header.getByRole('button', { name: '新建文件夹', exact: true })
    const file = header.getByRole('button', { name: '新建文件', exact: true })
    await expect(folder.locator('svg')).toBeVisible()
    await expect(file.locator('svg')).toBeVisible()
    await expect(header.locator('.files-create button')).toHaveText(['', ''])
    await expect.poll(() => header.evaluate(el => {
      const [dir, file] = Array.from(el.querySelectorAll('.files-create button'), b => b.getBoundingClientRect())
      const path = el.querySelector('.files-path')!.getBoundingClientRect()
      return dir.left >= 0 && dir.right <= file.left && file.right <= path.left && path.width >= 60 &&
        Math.abs(dir.top - file.top) < 1 && el.scrollWidth <= el.clientWidth + 1 &&
        el.getBoundingClientRect().right <= innerWidth + 1 && document.documentElement.scrollWidth <= innerWidth
    })).toBe(true)
    await header.screenshot({ path: testInfo.outputPath('workspace-header.png') })

    const modal = page.locator('.ant-modal')
    const input = modal.getByRole('textbox')
    const submit = modal.locator('.ant-btn-primary')
    const row = (name: string) => page.locator('.files-row').filter({ hasText: name })
    const filter = page.locator('.files-search input')
    await filter.fill('src')
    await folder.click()
    await expect(modal.locator('.ant-modal-title')).toHaveText('新建文件夹')
    await expect(input).toBeFocused()
    await expect(submit).toBeDisabled()
    await input.fill('src')
    await input.press('Enter')
    await expect(page.locator('.ant-message-error')).toContainText('名称已存在')
    await expect(input).toHaveValue('src')
    await input.fill('新目录')
    await input.press('Enter')
    await expect(modal).toBeHidden()
    await expect(row('新目录')).toBeVisible()
    await expect(filter).toHaveValue('')
    // 弹窗 Enter 不得同时打开第一行。选中子目录也不能把它当作新建的父目录。
    await row('src').click()
    await row('项目 资料').click({ modifiers: ['Control'] })
    await expect(row('项目 资料')).toHaveClass(/multi-selected/)
    await file.click()
    await expect(modal.locator('.ant-modal-title')).toHaveText('新建文件')
    await expect(input).toHaveValue('')
    await input.fill('笔记.md')
    await submit.click()
    await expect(modal).toBeHidden()
    await expect(row('笔记.md')).toBeVisible()
    await folder.click()
    await input.fill('文档')
    await input.press('Enter')
    await expect(modal).toBeHidden()
    await expect(row('文档')).toBeVisible()
    await expect(header.locator('.files-path button').last()).toHaveText('src')
    await row('文档').click()
    await expect(header.locator('.files-path button').last()).toHaveText('文档')
    await expect(header.locator('.files-path button').last()).toBeInViewport({ ratio: 0.99 })
    await page.locator('.files-tree').click({ button: 'right' })
    await expect(page.getByRole('menuitem', { name: '新建文件夹' })).toBeVisible()
    await expect(page.getByRole('menuitem', { name: '重命名' })).toHaveCount(0)
    await page.getByRole('menuitem', { name: /新建文件$/ }).click()
    await expect(input).toHaveValue('')
    await modal.locator('.ant-modal-footer button').first().click()
    await expect(modal).toBeHidden()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('CreateWorkspace')))).toEqual([
      { method: 'CreateWorkspaceDirectory', args: ['e2e-session', '.', 'src'] },
      { method: 'CreateWorkspaceDirectory', args: ['e2e-session', '.', '新目录'] },
      { method: 'CreateWorkspaceFile', args: ['e2e-session', 'src', '笔记.md'] },
      { method: 'CreateWorkspaceDirectory', args: ['e2e-session', 'src', '文档'] },
    ])
    expect(errors).toEqual([])
  })

  test(`workspace reveal targets the clicked entry only on desktop (${transport})`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openWorkspaceDrawer(page, transport)
    if (transport === 'web') {
      const more = page.locator('.files-row').filter({ hasText: 'src' }).getByRole('button', { name: 'src 的操作', exact: true })
      await expect(more).toBeVisible()
      await more.click()
      await expect(page.getByRole('menuitem', { name: /移动$/ })).toBeVisible()
      await page.locator('.files-search input').click()
    }
    await page.locator('.files-row').click()
    const reveal = page.getByRole('menuitem', { name: '在系统中打开所在目录' })
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('RevealWorkspace')))
    const expected = []
    for (const name of ['项目 资料', '说明 文件.md']) {
      await page.locator('.files-row').filter({ hasText: name }).click({ button: 'right' })
      await expect(page.getByRole('menuitem', { name: '重命名' })).toBeVisible()
      await expect(page.getByRole('menuitem', { name: /新建文件/ })).toHaveCount(0)
      if (transport === 'wails') {
        await reveal.hover()
        await expect(page.locator('.ant-dropdown').filter({ has: reveal })).toHaveCSS('opacity', '1')
        await expect(reveal).toBeInViewport({ ratio: 0.99 })
        if (name === '项目 资料') await page.screenshot({ path: testInfo.outputPath('workspace-menu.png'), animations: 'disabled' })
        await reveal.click()
        expected.push({ method: 'RevealWorkspaceEntry', args: ['e2e-session', `src/${name}`] })
      } else {
        await expect(reveal).toHaveCount(0)
        await page.getByText('本会话文件', { exact: true }).click()
      }
      await expect(page.locator('.ant-dropdown:visible')).toHaveCount(0)
      await expect.poll(calls).toEqual(expected)
      await expect(page.locator('.files-path button').last()).toHaveText('src')
    }
    if (transport === 'wails') {
      await page.evaluate(() => { window.__e2eHandlers.RevealWorkspaceEntry = async () => { throw new Error('目录已移除') } })
      await page.locator('.files-row').first().click({ button: 'right' })
      await reveal.click()
      await expect(page.locator('.ant-message-error')).toContainText('打开所在目录失败：目录已移除')
    }
    expect(errors).toEqual([])
  })
}

test('session text editor saves, cancels, and refuses a stale revision', async ({ page }) => {
  await openApp(page)
  await page.locator('.chat-head-actions .composer-icon-btn').first().click()
  await expect(page.getByText('本会话文件', { exact: true })).toBeVisible()
  const row = page.locator('.files-row').filter({ hasText: 'README.md' })
  const openEditor = async () => {
    await row.click({ button: 'right' })
    await page.getByRole('menuitem', { name: '编辑文本' }).click()
    return page.locator('.text-file-editor-modal')
  }

  let editor = await openEditor()
  await editor.getByRole('textbox', { name: '文本文件内容' }).fill('会话文件已保存')
  await editor.getByRole('button', { name: '保存' }).click()
  await expect(editor).toBeHidden()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.some((call) => call.method === 'SaveWorkspaceText' && call.args[1] === 'README.md' && call.args[2] === '会话文件已保存' && call.args[3] === 'workspace-r1'))).toBe(true)

  editor = await openEditor()
  await editor.getByRole('textbox', { name: '文本文件内容' }).fill('取消的会话改动')
  await editor.locator('.ant-modal-footer button').first().click()
  await expect(page.getByRole('dialog').filter({ hasText: '放弃未保存的修改？' })).toBeVisible()
  await page.getByRole('button', { name: '放弃修改' }).click()
  await expect(editor).toBeHidden()

  editor = await openEditor()
  await editor.getByRole('textbox', { name: '文本文件内容' }).fill('过期的会话改动')
  await page.evaluate(() => window.__e2eExternalModify('workspace'))
  await editor.getByRole('button', { name: '保存' }).click()
  await expect(page.locator('.ant-message')).toContainText('文件已被外部修改')
  await expect(editor).toBeVisible()
  await editor.locator('.ant-modal-footer button').first().click()
  await page.getByRole('button', { name: '放弃修改' }).click()
})

test('outer file editor saves, cancels, and refuses a stale revision', async ({ page }) => {
  await openApp(page)
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const row = page.locator('tr[data-row-key="/workspace/README.md"]')
  const openEditor = async () => {
    await row.click({ button: 'right' })
    await page.locator('.filesystem-context-menu').getByRole('button', { name: '编辑文本' }).click()
    return page.locator('.text-file-editor-modal')
  }

  let editor = await openEditor()
  await editor.getByRole('textbox', { name: '文本文件内容' }).fill('外层文件已保存')
  await editor.getByRole('button', { name: '保存' }).click()
  await expect(editor).toBeHidden()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.some((call) => call.method === 'FileSystemSaveText' && call.args[0] === '/workspace/README.md' && call.args[1] === '外层文件已保存' && call.args[2] === 'external-r1'))).toBe(true)

  await row.dblclick()
  const preview = page.locator('.filesystem-preview-modal')
  await expect(preview).toBeVisible()
  await preview.getByRole('button', { name: '编辑文本' }).click()
  editor = page.locator('.text-file-editor-modal')
  await editor.getByRole('textbox', { name: '文本文件内容' }).fill('预览入口保存内容')
  await editor.getByRole('button', { name: '保存' }).click()
  await expect(editor).toBeHidden()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.some((call) => call.method === 'FileSystemSaveText' && call.args[1] === '预览入口保存内容' && call.args[2] === 'external-r2'))).toBe(true)
  await preview.locator('.ant-modal-close').click()

  await expect(row).toBeVisible()
  editor = await openEditor()
  await editor.getByRole('textbox', { name: '文本文件内容' }).fill('取消的外层改动')
  await editor.locator('.ant-modal-footer button').first().click()
  await expect(page.getByRole('dialog').filter({ hasText: '放弃未保存的修改？' })).toBeVisible()
  await page.getByRole('button', { name: '放弃修改' }).click()
  await expect(editor).toBeHidden()

  editor = await openEditor()
  await editor.getByRole('textbox', { name: '文本文件内容' }).fill('过期的外层改动')
  await page.evaluate(() => window.__e2eExternalModify('external'))
  await editor.getByRole('button', { name: '保存' }).click()
  await expect(page.locator('.ant-message')).toContainText('文件已被外部修改')
  await expect(editor).toBeVisible()
  await editor.locator('.ant-modal-footer button').first().click()
  await page.getByRole('button', { name: '放弃修改' }).click()
})

test('settings shows the full AGENTS.md character count without truncation', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', (error) => errors.push(error.message))
  await openApp(page)
  const ruleCount = 16_384
  await page.evaluate((agentsMDRunes) => {
    const handlers = window.__e2eHandlers
    const runtimeInfo = handlers.RuntimeInfo
    handlers.RuntimeInfo = async (...args) => ({ ...(await runtimeInfo(...args) as RuntimeInfo), agentsMDRunes })
  }, ruleCount)
  const formattedCount = await page.evaluate((count) => count.toLocaleString(), ruleCount)

  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.locator('.settings-card').filter({ hasText: '项目规则注入' })
  await expect(card.getByText(/会完整注入系统提示词，不截断/)).toBeVisible()
  const countRow = card.locator('.settings-kv').filter({ hasText: '注入字符数' })
  await expect(countRow.getByText(formattedCount, { exact: true })).toBeVisible()
  await checkLayout(page)
  expect(errors).toEqual([])
})

test('tasks scope, settings theme, terminal stop, and file creation interactions work', async ({ page }) => {
  await openApp(page)
  await page.getByRole('button', { name: '任务与审批', exact: true }).click()
  await page.getByText('全部会话', { exact: true }).click()
  await expect(page.locator('.tasks-section').first()).toBeVisible()
  await checkLayout(page)

  await page.getByRole('button', { name: '设置', exact: true }).click()
  await expect(page.locator('.page-title')).toHaveText('设置')
  await page.getByText('亮色', { exact: true }).click()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  await checkLayout(page)

  await page.getByRole('button', { name: '终端', exact: true }).click()
  await expect(page.getByRole('button', { name: '关闭终端' })).toBeVisible()
  await page.getByRole('button', { name: '关闭终端' }).click()
  await expect(page.getByRole('button', { name: '重新启动' })).toBeVisible()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.some((call) => call.method === 'StopTerminal'))).toBe(true)
  await checkLayout(page)

  await page.getByRole('button', { name: '文件', exact: true }).click()
  await expect(page.locator('.page-title')).toHaveText('文件')
  await page.locator('.filesystem-toolbar').getByRole('button', { name: /新建文件$/ }).click()
  await expect(page.getByRole('dialog')).toContainText('新建文件')
  await page.getByPlaceholder('文件名（可包含扩展名）').fill('e2e-created.txt')
  await page.locator('.ant-modal-footer button').nth(1).click()
  await expect(page.getByText('e2e-created.txt', { exact: true })).toBeVisible()
  await checkLayout(page)
})


test('interrupted text is replaced without dropping the preceding tool or replaying buffered text', async ({ page }) => {
  await page.goto('/e2e/app.html?fourTurns=short')
  await expect(page.locator('.msg-assistant[data-turn="4"] .turn-status')).toBeVisible()
  await page.evaluate(() => {
    const turn = { sessionId: 'e2e-session', userSeq: 2001 }
    window.__e2eEmit('agent:delta', { ...turn, content: 'prefix:' })
    window.__e2eEmit('agent:tool', { ...turn, toolName: 'glob', callId: 'glob-1', index: 0, status: 'ok' })
    window.__e2eEmit('agent:delta', { ...turn, content: 'old answer'.repeat(30), reasoning: 'old thought' })
  })
  const bubble = page.locator('.msg-assistant').last()
  await expect(bubble.locator('.md-body')).toContainText('prefix:old')
  await page.evaluate(() => {
    const turn = { sessionId: 'e2e-session', userSeq: 2001 }
    window.__e2eEmit('agent:delta', { ...turn, replace: true, content: 'prefix:' })
    window.__e2eEmit('agent:delta', { ...turn, content: 'new answer', reasoning: 'new thought' })
    window.__e2eEmit('agent:done', { ...turn, messageId: 'retried', seq: 2002 })
  })
  await expect(bubble.locator('.md-body')).toHaveText('prefix:new answer')
  const toolGroup = bubble.locator('.tool-group-head')
  await expect(toolGroup).toContainText('glob')
  await toolGroup.click()
  await expect(bubble.locator('.tool-name')).toHaveText('glob')
  await expect(bubble.locator('.tool-arg')).toHaveText('查找文件')
  await expect(bubble).not.toContainText('old thought')
})

for (const transport of ['wails', 'web'] as const) {
  test('raw text is literal and copyable for both roles (' + transport + ')', async ({page}) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    // 验证传给剪贴板的原文，不读写系统剪贴板。避免并发用例相互覆盖和 Windows 换行转换。
    await page.addInitScript(() => {
      let copied = ''
      Object.defineProperty(navigator, 'clipboard', { value: {
        writeText: async (text: string) => { copied = text },
        readText: async () => copied,
      } })
    })
    await openApp(page, { width: transport === 'web' ? 390 : 1440, height: 840 }, transport)
    const question = '诊断 **加粗**\n\n  空格\t中文 🐱'
    const answer = '# 小标题\n\n**正文**\n\n<em>标签</em> &amp;\n\n' + '代码\t  一行\n'.repeat(80) + '长行'.repeat(340) + '\n\n结尾'
    const input = page.locator('.composer textarea')
    await input.fill(question)
    await input.press('Enter')
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.some(c => c.method === 'SendTrackedMessage'))).toBe(true)
    await page.evaluate(() => {
      const localId = window.__e2eCalls.find(c => c.method === 'SendTrackedMessage')!.args[3]
      window.__e2eEmit('agent:user', {sessionId:'e2e-session', messageId:'literal-u',seq:2001,localId})
    })
    const check = async (selector: string, raw: string) => {
      const msg = page.locator(selector).last()
      await msg.getByRole('button', {name:'原文',exact:true}).click()
      const dialog = page.getByRole('dialog')
      await expect(dialog).toBeVisible()
      const body = dialog.locator('.message-source')
      expect(await body.textContent()).toBe(raw)
      await expect(body.locator('*')).toHaveCount(0)
      const size = await body.evaluate(el => ({ width:el.scrollWidth - el.clientWidth, height:el.scrollHeight - el.clientHeight, right:el.getBoundingClientRect().right - innerWidth }))
      expect(size.width).toBeLessThanOrEqual(1)
      expect(size.right).toBeLessThanOrEqual(0)
      if (raw.length > 500) expect(size.height).toBeGreaterThan(0)
      const copy = dialog.getByRole('button', { name: '复制', exact: true })
      for (const shortcut of ['Control+a', 'Meta+a']) {
        if (shortcut === 'Meta+a') {
          await copy.focus()
          await page.evaluate(() => window.getSelection()?.removeAllRanges())
        }
        await page.keyboard.press(shortcut)
        const selected = await body.evaluate(el => {
          const selection = window.getSelection()
          if (!selection || !el.contains(selection.anchorNode) || !el.contains(selection.focusNode)) return null
          return selection.toString()
        })
        expect(selected, shortcut).toBe(raw)
      }
      await copy.click()
      await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(raw)
      await page.keyboard.press('Escape')
      await expect(dialog).toBeHidden()
    }
    await expect(page.locator('.msg-user-bubble').last()).toHaveText(question)
    await check('.msg-user', question)
    await page.evaluate(content => {
      window.__e2eEmit('agent:delta',{sessionId:'e2e-session',userSeq:2001,content,replace:true})
      window.__e2eEmit('agent:done',{sessionId:'e2e-session',userSeq:2001,seq:2002,messageId:'literal-a'})
    }, answer)
    await expect(page.locator('.msg-assistant h1').last()).toHaveText('小标题')
    await check('.msg-assistant',answer)
    // 关闭弹窗后，全选应由输入框自己处理。
    const draft = '下一条消息'
    await input.fill(draft)
    await input.press('End')
    await input.press('ControlOrMeta+a')
    expect(await input.evaluate((el: HTMLTextAreaElement) => [el.selectionStart, el.selectionEnd])).toEqual([0, draft.length])
    expect(errors).toEqual([])
  })

  test('composer shortcuts do not double send or interrupt composition (' + transport + ')', async ({page}) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    await openApp(page,{width:1360,height:850},transport)
    const input = page.locator('.composer textarea')
    const sends = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('SendTracked')))
    await input.press('Control+Enter')
    await input.fill('正在组词')
    await input.dispatchEvent('keydown',{key:'Enter',ctrlKey:true,isComposing:true})
    await input.dispatchEvent('keydown',{key:'Enter',metaKey:true,repeat:true})
    for (const modifiers of [{ altKey: true }, { ctrlKey: true, altKey: true }, { metaKey: true, shiftKey: true }, { ctrlKey: true, shiftKey: true }, { keyCode: 229, ctrlKey: true }]) {
      await input.dispatchEvent('keydown', { key: 'Enter', ...modifiers })
    }
    await input.press('Shift+Enter')
    await expect(input).toHaveValue('正在组词\n')
    expect(await sends()).toEqual([])
    for(const [key,text] of [['Meta+Enter','空闲时发送'],['Enter','普通排队'],['Meta+Enter','苹果引导'],['Control+Enter','控制键引导']]) {
      await input.fill(text)
      await input.press(key)
      await expect(input).toHaveValue('')
      await expect(page.locator('.composer-actions').getByRole('button',{name:/停止/})).toBeVisible()
    }
    await expect.poll(async () => (await sends()).length).toBe(4)
    const sent = await sends()
    expect(sent.map(c=>c.method)).toEqual(['SendTrackedMessage','SendTrackedMessage','SendTrackedQueuedMessage','SendTrackedQueuedMessage'])
    expect(new Set(sent.map(c=>c.args[3])).size).toBe(4)
    expect(sent.slice(2).map(c=>c.args.slice(4))).toEqual([[[],true],[[],true]])
    expect(sent.map(c=>c.args[1])).toEqual(['空闲时发送','普通排队','苹果引导','控制键引导'])
    await input.press('Meta+Enter')
    expect(await sends()).toHaveLength(4)
    expect(errors).toEqual([])
  })

  test('queue controls keep row identity and restore session order (' + transport + ')', async ({page}) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    await page.setViewportSize({width:transport==='web'?390:1440,height:844})
    await page.goto('/e2e/app.html?switchSessions&queueSmoke&transport=' + transport)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    await page.evaluate(() => window.__seedQueue([{localId:'a',content:'甲'},{localId:'b',content:'乙',attachments:[{name:'file.png',mimeType:'image/png'}]},{localId:'c',content:'丙'}]))
    await page.locator('.queue-head').click()
    const rows = page.locator('.queue-row')
    const order = (expected:string[]) => expect(rows.locator('.queue-content')).toHaveText(expected)
    await order(['甲','乙','丙'])
    await expect(rows.first().getByTitle('上移')).toBeDisabled()
    await expect(rows.last().getByTitle('下移')).toBeDisabled()
    await rows.nth(1).locator('.queue-files-toggle').click()
    await rows.nth(1).getByTitle('上移').click()
    await order(['乙','甲','丙'])
    await expect(rows.first().locator('.queue-attachment')).toHaveText('file.png')
    await expect(rows.first().locator('.queue-next')).toBeVisible()
    await rows.nth(1).getByTitle('下移').click()
    await order(['乙','丙','甲'])
    expect(await page.locator('.queue-list').evaluate(el=>el.scrollWidth-el.clientWidth)).toBeLessThanOrEqual(1)
    const moves=await page.evaluate(()=>window.__e2eCalls.filter(c=>c.method==='MoveQueuedMessage').map(c=>c.args))
    expect(moves).toEqual([['e2e-session','b',-1],['e2e-session','a',1]])
    if (transport === 'web') await page.setViewportSize({ width: 1440, height: 844 })
    await page.locator('.session-row-title').filter({hasText:'另一段长对话'}).click()
    await expect(page.locator('.queue-head')).toHaveCount(0)
    await page.locator('.session-row-title').filter({hasText:'E2E 会话'}).click()
    await page.locator('.queue-head').click()
    await order(['乙','丙','甲'])
    await rows.last().locator('.queue-steer').click()
    await order(['甲','乙','丙'])
    await rows.nth(1).locator('.queue-cancel').click()
    await order(['甲','丙'])
    await rows.first().locator('.queue-cancel').click()
    await order(['丙'])
    await expect(rows.first().getByTitle('上移')).toBeDisabled()
    await expect(rows.first().getByTitle('下移')).toBeDisabled()
    await rows.first().locator('.queue-cancel').click()
    await expect(page.locator('.queue-head')).toHaveCount(0)
    expect(errors).toEqual([])
  })

  test(`raw text handles empty, pending and failed messages (${transport})`, async ({ page }) => {
    await openApp(page, { width: 390, height: 800 }, transport)
    const source = { name: '原文', exact: true }
    const user = page.locator('.msg-user').last()
    const reply = page.locator('.msg-assistant').last()
    const dialog = page.getByRole('dialog')
    await page.evaluate(() => {
      Object.defineProperty(navigator, 'clipboard', { value: { writeText: async () => { throw new Error('剪贴板不可用') } } })
      window.__e2eEmit('agent:user', {
        sessionId: 'e2e-session', seq: 2001, messageId: 'files', localId: 'after-switch', content: '',
        attachments: [{ id: 'clip', name: 'clip.wav', mimeType: 'audio/wav', path: 'clip.wav', bytes: 16 }],
      })
    })
    await expect(user.locator('.msg-attachment-caption')).toContainText('clip.wav')
    await expect(user.getByRole('button', source)).toHaveCount(0)
    const turn = { sessionId: 'e2e-session', userSeq: 2001 }
    await page.evaluate(turn => window.__e2eEmit('agent:delta', { ...turn, replace: true, content: '**未完**' }), turn)
    await expect(reply.locator('.caret')).toBeVisible()
    await expect(reply.getByRole('button', source)).toHaveCount(0)
    await page.evaluate(turn => window.__e2eEmit('agent:done', { ...turn, seq: 2002, messageId: 'partial', error: '中途出错' }), turn)
    await expect(reply.locator('.msg-error')).toContainText('中途出错')
    await reply.getByRole('button', source).click()
    await expect(dialog.locator('.message-source')).toHaveText('**未完**')
    const copy = dialog.getByRole('button', { name: '复制', exact: true })
    await copy.click()
    await expect(page.locator('.ant-message-error')).toContainText('复制失败')
    await expect(copy).toBeVisible()
    await dialog.locator('.ant-modal-close').click()
    await expect(dialog).toBeHidden()
    await reply.getByRole('button', source).click()
    await expect(dialog.locator('.message-source')).toHaveText('**未完**')
    await page.keyboard.press('Escape')
    await expect(dialog).toBeHidden()
    await page.evaluate(() => window.__e2eEmit('agent:error', { sessionId: 'e2e-session', message: '首字前失败' }))
    await expect(reply.locator('.msg-error')).toContainText('首字前失败')
    await expect(reply.getByRole('button', source)).toHaveCount(0)
  })

  test(`slow clipboard files cannot be sent early or land in a different queued draft (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(`/e2e/app.html?queueSmoke&transport=${transport}`)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    await page.evaluate(() => {
      const read = FileReader.prototype.readAsDataURL
      FileReader.prototype.readAsDataURL = function (file) {
        window.addEventListener('finish-test-read', () => read.call(this, file), { once: true })
      }
    })
    const pasteSlow = async (selector: string) => page.locator(selector).evaluate(input => {
      const clipboardData = new DataTransfer()
      clipboardData.items.add(new File(['slow'], 'slow.wav', { type: 'audio/wav' }))
      input.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
    })
    const input = page.locator('.composer textarea')
    await input.fill('等附件')
    await pasteSlow('.composer textarea')
    await input.press('Enter')
    await expect(page.locator('.ant-message-warning').first()).toContainText('附件正在读取')
    expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'SendTrackedMessage'))).toBe(false)
    await page.evaluate(() => window.dispatchEvent(new Event('finish-test-read')))
    await expect(page.locator('.composer-draft-name')).toHaveText('slow.wav')
    await input.press('Enter')
    await expect(page.locator('.composer-hint')).toContainText('引导')
    await page.evaluate(() => window.__seedQueue([{ localId: 'a', content: '甲' }, { localId: 'b', content: '乙' }]))
    await page.locator('.queue-head').click()
    await page.locator('.queue-edit').first().click()
    const editor = page.locator('.queued-editor textarea')
    await expect(editor).toHaveValue('甲')
    await pasteSlow('.queued-editor textarea')
    await page.getByRole('dialog').locator('.ant-btn-primary').click()
    await expect(editor).toHaveValue('甲')
    expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'EditQueuedMessage'))).toBe(false)
    await page.getByRole('dialog').locator('.ant-modal-close').click()
    await expect(editor).toBeHidden()
    await page.locator('.queue-edit').last().click()
    await expect(editor).toHaveValue('乙')
    await page.evaluate(() => window.dispatchEvent(new Event('finish-test-read')))
    await editor.fill('乙已编辑')
    await page.getByRole('dialog').locator('.ant-btn-primary').click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'EditQueuedMessage')?.args)).toEqual(['e2e-session', 'b', '乙已编辑', []])
    expect(errors).toEqual([])
  })

  test(`attachment menu uses the stored file without opening a preview (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1280, height: 840 }, transport)
    const files = [
      { id: 'sound', name: '录音.wav', mimeType: 'audio/wav', path: 'attachments/a.wav', bytes: 20 },
      { id: 'movie', name: '视频.mp4', mimeType: 'video/mp4', path: 'attachments/v.mp4', bytes: 30 },
      { id: 'notes', name: '笔记.txt', mimeType: 'text/plain', path: 'attachments/n.bin', bytes: 5 },
    ]
    await page.evaluate(files => {
      const record = (method: string, text: string) => window.__e2eCalls.push({ method, args: [text] })
      Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
        writeText: async (text: string) => { record('BrowserWriteText', text) },
      } })
      window.runtime!.ClipboardSetText = async text => { record('ClipboardSetText', text); return true }
      window.__e2eHandlers.AttachmentPath = async path => `/data/${path}`
      window.__e2eHandlers.CopyAttachmentFile = async () => {}
      window.__e2eHandlers.RevealAttachment = async () => {}
      window.__e2eHandlers.ReadAttachment = async () => `data:text/plain;base64,${btoa('notes')}`
      window.__e2eHandlers.BrowseDirectories = async () => ({ path: '/home/test', parent: '/', dirs: [] })
      window.__e2eHandlers.SaveAttachmentDownload = async () => ({ path: '/home/test/笔记.txt' })
      window.__e2eEmit('agent:user', {
        sessionId: 'e2e-session', seq: 2001, messageId: 'files', content: '附件',
        attachments: files.map(file => ({ ...file, workspacePath: `.lathe/attachments/${file.name}` })),
      })
    }, files)
    const menu = page.locator('.ant-dropdown:visible [role=menu]')
    const entry = (name: string) => menu.getByText(name, { exact: true })
    const card = (name: string) => page.getByRole('button', { name: `预览 ${name}`, exact: true })
    const calls = (method: string) => page.evaluate(method =>
      window.__e2eCalls.filter(call => call.method === method).map(call => call.args), method)
    await expect(card(files[0].name)).toBeVisible()
    await waitForThreadToSettle(page)
    for (const [index, file] of files.entries()) {
      await card(file.name).locator(index === 1 ? '.msg-attachment.file' : '.msg-attachment-caption').click({ button: 'right' })
      await expect(entry('复制文件路径')).toBeVisible()
      await expect(entry('复制图片')).toHaveCount(0)
      await expect(entry('复制文件')).toHaveCount(transport === 'web' ? 0 : 1)
      await expect(entry('在系统中打开所在目录')).toHaveCount(transport === 'web' ? 0 : 1)
      await expect(entry(transport === 'web' ? '下载' : '另存为…')).toBeEnabled()
      await entry('复制文件路径').click()
      await expect(menu).toHaveCount(0)
      await expect(page.getByRole('dialog')).toHaveCount(0)
    }
    expect(await calls('AttachmentPath')).toEqual(files.map(file => [file.path]))
    await expect.poll(() => calls(transport === 'web' ? 'BrowserWriteText' : 'ClipboardSetText'))
      .toEqual(files.map(file => [`/data/${file.path}`]))
    if (transport === 'wails') {
      await card(files[0].name).click({ button: 'right' })
      await entry('复制文件').click()
      await expect(menu).toHaveCount(0)
      await card(files[1].name).click({ button: 'right' })
      await entry('在系统中打开所在目录').click()
      await expect(menu).toHaveCount(0)
    }
    expect(await calls('CopyAttachmentFile')).toEqual(transport === 'web' ? [] : [[files[0].path]])
    expect(await calls('RevealAttachment')).toEqual(transport === 'web' ? [] : [[files[1].path]])
    await card(files[2].name).click({ button: 'right' })
    await expect(menu).toBeVisible()
    expect(await calls('ReadAttachment')).toEqual([])
    if (transport === 'web') {
      await serveWebDownloads(page, { attachment: { name: files[2].name, body: 'notes' } })
      const [download] = await Promise.all([page.waitForEvent('download'), entry('下载').click()])
      expect(download.suggestedFilename()).toBe(files[2].name)
      expect(await calls('ReadAttachment')).toEqual([])
      expect(await calls('PrepareWebDownload')).toEqual([[{ scope: 'attachment', name: files[2].name, paths: [files[2].path] }]])
      expect(await calls('SaveAttachmentDownload')).toEqual([])
    } else {
      await entry('另存为…').click()
      const picker = page.getByRole('dialog', { name: '选择下载目录' })
      await picker.getByRole('button', { name: '保存到此目录' }).click()
      await expect(picker).toBeHidden()
      expect(await calls('SaveAttachmentDownload')).toEqual([[files[2].name, files[2].path, '', '/home/test']])
      expect(await calls('ReadAttachment')).toEqual([])
    }
    await expect(menu).toHaveCount(0)
    await card(files[2].name).click()
    await expect(page.getByRole('dialog').locator('.preview-code-text')).toHaveText('notes')
  })

  test(`attachment menu reports failures and does not substitute a text copy (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1280, height: 840 }, transport)
    await page.evaluate(() => {
      Object.defineProperty(navigator, 'clipboard', { configurable: true, value: undefined })
      window.__e2eHandlers.CopyAttachmentFile = async () => { throw new Error('剪贴板正被占用') }
      window.__e2eHandlers.ReadAttachment = async () => { throw new Error('no such file or directory') }
      window.__e2eEmit('agent:user', {
        sessionId: 'e2e-session', seq: 2001, messageId: 'missing', content: '',
        attachments: [{ id: 'missing', name: 'missing.zip', path: 'attachments/missing.bin', mimeType: 'application/zip', bytes: 32 }],
      })
    })
    await expect(page.getByRole('button', { name: '预览 missing.zip' })).toBeVisible()
    await waitForThreadToSettle(page)
    await page.getByRole('button', { name: '预览 missing.zip' }).click({ button: 'right' })
    const menu = page.locator('.ant-dropdown:visible [role=menu]')
    await expect(menu).toBeVisible()
    if (transport === 'web') await expect(menu.getByText('复制文件路径')).toHaveCount(0)
    if (transport === 'web') await serveWebDownloads(page, { attachment: { error: 'no such file or directory' } })
    await menu.getByText(transport === 'web' ? '下载' : '复制文件', { exact: true }).click()
    await expect(page.locator('.ant-message-error')).toContainText(transport === 'web' ? '找不到这个文件' : '剪贴板正被占用')
    await expect(menu).toHaveCount(0)
    await expect(page.getByRole('dialog')).toHaveCount(0)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => /^(CopyAttachmentFile|ReadAttachment|AttachmentPath|PrepareWebDownload)$/.test(c.method))))
      .toEqual(transport === 'web'
        ? [{ method: 'PrepareWebDownload', args: [{ scope: 'attachment', name: 'missing.zip', paths: ['attachments/missing.bin'] }] }]
        : [{ method: 'CopyAttachmentFile', args: ['attachments/missing.bin'] }])
  })

  test(`attachment menu keeps image actions in the thumbnail and preview (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1280, height: 840 }, transport)
    await page.evaluate(() => {
      const png = document.createElement('canvas').toDataURL('image/png')
      window.__e2eHandlers.ReadAttachment = async () => png
      window.__e2eHandlers.AttachmentPath = async path => `/data/${path}`
      Object.defineProperty(navigator, 'clipboard', { value: { writeText: async () => {} } })
      window.runtime!.ClipboardSetText = async () => true
      window.__e2eEmit('agent:user', {
        sessionId: 'e2e-session', seq: 2001, messageId: 'picture', content: '比较这些图片',
        attachments: Array.from({ length: 3 }, (_, i) => ({
          id: `img-${i}`, name: `shot-${i}.png`, path: `attachments/p${i}.png`, mimeType: 'image/png', bytes: 80,
        })),
      })
    })
    const pictures = page.locator('.msg-user').filter({ hasText: '比较这些图片' })
    const thumbnails = pictures.locator('.msg-attachments .ant-image')
    await expect(thumbnails).toHaveCount(3)
    await expect(pictures.locator('.msg-user-actions').getByRole('button', { name: '复制', exact: true })).toHaveCount(1)
    await expect(page.locator('.msg-user-actions, .msg-actions-buttons').getByText('复制图片', { exact: true })).toHaveCount(0)
    const thumbnail = thumbnails.nth(1)
    const preview = page.locator('.ant-image-preview-img')
    const menu = page.locator('.ant-dropdown:visible [role=menu]')
    await expect(thumbnail).toBeVisible()
    await waitForThreadToSettle(page)
    for (const image of [thumbnail, preview]) {
      if (image === preview) {
        await thumbnail.click()
        await expect(page.getByRole('button', { name: '复制图片到剪贴板' })).toBeVisible()
      }
      await image.click({ button: 'right' })
      await expect(menu.getByText('复制图片', { exact: true })).toBeVisible()
      await expect(menu.getByText('复制文件', { exact: true })).toHaveCount(transport === 'web' ? 0 : 1)
      await menu.getByText('复制文件路径').click()
      await expect(menu).toHaveCount(0)
      await expect(image).toBeVisible()
    }
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'AttachmentPath').map(c => c.args)))
      .toEqual([['attachments/p1.png'], ['attachments/p1.png']])
  })

  test(`attachment preview plays sent audio on demand and stops when closed (${transport})`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openApp(page, { width: transport === 'web' ? 390 : 1440, height: 850 }, transport)
    // 使用 30 秒静音，防止等到自然播放结束才误判为关闭成功。
    const wav = Buffer.concat([
      Buffer.from('UklGRqQ+AABXQVZFZm10IBAAAAABAAEAQB8AAEAfAAABAAgAZGF0YYA+AAA=', 'base64'),
      Buffer.alloc(30 * 8000, 128),
    ])
    wav.writeUInt32LE(wav.length - 8, 4)
    wav.writeUInt32LE(wav.length - 44, 40)
    const url = '/api/media/test-clip'
    await page.route('**/api/media/test-clip', route => route.fulfill({ contentType: 'audio/wav', body: wav }))
    const file = { id: 'clip', name: '会议录音-2ba23eba-5b2e-489f-91a7-10b73bb9643e.wav', mimeType: 'audio/wav', path: 'attachments/clip.bin', bytes: wav.length }
    await page.evaluate(({ file, url }) => {
      window.__e2eHandlers.OpenMediaPreview = async () => ({ path: file.path, mimeType: file.mimeType, size: file.bytes, streamUrl: url })
      window.__e2eEmit('agent:user', {
        sessionId: 'e2e-session', seq: 2001, messageId: 'sent', content: '这个音频有什么内容，看看', attachments: [file],
      })
    }, { file, url })
    const card = page.getByRole('button', { name: `预览 ${file.name}` })
    await expect(card).toBeVisible()
    await expect(page.locator('.msg-user audio')).toHaveCount(0)
    const reads = () => page.evaluate(() => window.__e2eCalls.filter(c => ['ReadAttachment', 'OpenMediaPreview'].includes(c.method)))
    expect(await reads()).toEqual([])
    await page.locator('.msg-user').last().screenshot({ path: testInfo.outputPath('attachment-card.png') })
    await card.locator('.msg-attachment.file').click()
    const dialog = page.getByRole('dialog')
    await expect(dialog.locator('.preview-modal-path')).toHaveText(file.name)
    const player = dialog.locator('audio[controls]')
    await expect(player).toHaveAttribute('src', url)
    await expect(player).toHaveJSProperty('duration', 30)
    expect(await reads()).toEqual([{ method: 'OpenMediaPreview', args: [{ scope: 'attachment', path: file.path, mimeType: file.mimeType }] }])
    if (transport === 'wails') {
      await expect.poll(async () => Math.round((await dialog.boundingBox())?.width ?? 0)).toBe(540)
    }
    expect(await dialog.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await dialog.screenshot({ path: testInfo.outputPath('attachment-audio.png'), animations: 'disabled' })
    const audio = await player.elementHandle()
    await player.evaluate(el => (el as HTMLAudioElement).play())
    await expect.poll(() => player.evaluate(el => (el as HTMLAudioElement).currentTime)).toBeGreaterThan(0)
    await dialog.locator('.ant-modal-close').click()
    await expect(player).toHaveCount(0)
    expect(await audio!.evaluate(el => (el as HTMLAudioElement).paused && !el.hasAttribute('src'))).toBe(true)
    expect(await audio!.evaluate(async el => {
      const audio = el as HTMLAudioElement
      const position = audio.currentTime
      await new Promise(resolve => setTimeout(resolve, 220))
      return audio.paused && audio.currentTime === position && audio.readyState === HTMLMediaElement.HAVE_NOTHING
    })).toBe(true)
    expect(errors).toEqual([])
  })

  test(`filesystem video releases its source on escape and mask close (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1440, height: 900 }, transport)
    await page.evaluate(async () => {
      const canvas = document.createElement('canvas')
      canvas.width = 160; canvas.height = 90
      const ctx = canvas.getContext('2d')!
      const stream = canvas.captureStream(15)
      const recorder = new MediaRecorder(stream, { mimeType: 'video/webm' })
      const chunks: Blob[] = []
      recorder.ondataavailable = e => chunks.push(e.data)
      const finished = new Promise<void>(resolve => { recorder.onstop = () => resolve() })
      recorder.start()
      for (let i = 0; i < 12; i++) {
        ctx.fillRect(10 * i, 10, 10, 10)
        await new Promise(resolve => setTimeout(resolve, 80))
      }
      recorder.stop()
      await finished
      stream.getTracks().forEach(track => track.stop())
      const clip = new Blob(chunks, { type: 'video/webm' })
      const streamUrl = URL.createObjectURL(clip)
      const path = '/workspace/sample.webm'
      window.__e2eHandlers.FileSystemList = async () => ({ path: '/workspace', parent: '/', dirs: [], files: [], entries: [
        { name: 'sample.webm', path, isDir: false, isSymlink: false, editable: false, size: clip.size, modTime: Date.now() },
      ] })
      window.__e2eHandlers.OpenMediaPreview = async () => ({ path, streamUrl, mimeType: 'video/webm', size: clip.size })
    })
    await page.getByRole('button', { name: '文件', exact: true }).click()
    for (const close of ['escape', 'mask']) {
      await page.getByText('sample.webm', { exact: true }).first().dblclick()
      const video = page.locator('.filesystem-preview video')
      await expect(video).toBeVisible()
      const old = await video.elementHandle()
      await video.evaluate(el => { const v = el as HTMLVideoElement; v.loop = true; return v.play() })
      await expect.poll(() => video.evaluate(el => (el as HTMLVideoElement).currentTime)).toBeGreaterThan(0)
      if (close === 'escape') {
        await video.focus()
        await page.keyboard.press('Escape')
      }
      else await page.locator('.ant-modal-wrap:visible').click({ position: { x: 8, y: 12 } })
      await expect(video, `close using ${close}`).toHaveCount(0)
      expect(await old!.evaluate(el => (el as HTMLVideoElement).paused && !el.hasAttribute('src'))).toBe(true)
      expect(await old!.evaluate(async el => {
        const video = el as HTMLVideoElement
        const position = video.currentTime
        await new Promise(resolve => setTimeout(resolve, 220))
        return video.paused && video.currentTime === position && video.readyState === HTMLMediaElement.HAVE_NOTHING
      })).toBe(true)
    }
  })

  test(`attachment preview retries a failed read and downloads the original (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openApp(page, { width: 1280, height: 840 }, transport)
    await page.evaluate(() => {
      let failed = false
      window.__e2eHandlers.BrowseDirectories = async () => ({ path: '/home/test', parent: '/', dirs: [] })
      window.__e2eHandlers.SaveAttachmentDownload = async () => ({ path: '/home/test/notes.txt', conflictToken: 'notes' })
      window.__e2eHandlers.ResolveDownloadConflict = async () => {}
      window.__e2eHandlers.ReadAttachment = async () => {
        if (failed) return `data:text/plain;base64,${btoa('line one\nline two\n')}`
        failed = true
        throw new Error('no such file or directory')
      }
      window.__e2eEmit('agent:user', {
        sessionId: 'e2e-session', seq: 2001, messageId: 'sent', content: '',
        attachments: [{ id: 'notes', name: 'notes.txt', mimeType: 'text/plain', path: 'attachments/123.bin', bytes: 18 }],
      })
    })
    await page.locator('.msg-attachment-caption').click()
    const dialog = page.getByRole('dialog')
    await expect(dialog.getByRole('alert')).toContainText('找不到这个文件')
    const download = dialog.getByRole('button', { name: '下载' })
    await expect(download).toBeDisabled()
    await dialog.getByRole('button', { name: /重\s*试/ }).click()
    await expect(dialog.locator('.preview-code-text')).toHaveText(['line one', 'line two'])
    if (transport === 'web') {
      await serveWebDownloads(page, { attachment: { name: 'notes.txt', body: 'line one\nline two\n' } })
      const [file] = await Promise.all([page.waitForEvent('download'), download.click()])
      expect(file.suggestedFilename()).toBe('notes.txt')
      const stream = await file.createReadStream()
      let contents = ''
      for await (const chunk of stream) contents += chunk
      expect(contents).toBe('line one\nline two\n')
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => /Download/.test(c.method)))).toEqual([
        { method: 'PrepareWebDownload', args: [{ scope: 'attachment', name: 'notes.txt', paths: ['attachments/123.bin'] }] },
      ])
    } else {
      await download.click()
      const picker = page.getByRole('dialog', { name: '选择下载目录' })
      await picker.getByRole('button', { name: '保存到此目录' }).click()
      await page.getByRole('button', { name: '确认覆盖' }).click()
      await expect(picker).toBeHidden()
      await expect(dialog.locator('.preview-modal-path')).toHaveText('notes.txt')
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => /Download/.test(c.method)))).toEqual([
        { method: 'SaveAttachmentDownload', args: ['notes.txt', 'attachments/123.bin', '', '/home/test'] },
        { method: 'ResolveDownloadConflict', args: ['notes', true] },
      ])
    }
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ReadAttachment').map(c => c.args)))
      .toEqual([['attachments/123.bin', 'text/plain'], ['attachments/123.bin', 'text/plain']])
    expect(errors).toEqual([])
  })

  test(`attachment preview keeps drafts and queue edits intact (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(`/e2e/app.html?queueSmoke&transport=${transport}`)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    const input = page.locator('.composer textarea')
    await input.fill('未发送正文')
    await page.locator('.composer input[type=file]').setInputFiles([
      { name: '说明.md', mimeType: 'application/octet-stream', buffer: Buffer.from('# 草稿预览\n') },
      { name: 'unknown.bin', mimeType: 'application/octet-stream', buffer: Buffer.from([0, 255, 0]) },
    ])
    const dialog = page.getByRole('dialog')
    await page.getByRole('button', { name: '预览 说明.md' }).press('Enter')
    await expect(dialog.getByRole('heading', { name: '草稿预览' })).toBeVisible()
    await expect(dialog.getByRole('button', { name: '编辑文本' })).toHaveCount(0)
    await dialog.locator('.ant-modal-close').click()
    await page.getByRole('button', { name: '预览 unknown.bin' }).click()
    await expect(dialog.locator('.preview-unsupported')).toContainText('暂不支持预览')
    if (transport === 'wails') {
      await page.evaluate(() => {
        window.__e2eHandlers.BrowseDirectories = async () => ({ path: '/home/test', parent: '/', dirs: [] })
        window.__e2eHandlers.SaveAttachmentDownload = async () => ({ path: '/home/test/unknown.bin' })
      })
      await dialog.getByRole('button', { name: '下载' }).click()
      await page.getByRole('button', { name: '保存到此目录' }).click()
      await expect(page.getByRole('dialog', { name: '选择下载目录' })).toBeHidden()
      expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SaveAttachmentDownload')?.args))
        .toEqual(['unknown.bin', '', 'data:application/octet-stream;base64,AP8A', '/home/test'])
    }
    await dialog.locator('.ant-modal-close').click()
    await page.locator('.composer-draft-remove').last().click()
    await expect(dialog).toHaveCount(0)
    await expect(input).toHaveValue('未发送正文')
    await expect(page.locator('.composer-draft-name')).toHaveText('说明.md')
    await page.evaluate(() => {
      const file = { name: 'queued.txt', mimeType: 'text/plain' }
      window.__seedQueue([{ localId: 'queued', content: '排队正文', attachments: [file] }])
      window.__e2eHandlers.QueuedMessageDetail = async () => ({
        localId: 'queued', content: '排队正文', attachments: [{ ...file, dataUrl: `data:text/plain;base64,${btoa('queued-file')}` }],
      })
    })
    await page.locator('.queue-head').click()
    await page.locator('.queue-files-toggle').click()
    const details = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'QueuedMessageDetail').map(c => c.args))
    expect(await details()).toEqual([])
    await page.locator('.queue-attachment').click()
    await expect(dialog.locator('.preview-code-text')).toHaveText('queued-file')
    expect(await details()).toEqual([['e2e-session', 'queued']])
    await dialog.locator('.ant-modal-close').click()
    await page.locator('.queue-edit').click()
    await page.locator('.queued-editor textarea').fill('修改中')
    await page.locator('.queued-editor .composer-draft-name').click()
    await expect(page.locator('.preview-code-text')).toHaveText('queued-file')
    await dialog.filter({ has: page.locator('.preview-code-text') }).locator('.ant-modal-close').click()
    await expect(page.locator('.queued-editor textarea')).toHaveValue('修改中')
    expect(await details()).toHaveLength(2)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => /^(ReadAttachment|ReadWorkspace|SendTracked|EditQueued)/.test(c.method)))).toEqual([])
    expect(errors).toEqual([])
  })

  test(`mixed file paste preserves selected text and raw attachments in both editors (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(`/e2e/app.html?queueSmoke&transport=${transport}`)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    const paste = async (selector: string) => {
      const input = page.locator(selector)
      await input.fill('左替换右')
      await input.evaluate(element => {
        const input = element as HTMLTextAreaElement
        input.setSelectionRange(1, 3)
        const clipboardData = new DataTransfer()
        clipboardData.setData('text/plain', '中')
        for (const [name, type] of [['voice.wav', 'audio/wav'], ['movie.mp4', 'video/mp4'], ['doc.pdf', 'application/pdf'], ['no-ext', '']]) {
          clipboardData.items.add(new File(['abc'], name, { type }))
        }
        input.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
      })
      await expect(input).toHaveValue('左中右')
    }
    const names = ['voice.wav', 'movie.mp4', 'doc.pdf', 'no-ext']
    const files = names.map((name, index) => ({ name, mimeType: ['audio/wav', 'video/mp4', 'application/pdf', 'application/octet-stream'][index], base64Data: expect.stringMatching(/;base64,YWJj$/) }))
    await paste('.composer textarea')
    await expect(page.locator('.composer .composer-draft-name')).toHaveText(names)
    await page.locator('.composer textarea').press('Enter')
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SendTrackedMessage')?.args)).toEqual(['e2e-session', '左中右', '', expect.any(String), files])
    await page.evaluate(() => window.__seedQueue([{ localId: 'edit', content: '旧稿' }]))
    await page.locator('.queue-head').click()
    await page.locator('.queue-edit').click()
    await expect(page.locator('.queued-editor textarea')).toHaveValue('旧稿')
    await paste('.queued-editor textarea')
    await expect(page.locator('.queued-editor .composer-draft-name')).toHaveText(names)
    await page.getByRole('dialog').locator('.ant-btn-primary').click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'EditQueuedMessage')?.args)).toEqual(['e2e-session', 'edit', '左中右', files])
    expect(errors).toEqual([])
  })

  test(`file picker and paste accept 200 MB and reject one byte more (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.addInitScript(() => {
      // 让真实 FileReader 读取小夹具，只替换边界检查所用的大小，避免在假绑定中复制数百 MB。
      const size = Object.getOwnPropertyDescriptor(Blob.prototype, 'size')!
      Object.defineProperty(Blob.prototype, 'size', {
        ...size,
        get() {
          if (this instanceof File && /^(at-limit|over-limit)-/.test(this.name)) {
            return 200 * 1024 * 1024 + Number(this.name.startsWith('over-limit-'))
          }
          return size.get!.call(this)
        },
      })
    })
    await page.goto(`/e2e/app.html?queueSmoke&transport=${transport}`)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    await page.locator('.composer input[type=file]').setInputFiles([
      { name: 'at-limit-upload.zip', mimeType: 'application/zip', buffer: Buffer.from('ok') },
      { name: 'over-limit-upload.zip', mimeType: 'application/zip', buffer: Buffer.from('no') },
    ])
    const composer = page.locator('.composer')
    const drafts = composer.locator('.composer-draft')
    await expect(composer.getByRole('button', { name: '预览 at-limit-upload.zip' })).toBeVisible()
    await expect(drafts).toHaveCount(1)
    const warnings = page.locator('.ant-message-warning').filter({ hasText: '单个文件不能超过 200 MB' })
    await expect(warnings).toHaveCount(1)
    await expect(warnings).toHaveCount(0)
    await page.locator('.composer textarea').evaluate(input => {
      const clipboardData = new DataTransfer()
      clipboardData.items.add(new File(['ok'], 'at-limit-paste.png', { type: 'image/png' }))
      clipboardData.items.add(new File(['no'], 'over-limit-paste.wav', { type: 'audio/wav' }))
      input.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
    })
    await expect(composer.getByRole('button', { name: '预览 at-limit-paste.png' })).toBeVisible()
    await expect(drafts).toHaveCount(2)
    await expect(warnings).toHaveCount(1)
    expect(errors).toEqual([])
  })

  test(`file picker and HTML image paste keep non-image files (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(`/e2e/app.html?queueSmoke&transport=${transport}`)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    const picker = page.locator('.composer input[type=file]')
    expect(await picker.getAttribute('accept')).toBeNull()
    await picker.setInputFiles({ name: 'readme.md', mimeType: 'text/markdown', buffer: Buffer.from('sample') })
    await expect(page.locator('.composer-draft-name')).toHaveText('readme.md')
    await page.locator('.composer textarea').evaluate(input => {
      const clipboardData = new DataTransfer()
      const image = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII='
      clipboardData.setData('text/html', `<div>图文<img src="data:image/png;base64,${image}"></div>`)
      clipboardData.items.add(new File(['sample'], 'notes.txt', { type: 'text/plain' }))
      input.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
    })
    await expect(page.locator('.composer textarea')).toHaveValue('图文')
    await expect(page.locator('.composer-draft-name')).toHaveText(['readme.md', 'notes.txt'])
    await expect(page.locator('.composer-draft img')).toHaveCount(1)
    expect(errors).toEqual([])
  })

  test(`queue and shortcuts steer directly across search settings (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.setViewportSize({ width: 1440, height: 850 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&webSearch&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const sessionId = 'second-session'
    const target = { runId: 8, webSearch: true }
    await page.evaluate(({ sessionId, target }) => {
      const api = window.__e2eHandlers
      const row = { localId: 'pending', content: '补充说明' }
      const snapshot = { sessionId, running: true, activeUserSeq: 7, steeringTarget: target, queueRevision: 9, pending: 1 }
      api.SessionRunState = async () => ({ ...snapshot, queued: [row] })
      api.SteerQueuedMessageWithOptions = async () => {
        window.__e2eEmit('agent:queued', { ...snapshot, queueRevision: 10, items: [{ ...row, steering: true }] })
      }
      api.SendTrackedMessageWithOptions = async (_, content, _reasoning, localId) => {
        if (content !== '追加要求') return
        window.__e2eEmit('agent:user', { ...row, sessionId, seq: 9, inTurnSeq: 7, messageId: 'queued-guide' })
        window.__e2eEmit('agent:user', { sessionId, seq: 10, inTurnSeq: 7, messageId: 'direct-guide', localId, content })
        window.__e2eEmit('agent:queued', { ...snapshot, queueRevision: 11, pending: 0, items: [] })
      }
    }, { sessionId, target })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await page.locator('.queue-head').click()
    if (transport === 'web') await page.setViewportSize({ width: 390, height: 844 })
    const steer = page.locator('.queue-steer')
    const dialog = page.getByRole('dialog')
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => /^(SteerQueued|SendTracked)/.test(c.method)))
    const input = page.locator('.composer textarea')
    await input.fill('追加要求')
    await steer.click()
    await expect(steer).toBeDisabled()
    await expect(steer).toContainText('待引导')
    const search = page.getByRole('button', { name: '联网搜索', exact: true })
    await expect(search).toHaveAttribute('aria-pressed', 'false')
    await expect(dialog).toHaveCount(0)
    await expect(input).toHaveValue('追加要求')
    await input.press('Control+Enter')
    await expect(input).toHaveValue('')
    await expect(page.locator('.msg-steering .msg-user-bubble')).toHaveText(['补充说明', '追加要求'])
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const reply = page.locator('.msg-assistant[data-turn="4"]')
    await expect(reply.locator(':scope > :is(.md-body, .msg-steering)')).toHaveText([/第二个会话的最后一行/, '补充说明', '追加要求'])
    await expect(reply.locator('.msg-steering .msg-turn')).toHaveCount(0)
    await expect(reply.locator('.msg-role-line')).toHaveCount(1)
    await expect(reply.locator('.msg-actions')).toHaveCount(0)
    await expect(reply.locator('.caret')).toHaveCount(1)
    expect(await reply.evaluate(el => {
      const right = document.querySelector('.thread-inner > .msg-user .msg-user-bubble')!.getBoundingClientRect().right
      return Array.from(el.querySelectorAll('.msg-steering .msg-user-bubble')).every(bubble =>
        Math.abs(bubble.getBoundingClientRect().right - right) < 1 && bubble.getBoundingClientRect().right <= innerWidth)
    })).toBe(true)
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1)
    await expect(dialog).toHaveCount(0)
    expect(await calls()).toEqual([
      { method: 'SteerQueuedMessageWithOptions', args: [sessionId, 'pending', target] },
      { method: 'SendTrackedMessageWithOptions', args: [sessionId, '追加要求', '', expect.any(String), [],
        { webSearch: false, steer: true, steerRunId: 8 }] },
    ])

    // 新回合未开搜索，旧快照不得覆盖执行 ID。输入框开启搜索仅影响普通排队。
    await page.evaluate(sessionId => {
      const next = { sessionId, running: true, activeUserSeq: 11, pending: 0 }
      window.__e2eEmit('agent:queued', { ...next, queueRevision: 12, steeringTarget: { runId: 11, webSearch: false } })
      window.__e2eEmit('agent:queued', { ...next, queueRevision: 10, steeringTarget: { runId: 8, webSearch: true } })
    }, sessionId)
    await search.click()
    await expect(search).toHaveAttribute('aria-pressed', 'true')
    await input.fill('继续当前任务')
    await input.press('Meta+Enter')
    await expect(input).toHaveValue('')
    await expect(dialog).toHaveCount(0)
    await input.fill('下一轮搜索')
    await input.press('Enter')
    await expect.poll(async () => (await calls()).slice(2)).toEqual([
      { method: 'SendTrackedMessageWithOptions', args: [sessionId, '继续当前任务', '', expect.any(String), [],
        { webSearch: true, steer: true, steerRunId: 11 }] },
      { method: 'SendTrackedMessageWithOptions', args: [sessionId, '下一轮搜索', '', expect.any(String), [], { webSearch: true }] },
    ])
    await expect(search).toHaveAttribute('aria-pressed', 'true')
    expect(errors).toEqual([])
  })

  test(`steering with search, completion and attachments recovers failed drafts (${transport})`, async ({ page }) => {
    await page.goto(`/e2e/app.html?queueSmoke&webSearch&transport=${transport}`)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    const input = page.locator('.composer textarea')
    const search = page.getByRole('button', { name: '联网搜索', exact: true })
    const sent = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SendTrackedMessageWithOptions').map(c => c.args))
    await input.fill('启动')
    await input.press('Enter')
    await expect(page.locator('.composer-hint')).toContainText('引导')
    await search.click()
    await expect(search).toHaveAttribute('aria-pressed', 'true')
    await expect(search).toBeEnabled()
    await input.fill('/')
    await expect(page.locator('.composer-cmd')).toBeVisible()
    await input.press('Control+Enter')
    await input.press('Control+Enter')
    await expect(page.locator('.composer-cmd')).toBeHidden()
    await expect.poll(sent).toEqual([['e2e-session', '/', '', expect.any(String), [], { webSearch: true, steer: true }]])
    const image = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII='
    await page.locator('.composer input[type=file]').setInputFiles({ name: 'a.png', mimeType: 'image/png', buffer: Buffer.from(image, 'base64') })
    const file = page.locator('.composer-draft img')
    await expect(file).toBeVisible()
    await page.evaluate(() => {
      window.__queueHandlers.SendTrackedMessageWithOptions = async () => { throw new Error('引导被拒绝') }
    })
    await input.fill('  恢复草稿\n')
    await input.press('Meta+Enter')
    await expect(page.locator('.ant-message-error')).toContainText('发送失败')
    await expect(input).toHaveValue('  恢复草稿\n')
    await expect(file).toBeVisible()
    await page.evaluate(() => { delete window.__queueHandlers.SendTrackedMessageWithOptions })
    await input.fill('')
    await input.press('Meta+Enter')
    await expect(file).toHaveCount(0)
    await expect.poll(async () => (await sent()).length).toBe(3)
    expect((await sent())[2]).toEqual(['e2e-session', '', '', expect.any(String), [
      { name: 'a.png', mimeType: 'image/png', base64Data: `data:image/png;base64,${image}` },
    ], { webSearch: true, steer: true }])
  })

  test(`queue rejects stale moves, serializes clicks and displays edited raw receipt (${transport})`, async ({ page }) => {
    await page.goto(`/e2e/app.html?queueSmoke&transport=${transport}`)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
    const input = page.locator('.composer textarea')
    await input.fill('旧稿')
    await input.press('Enter')
    await expect(page.locator('.composer-hint')).toContainText('引导')
    await page.evaluate(() => {
      const id = String(window.__e2eCalls.find(c => c.method === 'SendTrackedMessage')!.args[3])
      window.__seedQueue([{ localId: 'rejected', content: '失效' }, { localId: id, content: '旧稿' }, { content: '无标识' }])
    })
    await page.locator('.queue-head').click()
    const rows = page.locator('.queue-row')
    const contents = rows.locator('.queue-content')
    await expect(rows.last().getByTitle('上移')).toBeDisabled()
    await rows.first().getByTitle('下移').click()
    await expect(page.locator('.ant-message-error')).toContainText('调整排队顺序失败')
    await expect(contents).toHaveText(['失效', '旧稿', '无标识'])
    await rows.nth(1).locator('.queue-edit').click()
    const editor = page.locator('.queued-editor textarea')
    await expect(editor).toHaveValue('旧稿')
    await editor.fill('**已编辑**')
    await page.getByRole('dialog').locator('.ant-btn-primary').click()
    await expect(contents).toHaveText(['失效', '**已编辑**', '无标识'])
    await page.evaluate(() => {
      const move = window.__queueHandlers.MoveQueuedMessage
      window.__queueHandlers.MoveQueuedMessage = async (...args) => {
        await new Promise<void>(resolve => { window.__releaseQueueRequest = resolve })
        return move(...args)
      }
    })
    await rows.nth(1).getByTitle('上移').click()
    await expect(rows.nth(1).getByTitle('下移')).toBeDisabled()
    await rows.nth(1).getByTitle('下移').evaluate(el => (el as HTMLButtonElement).click())
    await page.evaluate(() => window.__releaseQueueRequest!())
    await expect(contents).toHaveText(['**已编辑**', '失效', '无标识'])
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'MoveQueuedMessage'))).toHaveLength(2)
    await page.evaluate(() => {
      const [, localId, content] = window.__e2eCalls.find(c => c.method === 'EditQueuedMessage')!.args
      window.__seedQueue([])
      window.__e2eEmit('agent:user', { sessionId: 'e2e-session', messageId: 'edited', seq: 2001, content, localId })
    })
    const lastUser = page.locator('.msg-user').last()
    await expect(lastUser.locator('.msg-user-bubble')).toHaveText('**已编辑**')
    await lastUser.getByRole('button', { name: '原文', exact: true }).click()
    await expect(page.locator('.message-source')).toHaveText('**已编辑**')
  })
}

for (const transport of ['wails', 'web'] as const) {
  test.describe(`session consistency ${transport}`, () => {
    const fixture = `/e2e/app.html?transport=${transport}&switchSessions&fourTurns=long&webSearch`
    const second = { sessionId: 'second-session', userSeq: 35, seq: 36, messageId: 'reply-18' }
    const selectSecond = (page: Page) => page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()

    const split = { sessionId: 'second-session', userSeq: 3 }
    const toolEnd = { ...split, callId: 'pending', index: 0, toolName: 'glob', status: 'ok', content: '最后的结果' }
    const finished = { ...split, messageId: 'split-166', seq: 166, content: '最早的回复\n\n分页处的回复\n\n最近的回复\n\n继续输出' }

    test('a long tool turn reconnects to a single reply before and after done', async ({ page }) => {
      await page.goto(`${fixture}&running&splitTurn`)
      await selectSecond(page)
      const thread = page.locator('.thread-virtual')
      await expect(thread.locator('.caret')).toBeVisible()
      await expect(thread.locator('.tool-group-head')).toHaveCount(1)
      await expect(page.locator('.chat-turn-label')).toContainText('/ 2 轮')
      await expect(thread.locator('.msg-user-bubble').last()).toHaveText('长工具任务')
      const reply = thread.locator('.msg-assistant[data-turn="2"]')
      await expect(reply).toHaveCount(1)
      await expect(reply).toContainText(/最早的回复\s*分页处的回复\s*最近的回复/)
      await expect(reply.locator('.tool-group-title')).toHaveText('82 次工具调用 · 1 个运行中')
      await expectThreadBottom(page)
      await page.evaluate(({ toolEnd, split }) => {
        window.__e2eEmit('agent:tool', toolEnd)
        window.__e2eEmit('agent:delta', { ...split, content: '\n\n继续输出' })
      }, { toolEnd, split })
      await expect(reply).toContainText('继续输出')
      await expect(reply.locator('.tool-group-title')).toHaveText('82 次工具调用')
      await expect(thread.locator('.tool-group-head')).toHaveCount(1)
      await page.evaluate((data) => window.__e2eEmit('agent:done', data), finished)
      await expect(reply.locator('.turn-status')).toContainText('完成')
      await expect(reply).toHaveCount(1)
      await expect(thread.locator('.caret')).toHaveCount(0)
      await reply.locator('.tool-group-head').click()
      await expect(reply.locator('.tool-card.ok')).toHaveCount(82)
      for (const id of ['left', 'right']) {
        const card = reply.locator('.tool-card').filter({ hasText: `${id}.txt` })
        await card.locator('.tool-head').click()
        await expect(card).toContainText(`结果 ${id}`)
      }
      const last = reply.locator('.tool-card').last()
      await last.locator('.tool-head').click()
      await expect(last).toContainText('最后的结果')
    })

    test('loading an older long tool turn pairs results and keeps the next turn separate', async ({ page }) => {
      await page.goto(`${fixture}&splitTurn&older`)
      await selectSecond(page)
      const thread = page.locator('.thread-virtual')
      await expect(thread.getByText('新回答 12')).toBeVisible()
      await scrollToHistoryStart(page)
      await expect(thread.locator('.msg-user-bubble').first()).toHaveText('新问题 3')
      await expect(thread.locator('.tool-group-head')).toHaveCount(0)
      await thread.getByRole('button', { name: '加载更早消息' }).click()
      await expect(thread.getByText('长工具任务', { exact: true })).toBeAttached()
      await expect(thread.locator('.msg-assistant[data-turn="2"]')).toHaveCount(1)
      await expect(thread.locator('.msg-assistant[data-turn="2"] .tool-group-title')).toHaveText('82 次工具调用')
      await expect(thread.locator('.msg-assistant[data-turn="3"]')).toContainText('新回答 3')
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ListMessagePage' && c.args[0] === 'second-session')
        .map(c => c.args.slice(1)))).toEqual([[0, 10], [167, 10]])
      await expect(thread.getByRole('button', { name: /加载更早消息/ })).toHaveCount(0)
    })

    test('a long tool turn keeps live tool results if done beats history', async ({ page }) => {
      await page.goto(`${fixture}&running&splitTurn&holdHistory`)
      await selectSecond(page)
      await page.waitForFunction(() => window.__e2eCalls.some(c => c.method === 'ListMessagePage' && c.args[0] === 'second-session'))
      await page.evaluate(({ toolEnd, finished }) => {
        window.__e2eEmit('agent:tool', toolEnd)
        window.__e2eEmit('agent:done', finished)
      }, { toolEnd, finished })
      await expect(page.locator('.composer-actions .stop-btn')).toHaveCount(0)
      await page.evaluate(() => window.dispatchEvent(new Event('release-history')))
      const reply = page.locator('.msg-assistant[data-turn="2"]')
      await expect(reply).toHaveCount(1)
      await expect(reply.locator('.turn-status')).toContainText('完成')
      await expect(reply).toContainText('继续输出')
      await expect(reply.locator('.tool-group-title')).toHaveText('82 次工具调用')
      await reply.locator('.tool-group-head').click()
      const last = reply.locator('.tool-card').last()
      await last.locator('.tool-head').click()
      await expect(last).toContainText('pending.txt')
      await expect(last).toContainText('最后的结果')
    })

    test('done during history load settles the correct turn and replaces both prefixes', async ({ page }) => {
      await page.goto(`${fixture}&running&unevenHistory&holdHistory`)
      await selectSecond(page)
      await page.waitForFunction(() => window.__e2eCalls.some((c) => c.method === 'ListMessagePage' && c.args[0] === 'second-session'))
      await page.evaluate((turn) => {
        window.__e2eEmit('agent:delta', { ...turn, content: '末尾', reasoning: '仅结尾' })
        window.__e2eEmit('agent:done', { ...turn, content: '完整回复末尾', reasoning: '完整推理仅结尾' })
      }, second)
      await expect(page.locator('.composer-actions .stop-btn')).toHaveCount(0)
      await page.evaluate(() => window.dispatchEvent(new Event('release-history')))
      const reply = page.locator('.msg-assistant[data-turn="18"]')
      await expect(reply).toHaveCount(1)
      await expect(reply).toContainText('完整回复末尾')
      await expect(reply.locator('.turn-status')).toContainText('完成')
      await reply.locator('.reasoning-toggle').click()
      await expect(reply).toContainText('完整推理仅结尾')
      await expect(page.locator('.caret, .composer-actions .stop-btn')).toHaveCount(0)
    })

    test('done with more pending during history load leaves the previous reply settled', async ({ page }) => {
      await page.goto(`${fixture}&running&unevenHistory&holdHistory`)
      await selectSecond(page)
      await page.waitForFunction(() => window.__e2eCalls.some(c => c.method === 'ListMessagePage' && c.args[0] === 'second-session'))
      await page.evaluate((turn) => {
        window.__e2eEmit('agent:done', { ...turn, content: '交接前已完成', more: true, queueRevision: 2 })
      }, second)
      await expect(page.locator('.composer-actions .stop-btn').filter({ hasText: '停止' })).toBeVisible()
      await page.evaluate(() => window.dispatchEvent(new Event('release-history')))
      const reply = page.locator('.msg-assistant[data-turn="18"]')
      await expect(reply).toContainText('交接前已完成')
      await expect(reply.locator('.msg-actions')).toHaveCount(1)
      await expect(reply.locator('.caret')).toHaveCount(0)
    })

    test('done before the first live delta prevents a stale running tail', async ({ page }) => {
      await page.goto(`${fixture}&running&unevenHistory&holdHistory`)
      await selectSecond(page)
      await page.waitForFunction(() => window.__e2eCalls.some((c) => c.method === 'ListMessagePage' && c.args[0] === 'second-session'))
      await page.evaluate((turn) => window.__e2eEmit('agent:done', { ...turn, content: '已经完成' }), second)
      await expect(page.locator('.composer-actions .stop-btn')).toHaveCount(0)
      await page.evaluate(() => window.dispatchEvent(new Event('release-history')))
      await expect(page.locator('.msg-assistant').last()).toContainText('已经完成')
      await expect(page.locator('.caret, .composer-actions .stop-btn')).toHaveCount(0)
    })

    test('manual compaction stays busy across session switches and ends in the background', async ({ page }) => {
      const errors: string[] = []
      page.on('pageerror', error => errors.push(error.message))
      await page.goto(fixture)
      await expect(page.locator('.thread-virtual')).toBeVisible()
      await page.evaluate(() => {
        const h = window.__e2eHandlers
        const state = h.SessionRunState
        h.CompactSession = async (sessionId) => {
          const progress = { sessionId, manual: true, sync: true, model: 'summary', startedAt: Date.now(), runes: 0 }
          const snapshot = { sessionId, running: true, queueRevision: 1, pending: 0, items: [] }
          h.SessionRunState = async id => id === sessionId ? { ...snapshot, compacting: progress, queued: [] } : state(id)
          window.__e2eEmit('agent:queued', snapshot)
          window.__e2eEmit('agent:compacting', progress)
          await new Promise<void>(resolve => window.addEventListener('finish-test-compaction', () => resolve(), { once: true }))
          h.SessionRunState = state
          window.__e2eEmit('agent:compacting', { ...progress, finished: true })
          window.__e2eEmit('agent:queued', { ...snapshot, running: false, queueRevision: 2 })
          return { summarizedUntil: 8, summaryRunes: 12 }
        }
      })
      const row = page.locator('.session-row').filter({ hasText: 'E2E 会话' })
      const badge = row.locator('.session-state')
      const progress = page.locator('.status-chip.working')
      await page.locator('.composer textarea').fill('/compact')
      await page.locator('.composer-cmd-item').filter({ hasText: '压缩历史' }).click()
      await expect(progress).toContainText('summary')
      await selectSecond(page)
      await expect(progress).toBeHidden()
      await expect(badge).toHaveText('进行中')
      await row.locator('.session-row-title').click()
      await expect(progress).toContainText('正在手动压缩')
      await expect(badge).toHaveText('进行中')
      await selectSecond(page)
      await expect(progress).toBeHidden()
      await expect(badge).toHaveText('进行中')
      await page.evaluate(() => window.dispatchEvent(new Event('finish-test-compaction')))
      await expect(badge).toHaveText('空闲')
      expect(errors).toEqual([])
    })

    test('queue revisions protect live events and cancel the final handoff', async ({ page }) => {
      await page.goto(fixture)
      await expect(page.locator('.thread-virtual')).toBeVisible()
      await page.evaluate(() => {
        const h = window.__e2eHandlers
        const state = h.SessionRunState
        h.SessionRunState = async (id) => {
          const old = await state(id)
          if (id === 'second-session') await new Promise<void>((resolve) => { window.__releaseQueueRequest = resolve })
          return old
        }
      })
      await selectSecond(page)
      await page.waitForFunction(() => Boolean(window.__releaseQueueRequest))
      await page.evaluate(() => window.__e2eEmit('agent:queued', {
        sessionId: 'second-session', queueRevision: 3, running: true, activeUserSeq: 9, pending: 1, items: [{ localId: 'q', content: '待取消' }],
      }))
      await expect(page.locator('.queue-head')).toBeVisible()
      await page.evaluate(() => window.__releaseQueueRequest?.())
      await expect(page.locator('.thread-virtual')).toBeVisible()
      await expect(page.locator('.queue-head')).toBeVisible()
      // 第 5 轮已开始，历史仍只包含前 4 轮。
      await expect(page.locator('.msg-assistant[data-turn="4"] .msg-actions')).toHaveCount(1)
      await page.evaluate(() => {
        const sessionId = 'second-session'
        window.__e2eEmit('agent:user', { sessionId, seq: 300, messageId: 'u', content: '本轮' })
        window.__e2eEmit('agent:done', { sessionId, userSeq: 300, seq: 301, messageId: 'a', content: '本轮回答', more: true, queueRevision: 4 })
        window.__e2eEmit('agent:queued', { sessionId, pending: 0, items: [], running: false, queueRevision: 5 })
        window.__e2eEmit('agent:queued', { sessionId, pending: 1, items: [{ localId: 'q', content: '迟到' }], running: true, queueRevision: 3 })
      })
      await expect(page.locator('.msg-assistant').last()).toContainText('本轮回答')
      await expect(page.locator('.queue-head, .composer-actions .stop-btn')).toHaveCount(0)
      await expect(page.locator('.turn-status').last()).toContainText('完成')
      await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
      const background = page.locator('.session-row').filter({ hasText: '另一段长对话' })
      await page.evaluate(() => window.__e2eEmit('agent:user', { sessionId: 'second-session', seq: 302, messageId: 'u302', content: '后台' }))
      await expect(background.locator('.session-state')).toHaveText('进行中')
      await page.evaluate(() => window.__e2eEmit('agent:queued', { sessionId: 'second-session', running: false, queueRevision: 7, pending: 0 }))
      await expect(background.locator('.session-state')).not.toHaveText('进行中')
    })

    test('stale list preserves search, does not block selection or fan out run queries', async ({ page }) => {
      await page.goto(fixture)
      await expect(page.locator('.thread-virtual')).toBeVisible()
      await page.evaluate(() => {
        const h = window.__e2eHandlers
        // StrictMode 在开发环境会重复挂载，单独统计一次 done 引发的请求。
        window.__e2eCalls.length = 0
        const get = h.ListSessions
        h.ListSessions = async () => {
          const old = await get()
          await new Promise<void>((resolve) => { window.__releaseQueueRequest = resolve })
          return old
        }
        window.__e2eEmit('agent:done', { sessionId: 'e2e-session', userSeq: 7, messageId: 'message-8', content: '完成', seq: 8 })
      })
      await page.waitForFunction(() => Boolean(window.__releaseQueueRequest))
      const search = page.getByRole('button', { name: '联网搜索', exact: true })
      await search.click()
      await expect(search).toHaveAttribute('aria-pressed', 'true')
      await expect(search).toBeEnabled()
      const refresh = await page.evaluate(() => window.__e2eCalls.map((c) => c.method))
      expect(refresh.filter((m) => m === 'ListSessions')).toHaveLength(1)
      expect(refresh).not.toContain('SessionRunState')
      await selectSecond(page)
      await expect(page.locator('.chat-head-title')).toHaveText('另一段长对话')
      await page.evaluate(() => window.__releaseQueueRequest?.())
      await expect(page.locator('.thread-virtual')).toBeVisible()
      await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
      await expect(search).toHaveAttribute('aria-pressed', 'true')
      await expect(page.locator('.thread-virtual')).toBeVisible()
      const calls = await page.evaluate(() => window.__e2eCalls.map((c) => c.method))
      expect(calls.filter((m) => m === 'ListSessions')).toHaveLength(1)
    })

    test('failed image send never adds the old image to the next draft', async ({ page }) => {
      await page.goto(fixture)
      const input = page.locator('.composer textarea')
      await expect(input).toBeVisible()
      await page.evaluate(() => {
        const h = window.__e2eHandlers
        h.SendTrackedMessage = () => new Promise((_, reject) => {
          window.__releaseQueueRequest = () => {
            h.SendTrackedMessage = async () => {}
            reject(new Error('拒绝发送'))
          }
        })
      })
      await page.locator('.composer input[type=file]').setInputFiles({
        name: 'first.png', mimeType: 'image/png',
        buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=', 'base64'),
      })
      await expect(page.locator('.composer-draft img')).toBeVisible()
      await input.fill('旧的图文')
      await input.press('Enter')
      await page.waitForFunction(() => Boolean(window.__releaseQueueRequest))
      await input.fill('新的纯文本')
      await page.evaluate(() => window.__releaseQueueRequest?.())
      await expect(page.getByText('恢复草稿')).toBeDisabled()
      await expect(page.locator('.composer-draft img')).toHaveCount(0)
      await input.press('Enter')
      await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter((c) => c.method === 'SendTrackedMessage').at(-1)?.args[4])).toEqual([])
      await page.getByText('恢复草稿').click()
      await expect(input).toHaveValue('旧的图文')
      await expect(page.locator('.composer-draft img')).toBeVisible()
    })

    test('retry clears stale compaction progress and unsaved assistant previews', async ({ page }) => {
      await page.goto(fixture)
      await expect(page.locator('.thread-virtual')).toBeVisible()
      const progress = { sessionId: 'e2e-session', startedAt: Date.now(), model: 'test', manual: true, sync: false }
      const status = page.locator('.status-chip.working')
      const emit = (attempt: number, runes: number, reasoningRunes = 0, waitingRetry = false) =>
        page.evaluate((data) => window.__e2eEmit('agent:compacting', data), {
          ...progress, attempt, runes, reasoningRunes, waitingRetry, attemptStartedAt: Date.now(),
        })
      await emit(1, 2390)
      await expect(status).toContainText('已生成 2,390 字')
      await emit(1, 2390, 0, true)
      await expect(status).toContainText('等待第 1 次重试 · 上次正文 2,390 字')
      await emit(2, 0)
      await expect(status).toContainText('第 1 次重试 · 等待模型返回')
      await emit(2, 0, 26)
      await emit(1, 2600)
      await emit(2, 0, 12)
      await expect(status).toContainText('第 1 次重试 · 推理中 · 26 字')
      await emit(2, 0, 26, true)
      await emit(2, 0, 26)
      await expect(status).toContainText('等待第 2 次重试 · 上次推理 26 字')
      await emit(3, 0)
      await expect(status).toContainText('第 2 次重试 · 等待模型返回')
      await expect(status).not.toContainText('已生成 0 字')
      await emit(3, 108, 0)
      await expect(status).toContainText('第 2 次重试 · 已生成 108 字')
      await page.evaluate((data) => {
        window.__e2eEmit('agent:compacting', { ...data, finished: true })
        const { sessionId } = data
        window.__e2eEmit('agent:user', { sessionId, seq: 9, messageId: 'u9', content: '问题' })
        window.__e2eEmit('agent:delta', { sessionId, userSeq: 9, content: '旧预览' })
        window.__e2eEmit('agent:delta', { sessionId, userSeq: 9, content: '', replace: true })
        window.__e2eEmit('agent:done', { sessionId, userSeq: 9, content: '', error: '首字前失败' })
      }, progress)
      await expect(page.locator('.thread')).toContainText('首字前失败')
      await expect(page.locator('.msg-assistant[data-turn="5"]')).toHaveCount(0)
    })

    for (const phase of ['before', 'after'] as const) {
      test(`automatic summary failure ${phase} reply clears busy state and keeps retry details`, async ({ page }) => {
        const errors: string[] = []
        page.on('pageerror', error => errors.push(error.message))
        await page.goto(fixture)
        await expect(page.locator('.thread-virtual')).toBeVisible()
        const progress = { sessionId: 'e2e-session', startedAt: Date.now(), model: 'deepseek-flash', manual: false, sync: false, runes: 0 }
        const cause = 'Anthropic 接口拒绝了 max_tokens（HTTP 400）'
        await page.evaluate(({ progress, cause, phase }) => {
          const { sessionId, startedAt } = progress
          window.__e2eEmit('agent:user', { sessionId, seq: 9, messageId: 'u9', content: '压缩回归' })
          if (phase === 'after') window.__e2eEmit('agent:delta', { sessionId, userSeq: 9, content: '已完成的回复' })
          window.__e2eEmit('agent:compacting', { ...progress, attempt: 1 })
          window.__e2eEmit('agent:retry', { sessionId, attempt: 1, maxAttempts: 1, delayMs: 1000, at: startedAt, error: cause })
          window.__e2eEmit('agent:compacting', { ...progress, attempt: 2 })
        }, { progress, cause, phase })
        const stop = page.locator('.composer-actions').getByRole('button', { name: /停止/ })
        await expect(stop).toBeVisible()
        await expect(page.locator('.status-chip.working')).toContainText('正在自动压缩')
        await expect(page.locator('.retry-drawer.active')).toContainText('正在重试')
        await page.evaluate(({ progress, cause, phase }) => {
          const { sessionId } = progress
          window.__e2eEmit('agent:compacting', { ...progress, attempt: 2, finished: true })
          const result = phase === 'before'
            ? { error: `自动压缩失败，本轮已中止，原始历史已保留：${cause}`, content: '' }
            : { compactionError: cause, content: '已完成的回复', messageId: 'a10', seq: 10 }
          window.__e2eEmit('agent:done', { sessionId, userSeq: 9, ...result })
          window.__e2eEmit('agent:compacting', { ...progress, attempt: 1, runes: 200 })
        }, { progress, cause, phase })
        await expect(stop).toHaveCount(0)
        await expect(page.locator('.status-chip.working')).toHaveCount(0)
        await expect(page.locator('.retry-head')).toContainText('本轮重试记录')
        const reply = page.locator('.msg-assistant[data-turn="5"]')
        if (phase === 'before') {
          await expect(reply).toHaveCount(0)
          await expect(page.locator('.msg-user').last()).toContainText(/本轮已中止.*max_tokens/)
        } else {
          await expect(reply).toContainText('已完成的回复')
          await expect(reply.locator('.turn-status')).toHaveText('完成')
          await expect(page.locator('.ant-message-warning')).toContainText('max_tokens')
        }
        await page.locator('.retry-head').click()
        await expect(page.locator('.retry-error')).toHaveText(cause)
        await page.evaluate(() => window.__e2eEmit('agent:user', { sessionId: 'e2e-session', seq: 11, messageId: 'u11', content: '新问题' }))
        await expect(page.locator('.retry-drawer')).toHaveCount(0)
        expect(errors).toEqual([])
      })
    }

    test('reading position survives trace and regeneration targets only the last question', async ({ page }) => {
      await page.goto(fixture)
      await expectThreadBottom(page)
      const thread = page.locator('.thread-virtual')
      await wheelThreadUp(page, 240)
      await expect(page.locator('.scroll-bottom')).toBeVisible()
      const top = await thread.evaluate((el) => el.scrollTop)
      expect(top).toBeGreaterThan(100)
      await page.locator('.chat-head .ant-segmented').getByText('轨迹').click()
      await expect(page.locator('.trace-pane')).toBeVisible()
      await page.locator('.chat-head .ant-segmented').getByText('对话').click()
      await expect(thread).toBeVisible()
      await expect.poll(() => thread.evaluate((el) => el.scrollTop)).toBeCloseTo(top, 0)
      await page.locator('.scroll-bottom').click()
      await expectThreadBottom(page)
      await expect(page.locator('.msg-assistant .anticon-redo')).toHaveCount(1)
      await page.locator('.msg-assistant[data-turn="4"] .anticon-redo').click()
      await expect.poll(() => page.evaluate(() => window.__e2eCalls.find((c) => c.method === 'RegenerateMessageWithOptions')?.args[1])).toEqual({ expectedUserId: 'message-7', webSearch: false })
    })
  })
}

for (const transport of ['wails', 'web'] as const) {
  test(`reply links containing tildes open without rewriting the URL (${transport})`, async ({ page, context }) => {
    const errors: string[] = []
    page.on('pageerror', (error) => errors.push(error.message))
    const urls = [
      'https://mobile.links.example.test/jobs/abc~~/',
      'https://links.example.test/jobs/def~~/?category=it&sort=new#results',
    ]
    // Intercept the first request from any new tab; never visit an external site.
    await context.route(/^https:\/\/(?:mobile\.)?links\.example\.test\//, (route) =>
      route.fulfill({ contentType: 'text/html', body: '<title>External fixture</title>' }))
    await page.setViewportSize({ width: 1440, height: 960 })
    await page.goto(`/e2e/app.html?transport=${transport}&fourTurns=short`)
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
    await page.evaluate((addresses) => {
      window.__e2eHandlers.OpenExternalURL = async () => undefined
      const turn = { sessionId: 'e2e-session', userSeq: 9 }
      window.__e2eEmit('agent:user', { ...turn, seq: 9, messageId: 'link-question', content: '查找岗位链接' })
      window.__e2eEmit('agent:done', { ...turn, messageId: 'link-reply', seq: 10,
        content: addresses.map((url, index) => `- [岗位 ${index + 1}](<${url}>)`).join('\n') })
    }, urls)

    for (const [index, url] of urls.entries()) {
      const link = page.getByRole('link', { name: `岗位 ${index + 1}`, exact: true })
      await expect(link).toHaveAttribute('href', url)
      if (transport === 'web') {
        const [popup] = await Promise.all([page.waitForEvent('popup'), link.click()])
        await expect(popup).toHaveURL(url)
        await popup.close()
      } else {
        await link.click()
        await expect.poll(() => page.evaluate(() => window.__e2eCalls
          .filter((call) => call.method === 'OpenExternalURL').map((call) => call.args[0]))).toEqual(urls.slice(0, index + 1))
      }
    }
    if (transport === 'web') {
      expect(await page.evaluate(() => window.__e2eCalls.some((call) => call.method === 'OpenExternalURL'))).toBe(false)
    } else {
      await page.evaluate(() => {
        window.__e2eHandlers.OpenExternalURL = async () => { throw new Error('默认浏览器未配置') }
      })
      await page.getByRole('link', { name: '岗位 1', exact: true }).click()
      await expect(page.getByText('打开链接失败：默认浏览器未配置')).toBeVisible()
    }
    expect(errors).toEqual([])
  })
}

for (const transport of ['wails', 'web'] as const) {
  test(`native web search updates one card and exposes searchable sources in the trace (${transport})`, async ({ page }, info) => {
    const errors: string[] = []
    page.on('pageerror', (error) => errors.push(error.message))
    await page.setViewportSize({ width: 1440, height: 960 })
    await page.goto(`/e2e/app.html?transport=${transport}&fourTurns=short&webSearch`)
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
    const turn = { sessionId: 'e2e-session', userSeq: 9 }
    const search = { id: 'web-1', revision: 1, status: 'running', steps: [{ kind: 'search', query: '最新天气预报' }] }
    const finished = { ...search, revision: 3, status: 'ok',
      steps: [...search.steps, { kind: 'open_page', url: 'https://example.org/weather' },
        { kind: 'find_in_page', query: '气温', url: 'https://example.org/weather' }],
      pages: [{ title: '城市预报', url: `https://example.org/${'x'.repeat(150)}` }],
      citations: [{ title: '气象公报', url: 'https://example.org/weather' }],
    }
    await page.evaluate(({ turn, search }) => {
      window.__e2eEmit('agent:user', { ...turn, seq: 9, messageId: 'question', content: '天气怎么样' })
      window.__e2eEmit('agent:search', { ...turn, sessionId: 'other', search })
    }, { turn, search })
    await expect(page.getByText('天气怎么样', { exact: true })).toBeVisible()
    const card = page.locator('.search-card')
    await expect(card).toHaveCount(0)
    await page.evaluate((payload) => window.__e2eEmit('agent:search', payload), { ...turn, search })
    await expect(card).toContainText('搜索中')
    await card.getByRole('button').click()
    await expect(card.locator('.search-detail')).toContainText('最新天气预报')
    await page.evaluate(({ turn, search, finished }) => {
      window.__e2eEmit('agent:search', { ...turn, search: finished })
      window.__e2eEmit('agent:search', { ...turn, search })
    }, { turn, search, finished })
    await expect(card).toHaveCount(1)
    await expect(card).toContainText('完成')
    await expect(card.locator('.search-detail')).toContainText('页内查找气温')
    const source = card.getByRole('link', { name: /气象公报/ })
    await expect(source).toHaveAttribute('href', 'https://example.org/weather')
    if (transport === 'wails') {
      await page.evaluate(() => { window.__e2eHandlers.OpenExternalURL = async () => undefined })
      await source.click()
      expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'OpenExternalURL')?.args)).toEqual(['https://example.org/weather'])
    } else {
      await expect(source).toHaveAttribute('target', '_blank')
      await expect(source).toHaveAttribute('rel', 'noopener noreferrer')
    }
    await checkLayout(page)
    await card.screenshot({ path: info.outputPath('search-card.png') })
    await page.evaluate((payload) => window.__e2eEmit('agent:done', payload), {
      ...turn, messageId: 'reply', seq: 10, content: '天气晴朗', searches: [finished],
    })
    await expect(page.locator('.msg-assistant[data-turn="5"]')).toContainText('天气晴朗')
    await expect(card).toHaveCount(1)
    await page.locator('.chat-head .ant-segmented').getByText('轨迹').click()
    await page.getByPlaceholder('搜索轨迹').fill('城市预报')
    const row = page.locator('.trace-row[data-kind="search"]')
    await expect(row).toHaveCount(1)
    await row.getByRole('button').click()
    await expect(row.getByRole('link', { name: /气象公报/ })).toHaveAttribute('href', 'https://example.org/weather')
    await expect(row).toContainText('第 5 轮')
    await page.setViewportSize({ width: 390, height: 844 })
    // resize 先改变视口，App 下一帧才移除桌面侧栏；此时行虽可见，却还不是手机布局。
    await expect(page.locator('.app-shell')).toHaveClass(/\bno-sidebar\b/)
    await expect(row).toBeVisible()
    expect(await row.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    expect(errors).toEqual([])
  })

  test(`Codex native web search distinguishes completion from a gateway failure (${transport})`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?transport=${transport}&fourTurns=short&webSearch`)
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
    const turn = { sessionId: 'e2e-session', userSeq: 9 }
    const search = { id: 'codex:one', revision: 1, status: 'running' }
    await page.evaluate(({ turn, search }) => {
      window.__e2eEmit('agent:user', { ...turn, seq: 9, messageId: 'search-user', content: '联网查一下' })
      window.__e2eEmit('agent:search', { ...turn, search })
    }, { turn, search })
    const card = page.locator('.search-card')
    await expect(card).toContainText('Codex 原生联网搜索')
    await card.getByRole('button').click()
    await expect(card).toContainText('正在等待供应商返回联网详情')
    const completed = { ...search, revision: 2, status: 'ok', steps: [{ kind: 'search', query: '隔离查询' }] }
    await page.evaluate(payload => window.__e2eEmit('agent:search', payload), { ...turn, search: completed })
    await expect(card).toHaveCount(1)
    await expect(card).toContainText('调用结束')
    await expect(card).toContainText('未提供可核对的来源')
    const failed = { ...completed, id: 'codex:two', status: 'error', error: '原生搜索接口不存在或不受支持，请确认网关支持 Base URL 下的 POST /alpha/search' }
    await page.evaluate(payload => window.__e2eEmit('agent:done', payload), {
      ...turn, messageId: 'search-reply', seq: 10, content: '查询已结束', searches: [completed, failed],
    })
    await page.locator('.chat-head .ant-segmented').getByText('轨迹').click()
    const row = page.locator('.trace-row[data-kind="search"]').filter({ hasText: '失败' })
    await expect(row).toHaveCount(1)
    await row.getByRole('button').click()
    await expect(row).toContainText('Codex 原生联网搜索')
    await expect(row).toContainText('POST /alpha/search')
  })

  test(`native web search restores live and saved records when switching sessions (${transport})`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?transport=${transport}&fourTurns=short&switchSessions`)
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      api.ListMessagePage = async (...args) => {
        const page = await list(...args) as { messages: Record<string, unknown>[] }
        const searches = [{ id: 'saved', revision: 2, status: 'ok', citations: [{ title: '保存的链接', url: 'https://example.org/history' }] }]
        page.messages = page.messages.map((m) => m.seq === 8 && args[0] === 'e2e-session' ? { ...m, searches } : m)
        return page
      }
      api.SessionRunState = async (id) => ({ running: id === 'second-session', activeUserSeq: id === 'second-session' ? 7 : 0, queueRevision: 2, pending: 0,
        searches: id === 'second-session' ? [{ sessionId: id, userSeq: 7,
          search: { id: 'active', revision: 2, status: 'running', steps: [{ kind: 'search', query: '后台查询' }] } }] : [],
      })
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const card = page.locator('.search-card')
    await expect(card).toContainText('后台查询')
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toHaveCount(1)
    await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
    await expect(card).toContainText('1 条引用')
    await card.getByRole('button').click()
    await expect(card).toContainText('供应商未返回搜索词')
    await expect(card).toContainText('保存的链接')
    await expect(card).not.toContainText('后台查询')
  })
}

test('file page downloads the selected original, preview and multiple entries via the same ticket endpoint', async ({ page }) => {
  await openApp(page, { width: 1440, height: 960 }, 'web')
  const files = { filesystem: { name: 'README.md', body: 'original file, not preview text' } }
  await serveWebDownloads(page, files)
  await page.getByRole('button', { name: '文件', exact: true }).click()
  const row = page.locator('tr[data-row-key="/workspace/README.md"]')
  const folder = page.locator('tr[data-row-key="/workspace/src"]')
  const toolbar = page.locator('.filesystem-toolbar')
  const menu = page.locator('.filesystem-context-menu')
  const download = async (button: Locator) => {
    const [file] = await Promise.all([page.waitForEvent('download'), button.click()])
    expect(new URL(file.url()).pathname).toMatch(/^\/api\/download\/[a-f0-9]{64}$/)
    expect(file.suggestedFilename()).toBe(files.filesystem.name)
    const chunks: Buffer[] = []
    for await (const chunk of await file.createReadStream()) chunks.push(Buffer.from(chunk))
    expect(Buffer.concat(chunks).toString()).toBe(files.filesystem.body)
  }
  await folder.click()
  await row.click({ button: 'right' })
  await expect(row.getByRole('checkbox')).toBeChecked()
  await expect(folder.getByRole('checkbox')).not.toBeChecked()
  await download(menu.getByRole('button', { name: /下载$/ }))
  const single = toolbar.getByRole('button', { name: /下载$/ })
  await expect(single).not.toContainText('压缩')
  await download(single)
  await row.dblclick()
  const preview = page.locator('.filesystem-preview-modal')
  await download(preview.getByRole('button', { name: /下载$/ }))
  await preview.locator('.ant-modal-close').click()
  await expect(preview).toBeHidden()
  files.filesystem = { name: 'selected-items.zip', body: 'archive fixture' }
  await folder.click({ modifiers: ['ControlOrMeta'] })
  await expect(toolbar.getByRole('button', { name: '压缩下载' })).toBeEnabled()
  await row.getByRole('button', { name: 'README.md 的操作' }).click()
  await download(menu.getByRole('button', { name: '压缩并下载所选项目' }))
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => /Download/.test(c.method)))).toEqual([
    ...Array(3).fill({ method: 'PrepareWebDownload', args: [{ scope: 'filesystem', paths: ['/workspace/README.md'] }] }),
    { method: 'PrepareWebDownload', args: [{ scope: 'filesystem', paths: ['/workspace/README.md', '/workspace/src'] }] },
  ])
})

test('web cancels download preparation before the browser takes over', async ({ page }) => {
  await openApp(page, { width: 1440, height: 960 }, 'web')
  await page.evaluate(() => {
    const network = window.fetch
    window.fetch = async (input, init) => {
      if (input !== '/api/download') return network(input, init)
      return new Promise<Response>((_, reject) => init?.signal?.addEventListener('abort', () => {
        document.body.dataset.preparation = 'cancelled'
        reject(new DOMException('cancelled', 'AbortError'))
      }))
    }
  })
  const downloads: string[] = []
  page.on('download', file => downloads.push(file.url()))
  await page.getByRole('button', { name: '文件', exact: true }).click()
  await page.locator('tr[data-row-key="/workspace/src"]').click()
  await page.getByRole('button', { name: '压缩下载' }).click()
  const cancel = page.getByRole('button', { name: '取消下载' })
  await cancel.click()
  await expect(page.locator('body')).toHaveAttribute('data-preparation', 'cancelled')
  await expect(cancel).toBeHidden()
  await expect(page.getByText(/下载失败|已发起下载/)).toHaveCount(0)
  expect(downloads).toEqual([])
})

for (const transport of ['wails', 'web'] as const) {
  test(`file downloads follow the desktop directory picker or browser (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', (error) => errors.push(error.message))
    await page.setViewportSize({ width: 1440, height: 960 })
    await page.goto(`/e2e/app.html?fourTurns=short&transport=${transport}`)
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      api.BrowseDirectories = async (path) => ({ path: path || '/home/test', parent: '/', dirs: [{ name: 'Downloads', path: '/home/test/Downloads' }] })
      api.SaveFileSystemDownload = async (_paths, directory) => ({ path: `${directory}/src.zip`, conflictToken: directory === '/home/test' ? 'zip' : undefined })
      api.ResolveDownloadConflict = async () => {}
      api.SaveWorkspaceDownload = async (_id, _paths, directory) => ({ path: `${directory}/selected-items.zip` })
      api.SavePreviewDownload = async (_id, path, directory) => ({ path: `${directory}/${path}` })
      const png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/lNUAAAAASUVORK5CYII='
      api.ReadWorkspaceBinary = async (_session, path) => ({ path, dataUrl: `data:image/png;base64,${png}`, mimeType: 'image/png', size: 68, truncated: false })
      api.WorkspacePathInfo = async () => ({ exists: true, isDir: false, size: 68 })
    })

    if (transport === 'web') await serveWebDownloads(page, {
      filesystem: { name: 'src.zip', body: 'fixture' },
      workspace: { name: 'selected-items.zip', body: 'workspace archive' },
      preview: { name: 'README.md', body: 'original Markdown resource' },
    })
    const singleDownload = /(?:^|\s)下载$/
    const picker = page.getByRole('dialog', { name: '选择下载目录' })
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => /Download/.test(c.method)))
    const download = async (action: Locator, filename: string) => {
      if (transport === 'web') {
        const [file] = await Promise.all([page.waitForEvent('download'), action.click()])
        expect(file.suggestedFilename()).toBe(filename)
        const stream = await file.createReadStream()
        const chunks: Buffer[] = []
        for await (const chunk of stream) chunks.push(Buffer.from(chunk))
        return Buffer.concat(chunks).toString()
      }
      await action.click()
      await expect(picker).toBeVisible()
    }
    const save = () => picker.getByRole('button', { name: '保存到此目录' }).click()

    await page.getByRole('button', { name: '文件', exact: true }).click()
    await page.locator('tr[data-row-key="/workspace/src"]').click()
    const zip = page.getByRole('button', { name: '压缩下载' })
    const zipBytes = await download(zip, 'src.zip')
    if (transport === 'wails') {
      await picker.getByRole('button', { name: /取\s*消/ }).click()
      expect(await calls()).toEqual([])
      await download(zip, 'src.zip')
      await save()
      const conflict = page.getByRole('dialog').filter({ hasText: '文件已存在，是否覆盖？' })
      await expect(conflict).toContainText('/home/test/src.zip')
      await conflict.getByRole('button', { name: /取\s*消/ }).click()
      await expect(conflict).toBeHidden()
      await expect(picker.getByRole('textbox')).toHaveValue('/home/test')
      await expect(picker.locator('.dir-picker-error')).toHaveCount(0)
      await expect(page.getByText(/已保存到：/)).toHaveCount(0)
      await picker.getByRole('button', { name: /Downloads$/ }).click()
      await save()
      await expect(picker).toBeHidden()
      await expect(page.getByText('已保存到：/home/test/Downloads/src.zip')).toBeVisible()
    } else expect(zipBytes).toBe('fixture')

    await page.getByRole('button', { name: '对话', exact: true }).click()
    await page.locator('.chat-head-actions .composer-icon-btn').first().click()
    const readme = page.locator('.files-row').filter({ hasText: 'README.md' })
    await readme.click()
    await page.locator('.files-row').filter({ hasText: 'src' }).click({ modifiers: ['ControlOrMeta'] })
    await readme.click({ button: 'right' })
    const sessionBytes = await download(page.getByRole('menuitem', { name: /下载 2 项$/ }), 'selected-items.zip')
    if (transport === 'wails') {
      await save()
      await expect(picker).toBeHidden()
    } else expect(sessionBytes).toBe('workspace archive')
    await page.locator('.ant-drawer-close').click()
    await page.evaluate(() => {
      const turn = { sessionId: 'e2e-session', userSeq: 9 }
      window.__e2eEmit('agent:user', { ...turn, seq: 9, messageId: 'download-question', content: '查看文件' })
      window.__e2eEmit('agent:done', { ...turn, seq: 10, messageId: 'download-reply', content: '[项目说明](README.md)\n\n![本地图示](photo.png)' })
    })

    const link = page.getByRole('link', { name: '项目说明' })
    await link.click({ button: 'right' })
    const original = await download(page.getByRole('menuitem', { name: singleDownload }), 'README.md')
    if (transport === 'wails') {
      await save()
      await expect(picker).toBeHidden()
    } else expect(original).toBe('original Markdown resource')

    await link.click()
    const preview = page.getByRole('dialog').filter({ hasText: 'README.md' })
    await expect(preview).toBeVisible()
    const fullFile = await download(preview.getByRole('button', { name: singleDownload }), 'README.md')
    if (transport === 'wails') {
      await save()
      await expect(picker).toBeHidden()
      await preview.locator('.ant-modal-close').click()
      await page.locator('.md-media-image-frame').filter({ has: page.getByRole('img', { name: '本地图示' }) }).click()
      await page.locator('.ant-image-preview-img').click({ button: 'right' })
      await download(page.getByRole('menuitem', { name: singleDownload }), 'photo.png')
      await save()
      await expect(picker).toBeHidden()
      expect(await calls()).toEqual([
        { method: 'SaveFileSystemDownload', args: [['/workspace/src'], '/home/test'] },
        { method: 'ResolveDownloadConflict', args: ['zip', false] },
        { method: 'SaveFileSystemDownload', args: [['/workspace/src'], '/home/test/Downloads'] },
        { method: 'SaveWorkspaceDownload', args: ['e2e-session', ['README.md', 'src'], '/home/test/Downloads'] },
        { method: 'SavePreviewDownload', args: ['e2e-session', 'README.md', '/home/test/Downloads'] },
        { method: 'SavePreviewDownload', args: ['e2e-session', 'README.md', '/home/test/Downloads'] },
        { method: 'SavePreviewDownload', args: ['e2e-session', 'photo.png', '/home/test/Downloads'] },
      ])
    } else {
      expect(fullFile).toBe('original Markdown resource')
      await expect(picker).toHaveCount(0)
      expect(await calls()).toEqual([
        { method: 'PrepareWebDownload', args: [{ scope: 'filesystem', paths: ['/workspace/src'] }] },
        { method: 'PrepareWebDownload', args: [{ scope: 'workspace', sessionId: 'e2e-session', paths: ['README.md', 'src'] }] },
        { method: 'PrepareWebDownload', args: [{ scope: 'preview', sessionId: 'e2e-session', paths: ['README.md'] }] },
        { method: 'PrepareWebDownload', args: [{ scope: 'preview', sessionId: 'e2e-session', paths: ['README.md'] }] },
      ])
    }
    expect(errors).toEqual([])
  })
}

for (const transport of ['wails', 'web'] as const) {
  test(`workspace move revalidates the relative parent breadcrumb (${transport})`, async ({ page }) => {
    await openApp(page, { width: transport === 'wails' ? 1440 : 390, height: 844 }, transport)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const file = { name: 'preview.png', path: 'docs/screenshots/preview.png', isDir: false, size: 1, modTime: 1700000000000 }
      const docs = { name: 'docs', path: 'docs', isDir: true }
      const screenshots = { name: 'screenshots', path: 'docs/screenshots', isDir: true }
      let moved = false
      api.BrowseDir = async (_, path) => {
        if (path === '.') return { path, parent: '', entries: [docs] }
        if (path === 'docs') return { path, parent: '.', entries: moved ? [screenshots, { ...file, path: 'docs/preview.png' }] : [screenshots] }
        if (path === 'docs/screenshots') return { path, parent: 'docs', entries: moved ? [] : [file] }
        throw new Error(`目录不存在：${path}`)
      }
      api.MoveWorkspace = async () => { moved = true }
    })
    await page.locator('.chat-head-actions .composer-icon-btn').first().click()
    const row = (name: string) => page.locator('.files-row').filter({ hasText: name })
    await row('docs').click()
    await row('screenshots').click()
    await page.getByRole('button', { name: 'preview.png 的操作', exact: true }).click()
    await page.getByRole('menuitem', { name: /移动$/ }).click()
    const picker = page.getByRole('dialog').filter({ hasText: '只能选择当前会话工作区内的文件夹' })
    await expect(picker.getByRole('textbox')).toHaveValue('docs/screenshots')
    await picker.getByRole('button', { name: 'docs', exact: true }).click()
    await expect(picker.getByRole('textbox')).toHaveValue('docs')
    await expect(picker.locator('.dir-picker-error')).toHaveCount(0)
    await picker.getByRole('button', { name: '移动到此目录' }).click()
    await expect(picker).toBeHidden()
    await expect(row('preview.png')).toHaveCount(0)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['BrowseDir', 'MoveWorkspace', 'BrowseDirectories'].includes(c.method)).slice(-4)))
      .toEqual([
        { method: 'BrowseDir', args: ['e2e-session', 'docs'] },
        { method: 'BrowseDir', args: ['e2e-session', 'docs'] },
        { method: 'MoveWorkspace', args: ['e2e-session', ['docs/screenshots/preview.png'], 'docs'] },
        { method: 'BrowseDir', args: ['e2e-session', 'docs/screenshots'] },
      ])
    await page.getByTitle('上级目录', { exact: true }).click()
    await expect(row('preview.png')).toBeVisible()
  })

  test(`workspace files support multi-select drag move and folder-picker move (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openWorkspaceDrawer(page, transport)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const original = api.BrowseDir
      api.BrowseDir = async (sessionId, path) => {
        const result = await original(sessionId, path) as { entries?: Array<Record<string, unknown>> }
        if (path === 'src') {
          result.entries = [
            ...(result.entries ?? []),
            { name: '第二个.txt', path: 'src/第二个.txt', isDir: false, editable: true, size: 0, modTime: 1700000000000 },
          ]
        }
        return result
      }
    })
    const row = (name: string) => page.locator('.files-row').filter({ hasText: name })
    await row('src').click()
    const target = row('项目 资料')
    const first = row('说明 文件.md')
    const second = row('第二个.txt')
    const moveCalls = () => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'MoveWorkspace').length)
    const beforeNoopDrop = await moveCalls()
    await first.dragTo(page.locator('.files-path'))
    await expect.poll(moveCalls).toBe(beforeNoopDrop)
    await first.click()
    await second.click({ modifiers: ['ControlOrMeta'] })
    await expect(first).toHaveClass(/multi-selected/)
    await expect(second).toHaveClass(/multi-selected/)
    await first.dragTo(target)
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'MoveWorkspace').at(-1)?.args)).toEqual(
      ['e2e-session', ['src/说明 文件.md', 'src/第二个.txt'], 'src/项目 资料'],
    )
    await expect(page.getByRole('button', { name: '新建文件夹', exact: true })).toBeEnabled()

    await first.click({ button: 'right' })
    await page.getByRole('menuitem', { name: /移动$/ }).click()
    const picker = page.getByRole('dialog').filter({ hasText: '只能选择当前会话工作区内的文件夹' })
    await expect(picker).toBeVisible()
    await expect(picker.getByRole('button', { name: '系统选择框' })).toHaveCount(0)
    await picker.getByRole('button', { name: '项目 资料', exact: true }).click()
    await picker.getByRole('button', { name: '移动到此目录' }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'MoveWorkspace').at(-1)?.args)).toEqual(
      ['e2e-session', ['src/说明 文件.md'], 'src/项目 资料'],
    )
    await page.getByRole('button', { name: '说明 文件.md 的操作', exact: true }).click()
    await expect(page.getByRole('menuitem', { name: /移动$/ })).toBeVisible()
    expect(errors).toEqual([])
  })

  test(`file page supports multi-select drag move and folder-picker move (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await openApp(page, { width: 1440, height: 1000 }, transport)
    await page.evaluate(() => {
      window.__e2eHandlers.BrowseDirectories = async path => ({
        path: String(path || '/workspace'),
        parent: path === '/workspace' ? '' : '/workspace',
        dirs: path === '/workspace' ? [{ name: 'src', path: '/workspace/src' }] : [],
        truncated: false,
      })
    })
    await page.getByRole('button', { name: '文件', exact: true }).click()
    const row = (path: string) => page.locator(`tr[data-row-key="${path}"]`)
    const readme = row('/workspace/README.md')
    const main = row('/workspace/Main.java')
    const src = row('/workspace/src')
    const fileMoveCalls = () => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'FileSystemMove').length)
    const beforeFileNoopDrop = await fileMoveCalls()
    await readme.dragTo(page.locator('.filesystem-pathbar'))
    await expect.poll(fileMoveCalls).toBe(beforeFileNoopDrop)
    await readme.click()
    await main.click({ modifiers: ['ControlOrMeta'] })
    await readme.dragTo(src)
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'FileSystemMove').at(-1)?.args)).toEqual(
      [['/workspace/README.md', '/workspace/Main.java'], '/workspace/src'],
    )
    await expect.poll(() => page.locator('.filesystem-table .ant-spin-spinning').count()).toBe(0)

    await readme.click({ button: 'right' })
    await page.locator('.filesystem-context-menu').getByRole('button', { name: /移动到…/ }).click()
    const picker = page.getByRole('dialog').filter({ hasText: '移动 1 项到…' })
    await expect(picker).toBeVisible()
    await expect(picker.getByRole('button', { name: '系统选择框' })).toHaveCount(transport === 'wails' ? 1 : 0)
    await picker.getByRole('button', { name: 'src', exact: true }).click()
    await picker.getByRole('button', { name: '移动到此目录' }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'FileSystemMove').at(-1)?.args)).toEqual(
      [['/workspace/README.md'], '/workspace/src'],
    )
    expect(errors).toEqual([])
  })

  test(`workspace folder move disables source subtree targets (${transport})`, async ({ page }) => {
    await openWorkspaceDrawer(page, transport)
    const source = page.locator('.files-row').filter({ hasText: 'src' })
    await source.getByRole('button', { name: 'src 的操作' }).click()
    await page.getByRole('menuitem', { name: /移动$/ }).click()
    const picker = page.getByRole('dialog').filter({ hasText: '源目录自身及子目录会置灰' })
    const confirm = picker.getByRole('button', { name: '移动到此目录' })
    await expect(confirm).toBeDisabled()
    await picker.locator('.dir-picker-crumb-btn').first().click()
    const sourceTarget = picker.locator('.dir-picker-row').filter({ hasText: 'src' })
    await expect(sourceTarget).toHaveAttribute('data-target-disabled', 'true')
    await picker.getByRole('textbox').fill('src/项目 资料')
    await picker.getByRole('textbox').press('Enter')
    await expect(picker.locator('.dir-picker-error')).toContainText('不能将项目移动到自身或其子目录')
    await sourceTarget.click()
    await expect(confirm).toBeDisabled()
    const childTarget = picker.locator('.dir-picker-row').filter({ hasText: '项目 资料' })
    await expect(childTarget).toHaveAttribute('data-target-disabled', 'true')
    await childTarget.click()
    await expect(picker.getByRole('textbox')).toHaveValue('src/项目 资料')
    await expect(picker.locator('.dir-picker-list')).toContainText('没有子目录')
    await expect(confirm).toBeDisabled()
    expect(await page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'MoveWorkspace'))).toEqual([])
  })

  test(`outer file folder move disables Windows source subtree targets (${transport})`, async ({ page }) => {
    await openApp(page, { width: 1440, height: 900 }, transport)
    await page.evaluate(() => {
      window.__e2eHandlers.FileSystemList = async path => ({
        path: String(path || 'C:\\workspace'), parent: '', truncated: false,
        entries: String(path || 'C:\\workspace').toLowerCase() === 'c:\\workspace'
          ? [{ name: 'source', path: 'C:\\workspace\\source', isDir: true }]
          : [],
      })
      window.__e2eHandlers.BrowseDirectories = async path => {
        const current = String(path || 'C:\\workspace')
        const key = current.replaceAll('\\', '/').toLowerCase()
        return {
          path: current, parent: key === 'c:/workspace' ? '' : 'C:\\workspace', truncated: false,
          dirs: key === 'c:/workspace'
            ? [{ name: 'source', path: 'c:/WORKSPACE/SOURCE' }]
            : key === 'c:/workspace/source'
              ? [{ name: 'child', path: 'C:/WORKSPACE/SOURCE/child' }]
              : [],
        }
      }
    })
    await page.getByRole('button', { name: '文件', exact: true }).click()
    const source = page.locator('.filesystem-table tbody tr').filter({ hasText: 'source' })
    await expect(source).toBeVisible()
    await source.click({ button: 'right' })
    await page.locator('.filesystem-context-menu').getByRole('button', { name: /移动到/ }).click()
    const picker = page.getByRole('dialog').filter({ hasText: '移动 1 项到…' })
    const confirm = picker.getByRole('button', { name: '移动到此目录' })
    const sourceTarget = picker.locator('.dir-picker-row').filter({ hasText: 'source' })
    await expect(sourceTarget).toHaveAttribute('data-target-disabled', 'true')
    await sourceTarget.click()
    const childTarget = picker.locator('.dir-picker-row').filter({ hasText: 'child' })
    await expect(childTarget).toHaveAttribute('data-target-disabled', 'true')
    await childTarget.click()
    await expect(confirm).toBeDisabled()
    expect(await page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'FileSystemMove'))).toEqual([])
  })
}

for (const [transport, theme] of [['wails', 'light'], ['web', 'dark']] as const) {
  test(`terminal reserves the bottom status strip and uses a compact shell font (${transport}, ${theme})`, async ({ page }) => {
    await page.addInitScript(mode => localStorage.setItem('lathe.theme', mode), theme)
    await openApp(page, { width: 1366, height: 860 }, transport)
    await page.getByRole('button', { name: '终端', exact: true }).click()
    await expect(page.getByRole('button', { name: '关闭终端' })).toBeVisible()
    await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
    const host = page.locator('.terminal-host')
    await expect(host.locator('.xterm-rows')).toContainText('pwd')
    await expect(host.locator('.xterm')).toHaveCSS('font-family', /ui-monospace/)
    const background = await host.evaluate(el => getComputedStyle(el).backgroundColor)
    await expect(host.locator('.xterm-viewport')).toHaveCSS('background-color', background)
    await expect(host.locator('.xterm-scrollable-element')).toHaveCSS('background-color', background)

    // 不能只测外框：FitAddon 多算的列会占用滚动条，多算的行会被宿主裁掉。
    const checkFit = () => expect.poll(() => host.evaluate(el => {
      const bounds = el.getBoundingClientRect()
      const screen = el.querySelector('.xterm-screen')!.getBoundingClientRect()
      const scrollbar = el.querySelector('.scrollbar.vertical')!.getBoundingClientRect()
      const last = el.querySelector('.xterm-rows > div:last-child')!.getBoundingClientRect()
      const strip = document.querySelector('.status-strip')!.getBoundingClientRect()
      const gap = bounds.bottom - last.bottom
      return {
        aligned: Math.abs(screen.left - bounds.left) < 1 && Math.abs(screen.top - bounds.top) < 1,
        clearOfScrollbar: screen.right <= scrollbar.left + 1,
        fullRows: gap >= -1 && gap < last.height + 1,
        aboveStatus: bounds.bottom <= strip.top + 1,
      }
    })).toEqual({ aligned: true, clearOfScrollbar: true, fullRows: true, aboveStatus: true })
    await checkFit()
    await page.setViewportSize({ width: 390, height: 844 })
    await checkFit()
  })
}

test('desktop terminal copies selection without interrupt even on clipboard failure', async ({ page }) => {
  await openApp(page, { width: 1366, height: 860 }, 'wails')
  await page.evaluate(() => {
    window.__e2eHandlers.StartTerminal = async () => ({ id: 't', shellId: 'bash', workDir: '/tmp', offset: 8, output: 'SELECTME' })
    window.__e2eHandlers.PollTerminal = () => new Promise(() => {})
    window.__e2eHandlers.WriteTerminal = async () => {}
    window.runtime!.ClipboardSetText = async text => {
      window.__e2eCalls.push({ method: 'ClipboardSetText', args: [text] })
      return true
    }
  })
  await page.getByRole('button', { name: '终端', exact: true }).click()
  const row = page.locator('.terminal-host .xterm-rows > div').first()
  await expect(row).toContainText('SELECTME')
  await row.dblclick({ position: { x: 12, y: 6 }, force: true })
  await page.keyboard.press('Control+c')
  const calls = (method: string) => page.evaluate(m => window.__e2eCalls.filter(c => c.method === m).map(c => c.args), method)
  await expect.poll(() => calls('ClipboardSetText')).toEqual([['SELECTME']])
  await page.evaluate(() => { window.runtime!.ClipboardSetText = async () => false })
  await page.keyboard.press('Control+c')
  await expect(page.locator('.ant-message')).toContainText('复制终端选区失败')
  expect(await calls('WriteTerminal')).toEqual([])
  await page.locator('.terminal-host .xterm-screen').click()
  await page.keyboard.press('Control+c')
  await expect.poll(() => calls('WriteTerminal')).toEqual([['t', '\x03']])
})

test('web terminal copies selection, preserves interrupt, pastes once and drops scrollback', async ({ page }) => {
  await openApp(page, { width: 1366, height: 860 }, 'web')
  await page.evaluate(() => {
    let copied = ''
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
      writeText: async (text: string) => { copied = text }, readText: async () => copied,
    } })
    const api = window.__e2eHandlers
    api.StartTerminal = async () => ({ id: 't', shellId: 'bash', workDir: '/tmp', offset: 500, output: 'history\r\n'.repeat(150) + 'SELECTME' })
    api.WriteTerminal = async () => {}
    api.PollTerminal = async (_, offset) => {
      if (offset === 500) {
        await new Promise(resolve => window.addEventListener('enter-editor', resolve, { once: true }))
        return { id: 't', output: '\x1b[?1049h\x1b[H\x1b[2JEDITOR', offset: 530 }
      }
      await new Promise(resolve => window.addEventListener('clear-screen', resolve, { once: true }))
      if (offset === 530) return { id: 't', cleared: true, output: 'FRESH', offset: 550 }
      return { id: 't', output: '\x1b[?1049h\x1b[?1049l DONE', offset: 580 }
    }
  })
  await page.getByRole('button', { name: '终端', exact: true }).click()
  const rows = page.locator('.terminal-host .xterm-rows')
  await expect(rows).toContainText('SELECTME')
  const row = await rows.locator('div').filter({ hasText: 'SELECTME' }).last().boundingBox()
  await page.mouse.dblclick(row!.x + 12, row!.y + row!.height / 2)
  await page.keyboard.press('Control+c')
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe('SELECTME')
  await page.keyboard.press('Control+Shift+v')
  const sent = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'WriteTerminal').map(c => c.args[1]).join(''))
  await expect.poll(sent).toBe('SELECTME')
  await page.locator('.terminal-host .xterm-screen').click()
  await page.keyboard.press('Control+c')
  await expect.poll(sent).toBe('SELECTME\x03')
  await page.evaluate(() => { navigator.clipboard.readText = async () => { throw new Error('权限不足') } })
  await page.keyboard.press('Control+v')
  await expect(page.locator('.ant-message')).toContainText('剪贴板')
  expect(await sent()).toBe('SELECTME\x03')
  await page.evaluate(() => window.dispatchEvent(new Event('enter-editor')))
  await expect(rows).toContainText('EDITOR')
  await page.evaluate(() => window.dispatchEvent(new Event('clear-screen')))
  await expect(rows).toContainText('FRESH')
  await page.evaluate(() => window.dispatchEvent(new Event('clear-screen')))
  await expect(rows).toContainText('DONE')
  await page.locator('.terminal-host .xterm-screen').hover()
  await page.mouse.wheel(0, -2000)
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
  await expect(rows).not.toContainText('history')
  await expect(rows).toContainText('FRESH')
})
