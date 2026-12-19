import { expect, test, type Page } from '@playwright/test'

declare global {
  interface Window {
    __e2eCalls: Array<{ method: string; args: unknown[] }>
    __e2eExternalModify: (kind: 'workspace' | 'external') => void
    __e2eEmit: (name: string, payload: unknown) => void
  }
}

const navigation = [
  { label: '对话', heading: 'chat' },
  { label: '供应商', heading: '供应商' },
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
  await expect(page.locator('.composer-hint')).toContainText('可在队列里选择「引导」插队')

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

test('current turn follows the visible message after loading earlier history', async ({ page }) => {
  await openApp(page)
  const initialTurn = await currentTurn(page)
  await expectVisibleTurnCurrent(page)
  const scroller = page.locator('.thread-virtual')
  await scroller.evaluate((element) => { element.scrollTop = 0 })
  await expect(page.getByRole('button', { name: '加载更早消息' })).toBeVisible()
  await expect.poll(async () => currentTurn(page)).toBeLessThan(initialTurn)
  await expectVisibleTurnCurrent(page)
  await page.getByRole('button', { name: '加载更早消息' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter((call) => call.method === 'ListMessagePage').length)).toBeGreaterThan(1)

  // 新页插入后列表会保留原视口锚点；再滚到已加载历史的顶部，轮次应反映新的可见消息。
  await scroller.evaluate((element) => { element.scrollTop = 0 })
  await expect.poll(async () => currentTurn(page)).toBeLessThan(initialTurn)
  await expectVisibleTurnCurrent(page)
  await expect(page.locator('.chat-turn-label')).toContainText('/ 100 轮')
  await checkLayout(page)
})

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
  await group.scrollIntoViewIfNeeded()
  await group.click()
  const tools = page.locator('.msg-tools').filter({ has: page.locator('.tool-card') }).first()
  await expect(tools.locator('.tool-card')).toHaveCount(12)
  const metrics = await tools.evaluate((element) => ({ height: element.clientHeight, scrollHeight: element.scrollHeight }))
  expect(metrics.height).toBeLessThanOrEqual(100)
  expect(metrics.scrollHeight).toBeGreaterThan(metrics.height)

  const conversation = page.locator('.thread-virtual')
  await tools.evaluate((element) => { element.scrollTop = element.scrollHeight })
  const before = await conversation.evaluate((element) => element.scrollTop)
  const bounds = await tools.boundingBox()
  expect(bounds).not.toBeNull()
  await page.mouse.move(bounds!.x + bounds!.width / 2, bounds!.y + bounds!.height / 2)
  await page.mouse.wheel(0, 180)
  await expect.poll(() => conversation.evaluate((element) => element.scrollTop)).toBeGreaterThan(before)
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
  await page.getByRole('button', { name: /新建/ }).click()
  await expect(page.getByRole('dialog')).toContainText('新建文件')
  await page.getByPlaceholder('文件名（可包含扩展名）').fill('e2e-created.txt')
  await page.locator('.ant-modal-footer button').nth(1).click()
  await expect(page.getByText('e2e-created.txt', { exact: true })).toBeVisible()
  await checkLayout(page)
})
