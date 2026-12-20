import { expect, test, type Locator } from '@playwright/test'

async function taskOffsets(reply: Locator) {
  return reply.evaluate((row) => {
    const tool = row.querySelector('.tool-group-head')!.getBoundingClientRect()
    const body = row.querySelector(':scope > .md-body')!.getBoundingClientRect()
    const cards = Array.from(row.querySelectorAll(':scope > .task-group > .activity-items > .msg-task'), card => card.getBoundingClientRect())
    return {
      positions: cards.map(card => Math.round(card.top - tool.bottom)),
      beforeBody: cards.length === 2 && cards.every(card => card.height > 0 && card.top >= tool.bottom && card.bottom <= body.top),
      bodyHeight: body.height,
    }
  })
}

for (const transport of ['wails', 'web']) {
  test(`${transport}: grouped searches and manual subagent cancellation stay independent`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const sessionId = 'e2e-session', originId = 'origin-9', userSeq = 9
    const start = Date.now() - 6000
    const command = { id: 'cmd', originId, kind: 'command', name: 'make', status: 'success', startedAt: start, finishedAt: start + 1000 }
    const run = { id: 'retry', originId, sessionId, name: 'reviewer', prompt: '审查变更', revision: 1, status: 'running', startedAt: start + 1000, retry: 96 }
    await page.evaluate(({ sessionId, userSeq, originId, command, run }) => {
      let failOnce = true
      window.__e2eHandlers.StopSubagentTask = async () => {
        if (failOnce) {
          failOnce = false
          throw new Error('测试取消失败，请重试')
        }
      }
      const emit = window.__e2eEmit
      emit('agent:user', { sessionId, seq: userSeq, messageId: originId, content: '搜索并审查' })
      for (const [index, toolName] of ['run_command_background', 'run_subagent'].entries()) {
        const call = { sessionId, userSeq, index, toolName, callId: `launch-${index}`, arguments: '{}' }
        emit('agent:tool', { ...call, status: 'running' })
        emit('agent:tool', { ...call, status: 'ok', content: '已启动' })
      }
      emit('agent:subagent', run)
      emit('agent:queued', { sessionId, running: true, activeUserSeq: userSeq, queueRevision: 2, pending: 0, tasks: [command] })
      emit('agent:delta', { sessionId, userSeq, content: '正在处理' })
      for (let i = 0; i < 3; i++) {
        const search = { id: `s-${i}`, revision: 1, status: 'running', steps: [{ kind: 'search', query: `资料 ${i}` }] }
        emit('agent:search', { sessionId, userSeq, search })
        const links = [{ title: `示例 ${i}`, url: `https://example.org/${i}` }]
        emit('agent:search', { sessionId, userSeq, search: { ...search, revision: 2, status: 'ok', pages: links, citations: i === 2 ? links : [] } })
      }
    }, { sessionId, originId, userSeq, command, run })
    const searches = page.locator('.search-group')
    const searchHead = searches.locator('.activity-group-head')
    await expect(searchHead).toHaveAttribute('aria-expanded', 'false')
    await expect(searchHead).toContainText('3 次联网搜索')
    await expect(searchHead).toContainText('1 条引用 · 全部完成')
    await searchHead.click()
    await expect(searches.locator('.search-card')).toHaveCount(3)
    await searches.locator('.search-card .tool-group-head').last().click()
    await expect(searches.locator('.search-detail')).toContainText('示例 2')
    await searchHead.click()
    const group = page.locator('.task-group')
    const header = group.locator('.activity-group-head')
    await expect(header).toContainText('2 个后台任务')
    await expect(header).toContainText('1 个完成 · reviewer 第 96 次重试')
    await expect(header).toHaveAttribute('aria-expanded', 'false')
    const expand = page.getByRole('button', { name: '展开会话状态栏', exact: true })
    if (await expand.isVisible()) await expand.click()
    const cancel = page.getByRole('button', { name: '取消子代理 reviewer', exact: true })
    await expect(cancel).toBeVisible()
    await page.locator('.subagent-link-row').screenshot({ path: testInfo.outputPath('cancel-row.png') })
    await cancel.click()
    await expect(page.getByText(/测试取消失败，请重试/).first()).toBeVisible()
    await expect(cancel).toBeEnabled()
    await cancel.click()
    await expect(cancel).toBeDisabled()
    await expect(header).toHaveAttribute('aria-expanded', 'false')
    await expect(header).toContainText('第 96 次重试')
    expect(await page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'StopSubagentTask').map(call => call.args)))
      .toEqual([[sessionId, run.id], [sessionId, run.id]])
    await page.evaluate(({ run, command, userSeq }) => {
      const stopped = { ...run, status: 'stopped', revision: 2, retry: 0, finishedAt: Date.now() }
      window.__e2eEmit('agent:subagent', stopped)
      window.__e2eEmit('agent:queued', { sessionId: run.sessionId, running: true, activeUserSeq: userSeq, queueRevision: 3, pending: 0,
        tasks: [command, { ...stopped, kind: 'subagent' }] })
    }, { run, command, userSeq })
    await expect(cancel).toHaveCount(0)
    await expect(header).toContainText('1 个已停止')
    await header.click()
    await expect(group.locator('.msg-task')).toHaveCount(2)
    await expect(group.locator('[data-task-id="retry"]')).toHaveClass(/stopped/)
    await expect(group.locator('[data-task-id="cmd"]')).toHaveClass(/success/)
    await expect(searchHead).toHaveAttribute('aria-expanded', 'false')
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(page.getByRole('button', { name: '打开会话状态面板', exact: true })).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1)
    expect(errors).toEqual([])
  })

  test(`${transport}: live Bash and steering stay on the same reply`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const expand = page.getByRole('button', { name: '展开会话状态栏', exact: true })
    if (await expand.isVisible()) await expand.click()
    const command = { sessionId: 'e2e-session', originId: 'input-9', id: 'build-9', command: 'make test',
      shellId: 'bash', startedAt: Date.now() - 4000, finishedAt: 0, status: 'running', output: '', revision: 0 }
    await page.evaluate(command => {
      const { sessionId, originId } = command
      const emit = window.__e2eEmit
      window.__e2eHandlers.StopBackgroundTask = async () => {}
      emit('agent:user', { sessionId, messageId: originId, seq: 9, content: '执行构建' })
      const call = { sessionId, userSeq: 9, toolName: 'run_command_background', callId: 'launch', arguments: '{}', index: 0 }
      emit('agent:tool', { ...call, status: 'running' })
      emit('agent:command', command)
      emit('agent:tool', { ...call, status: 'ok', content: '已启动' })
      emit('agent:command', { ...command, revision: 2, output: '正在构建' })
      emit('agent:command', { ...command, revision: 1, output: '旧输出' })
      emit('agent:command', { ...command, sessionId: 'second-session', id: 'unrelated' })
    }, command)
    const reply = page.locator('.msg-assistant[data-turn="5"]')
    const card = reply.locator('[data-task-id="build-9"]')
    await expect(card.locator('.msg-task-head')).toContainText('后台命令运行中')
    await expect(card).toHaveClass(/running/)
    await expect(card).not.toContainText('等待处理')
    await expect(card).not.toContainText('退出码')
    await card.locator('.msg-task-head').click()
    await expect(card.locator('pre')).toHaveText('正在构建')
    await expect(page.locator('.bg-task')).toHaveCount(1)
    await expect(page.locator('.bg-task-output')).toHaveText('正在构建')
    await card.screenshot({ path: testInfo.outputPath('running-bash.png') })
    await card.getByRole('button', { name: '取消后台命令' }).click()
    await expect(page.locator('.bg-task button')).toBeDisabled()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StopBackgroundTask').map(c => c.args)))
      .toEqual([[command.sessionId, command.id]])
    await page.evaluate(command => {
      const { sessionId } = command
      const emit = window.__e2eEmit
      const finished = { ...command, status: 'stopped', finishedAt: Date.now(), revision: 3, output: '最终输出' }
      emit('agent:command', finished)
      emit('agent:command', command)
      const task = { ...finished, name: command.command, kind: 'command' }
      emit('agent:queued', { sessionId, running: true, pending: 0, activeUserSeq: 9, queueRevision: 4, tasks: [task] })
      emit('agent:task', { sessionId, task, seq: 12, inTurnSeq: 9, messageId: 'notice', content: '已手动取消' })
      const steering = { sessionId, seq: 13, inTurnSeq: 9, messageId: 'guide', content: '补充说明' }
      emit('agent:user', steering)
      emit('agent:user', steering)
      emit('agent:delta', { sessionId, userSeq: 9, content: '已经收到' })
      emit('agent:done', { sessionId, userSeq: 9, messageId: 'answer', seq: 14, content: '已经收到', more: false })
    }, command)
    await expect(card).toHaveCount(1)
    await expect(card).toHaveClass(/stopped/)
    await expect(card.locator('pre')).toHaveText('已手动取消')
    await expect(page.locator('.bg-task.stopped')).toHaveCount(1)
    await expect(reply.locator('.msg-steering .msg-user-bubble')).toHaveText(['补充说明'])
    await expect(reply).toContainText('已经收到')
    await expect(page.locator('.msg-assistant')).toHaveCount(5)
    expect(errors).toEqual([])
  })

  test(`${transport}: replay keeps inline task results and the final reply in one turn`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width: 1280, height: 800 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      api.ListMessagePage = async (...args) => {
        const history = await list(...args) as { messages: Record<string, unknown>[] }
        if (args[0] !== 'second-session') return history
        const row = history.messages.find(message => message.seq === 7)!
        const message = (seq: number, role: string, content: string) => ({ ...row, seq, id: `inline-${seq}`, role, content })
        const notice = { status: 'success', originId: 'inline-7', startedAt: 1000, finishedAt: 5000 }
        const calls = ['run_command_background', 'run_subagent'].map((name, i) => ({ id: `call-${i}`, name, arguments: '{}' }))
        history.messages = [
          ...history.messages.filter(msg => Number(msg.seq) < 7),
          message(7, 'user', '处理两项后台结果'),
          { ...message(8, 'assistant', '正在核对。'), toolCalls: calls },
          ...calls.map((call, i) => ({ ...message(9 + i, 'tool', '已启动'), toolName: call.name, toolCallId: call.id })),
          { ...message(11, 'task_result', '审查已通过'), task: { ...notice, id: 'review', kind: 'subagent', name: 'review', startedAt: 2000 } },
          { ...message(12, 'task_result', '构建已通过'), task: { ...notice, id: 'build', kind: 'command', name: 'make', exitCode: 0 } },
          message(13, 'steer', '请再检查一次'),
          message(14, 'assistant', '两项均已完成。'),
        ]
        return history
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const reply = page.locator('.msg-assistant[data-turn="4"]')
    await expect(reply).toContainText('两项均已完成。')
    await expect(reply).toContainText('正在核对。')
    await expect(reply.locator('.msg-steering .msg-user-bubble')).toHaveText(['请再检查一次'])
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await reply.locator('.task-group > .activity-group-head').click()
    await expect(reply.locator('.msg-task-name')).toHaveText(['make', 'review'])
    for (const [id, text] of [['review', '审查已通过'], ['build', '构建已通过']]) {
      const card = reply.locator(`[data-task-id="${id}"]`)
      await card.locator('.msg-task-head').click()
      await expect(card.locator('pre')).toHaveText(text)
      await expect(card.getByTitle('删除通知与这一轮回复')).toHaveCount(0)
    }
    expect(errors).toEqual([])
  })

  test(`${transport}: subagent settings align and task cards return to the initiating tools in history`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      api.SessionSubAgents = async () => ({ enabled: ['long'], agents: [
        { id: 'short', name: 'test', description: 'test' },
        { id: 'long', name: 'reviewer-with-a-long-name-for-this-session', description: '检查输出' },
      ] })
      const list = api.ListMessagePage
      api.ListMessagePage = async (...args) => {
        const history = await list(...args) as { messages: Record<string, unknown>[] }
        if (args[0] !== 'second-session') return history
        const row = history.messages.find(message => message.seq === 7)!
        const message = (seq: number, role: string, content: string) => ({ ...row, seq, id: `saved-${seq}`, role, content })
        const calls = ['run_command_background', 'run_subagent'].map((name, i) => ({ id: `tool-${i}`, name, arguments: '{}' }))
        const notice = { status: 'success', originId: 'saved-7', startedAt: 1000, finishedAt: 5000 }
        history.messages = [
          ...history.messages.filter(msg => Number(msg.seq) < 7),
          message(7, 'user', '并行执行'), { ...message(8, 'assistant', ''), toolCalls: calls },
          ...calls.map((call, i) => ({ ...message(9 + i, 'tool', '已启动'), toolName: call.name, toolCallId: call.id })),
          { ...message(11, 'assistant', '两项任务已启动。'), continued: true },
          { ...message(12, 'task', '审查结果'), task: { ...notice, id: 'review', kind: 'subagent', name: 'test', startedAt: 2000 } },
          // 两条续跑各占一屏，验证滚到其中任意一段都停留在同一展示轮。
          message(13, 'assistant', '审查结束。\n\n'.repeat(36)),
          { ...message(14, 'task', '命令结果'), task: { ...notice, id: 'build', kind: 'command', name: 'make', exitCode: 0 } },
          message(15, 'assistant', '构建结束。\n\n'.repeat(36)),
        ]
        return history
      }
    })
    const second = page.locator('.session-row-title').filter({ hasText: '另一段长对话' })
    await second.click()
    const replies = page.locator('.msg-assistant[data-turn="4"]')
    await expect(replies).toHaveCount(3)
    const source = replies.first()
    const tasks = source.locator('.task-group > .activity-group-head')
    await expect(tasks).toHaveAttribute('aria-expanded', 'false')
    await expect(tasks).toContainText('全部完成')
    await tasks.click()
    await expect(source.locator('.msg-task-name')).toHaveText(['make', 'test'])
    await expect(page.locator('.msg-task')).toHaveCount(2)
    expect((await taskOffsets(source)).beforeBody).toBe(true)
    await expect(source.locator('.turn-status')).toHaveText('已接续后台任务')
    await expect(replies.nth(1)).toContainText('审查结束。')
    await expect(replies.nth(2)).toContainText('构建结束。')
    const expandContext = page.getByRole('button', { name: '展开会话状态栏', exact: true })
    if (await expandContext.isVisible()) await expandContext.click()
    const agents = page.locator('.session-config-agent')
    await expect(agents).toHaveCount(2)
    await page.evaluate(() => document.fonts.ready.then(() => true))
    for (const agent of await agents.all()) {
      const geometry = await agent.evaluate((card) => {
        const header = card.querySelector('.session-config-agent-head')!
        const controls = Array.from(header.querySelectorAll('.ant-checkbox, .session-config-agent-name, button'))
        const centers = controls.map((control) => {
          const rect = control.getBoundingClientRect()
          return (rect.top + rect.bottom) / 2
        })
        const description = document.createRange()
        description.selectNodeContents(card.querySelector('.session-config-agent-desc')!)
        const name = header.querySelector('.session-config-agent-name')!.getBoundingClientRect()
        return { count: centers.length, delta: Math.max(...centers) - Math.min(...centers),
          indent: Math.abs(description.getBoundingClientRect().left - name.left), overflow: header.scrollWidth - header.clientWidth }
      })
      expect(geometry.count).toBe(4)
      expect(geometry.delta).toBeLessThanOrEqual(1)
      expect(geometry.indent).toBeLessThanOrEqual(1)
      expect(geometry.overflow).toBeLessThanOrEqual(1)
    }
    await page.locator('.session-config-agents').screenshot({ path: testInfo.outputPath('agent-rows.png') })
    await source.screenshot({ path: testInfo.outputPath('saved-tasks.png') })
    await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
    await expect(page.locator('.msg-task')).toHaveCount(0)
    await second.click()
    await expect(source.locator('.msg-task-name')).toHaveText(['make', 'test'])
    await expect(page.locator('.msg-task')).toHaveCount(2)
    await expect(replies.nth(2)).toBeInViewport()
    await expect(replies.nth(1)).not.toBeInViewport()
    const label = page.locator('.chat-turn-label')
    const next = page.getByTitle('下一轮', { exact: true })
    await expect(label).toContainText('第 4 / 4 轮')
    await expect(next).toBeDisabled()
    await page.getByTitle('上一轮', { exact: true }).click()
    await expect(label).toContainText('第 3 / 4 轮')
    await expect(page.locator('.msg-assistant[data-turn="3"]')).toBeInViewport()
    await next.click()
    await expect(label).toContainText('第 4 / 4 轮')
    await expect(page.locator('.msg-user-bubble').filter({ hasText: '并行执行' })).toBeInViewport()
    await expect(replies.nth(2)).not.toBeInViewport()
    await page.locator('.chat-head .ant-segmented').getByText('轨迹').click()
    await expect(page.locator('.trace-row[data-kind="request"] .trace-turn')).toHaveText(
      [1, 2, 3, 4, 4, 4].map(n => `第 ${n} 轮`),
    )
    await expect(page.locator('.trace-row[data-kind="answer"] .trace-turn')).toHaveText(
      [1, 2, 3, 4, 4, 4].map(n => `第 ${n} 轮`),
    )
    await page.locator('.chat-head .ant-segmented').getByText('对话').click()
    await replies.nth(2).locator('.anticon-redo').click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(call => call.method === 'RegenerateMessageWithOptions')?.args[1])).toMatchObject({ expectedUserId: 'saved-14' })
    await expect(replies).toHaveCount(2)
    await expect(replies.nth(1)).toContainText('审查结束。')
    expect(errors).toEqual([])
  })

  test(`${transport}: live task cards stay below tools through streaming and handoff`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width: 1440, height: 900 })
    await page.goto(`/e2e/app.html?fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const sessionId = 'e2e-session', originId = 'launch', userSeq = 9
    const start = Date.now() - 4000
    const command = { originId, id: 'job', kind: 'command', name: 'make', status: 'success', exitCode: 0, startedAt: start, finishedAt: start + 2000 }
    const run = { sessionId, originId, id: 'review', name: 'test', prompt: '检查输出', status: 'running', revision: 1, startedAt: start + 1000 }
    await page.evaluate(({ sessionId, originId, userSeq, command, run }) => {
      const emit = window.__e2eEmit
      emit('agent:user', { sessionId, messageId: originId, seq: userSeq, content: '并行执行' })
      for (const [index, toolName] of ['run_command_background', 'run_subagent'].entries()) {
        const tool = { sessionId, userSeq, index, toolName, callId: `call-${index}`, arguments: '{}' }
        emit('agent:tool', { ...tool, status: 'running' })
        emit('agent:tool', { ...tool, status: 'ok', content: '已启动' })
      }
      emit('agent:subagent', run)
      emit('agent:queued', { sessionId, running: true, activeUserSeq: userSeq, queueRevision: 2, pending: 0, tasks: [command] })
      emit('agent:delta', { sessionId, userSeq, content: '回复开始。' })
    }, { sessionId, originId, userSeq, command, run })
    const replies = page.locator('.msg-assistant[data-turn="5"]')
    const source = replies.first()
    const review = source.locator('[data-task-id="review"]')
    const taskHead = source.locator('.task-group > .activity-group-head')
    await expect(taskHead).toHaveAttribute('aria-expanded', 'false')
    await expect(taskHead).toContainText('1 个运行中')
    await expect(review).toBeHidden()
    await expect(source.locator(':scope > .md-body')).toContainText('回复开始')
    await source.locator('.tool-group-head').click()
    await expect(source.locator('.tool-card')).toHaveCount(2)
    await source.locator('.tool-group-head').click()
    await expect(source.locator('.tool-card')).toHaveCount(0)
    const showPanel = page.getByRole('button', { name: '展开会话状态栏', exact: true })
    if (await showPanel.isVisible()) await showPanel.click()
    await page.locator('.subagent-link').filter({ hasText: run.prompt }).click()
    await expect(taskHead).toHaveAttribute('aria-expanded', 'true')
    await expect(source.locator('.msg-task-name')).toHaveText(['make', 'test'])
    await expect(review.locator('.msg-task-head')).toBeInViewport({ ratio: 1 })
    await expect(review.locator('.subagent-prompt')).toContainText('检查输出')
    const card = await review.elementHandle()
    const before = await taskOffsets(source)
    expect(before.beforeBody).toBe(true)
    await source.screenshot({ path: testInfo.outputPath('live-tasks.png') })
    const content = '回复开始。' + '\n\n回复内容继续增长。'.repeat(22) + '结束标记'
    await page.evaluate(payload => window.__e2eEmit('agent:delta', payload), { sessionId, userSeq, replace: true, content })
    await expect(source.locator(':scope > .md-body')).toContainText('结束标记')
    const after = await taskOffsets(source)
    expect(after.beforeBody).toBe(true)
    expect(after.bodyHeight).toBeGreaterThan(before.bodyHeight + 200)
    expect(after.positions).toEqual(before.positions)
    await page.evaluate(({ sessionId, userSeq, content, command, run }) => {
      const emit = window.__e2eEmit
      const result = { ...run, status: 'success', content: '审查完成', finishedAt: Date.now(), revision: 2 }
      emit('agent:subagent', result)
      const task = { ...result, kind: 'subagent' }
      emit('agent:queued', { sessionId, running: true, activeUserSeq: userSeq, pending: 0, queueRevision: 3, tasks: [command, task] })
      emit('agent:done', { sessionId, userSeq, messageId: 'answer-13', seq: 13, content, more: true, queueRevision: 4 })
      emit('agent:task', { sessionId, seq: 14, messageId: 'task-14', task: command, content: '命令完成' })
      emit('agent:delta', { sessionId, userSeq: 14, content: '自动续跑' })
      emit('agent:done', { sessionId, userSeq: 14, messageId: 'answer-15', seq: 15, content: '自动续跑', more: true, queueRevision: 5 })
      emit('agent:task', { sessionId, seq: 16, messageId: 'task-16', task, content: result.content })
      emit('agent:queued', { sessionId, running: true, activeUserSeq: 16, pending: 0, queueRevision: 6 })
      emit('agent:delta', { sessionId, userSeq: 16, content: '主助手继续' })
    }, { sessionId, userSeq, content, command, run })
    await expect(replies).toHaveCount(3)
    await expect(source).toContainText('结束标记')
    await expect(replies.nth(1)).toContainText('自动续跑')
    await expect(replies.nth(2)).toContainText('主助手继续')
    await expect(page.locator('.chat-turn-label')).toContainText('/ 5 轮')
    await expect(page.locator('.msg-task')).toHaveCount(2)
    await expect(source.locator('.msg-task-name')).toHaveText(['make', 'test'])
    expect(await review.evaluate((node, old) => node === old, card)).toBe(true)
    await expect(review.locator('.msg-task-head')).toHaveAttribute('aria-expanded', 'true')
    await expect(review).toContainText('审查完成')
    await page.setViewportSize({ width: 390, height: 844 })
    // 等待窄屏布局接管；视口尺寸刚改变时，桌面两侧栏仍可能把消息列挤到零宽。
    await expect(page.getByRole('button', { name: '打开会话状态面板', exact: true })).toBeVisible()
    expect((await taskOffsets(source)).beforeBody).toBe(true)
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1)
    expect(errors).toEqual([])
  })
}
