import { expect, test } from '@playwright/test'
import type { SearchRecord } from '../src/api/events'

const first = 'turn624875search0'
const second = 'turn624875search2'
const cite = (...ids: string[]) => `\uE200cite\uE202${ids.join('\uE202')}\uE201`
const marker = cite(first, second)
const record: SearchRecord = {
  id: 'native', revision: 3, status: 'ok',
  citations: [
    { title: '无标识', url: 'https://example.org/other' },
    { title: '乙', url: 'https://example.org/b', refIds: [second] },
  ],
  pages: [{ title: '甲', url: 'https://example.org/a', refIds: [first, 'turn1view0'] }],
}
const turn = { sessionId: 'e2e-session', userSeq: 9 }

for (const transport of ['wails', 'web'] as const) {
  test(`citations: streaming markers stay hidden until exact links arrive (${transport})`, async ({ page }, info) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    await page.setViewportSize({ width: transport === 'web' ? 390 : 1440, height: 900 })
    await page.goto(`/e2e/app.html?transport=${transport}&fourTurns=short&webSearch`)
    await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
    await page.evaluate(turn => {
      window.__e2eHandlers.OpenExternalURL = async () => undefined
      window.__e2eEmit('agent:user', { ...turn, seq: 9, messageId: 'question', content: '查一下来源' })
      window.__e2eEmit('agent:delta', { ...turn, content: '结果' })
    }, turn)
    const reply = page.locator('.msg-assistant[data-turn="5"]')
    const body = reply.locator('.md-body')
    await expect(body).toHaveText('结果')
    // 监测每一帧，而不是只看最终快照。尾部「。」证明打字机已消费所有分片。
    const leaked = await reply.evaluateHandle(el => {
      const seen: string[] = []
      const observer = new MutationObserver(() => {
        const text = el.querySelector('.md-body')?.textContent ?? ''
        if (/[\uE200-\uE202]|turn624875/.test(text)) seen.push(text)
      })
      observer.observe(el, { subtree: true, characterData: true, childList: true })
      return { seen, observer }
    })
    for (const chunk of [marker.slice(0, 1), marker.slice(1, 4), marker.slice(4, 15), marker.slice(15), '。']) {
      await page.evaluate(({ turn, chunk }) => window.__e2eEmit('agent:delta', { ...turn, content: chunk }), { turn, chunk })
    }
    await expect(body).toHaveText('结果。')
    await page.evaluate(payload => window.__e2eEmit('agent:search', payload), { ...turn, search: record })
    await expect(body).toHaveText('结果[1][2]。')
    const links = body.getByRole('link')
    await expect(links.nth(0)).toHaveAttribute('href', 'https://example.org/a')
    await expect(links.nth(1)).toHaveAttribute('href', 'https://example.org/b')
    if (transport === 'wails') {
      await links.nth(0).click()
      expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'OpenExternalURL')?.args)).toEqual(['https://example.org/a'])
    } else {
      await expect(links.nth(1)).toHaveAttribute('target', '_blank')
      await expect(links.nth(1)).toHaveAttribute('rel', 'noopener noreferrer')
    }
    const content = `结果${marker}。再见${cite('turn1view0', first, 'turn9news9')}。`
    await page.evaluate(payload => window.__e2eEmit('agent:done', payload), {
      ...turn, seq: 10, messageId: 'answer', content, reasoning: `查阅${marker}来源`, searches: [record],
    })
    await expect(body).toHaveText('结果[1][2]。再见[1]。')
    expect(await leaked.evaluate(({ observer, seen }) => { observer.disconnect(); return seen })).toEqual([])
    expect(await body.evaluate(el => Math.max(el.scrollWidth - el.clientWidth, document.documentElement.scrollWidth - innerWidth))).toBeLessThanOrEqual(1)
    await reply.screenshot({ path: info.outputPath('citations.png') })
    await reply.locator('.reasoning-toggle').click()
    await expect(reply.locator('.reasoning-body')).toHaveText('查阅来源')
    await reply.getByRole('button', { name: '原文' }).click()
    await expect(page.locator('.message-source')).toHaveText(content)
    await page.keyboard.press('Escape')
    await page.evaluate(({ turn, marker }) => {
      const next = { ...turn, userSeq: 11 }
      window.__e2eEmit('agent:user', { ...next, seq: 11, messageId: 'next', content: marker })
      window.__e2eEmit('agent:delta', { ...next, content: `下一轮${marker}。`, replace: true })
    }, { turn, marker })
    await expect(page.locator('.msg-user-bubble').last()).toHaveText(marker)
    await expect(page.locator('.msg-assistant[data-turn="6"] .md-body')).toHaveText('下一轮。')
    if (transport === 'wails') {
      await page.locator('.chat-head .ant-segmented').getByText('轨迹').click()
      await expect(page.locator('.trace-row[data-kind="answer"]').last().locator('.trace-output')).toHaveText('下一轮。')
      await expect(page.locator('.trace-row[data-kind="reasoning"]').last()).toContainText('查阅来源')
    }
    expect(errors).toEqual([])
  })
}

test('citations: history preserves code and original links, rejects guesses, conflicts and unsafe targets', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: 1440, height: 960 })
  await page.goto('/e2e/app.html?fourTurns=short&switchSessions')
  await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
  const content = `正文${marker}${cite('turn1search4', 'turn1search5')}。\n\n[原链接](https://example.org/x) 和 \`${marker}\`\n\n\`\`\`text\n${marker}\n\`\`\``
  const searches = [record, { id: 'other', revision: 1, status: 'ok', citations: [
    { title: '冲突', url: 'https://example.org/conflict', refIds: [second] },
    { title: '不可用', url: 'javascript:void(0)', refIds: ['turn1search4'] },
    { title: '不可用', url: 'https://user@example.org/', refIds: ['turn1search5'] },
  ] }]
  await page.evaluate(({ content, searches, marker }) => {
    const api = window.__e2eHandlers
    const list = api.ListMessagePage
    api.ListMessagePage = async (...args) => {
      const result = await list(...args) as { messages: Record<string, unknown>[] }
      if (args[0] === 'e2e-session') {
        result.messages = result.messages.map(m => {
          if (m.seq === 8) return { ...m, content, searches }
          if (m.seq === 4) return { ...m, content: `中断${marker.slice(0, -2)}`, stopped: true }
          if (m.seq === 6) return { ...m, content: `旧记录${marker}，普通文字 turn624875search0。`, searches: [
            { id: 'old', revision: 1, status: 'ok', citations: [{ title: '旧来源', url: 'https://example.org/unrelated' }] },
          ] }
          return m
        })
      }
      return result
    }
  }, { content, searches, marker })
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect(page.locator('.session-row.active .session-row-title')).toHaveText('另一段长对话')
  await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
  const body = page.locator('.msg-assistant[data-turn="4"] .md-body')
  await expect(body.locator('p').first()).toHaveText('正文[1]。')
  await expect(body.getByRole('link')).toHaveText(['[1]', '原链接'])
  await expect(body.locator('code')).toHaveText([marker, marker])
  await expect(page.locator('.msg-assistant[data-turn="3"] .md-body')).toHaveText('旧记录，普通文字 turn624875search0。')
  await expect(page.locator('.msg-assistant[data-turn="2"] .md-body')).toHaveText('中断')
  expect(errors).toEqual([])
})
