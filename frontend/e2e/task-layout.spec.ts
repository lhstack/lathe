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

// 读取实际排版顺序；每个片段仍共用原轮次的导航锚点和操作条。
async function expectTimeline(reply: Locator, expected: (string | RegExp)[]) {
  const blocks = reply.locator(':scope > :is(.md-body, .msg-steering, .tool-group, .search-card, .reasoning), :scope > div:not(.task-group) > div > .msg-task')
  await expect(blocks).toHaveText(expected)
  const layout = await blocks.evaluateAll(nodes => nodes.map(node => {
    const { top, bottom, right } = node.getBoundingClientRect()
    return { top, bottom, right, user: node.matches('.msg-steering') }
  }))
  const right = await reply.evaluate(node => node.getBoundingClientRect().right)
  for (const [i, block] of layout.entries()) {
    if (i) expect(block.top).toBeGreaterThanOrEqual(layout[i - 1].bottom - 1)
    if (block.user) expect(Math.abs(right - block.right)).toBeLessThanOrEqual(1)
  }
  await expect(reply.locator('.msg-steering .msg-turn')).toHaveCount(0)
  await expect(reply.locator('.msg-role-line .msg-turn').filter({ hasText: /第 \d+ 轮/ })).toHaveCount(1)
}

test('web: phone subagent lists keep long labels, task progress and controls separate', async ({ page }, info) => {
  await page.setViewportSize({ width: 320, height: 720 })
  await page.goto('/e2e/app.html?fourTurns=1&transport=web')
  await expect(page.locator('.msg-assistant')).toHaveCount(4)
  const name = 'reviewer-with-a-very-long-name-for-this-project'
  const run = { id: 'live', sessionId: 'e2e-session', originId: 'message-7', name, prompt: '检查变更：' + 'long-path/'.repeat(20),
    status: 'running', revision: 1, startedAt: Date.now() - 3000 }
  await page.evaluate(run => {
    const api = window.__e2eHandlers
    let agents = [
      { id: 'review', name: run.name, description: '审查项目中的逻辑错误和性能问题。'.repeat(6), allowBash: true },
      { id: 'docs', name: 'docs', description: '编写文档', allowBash: false },
    ]
    let enabled = ['review']
    api.SessionSubAgents = async () => ({ agents, enabled })
    api.SetSessionSubAgents = async (_, ids) => { enabled = ids as string[] }
    api.DeleteSubAgent = async id => {
      agents = agents.filter(agent => agent.id !== id)
      enabled = enabled.filter(item => item !== id)
    }
    window.__e2eEmit('agent:subagent', run)
  }, run)
  await page.getByRole('button', { name: '打开会话状态面板' }).click()
  const running = page.getByRole('region', { name: '运行中的子代理' })
  const definitions = page.getByRole('region', { name: '子代理', exact: true })
  const summary = running.locator('.subagent-link-meta')
  await expect(summary).toHaveText(/等待输出\d+s/)
  await page.evaluate(run => window.__e2eEmit('agent:subagent', { ...run, revision: 2, tools: [
    { sessionId: run.sessionId, callId: 'r', index: 0, toolName: 'read', arguments: '{}', status: 'running' },
  ] }), run)
  await expect(summary).toContainText('正在调用 read')
  await expect(running.locator('.bg-task-count')).toHaveText('1')
  await expect(definitions.locator('.bg-task-count')).toHaveText('1/2')
  await expect(definitions.getByRole('checkbox', { name: /Bash/ })).toBeChecked()
  await running.screenshot({ path: info.outputPath('mobile-subagent-run.png'), animations: 'disabled' })
  await definitions.screenshot({ path: info.outputPath('mobile-subagents.png'), animations: 'disabled' })
  const layout = await page.locator('.context-panel-body').evaluate(panel => {
    const clipped = ['.subagent-link-title strong', '.session-config-agent-name > span', '.session-config-agent-desc']
      .every(selector => {
        const label = panel.querySelector(selector)!
        return label.scrollWidth > label.clientWidth && label.clientWidth > 40
      })
    const buttons = panel.querySelectorAll('.session-config-agent-head button, .subagent-link-row button')
    return {
      clipped,
      touch: Array.from(buttons).every(button => button.clientWidth >= 40 && button.clientHeight >= 40),
      overflow: [panel, ...panel.querySelectorAll('.session-config-agents, .session-config-agent-head, .subagent-links, .subagent-link')]
        .filter(el => el.scrollWidth > el.clientWidth + 1).map(el => el.className),
    }
  })
  expect(layout).toEqual({ clipped: true, touch: true, overflow: [] })
  await definitions.getByRole('checkbox', { name: 'docs' }).check()
  await expect(definitions.locator('.bg-task-count')).toHaveText('2/2')
  await definitions.getByRole('button', { name: '删除子代理 docs' }).click()
  const confirm = page.getByRole('dialog').filter({ hasText: '删除子代理「docs」' })
  await confirm.getByRole('button', { name: /删\s*除/ }).click()
  await expect(definitions.locator('.bg-task-count')).toHaveText('1/1')
  await page.evaluate(run => window.__e2eEmit('agent:subagent', { ...run, revision: 3, content: '审查输出' }), run)
  await expect(summary).toContainText('正在输出')
  await running.getByRole('button', { name: /查看子代理/ }).click()
  await expect(running).toBeHidden()
  await expect(page.locator('[data-task-id="live"] .subagent-transcript')).toContainText('审查输出')
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['SetSessionSubAgents', 'DeleteSubAgent', 'StopSubagentTask'].includes(c.method))))
    .toEqual([{ method: 'SetSessionSubAgents', args: ['e2e-session', ['review', 'docs']] }, { method: 'DeleteSubAgent', args: ['docs'] }])
})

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
    await expect(page.locator('.subagent-link-meta')).toContainText('第 96 次重试')
    await page.locator('.subagent-link-row').screenshot({ path: testInfo.outputPath('cancel-row.png') })
    await cancel.click()
    await expect(page.getByText(/测试取消失败，请重试/).first()).toBeVisible()
    await expect(cancel).toBeEnabled()
    await cancel.click()
    await expect(cancel).toBeDisabled()
    await expect(page.locator('.subagent-link-status')).toHaveText('正在取消')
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
    const row = page.locator('.bg-task')
    await expect(row).toHaveText('make test')
    const details = row.getByRole('button', { name: '查看任务详情' })
    await details.click()
    const dialog = page.getByRole('dialog', { name: '后台任务详情' })
    await expect(dialog.locator('.bg-task-output')).toHaveText('正在构建')
    await dialog.locator('.ant-modal-close').click()
    await expect(dialog).not.toBeVisible()
    await card.screenshot({ path: testInfo.outputPath('running-bash.png') })
    // 在同一事件循环内打断打字机，工具还在执行；后到的结果必须回到已展开的原位。
    await page.evaluate(({ sessionId }) => {
      const emit = window.__e2eEmit
      const turn = { sessionId, userSeq: 9 }
      emit('agent:tool', { ...turn, toolName: 'read', callId: 'check', index: 1, status: 'running' })
      emit('agent:delta', { ...turn, content: '初步设计 🧩，已启动检查。', reasoning: '先看目录' })
      emit('agent:user', { sessionId, seq: 13, inTurnSeq: 9, messageId: 'guide', content: '嗯，就是这样设计' })
      emit('agent:delta', { ...turn, content: '这一段需要撤回'.repeat(40), reasoning: '撤回思考' })
    }, command)
    await expect(card.locator('pre')).toHaveText('正在构建')
    await expect(reply.locator('.md-body').first()).toHaveText('初步设计 🧩，已启动检查。')
    await expect(reply.locator('.tool-group-head')).toContainText('1 个运行中')
    await expect(reply.locator('.msg-actions')).toHaveCount(0)
    await reply.locator('.tool-group-head').click()
    await expect(reply.locator('.tool-card')).toHaveCount(2)
    await card.getByRole('button', { name: '取消后台命令' }).click()
    await expect(row.getByRole('button', { name: '停止后台任务' })).toBeDisabled()
    await expect(details).toBeEnabled()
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
      emit('agent:task', { sessionId, task, seq: 14, inTurnSeq: 9, messageId: 'notice', content: '已手动取消' })
      const turn = { sessionId, userSeq: 9 }
      const content = '初步设计 🧩，已启动检查。'
      emit('agent:delta', { ...turn, replace: true, content, reasoning: '先看目录' })
      emit('agent:tool', { ...turn, toolName: 'edit', callId: 'change', index: 2, status: 'ok' })
      emit('agent:tool', { ...turn, toolName: 'read', callId: 'check', index: 0, status: 'ok', content: '检查完成' })
      emit('agent:delta', { ...turn, content: '已修改并验证。', reasoning: '再修改' })
      emit('agent:user', { sessionId, seq: 13, inTurnSeq: 9, messageId: 'guide', content: '嗯，就是这样设计' })
      emit('agent:user', { sessionId, seq: 17, inTurnSeq: 9, messageId: 'package', content: '做完之后打个包吧' })
      // 引导后的下一次请求复用已经结算的调用 ID，也必须是独立的新工具。
      const build = { ...turn, toolName: 'bash', callId: 'change', index: 3 }
      emit('agent:tool', { ...build, status: 'running' })
      emit('agent:tool', { ...build, status: 'ok' })
      emit('agent:delta', { ...turn, content: '打包中' })
    }, command)
    await expect(reply.locator('.md-body')).toHaveText(['初步设计 🧩，已启动检查。', '已修改并验证。', '打包中'])
    await expect(reply.locator('.tool-group-head').first()).toHaveAttribute('aria-expanded', 'true')
    await expect(reply.locator('.tool-card')).toHaveCount(2)
    await expect(reply.locator('.tool-group-head').first()).not.toContainText('运行中')
    await expect(reply.locator('.caret')).toHaveCount(1)
    await expect(reply.locator('.turn-status')).toHaveCount(0)
    await page.evaluate(({ sessionId }) => {
      window.__e2eEmit('agent:done', { sessionId, userSeq: 9, messageId: 'answer', seq: 20,
        content: '初步设计 🧩，已启动检查。已修改并验证。打包完成。', reasoning: '先看目录再修改', more: false })
    }, command)
    await expect(card).toHaveCount(1)
    await expect(card).toHaveClass(/stopped/)
    await expect(card.locator('pre')).toHaveText('已手动取消')
    await expect(page.locator('.bg-task.stopped')).toHaveCount(1)
    await expect(reply.locator('.msg-steering .msg-user-bubble')).toHaveText(['嗯，就是这样设计', '做完之后打个包吧'])
    await expect(reply.locator('.md-body')).toHaveText(['初步设计 🧩，已启动检查。', '已修改并验证。', '打包完成。'])
    await expect(reply.locator('.msg-actions')).toHaveCount(1)
    await expect(reply.locator('.caret')).toHaveCount(0)
    await expect(reply.locator('.tool-group-head').first()).toHaveAttribute('aria-expanded', 'true')
    await reply.locator('.tool-group-head').first().click()
    for (const toggle of await reply.locator('.reasoning-toggle').all()) await toggle.click()
    await expectTimeline(reply, [
      /先看目录/, /2 次工具调用.*read/, /已手动取消/, '初步设计 🧩，已启动检查。', '嗯，就是这样设计',
      /再修改/, /1 次工具调用.*edit/, '已修改并验证。', '做完之后打个包吧', /1 次工具调用.*bash/, '打包完成。',
    ])
    await expect(reply).not.toContainText('撤回')
    await expect(page.locator('.chat-turn-label')).toContainText('/ 5 轮')
    await page.setViewportSize({ width: 1440, height: 1260 })
    await reply.screenshot({ path: testInfo.outputPath('steering-timeline.png') })
    await expect(page.locator('.msg-assistant')).toHaveCount(5)
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1)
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
          { ...message(13, 'steer', '请再检查一次'), createdAt: 6000 },
          { ...message(14, 'assistant', '两项均已完成。'), toolCalls: [{ id: 'late', name: 'run_command_background', arguments: '{}' }] },
          { ...message(15, 'tool', '已启动'), toolCallId: 'late', toolName: 'run_command_background' },
          { ...message(16, 'steer', '完成后打包'), createdAt: 9000 },
          { ...message(17, 'task_result', '测试结果'), task: { ...notice, id: 'verify', kind: 'command', name: 'test', startedAt: 7000, finishedAt: 10000 } },
          { ...message(18, 'assistant', '已打包。'), searches: [
            { id: 's1', segment: 0, revision: 2, status: 'ok', steps: [{ kind: 'search', query: '第一份资料' }] },
            { id: 's2', segment: 2, revision: 2, status: 'ok', steps: [{ kind: 'search', query: '打包资料' }] },
          ] },
        ]
        return history
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const reply = page.locator('.msg-assistant[data-turn="4"]')
    await expect(reply).toContainText('两项均已完成。')
    await expect(reply).toContainText('正在核对。')
    await expect(reply.locator('.msg-steering .msg-user-bubble')).toHaveText(['请再检查一次', '完成后打包'])
    await expect(reply.locator('.md-body')).toHaveText(['正在核对。', '两项均已完成。', '已打包。'])
    await expectTimeline(reply, [
      /第一份资料/, /2 次工具调用/, /2 个后台任务/, '正在核对。', '请再检查一次', /1 次工具调用/,
      /test/, '两项均已完成。', '完成后打包', /打包资料/, '已打包。',
    ])
    await expect(reply.locator('.msg-actions')).toHaveCount(1)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await reply.locator('.task-group > .activity-group-head').click()
    await expect(reply.locator('.msg-task-name')).toHaveText(['make', 'review', 'test'])
    for (const [id, text] of [['review', '审查已通过'], ['build', '构建已通过']]) {
      const card = reply.locator(`[data-task-id="${id}"]`)
      await card.locator('.msg-task-head').click()
      await expect(card.locator('pre')).toHaveText(text)
      await expect(card.getByTitle('删除通知与这一轮回复')).toHaveCount(0)
    }
    await page.evaluate(() => {
      window.__e2eHandlers.SetMessageFeedback = async () => {}
      window.__e2eHandlers.BranchSession = async () => ({ id: 'e2e-session' })
    })
    const actions = reply.locator('.msg-actions-buttons')
    await actions.locator('.msg-action').filter({ has: page.locator('.anticon-like') }).click()
    await actions.locator('.msg-action').filter({ has: page.locator('.anticon-fork') }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => ['SetMessageFeedback', 'BranchSession'].includes(c.method))))
      .toEqual([{ method: 'SetMessageFeedback', args: ['inline-18', 'good'] }, { method: 'BranchSession', args: ['second-session', 18] }])
    expect(errors).toEqual([])
  })

  test(`${transport}: remount resumes after the last guide, then replays and regenerates one turn`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width: 1440, height: 1080 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    const turn = { sessionId: 'second-session', userSeq: 7 }
    await page.evaluate(turn => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      const state = api.SessionRunState
      let done = false
      window.addEventListener('finish-reply', () => { done = true })
      const search = { id: 'search', segment: 0, status: 'ok', revision: 2, steps: [{ kind: 'search', query: '设计资料' }] }
      api.SessionRunState = async id => id !== turn.sessionId || done ? state(id) : {
        running: true, activeUserSeq: turn.userSeq, queueRevision: 5, pending: 0, searches: [{ ...turn, search }],
      }
      api.ListMessagePage = async (...args) => {
        const result = await list(...args) as { messages: Record<string, unknown>[] }
        if (args[0] !== turn.sessionId) return result
        const row = result.messages.find(m => m.seq === turn.userSeq)!
        const msg = (seq: number, role: string, content: string) => ({ ...row, seq, role, content, id: `m${seq}` })
        result.messages = [
          ...result.messages.slice(0, 6), msg(7, 'user', '给工作区加上文件操作'),
          { ...msg(8, 'assistant', '先梳理入口。'), toolCalls: [{ name: 'read', id: 'files', arguments: '{}' }], promptTokens: 10 },
          { ...msg(9, 'tool', '找到入口'), toolName: 'read', toolCallId: 'files' },
          msg(10, 'assistant', '右键打开目录。'), msg(11, 'steer', '嗯，就是这样设计'),
          { ...msg(12, 'assistant', '已修改。'), toolCalls: [{ name: 'edit', id: 'edit', arguments: '{}' }], promptTokens: 11 },
        ]
        if (done) result.messages.push(
          { ...msg(13, 'tool', '已保存'), toolName: 'edit', toolCallId: 'edit' },
          msg(14, 'assistant', '测试通过。'), msg(15, 'steer', '做完之后打个包吧'),
          { ...msg(16, 'assistant', '已打包。'), searches: [search], promptTokens: 12, completionTokens: 5 },
        )
        return result
      }
    }, turn)
    const select = (title: string) => page.locator('.session-row-title').filter({ hasText: title }).click()
    await select('另一段长对话')
    const reply = page.locator('.msg-assistant[data-turn="4"]')
    await expect(reply.locator('.caret')).toHaveCount(1)
    await expectTimeline(reply, [/设计资料/, /read/, /先梳理入口.*右键打开目录/, '嗯，就是这样设计', /运行中/, '已修改。'])
    await page.evaluate(turn => {
      const emit = window.__e2eEmit
      emit('agent:tool', { ...turn, index: 0, callId: 'edit', toolName: 'edit', status: 'ok', content: '已保存' })
      // 切回时已错过预览的“测试”，落库回执应只补齐第二段，而非追加一份完整前缀。
      emit('agent:delta', { ...turn, content: '通过。' })
      const guide = { sessionId: turn.sessionId, inTurnSeq: turn.userSeq, seq: 15, messageId: 'm15',
        content: '做完之后打个包吧', preceding: { content: '已修改。测试通过。', reasoning: '' } }
      emit('agent:user', guide)
      emit('agent:delta', { ...turn, content: '打包中。' })
      emit('agent:user', guide)
    }, turn)
    const prefix = ['先梳理入口。右键打开目录。', '已修改。测试通过。']
    await expect(reply.locator('.md-body')).toHaveText([...prefix, '打包中。'])
    await expect(reply.locator('.msg-actions')).toHaveCount(0)
    await page.evaluate(({ turn, prefix }) => {
      window.dispatchEvent(new Event('finish-reply'))
      window.__e2eEmit('agent:done', { ...turn, messageId: 'm16', seq: 16, queueRevision: 6, content: prefix.join('') + '已打包。' })
    }, { turn, prefix })
    const expected = [/设计资料/, /read/, prefix[0], '嗯，就是这样设计', /edit.*完成/, prefix[1], '做完之后打个包吧', '已打包。']
    await expectTimeline(reply, expected)
    await select('E2E 会话')
    await expect(reply.locator('.msg-steering')).toHaveCount(0)
    await select('另一段长对话')
    await expectTimeline(reply, expected)
    await expect(reply.locator('.msg-role-line')).toHaveCount(3)
    await expect(reply.locator('.msg-turn').filter({ hasText: '33 入 / 5 出' })).toHaveCount(1)
    await expect(reply.locator('.msg-actions')).toHaveCount(1)
    await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
    await page.locator('.thread-virtual').screenshot({ path: testInfo.outputPath('steering-replay.png') })
    await reply.locator('.msg-action').filter({ has: page.locator('.anticon-redo') }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'RegenerateMessageWithOptions').map(c => c.args)))
      .toEqual([[turn.sessionId, { webSearch: false, expectedUserId: 'm7' }]])
    await expect(page.locator('.msg-steering')).toHaveCount(0)
    await expect(page.locator('.thread-inner > .msg-user').last()).toContainText('给工作区加上文件操作')
    await expect(page.locator('.msg-assistant')).toHaveCount(3)
    expect(errors).toEqual([])
  })

  test(`${transport}: steering and completion racing a stale page preserve the tool and the guide exactly once`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width: 1280, height: 850 })
    await page.goto(`/e2e/app.html?switchSessions&running&fourTurns=1&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      let fresh = false
      api.ListMessagePage = async (...args) => {
        const result = await list(...args) as { messages: Record<string, unknown>[] }
        if (args[0] !== 'second-session') return result
        const row = result.messages[6]
        result.messages[7] = { ...row, id: 'start', seq: 8, role: 'assistant', content: '初步分析',
          toolCalls: [{ name: 'glob', id: 'lookup', arguments: '{}' }] }
        if (fresh) result.messages.push(
          { ...row, id: 'result', seq: 9, role: 'tool', toolCallId: 'lookup', toolName: 'glob', content: '查到了' },
          { ...row, id: 'guide', seq: 10, role: 'steer', content: '继续' },
        )
        else await new Promise<void>(resolve => {
          window.__releaseQueueRequest = () => { fresh = true; resolve() }
        })
        return result
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await page.waitForFunction(() => typeof window.__releaseQueueRequest === 'function')
    await page.evaluate(() => {
      const turn = { sessionId: 'second-session', userSeq: 7 }
      const emit = window.__e2eEmit
      emit('agent:tool', { ...turn, index: 0, callId: 'lookup', toolName: 'glob', status: 'ok', content: '查到了' })
      emit('agent:user', { sessionId: turn.sessionId, inTurnSeq: 7, seq: 10, messageId: 'guide', content: '继续',
        preceding: { content: '初步分析', reasoning: '' } })
      emit('agent:delta', { ...turn, content: '初步分析之后' })
      emit('agent:done', { ...turn, content: '初步分析初步分析之后', seq: 11, messageId: 'final', queueRevision: 2 })
    })
    await page.evaluate(() => window.__releaseQueueRequest!())
    const reply = page.locator('.msg-assistant[data-turn="4"]')
    await expectTimeline(reply, [/1 次工具调用.*glob.*完成/, '初步分析', '继续', '初步分析之后'])
    await expect(reply.locator('.caret')).toHaveCount(0)
    await expect(reply.locator('.msg-actions')).toHaveCount(1)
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
      const name = await agent.locator('.session-config-agent-name').getAttribute('title')
      await expect(agent.locator('.session-config-agent-head button')).toHaveCount(3)
      for (const action of ['调试', '编辑', '删除']) {
        await expect(agent.getByRole('button', { name: `${action}子代理 ${name}`, exact: true })).toBeVisible()
      }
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
      expect(geometry.count).toBe(5) // 勾选框、名称、调试、编辑、删除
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

for (const transport of ['wails', 'web']) {
  test(`${transport}: Codex 追加在流式、切回、结束重开时保持相同分段`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&nativeCodex&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      const sessionId = 'second-session'
      const turn = { sessionId, userSeq: 7 }
      const cmd = { ...turn, callId: 'codex:t:cmd', index: 0, toolName: 'codex_command', status: 'running' }
      const plan = { ...turn, callId: 'codex:t:plan', index: 1, toolName: 'codex_plan', status: 'ok', content: '新计划' }
      const cuts = [
        { id: 'first-guide', seq: 8, role: 'steer', content: '补充一', steeringBefore: { content: 4, reasoning: 4, tools: 1, searches: 0 } },
        { id: 'second-guide', seq: 9, role: 'steer', content: '补充二', steeringBefore: { content: 6, reasoning: 4, tools: 2, searches: 0 } },
      ]
      const reply = { content: '开头🧩中段结尾', reasoning: '计划🧰' }
      const done = { ...cmd, status: 'ok', content: '命令结果' }
      let stage = 0
      const cards = () => stage === 0 ? [cmd] : [done, plan]
      api.SessionRunState = async id => {
        if (id !== sessionId || stage === 2) return { running: false, activeUserSeq: 0, queueRevision: 4, pending: 0 }
        return { running: true, activeUserSeq: 7, queueRevision: 2, pending: 0, codexTools: cards(),
          preview: { ...turn, ...reply, revision: stage ? 3 : 1, content: stage ? reply.content : '开头' } }
      }
      api.ListMessagePage = async (...args) => {
        const result = await list(...args) as { messages: Record<string, unknown>[] }
        if (args[0] !== sessionId) return result
        const row = { ...result.messages[6], sessionId }
        result.messages.splice(6, 2, { ...row, nativeItems: cards() })
        if (stage) result.messages.push(...cuts.map(guide => ({ ...row, ...guide })))
        if (stage === 2) result.messages.push({ ...row, ...reply, role: 'assistant', id: 'final', seq: 10 })
        return result
      }
      window.addEventListener('test-guide', () => {
        stage = 1
        const emit = window.__e2eEmit
        const guide = (i: number) => emit('agent:user', { ...cuts[i], sessionId, inTurnSeq: 7, messageId: cuts[i].id })
        // 分界可能比打字机和增量先到。旧卡片在追加后才结束，仍属于第一段。
        guide(0)
        emit('agent:delta', { ...turn, revision: 2, content: '🧩中段' })
        emit('agent:tool', done)
        emit('agent:tool', plan)
        guide(1)
        emit('agent:delta', { ...turn, revision: 3, content: '结尾' })
      }, { once: true })
      window.addEventListener('test-finish', () => {
        stage = 2
        window.__e2eEmit('agent:done', { ...turn, ...reply, messageId: 'final', seq: 10, queueRevision: 4 })
      }, { once: true })
    })
    const target = page.locator('.session-row-title').filter({ hasText: '另一段长对话' })
    const other = page.locator('.session-row-title').filter({ hasNotText: '另一段长对话' }).first()
    const reply = page.locator('.msg-assistant[data-turn="4"]')
    const verify = async () => {
      await expect(reply).toHaveCount(1)
      await expectTimeline(reply, [/思考/, /1 次工具调用.*codex_command/, '开头🧩', '补充一', /1 次工具调用.*codex_plan/, '中段', '补充二', '结尾'])
      await expect(reply.locator('.msg-steering')).toHaveCount(2)
    }
    await target.click()
    await expect(reply.locator('.md-body')).toHaveText('开头')
    await page.evaluate(() => window.dispatchEvent(new Event('test-guide')))
    await verify()
    await other.click()
    await expect(reply.locator('.msg-steering')).toHaveCount(0)
    await target.click()
    await verify()
    await expect(reply.locator('.caret')).toHaveCount(1)
    await page.evaluate(() => window.dispatchEvent(new Event('test-finish')))
    await expect(reply.locator('.caret')).toHaveCount(0)
    await other.click()
    await expect(reply.locator('.msg-steering')).toHaveCount(0)
    await target.click()
    await verify()
    await expect(reply.locator('.msg-actions')).toHaveCount(1)
    expect(errors).toEqual([])
  })

  test(`${transport}: Codex 混合工具回放按追加前后分组`, async ({ page }) => {
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&nativeCodex&transport=${transport}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      api.ListMessagePage = async (...args) => {
        const result = await list(...args) as { messages: Record<string, unknown>[] }
        const sessionId = 'second-session'
        if (args[0] !== sessionId) return result
        const row = { ...result.messages[6], sessionId }
        const card = { sessionId, userSeq: 7, status: 'ok' }
        result.messages.splice(6, 2,
          { ...row, nativeItems: [
            { ...card, index: 0, callId: 'codex:t:cmd', toolName: 'codex_command' },
            { ...card, index: 2, callId: 'codex:t:plan', toolName: 'codex_plan' },
          ] },
          { ...row, id: 'call', seq: 8, role: 'assistant', content: '之前', toolCalls: [{ id: 'read-1', name: 'read', arguments: '{}' }] },
          { ...row, id: 'result', seq: 9, role: 'tool', content: '读取完成', toolCallId: 'read-1', toolName: 'read' },
          { ...row, id: 'guide', seq: 10, role: 'steer', content: '补充要求', steeringBefore: { content: 2, reasoning: 0, tools: 2, searches: 0 } },
          { ...row, id: 'end', seq: 11, role: 'assistant', content: '之后' },
        )
        return result
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const reply = page.locator('.msg-assistant[data-turn="4"]')
    await expectTimeline(reply, [/2 次工具调用.*read/, '之前', '补充要求', /1 次工具调用.*codex_plan/, '之后'])
    await reply.locator('.tool-group-head').first().click()
    await expect(reply.locator('.tool-card')).toHaveCount(2)
    await reply.locator('.tool-head').last().click()
    await expect(reply).toContainText('读取完成')
  })
}
