import { expect, test, type Locator, type Page } from '@playwright/test'

async function openChat(page: Page, transport: 'wails' | 'web', mobile = false) {
  const errors: string[] = []
  page.on('pageerror', error => errors.push(error.message))
  await page.setViewportSize(mobile ? { width: 390, height: 844 } : { width: 1440, height: 1000 })
  await page.goto(`/e2e/app.html?transport=${transport}`)
  await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
  await expect(page.locator('.tool-group-head').filter({ hasText: '12 次工具调用' })).toBeInViewport()
  return errors
}

// 首屏待办栏会改变消息区高度。等浏览器完成这段布局再选择点击位置。
async function stableToolGroup(page: Page) {
  const group = page.locator('.tool-group-head').filter({ hasText: '12 次工具调用' })
  await expect.poll(() => group.evaluate(async head => {
    const el = head.closest<HTMLElement>('.thread-virtual')!
    const position = () => [el.scrollTop, el.scrollHeight, el.clientHeight, head.getBoundingClientRect().top].join(',')
    const start = position()
    for (let i = 0; i < 5; i++) {
      await new Promise(requestAnimationFrame)
      if (position() !== start) return false
    }
    return Math.abs(el.scrollHeight - el.clientHeight - el.scrollTop) <= 1
      && el.getBoundingClientRect().bottom - head.getBoundingClientRect().bottom >= 90
  })).toBe(true)
  return group
}

async function expectNestedWheelHandoff(page: Page, scroller: Locator) {
  const thread = page.locator('.thread-virtual')
  await scroller.scrollIntoViewIfNeeded()
  const hoverScroller = async () => {
    const position = await scroller.evaluate(el => ({
      x: Math.max(1, el.clientWidth - 3),
      y: Math.max(1, Math.min(8, el.clientHeight - 2)),
    }))
    await scroller.hover({ position })
  }
  const range = await scroller.evaluate(el => el.scrollHeight - el.clientHeight)
  expect(range).toBeGreaterThan(40)

  await scroller.evaluate(el => { el.scrollTop = Math.floor((el.scrollHeight - el.clientHeight) / 2) })
  await hoverScroller()
  const innerStart = await scroller.evaluate(el => el.scrollTop)
  const outerStart = await thread.evaluate(el => el.scrollTop)
  const ancestorPositions = () => scroller.evaluate(el => {
    const thread = el.closest<HTMLElement>('.thread-virtual')!
    const positions: number[] = []
    for (let node = el.parentElement; node && node !== thread; node = node.parentElement) {
      if (node.scrollHeight > node.clientHeight) positions.push(node.scrollTop)
    }
    return positions
  })
  const ancestorsAtMiddle = await ancestorPositions()
  await page.mouse.wheel(0, 60)
  await expect.poll(() => scroller.evaluate(el => el.scrollTop)).toBeGreaterThan(innerStart)
  await expect.poll(async () => Math.abs(await thread.evaluate(el => el.scrollTop) - outerStart)).toBeLessThanOrEqual(1)
  expect(await ancestorPositions()).toEqual(ancestorsAtMiddle)
  await page.waitForTimeout(140)

  await thread.evaluate(el => { el.scrollTop = el.scrollHeight })
  await scroller.scrollIntoViewIfNeeded()
  await scroller.evaluate(el => {
    const thread = el.closest<HTMLElement>('.thread-virtual')!
    for (let node: HTMLElement | null = el; node && node !== thread; node = node.parentElement) node.scrollTop = 0
  })
  await hoverScroller()
  const topStart = await thread.evaluate(el => el.scrollTop)
  expect(topStart).toBeGreaterThan(40)
  await page.mouse.wheel(0, -120)
  await page.waitForTimeout(140)
  await expect.poll(() => thread.evaluate(el => el.scrollTop)).toBeLessThan(topStart - 40)

  await scroller.evaluate(el => {
    const thread = el.closest<HTMLElement>('.thread-virtual')!
    for (let node: HTMLElement | null = el; node && node !== thread; node = node.parentElement) node.scrollTop = node.scrollHeight
  })
  await hoverScroller()
  const bottomStart = await thread.evaluate(el => el.scrollTop)
  await page.mouse.wheel(0, 120)
  await expect.poll(() => thread.evaluate(el => el.scrollTop)).toBeGreaterThan(bottomStart + 40)
}

async function emitSearchScrollFixture(page: Page) {
  await page.evaluate(() => {
    const emit = window.__e2eEmit
    const sessionId = 'e2e-session'
    const userSeq = 2001
    emit('agent:user', { sessionId, seq: userSeq, messageId: 'search-scroll-user', content: '核对长搜索详情' })
    emit('agent:queued', { sessionId, running: true, activeUserSeq: userSeq, queueRevision: 1, pending: 0, steer: false, tasks: [] })
    const record = { id: 'scroll-search', revision: 1, status: 'running', steps: [{ kind: 'search', query: '长搜索详情' }] }
    emit('agent:search', { sessionId, userSeq, search: record })
    const pages = Array.from({ length: 64 }, (_, index) => ({ title: `资料来源 ${index + 1}`, url: `https://example.org/search/${index}` }))
    emit('agent:search', { sessionId, userSeq, search: { ...record, revision: 2, status: 'ok', pages, citations: pages.slice(0, 1) } })
    emit('agent:delta', { sessionId, userSeq, content: '搜索完成。' })
  })
}

async function emitSearchGroupScrollFixture(page: Page) {
  await page.evaluate(() => {
    const emit = window.__e2eEmit
    const sessionId = 'e2e-session'
    const userSeq = 2001
    emit('agent:user', { sessionId, seq: userSeq, messageId: 'search-group-scroll-user', content: '检查搜索列表' })
    emit('agent:queued', { sessionId, running: true, activeUserSeq: userSeq, queueRevision: 1, pending: 0, steer: false, tasks: [] })
    for (let index = 0; index < 12; index++) {
      const record = { id: `scroll-search-${index}`, revision: 1, status: 'running', steps: [{ kind: 'search', query: `资料 ${index + 1}` }] }
      emit('agent:search', { sessionId, userSeq, search: record })
      const pages = [{ title: `来源 ${index + 1}`, url: `https://example.org/group/${index}` }]
      emit('agent:search', { sessionId, userSeq, search: { ...record, revision: 2, status: 'ok', pages } })
    }
    emit('agent:delta', { sessionId, userSeq, content: '搜索列表已就绪。' })
  })
}

async function emitTaskScrollFixture(page: Page) {
  await page.evaluate(() => {
    const emit = window.__e2eEmit
    const sessionId = 'e2e-session'
    const originId = 'task-scroll-user'
    const userSeq = 2001
    const now = Date.now() - 5000
    emit('agent:user', { sessionId, seq: userSeq, messageId: originId, content: '检查后台任务' })
    const call = { sessionId, userSeq, index: 0, callId: 'scroll-command-launch', toolName: 'run_command_background', arguments: '{}' }
    emit('agent:tool', { ...call, status: 'running' })
    emit('agent:tool', { ...call, status: 'ok', content: '已启动' })
    const tasks = Array.from({ length: 12 }, (_, index) => ({
      id: `scroll-command-${index}`, originId, kind: 'command', name: `后台检查 ${index + 1}`,
      status: 'success', startedAt: now + index, finishedAt: now + index + 500,
    }))
    emit('agent:queued', { sessionId, running: true, activeUserSeq: userSeq, queueRevision: 1, pending: 0, steer: false, tasks })
    emit('agent:delta', { sessionId, userSeq, content: '后台检查完成。' })
  })
}

async function emitSubagentScrollFixture(page: Page) {
  await page.evaluate(() => {
    const emit = window.__e2eEmit
    const sessionId = 'e2e-session'
    const originId = 'subagent-scroll-user'
    const userSeq = 2001
    const now = Date.now() - 5000
    emit('agent:user', { sessionId, seq: userSeq, messageId: originId, content: '核对子代理报告' })
    const call = { sessionId, userSeq, index: 0, callId: 'scroll-subagent-launch', toolName: 'run_subagent', arguments: '{}' }
    emit('agent:tool', { ...call, status: 'running' })
    emit('agent:tool', { ...call, status: 'ok', content: '已启动' })
    emit('agent:queued', { sessionId, running: true, activeUserSeq: userSeq, queueRevision: 1, pending: 0, steer: false, tasks: [] })
    emit('agent:subagent', {
      sessionId, originId, id: 'scroll-subagent', name: 'reviewer', prompt: '核对长报告', revision: 1,
      status: 'success', startedAt: now, finishedAt: now + 4000,
      content: Array.from({ length: 54 }, (_, index) => `子代理报告第 ${index + 1} 段：${'证据与结论。'.repeat(10)}`).join('\n\n'),
    })
    emit('agent:delta', { sessionId, userSeq, content: '子代理检查完成。' })
  })
}

for (const [transport, mobile] of [['wails', false], ['web', true]] as const) {
  test(`${transport}${mobile ? ' phone' : ''}: search detail scroll boundaries hand off to chat`, async ({ page }) => {
    const errors = await openChat(page, transport, mobile)
    await emitSearchScrollFixture(page)
    const reply = page.locator('.msg-assistant').last()
    const card = reply.locator('.search-card')
    await expect(card).toHaveCount(1)
    await card.locator('.tool-group-head').click()
    const detail = card.locator('.search-detail')
    await expect(detail).toBeVisible()
    await expectNestedWheelHandoff(page, detail)
    expect(errors).toEqual([])
  })

  test(`${transport}${mobile ? ' phone' : ''}: search group list scroll boundaries hand off to chat`, async ({ page }) => {
    const errors = await openChat(page, transport, mobile)
    await emitSearchGroupScrollFixture(page)
    const reply = page.locator('.msg-assistant').last()
    const group = reply.locator('.search-group')
    await group.locator('.activity-group-head').click()
    const list = group.locator('.msg-tools.activity-items')
    await expect(list.locator('.search-card')).toHaveCount(12)
    await expectNestedWheelHandoff(page, list)
    expect(errors).toEqual([])
  })

  test(`${transport}${mobile ? ' phone' : ''}: background task scroll boundaries hand off to chat`, async ({ page }) => {
    const errors = await openChat(page, transport, mobile)
    await emitTaskScrollFixture(page)
    const reply = page.locator('.msg-assistant').last()
    const group = reply.locator('.task-group')
    await group.locator('.activity-group-head').click()
    const tasks = group.locator('.msg-tools.activity-items')
    await expect(tasks.locator('.msg-task')).toHaveCount(12)
    await expectNestedWheelHandoff(page, tasks)
    expect(errors).toEqual([])
  })

  test(`${transport}${mobile ? ' phone' : ''}: subagent transcript scroll boundaries hand off to chat`, async ({ page }) => {
    const errors = await openChat(page, transport, mobile)
    await emitSubagentScrollFixture(page)
    const reply = page.locator('.msg-assistant').last()
    const subagent = reply.locator('[data-task-id="scroll-subagent"]')
    await subagent.locator('.msg-task-head').click()
    const transcript = subagent.locator('.subagent-transcript')
    await expect(transcript).toBeVisible()
    await expectNestedWheelHandoff(page, transcript)
    expect(errors).toEqual([])
  })
}


for (const transport of ['wails', 'web'] as const) {
  test(`${transport}: tool group hands wheel scrolling to the conversation at its edges`, async ({ page }) => {
    const errors = await openChat(page, transport)
    const group = page.locator('.tool-group-head').filter({ hasText: '12 次工具调用' })
    await group.click()
    const tools = page.locator('.tool-group.open .msg-tools').first()
    await expect(tools.locator('.tool-card')).toHaveCount(12)
    await expectNestedWheelHandoff(page, tools)
    expect(errors).toEqual([])
  })
}
// 从真实点击开始采样，避免只比较最终位置，漏掉跳走又回来的帧。
async function clickWithoutJump(head: Locator) {
  const samples = await head.evaluateHandle(node => {
    const question = node.closest('.msg-assistant')!.previousElementSibling!
    const frames: number[][] = []
    const record = () => {
      frames.push([node.getBoundingClientRect().top, question.getBoundingClientRect().top])
      if (frames.length < 8) requestAnimationFrame(record)
    }
    node.addEventListener('click', record, { once: true, capture: true })
    return frames
  })
  await head.click()
  await expect.poll(() => samples.evaluate(frames => frames.length)).toBe(8)
  const frames = await samples.jsonValue()
  await samples.dispose()
  for (const frame of frames) {
    frame.forEach((y, i) => expect(Math.abs(y - frames[0][i]), JSON.stringify(frames)).toBeLessThanOrEqual(1))
  }
}

test('opening at the lower edge reveals just the first tool row', async ({ page }) => {
  const errors = await openChat(page, 'wails')
  const group = await stableToolGroup(page)
  const before = await group.evaluate(head => {
    const el = head.closest<HTMLElement>('.thread-virtual')!
    el.dispatchEvent(new WheelEvent('wheel', { deltaY: -300, bubbles: true }))
    el.scrollTop += head.getBoundingClientRect().bottom - el.getBoundingClientRect().bottom + 1
    return head.getBoundingClientRect().top
  })
  await expect(page.locator('.scroll-bottom')).toBeVisible()
  await group.click({ position: { x: 12, y: 12 } })
  await expect(group).toHaveAttribute('aria-expanded', 'true')
  const first = page.locator('.tool-group.open .tool-card').first()
  await expect(first).toBeInViewport({ ratio: 0.99 })
  const result = await first.evaluate(async card => {
    const thread = card.closest('.thread-virtual')!
    const title = card.closest('.tool-group')!.querySelector('.tool-group-head')!
    const frames = []
    for (let i = 0; i < 8; i++) {
      await new Promise(requestAnimationFrame)
      frames.push({ y: title.getBoundingClientRect().top, gap: thread.getBoundingClientRect().bottom - card.getBoundingClientRect().bottom })
    }
    return frames
  })
  for (const { y, gap } of result) {
    expect(y).toBeLessThan(before)
    expect(Math.abs(gap)).toBeLessThanOrEqual(1)
  }
  expect(errors).toEqual([])
})

// 连续记录绘制帧，分别量距底和指定段落的屏幕位置，不把 scrollTop 不变当作阅读位置不变。
async function trackPosition(target: Locator) {
  const trace = await target.evaluateHandle(node => {
    const thread = node.closest<HTMLElement>('.thread-virtual')!
    const values: number[] = []
    let frame: number
    const record = () => {
      values.push(node === thread ? thread.scrollHeight - thread.clientHeight - thread.scrollTop
        : node.getBoundingClientRect().top - thread.getBoundingClientRect().top)
      frame = requestAnimationFrame(record)
    }
    record()
    return () => { cancelAnimationFrame(frame); return values }
  })
  return async () => {
    const values = await trace.evaluate(async stop => {
      for (let i = 0; i < 6; i++) await new Promise(requestAnimationFrame)
      return stop()
    })
    await trace.dispose()
    return values
  }
}

async function loadAllTurns(page: Page, thread: Locator) {
  const earlier = thread.getByRole('button', { name: '加载更早消息' })
  for (let first = 91; first > 1; first -= 10) {
    await thread.hover({ position: { x: 6, y: 60 } })
    await page.mouse.wheel(0, -5000)
    await expect(earlier).toBeInViewport({ ratio: 1 })
    const anchor = thread.getByText(`问题 ${first}`, { exact: true })
    const y = () => anchor.evaluate(node => node.getBoundingClientRect().top)
    const before = await y()
    await earlier.click()
    await expect(thread.getByText(`问题 ${first - 10}`, { exact: true })).toBeAttached()
    expect(Math.abs(await y() - before)).toBeLessThanOrEqual(1)
  }
  await expect(thread.locator('.thread-inner > .msg-user')).toHaveCount(100)
  await page.locator('.scroll-bottom').click()
}

for (const [transport, running, step] of [['wails', false, 18], ['web', true, 90]] as const) {
  test(`${transport}: first wheel over a long code block in the second session preserves the reader`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.setViewportSize({ width: 1280, height: 890 })
    await page.goto(`/e2e/app.html?switchSessions&fourTurns=1&transport=${transport}${running ? '&running' : ''}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const list = api.ListMessagePage
      api.ListMessagePage = async (...args) => {
        const history = await list(...args) as { messages: { content: string }[] }
        const lines = Array.from({ length: 74 }, (_, i) => `- **第 ${i} 项** ${'示例内容'.repeat(24)}`)
        history.messages.at(-1)!.content = ['示例：', '', '```markdown', ...lines, '```'].join('\n')
        return history
      }
    })
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    const thread = page.locator('.thread-virtual')
    const reply = thread.locator('.msg-assistant[data-turn="4"]')
    const code = reply.locator('.code-block code')
    const gap = () => thread.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)
    await expect(code).toBeInViewport()
    await expect.poll(gap).toBeLessThanOrEqual(1)
    // WebKit 会在长代码块卸载时截短外层滚动范围。Chromium 也会丢掉被替换节点的横向位置。
    await code.evaluate(el => { el.scrollLeft = 48 })
    await thread.hover({ position: { x: 180, y: 200 } })
    const reading = await trackPosition(code)
    await page.mouse.wheel(0, -step)
    await expect(page.locator('.scroll-bottom')).toBeVisible()
    await expect.poll(gap).toBe(step)
    if (running) {
      await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'second-session', userSeq: 7, content: '\n\n继续补充' }))
      await expect(reply.getByText('继续补充', { exact: true })).toBeAttached()
    }
    const ys = await reading()
    const offsets = ys.map(y => y - ys[0])
    expect(Math.max(...offsets)).toBeLessThanOrEqual(step + 1)
    expect(Math.min(...offsets)).toBeGreaterThanOrEqual(-1)
    expect(offsets.at(-1)).toBeCloseTo(step, 0)
    expect(await code.evaluate(el => el.scrollLeft)).toBe(48)
    await page.locator('.scroll-bottom').click()
    await expect.poll(gap).toBeLessThanOrEqual(1)
    expect(errors).toEqual([])
  })
}

for (const transport of ['wails', 'web'] as const) {
  test(`${transport}: clearing history while reading removes the jump-to-bottom button`, async ({ page }) => {
    const errors = await openChat(page, transport)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      api.ClearSessionMessages = async () => {
        api.ListMessagePage = async () => ({ messages: [], hasOlder: false, earlierTurns: 0 })
      }
    })
    await page.locator('.thread-virtual').hover({ position: { x: 6, y: 110 } })
    await page.mouse.wheel(0, -240)
    const back = page.locator('.scroll-bottom')
    await expect(back).toBeVisible()
    await page.locator('.chat-head button:has(.anticon-clear)').click()
    await page.getByRole('button', { name: /^清\s*空$/ }).click()
    await expect(page.locator('.thread .empty-state')).toContainText('开始一段新对话')
    await expect(back).toHaveCount(0)
    expect(errors).toEqual([])
  })

  test(`${transport}: 100 turns keep the bottom or the same paragraph throughout streaming and completion`, async ({ page }, info) => {
    test.setTimeout(60000)
    const errors = await openChat(page, transport)
    await page.setViewportSize({ width: 1100, height: 740 })
    const thread = page.locator('.thread-virtual')
    const back = page.locator('.scroll-bottom')
    const gap = () => thread.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)
    await loadAllTurns(page, thread)
    await expect.poll(gap).toBeLessThanOrEqual(1)
    const reply = thread.locator('.msg-assistant[data-turn="101"]')
    const emit = (event: string, fields: Record<string, unknown>) => page.evaluate(({ event, fields }) => {
      window.__e2eEmit(`agent:${event}`, { sessionId: 'e2e-session', userSeq: 2001, ...fields })
    }, { event, fields })
    const tool = async (index: number) => {
      const call = { index, callId: `step-${index}`, toolName: 'read', arguments: JSON.stringify({ path: `part${index}.md` }) }
      await emit('tool', { ...call, status: 'running' })
      await emit('tool', { ...call, status: 'ok', content: `已核对记录 ${index}` })
    }
    await emit('user', { seq: 2001, messageId: 'live-user', content: '逐项核对，分段给出结果' })
    await emit('queued', { running: true, activeUserSeq: 2001, queueRevision: 1, pending: 0 })
    await emit('todos', { items: [{ id: 'one', content: '核对段落', status: 'in_progress' }, { id: 'two', content: '继续检查', status: 'pending' }] })
    const reasoning = '准备逐项核对'
    await emit('delta', { reasoning })
    await tool(0)
    await emit('search', { search: { id: 's', revision: 1, status: 'running', steps: [{ kind: 'search', query: '逐项核对' }] } })
    const start = '正在整理。'
    await emit('delta', { content: start })
    await expect(reply.getByText(start, { exact: true })).toBeInViewport()
    await expect.poll(gap).toBeLessThanOrEqual(1)
    const pinned = await trackPosition(thread)
    const search = reply.locator('.search-card .tool-group-head')
    await search.click()
    await expect(reply.locator('.search-detail')).toBeInViewport()
    await search.click()
    await reply.locator('.reasoning-toggle').click()
    await reply.locator('.tool-group > .tool-group-head').click()
    const detail = reply.locator('.tool-card').first().locator('.tool-body')
    await reply.locator('.tool-head').first().click()
    await expect(detail).toBeInViewport()
    await expect(reply.locator('.caret')).toBeInViewport()
    await expect(back).toHaveCount(0)
    await page.screenshot({ path: info.outputPath('pinned.png') })
    const text = Array.from({ length: 32 }, (_, i) => `\n\n第 ${i + 1} 段：记录 ${i + 1}。`).join('')
    await emit('delta', { content: text })
    await expect(reply.getByText('第 32 段：记录 32。', { exact: true })).toBeInViewport()
    const gaps = await pinned()
    const maxGap = Math.max(...gaps.map(Math.abs))
    expect(maxGap, `距底：${gaps}`).toBeLessThanOrEqual(1)
    await expect(back).toHaveCount(0)

    await thread.hover({ position: { x: 6, y: 110 } })
    let distance = 0
    for (const dy of [-90, -120, -140, -105, 55, -30]) {
      await page.mouse.wheel(0, dy)
      distance -= dy
      await expect.poll(async () => Math.abs(await gap() - distance)).toBeLessThanOrEqual(1)
    }
    await expect(back).toBeVisible()
    const anchor = reply.getByText('第 11 段：记录 11。', { exact: true })
    await expect(anchor).toBeInViewport({ ratio: 1 })
    const reading = await trackPosition(anchor)
    const height = (selector: string) => reply.locator(selector).evaluate(el => el.clientHeight)
    const before = [await height('.reasoning-body'), await height('.msg-tools')]
    const more = '\n\n第 33 段：只追加。'
    await emit('delta', { content: more })
    await expect(reply.getByText('第 33 段：只追加。', { exact: true })).toBeAttached()
    const extra = '\n再次核对记录\n补充检查甲\n补充检查乙\n继续整理'
    await emit('delta', { reasoning: extra })
    await expect.poll(() => height('.reasoning-body')).toBeGreaterThan(before[0] + 60)
    await tool(1)
    await tool(2)
    await expect.poll(() => height('.msg-tools')).toBeGreaterThan(before[1] + 60)
    await emit('done', { seq: 2002, messageId: 'live-done', content: start + text + more, reasoning: reasoning + extra, queueRevision: 2 })
    await emit('queued', { running: false, pending: 0, activeUserSeq: 0, queueRevision: 3 })
    await expect(reply.locator('.msg-actions')).toBeAttached()
    await expect(detail).toContainText('已核对记录 0')
    await expect(back).toBeVisible()
    const ys = await reading()
    const drift = Math.max(...ys.map(y => Math.abs(y - ys[0])))
    console.log(`${transport}: 100+1 turns, pinned ${gaps.length} frames, max gap ${maxGap}px; paragraph 11 ${ys.length} frames, max drift ${drift}px`)
    expect(drift, `第 11 段：${ys}`).toBeLessThanOrEqual(1)
    await page.screenshot({ path: info.outputPath('reading.png') })
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1)
    await back.click()
    await expect.poll(gap).toBeLessThanOrEqual(1)
    await expect(reply.locator('.msg-actions')).toBeInViewport()
    expect(errors).toEqual([])
  })

  test(`${transport}: diagonal wheel and task receipts during streaming keep the same reader and reply`, async ({ page }) => {
    const errors = await openChat(page, transport)
    await page.setViewportSize({ width: 1100, height: 740 })
    const thread = page.locator('.thread-virtual')
    const back = page.locator('.scroll-bottom')
    const gap = () => thread.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)
    const emit = (event: string, fields: Record<string, unknown>) => page.evaluate(({ event, fields }) => {
      window.__e2eEmit(`agent:${event}`, { sessionId: 'e2e-session', userSeq: 2001, ...fields })
    }, { event, fields })
    await emit('user', { seq: 2001, messageId: 'wheel-user', content: '核对并汇总' })
    await emit('queued', { running: true, activeUserSeq: 2001, queueRevision: 1, pending: 0 })
    const call = { index: 0, toolName: 'read', callId: 'step', arguments: '{"path":"."}' }
    await emit('tool', { ...call, status: 'running' })
    await emit('tool', { ...call, status: 'ok', content: '已读取' })
    const text = Array.from({ length: 34 }, (_, i) => `核对第 ${i + 1} 项`).join('\n\n')
    await emit('delta', { content: text })
    const reply = thread.locator('.msg-assistant').last()
    await expect(reply.getByText('核对第 34 项', { exact: true })).toBeInViewport()
    const count = await thread.locator('.msg-assistant').count()
    await thread.hover({ position: { x: 6, y: 100 } })
    await page.mouse.wheel(0, -2)
    await expect.poll(gap).toBe(2)
    await page.mouse.wheel(0, 1)
    await expect.poll(gap).toBe(1)
    await expect(back).toBeVisible()
    await back.click()
    await expect(back).toHaveCount(0)
    await thread.hover({ position: { x: 6, y: 100 } })
    await page.mouse.wheel(1, -24)
    await emit('delta', { content: '\n\n流式继续' })
    await expect(reply.getByText('流式继续', { exact: true })).toBeAttached()
    await expect(back).toBeVisible()
    await expect.poll(gap).toBeGreaterThanOrEqual(23)
    const anchor = reply.getByText('核对第 32 项', { exact: true })
    await expect(anchor).toBeInViewport()
    const reading = await trackPosition(anchor)
    const tasks = Array.from({ length: 10 }, (_, i) => ({ id: `review-${i}`, originId: 'wheel-user', kind: i ? 'subagent' : 'command', name: `检查 ${i}`, status: 'success', startedAt: 1000 + i, finishedAt: 2000 + i }))
    await emit('queued', { running: true, activeUserSeq: 2001, tasks, queueRevision: 2, pending: 0 })
    for (const [i, task] of tasks.entries()) {
      const receipt = { seq: 2004 + i, messageId: `result-${i}`, inTurnSeq: 2001, content: `结果 ${i}`, task }
      await emit('task', receipt)
      if (i === 0) await emit('task', receipt)
    }
    await emit('delta', { content: '\n\n汇总完毕' })
    await expect(reply.getByText('汇总完毕', { exact: true })).toBeAttached()
    await emit('done', { seq: 2014, messageId: 'wheel-done', content: `${text}\n\n流式继续\n\n汇总完毕`, queueRevision: 3 })
    await emit('queued', { running: false, activeUserSeq: 0, queueRevision: 4, pending: 0 })
    await expect(reply.locator('.msg-actions')).toBeAttached()
    await expect(thread.locator('.msg-assistant')).toHaveCount(count)
    await expect(back).toBeVisible()
    const ys = await reading()
    expect(Math.max(...ys.map(y => Math.abs(y - ys[0])))).toBeLessThanOrEqual(1)
    await reply.locator('.task-group .activity-group-head').click()
    await expect(reply.locator('[data-task-id]')).toHaveCount(10)
    const result = reply.locator('[data-task-id="review-0"]')
    await result.locator('.msg-task-head').click()
    await expect(result.locator('pre')).toHaveText('结果 0')
    expect(errors).toEqual([])
  })

  test(`${transport}: reading position survives opening and closing a tool group`, async ({ page }) => {
    const mobile = transport === 'web'
    const errors = await openChat(page, transport, mobile)
    const thread = page.locator('.thread-virtual')
    const gap = () => thread.evaluate(el => el.scrollHeight - el.scrollTop - el.clientHeight)
    const group = await stableToolGroup(page)
    await expect(group).toHaveAttribute('aria-expanded', 'false')
    await thread.hover({ position: { x: 5, y: 60 } })
    await page.mouse.wheel(0, -48)
    await expect.poll(gap).toBeGreaterThan(40)
    const readingGap = await gap()
    await clickWithoutJump(group)
    const tools = page.locator('.tool-group.open .msg-tools')
    await expect(tools.locator('.tool-card')).toHaveCount(12)
    expect(await gap()).toBeGreaterThan(60)
    await clickWithoutJump(tools.locator('.tool-head').first())
    await expect(tools.locator('.tool-body')).toBeVisible()
    await clickWithoutJump(tools.locator('.tool-head').first())
    await clickWithoutJump(group)
    expect(Math.abs(await gap() - readingGap)).toBeLessThanOrEqual(1)
    await page.locator('.scroll-bottom').click()
    await expect.poll(gap).toBeLessThanOrEqual(1)
    await expect(page.locator('.scroll-bottom')).toHaveCount(0)
    if (!mobile) {
      await group.click()
      await expect.poll(gap).toBeLessThanOrEqual(1)
      await tools.locator('.tool-head').first().hover()
      await page.mouse.wheel(0, -80)
      await expect.poll(gap).toBeGreaterThan(40)
      await expect(page.locator('.scroll-bottom')).toBeVisible()
    }
    expect(errors).toEqual([])
  })

  test(`${transport}: Bash is opt-in per subagent and approvals close by request ID`, async ({ page }, info) => {
    const errors = await openChat(page, transport)
    await page.evaluate(() => {
      let saved: Record<string, unknown> | undefined
      window.__e2eHandlers.SaveSubAgent = async draft => {
        saved = { ...(draft as Record<string, unknown>), id: 'runner' }
        return saved
      }
      window.__e2eHandlers.SessionSubAgents = async () => ({ agents: saved ? [saved] : [], enabled: [] })
    })
    if (await page.locator('.shell.context-collapsed').count()) await page.locator('.context-toggle-btn').click()
    const section = page.locator('.context-section').filter({ has: page.locator('.context-head', { hasText: '子代理' }) })
    await section.getByRole('button', { name: /新\s*建/ }).click()
    const dialog = page.getByRole('dialog')
    const permission = dialog.getByRole('checkbox', { name: /允许执行命令/ })
    await expect(permission).not.toBeChecked()
    await dialog.getByPlaceholder(/名称，供模型/).fill('reviewer')
    const instruction = '仅报告有证据的问题。输出为 JSON：{"result":"..."}'
    const system = dialog.getByRole('textbox', { name: '系统提示词' })
    await system.fill(instruction)
    await permission.check()
    await expect(dialog).toContainText('全自动模式下不会询问')
    await dialog.screenshot({ path: info.outputPath('bash-permission.png') })
    await dialog.locator('.ant-modal-footer .ant-btn-primary').click()
    await expect(section.locator('.session-config-agent-name')).toHaveText('reviewer · Bash')
    await section.getByRole('button', { name: /编\s*辑/ }).click()
    await expect(system).toHaveValue(instruction)
    await expect(permission).toBeChecked()
    await permission.uncheck()
    await dialog.locator('.ant-modal-footer .ant-btn-primary').click()
    await expect(section.locator('.session-config-agent-name')).toHaveText('reviewer')
    expect(await page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'SaveSubAgent')
      .map(call => {
        const item = call.args[0] as { allowBash: boolean; instruction: string }
        return { allowBash: item.allowBash, instruction: item.instruction }
      }))).toEqual([
      { allowBash: true, instruction }, { allowBash: false, instruction },
    ])

    await page.evaluate(() => {
      const request = { sessionId: 'e2e-session', callId: 'same-call', toolName: 'bash', policy: 'exec' }
      window.__e2eEmit('agent:approval', { ...request, requestId: 'parent', arguments: '{"command":"echo parent"}' })
      window.__e2eEmit('agent:approval', { ...request, requestId: 'child', subagentName: 'reviewer', arguments: '{"command":"echo child"}' })
      window.__e2eEmit('agent:approval-closed', { sessionId: 'other', requestId: 'child' })
    })
    const cards = page.locator('.approval-inline')
    await expect(cards).toHaveCount(2)
    await expect(cards.filter({ hasText: 'echo child' })).toContainText('子代理「reviewer」')
    await page.evaluate(() => window.__e2eEmit('agent:approval-closed', { sessionId: 'e2e-session', requestId: 'child' }))
    await expect(cards).toHaveCount(1)
    await expect(cards).toContainText('echo parent')
    expect(errors).toEqual([])
  })
}
