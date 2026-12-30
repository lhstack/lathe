import { expect, test, type Page } from '@playwright/test'

async function openChat(page: Page, transport: 'web' | 'wails', mode: string) {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: transport === 'web' ? 390 : 1440, height: 870 })
  await page.goto(`/e2e/app.html?fourTurns=short&switchSessions&transport=${transport}&nativeTools=${mode}`)
  await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
  return errors
}

const saves = (page: Page) => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SetSessionNativeTools').map(c => c.args))

for (const transport of ['wails', 'web'] as const) {
  test(`native tools ${transport}: independent toggles and send snapshots`, async ({ page }, info) => {
    const errors = await openChat(page, transport, 'flash')
    const trigger = page.getByRole('button', { name: /^联网工具，已开启/ })
    await expect(trigger).toHaveAccessibleName('联网工具，已开启 0 项')
    await trigger.click()
    const menu = page.getByRole('group', { name: '联网工具设置' })
    const search = menu.getByRole('switch', { name: '联网搜索' })
    const read = menu.getByRole('switch', { name: '读取链接' })
    await expect(search).not.toBeChecked()
    await expect(read).not.toBeChecked()
    await read.click()
    await expect(search).not.toBeChecked()
    await expect(trigger).toHaveAccessibleName('联网工具，已开启 1 项')
    await search.click()
    await expect(menu).toContainText('深度搜索')
    await expect(menu).toContainText('可关闭「联网搜索」')
    await expect(menu).not.toContainText('不使用本地工具')
    await expect(trigger).toHaveAccessibleName('联网工具，已开启 2 项')
    await page.screenshot({ path: info.outputPath(`native-tools-${transport}.png`), animations: 'disabled' })
    expect(await menu.evaluate(el => {
      const box = el.getBoundingClientRect()
      const app = document.querySelector('.app-shell')!
      const chat = document.querySelector('.chat-head')!.getBoundingClientRect()
      return Math.max(-box.left, box.right - innerWidth, -box.top, box.bottom - innerHeight, -chat.left, chat.right - innerWidth,
        document.documentElement.scrollWidth - innerWidth, app.scrollWidth - app.clientWidth)
    })).toBeLessThanOrEqual(1)
    await search.click()
    await expect(menu).not.toContainText('深度搜索')
    await expect(read).toBeChecked()
    await trigger.click()
    if (transport === 'wails') {
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      await expect(trigger).toHaveAccessibleName('联网工具，已开启 0 项')
      await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
      await expect(trigger).toHaveAccessibleName('联网工具，已开启 1 项')
    }
    const input = page.locator('.composer textarea')
    await input.fill('读取链接')
    await input.press('Enter')
    await trigger.click()
    await expect(menu).toContainText('引导沿用本轮设置')
    await search.click()
    await read.click()
    await trigger.click()
    await input.fill('下一轮只搜索')
    await input.press('Enter')
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SendTrackedMessageWithOptions').map(c => c.args[5])))
      .toEqual([{ nativeTools: ['read_url'] }, { nativeTools: ['web_search'] }])
    expect(await saves(page)).toEqual([['e2e-session', ['read_url']], ['e2e-session', ['web_search', 'read_url']],
      ['e2e-session', ['read_url']], ['e2e-session', ['web_search', 'read_url']], ['e2e-session', ['web_search']]])
    expect(errors).toEqual([])
  })

  test(`native tools ${transport}: separate search and link groups in live and saved replies`, async ({ page }, info) => {
    const errors = await openChat(page, transport, 'flash')
    const turn = { sessionId: 'e2e-session', userSeq: 9 }
    const content = '阶段一。阶段二。综合结论。'
    const searches = ['search', 'read_link', 'search', 'read_link'].map((kind, i) => ({
      id: `web-${i}`, revision: 4, status: 'ok',
      steps: kind === 'search' ? [{ kind, query: `查询 ${i}` }, { kind, query: '同一调用的补充词' }] : [{ kind, url: `https://example.org/${i}` }],
      citations: [{ title: `引用 ${i}`, url: `https://example.org/${i}` }],
    }))
    await page.evaluate(({ turn, searches }) => {
      const emit = window.__e2eEmit
      emit('agent:user', { sessionId: turn.sessionId, seq: turn.userSeq, messageId: 'multi', content: '两次搜索，两次读链接' })
      for (const record of searches) {
        emit('agent:search', { ...turn, search: { ...record, revision: 1, status: 'running' } })
        emit('agent:search', { ...turn, search: record })
        emit('agent:search', { ...turn, search: { ...record, status: 'running', revision: 2 } })
      }
    }, { turn, searches })
    const groups = page.locator('.search-group')
    const heads = groups.locator('.activity-group-head')
    const titles = [/2 次联网搜索.*2 条引用 · 全部完成/, /2 次读取链接.*2 条引用 · 全部完成/]
    await expect(heads).toHaveText(titles)
    await page.evaluate(({ turn, searches, content }) => {
      window.__e2eEmit('agent:done', { ...turn, searches, content, messageId: 'summary', seq: 10 })
    }, { turn, searches, content })
    await expect(page.locator('.msg-assistant').last().locator('.md-body')).toHaveText(content)
    for (let i = 0; i < 2; i++) {
      await heads.nth(i).click()
      const group = groups.nth(i)
      await expect(group.locator('.search-card')).toHaveCount(2)
      await group.locator('.tool-group-head').last().click()
      await expect(group.locator('.search-detail')).toContainText(`引用 ${i + 2}`)
      await heads.nth(i).click()
    }
    await page.screenshot({ path: info.outputPath('grouped-native-tools.png'), animations: 'disabled' })
    if (transport === 'wails') {
      await page.evaluate(({ content, searches }) => {
        const api = window.__e2eHandlers, list = api.ListMessagePage
        api.ListMessagePage = async (...args) => {
          const result = await list(...args) as { messages: Record<string, unknown>[] }
          if (args[0] === 'e2e-session') result.messages = result.messages.map(m => m.seq === 8 ? { ...m, content, searches } : m)
          return result
        }
      }, { content, searches })
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      await expect(groups).toHaveCount(0)
      await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
      await expect(heads).toHaveText(titles)
    }
    expect(errors).toEqual([])
  })

  test(`native tools ${transport}: single tool and regenerate`, async ({ page }) => {
    const errors = await openChat(page, transport, 'read')
    const read = page.getByRole('button', { name: '读取链接', exact: true })
    await read.click()
    await expect(read).toHaveAttribute('aria-pressed', 'true')
    await page.locator('.msg-assistant[data-turn="4"] .anticon-redo').click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'RegenerateMessageWithOptions')?.args[1]))
      .toEqual({ nativeTools: ['read_url'], expectedUserId: 'message-7' })
    expect(errors).toEqual([])
  })
}

test('Codex: search requires a model declaration and an explicit session toggle', async ({ page }) => {
  const errors = await openChat(page, 'wails', 'codexOff')
  const search = page.getByRole('button', { name: '联网搜索', exact: true })
  await expect(search).toHaveCount(0)
  await openChat(page, 'wails', 'codex')
  await expect(search).toHaveAttribute('aria-pressed', 'false')
  await search.click()
  await expect(search).toHaveAttribute('aria-pressed', 'true')
  expect(await saves(page)).toEqual([['e2e-session', ['web_search']]])
  const input = page.locator('.composer textarea')
  await input.fill('使用本轮授权')
  await input.press('Enter')
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SendTrackedMessageWithOptions')?.args[5]))
    .toEqual({ nativeTools: ['web_search'] })
  expect(errors).toEqual([])
})

test('native tools: unavailable tools stay hidden and failed saves roll back', async ({ page }) => {
  const errors = await openChat(page, 'wails', 'none')
  await expect(page.locator('.composer .anticon-global')).toHaveCount(0)
  await openChat(page, 'wails', 'pro')
  const search = page.getByRole('button', { name: '联网搜索', exact: true })
  await search.click()
  await expect(search).toHaveAttribute('aria-pressed', 'true')
  expect(await saves(page)).toEqual([['e2e-session', ['web_search']]])
  await openChat(page, 'wails', 'flash&failSearchSave')
  const menu = page.getByRole('button', { name: /^联网工具，已开启/ })
  await menu.click()
  await page.getByRole('switch', { name: '读取链接' }).click()
  await expect(page.getByText('保存联网工具设置失败：无法写入会话')).toBeVisible()
  await expect(menu).toHaveAccessibleName('联网工具，已开启 0 项')
  expect(errors).toEqual([])
})

test('native tools: editing and multi-ID manual creation restrict tools by protocol and ID', async ({ page }) => {
  const errors = await openChat(page, 'wails', 'flash')
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  const row = page.locator('.provider-row').first()
  await row.locator('.model-actions button').nth(1).click()
  const dialog = page.getByRole('dialog')
  const read = dialog.getByRole('checkbox', { name: /读取链接/ })
  const search = dialog.getByRole('checkbox', { name: /联网搜索/ })
  await expect(read).toBeChecked()
  await search.uncheck()
  await dialog.getByRole('button', { name: /^保\s*存$/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args[5])).toEqual(['text', 'read_url'])
  await row.getByText('手动添加', { exact: true }).click()
  const ids = dialog.getByRole('textbox', { name: '模型 ID', exact: true })
  await ids.fill('gateway/custom-dsf')
  await expect(dialog).toContainText('DeepSeek Flash 工具格式')
  await read.check()
  await search.check()
  await ids.fill('gateway/custom-dsf\ndeepseek-v4-pro')
  await expect(read).toHaveCount(0)
  await expect(search).toBeChecked()
  await dialog.getByRole('button', { name: /^添\s*加$/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'CreateModel').map(c => [c.args[1], c.args[5]])))
    .toEqual([['gateway/custom-dsf', ['text', 'web_search']], ['deepseek-v4-pro', ['text', 'web_search']]])
  expect(errors).toEqual([])
})

test('changing the provider protocol refreshes the same session before the next send', async ({ page }) => {
  const errors = await openChat(page, 'wails', 'flash')
  await page.getByRole('button', { name: /^联网工具，已开启/ }).click()
  await page.getByRole('switch', { name: '读取链接' }).click()
  await page.getByRole('switch', { name: '联网搜索' }).click()
  await page.getByRole('button', { name: /^联网工具，已开启/ }).click()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const list = api.ListProviders
    api.UpdateProviderWithOptions = async (_id, _name, _url, _key, protocol) => {
      const [p] = await list() as { models: object[] }[]
      api.ListProviders = async () => [{ ...p, protocol, models: [{ ...p.models[0], capabilities: 'text,web_search', supportedNativeTools: ['web_search'] }] }]
    }
  })
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  await page.locator('.provider-row-actions .anticon-edit').click()
  const dialog = page.getByRole('dialog')
  await dialog.locator('.ant-select').filter({ has: page.getByRole('combobox', { name: '请求协议' }) }).click()
  await page.getByRole('option', { name: 'OpenAI Responses', exact: true }).click()
  await dialog.getByRole('button', { name: /^保\s*存$/ }).click()
  await expect(dialog).toBeHidden()
  await page.getByRole('button', { name: '对话', exact: true }).click()
  await expect(page.getByRole('button', { name: '联网搜索', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(page.getByRole('button', { name: /^联网工具，已开启/ })).toHaveCount(0)
  const input = page.locator('.composer textarea')
  await input.fill('只使用新协议')
  await input.press('Enter')
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SendTrackedMessageWithOptions')?.args[5]))
    .toEqual({ nativeTools: ['web_search'] })
  expect(errors).toEqual([])
})
