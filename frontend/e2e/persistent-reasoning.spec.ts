import { expect, test, type Page } from '@playwright/test'
import type { PersistentReasoning } from '../src/api/events'

const sessionId = 'e2e-session'
const initial: PersistentReasoning = { sessionId, runId: 7, status: 'running', reason: 'turn_start', deadline: '2031-01-02T12:00:00Z' }
const half: PersistentReasoning = { ...initial, status: 'tools', deadline: '2031-01-02T00:00:00Z' }

async function emit(page: Page, revision: number, clock?: PersistentReasoning) {
  await page.evaluate(payload => window.__e2eEmit('agent:queued', payload), {
    sessionId: clock?.sessionId ?? sessionId, queueRevision: revision, activeUserSeq: 9, running: true, pending: 0, persistent: clock,
  })
}

async function togglePanel(page: Page, mobile: boolean, open: boolean) {
  const button = mobile && open ? '打开会话状态面板' : open ? '展开会话状态栏' : '收起会话状态栏'
  await page.getByRole('button', { name: button }).click()
  if (open) await expect(page.locator('.context-panel-title')).toBeVisible()
  else await expect(page.locator('.context-panel-body')).not.toBeVisible()
}

async function selectPersistent(page: Page) {
  await page.locator('.model-trigger').click()
  await page.locator('.model-picker-section').filter({ hasText: '推理级别' }).locator('.ant-select-selector').click()
  await page.locator('.ant-select-dropdown:visible').getByText('持久化推理', { exact: true }).click()
  await expect(page.locator('.model-trigger')).toContainText('持久化推理')
}

for (const [mode, width] of [['wails', 1440], ['web', 390]] as const) {
  test(`${mode}: local budget follows the active run across refresh, local zero and stop`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    const mobile = width === 390
    await page.setViewportSize({ width, height: 900 })
    await page.clock.setFixedTime(new Date('2031-01-01T12:00:00Z'))
    if (mobile) await page.addInitScript(() => localStorage.setItem('lathe.theme', 'light'))
    await page.goto(`/e2e/app.html?fourTurns=1&persistent&transport=${mode}`)
    await expect(page.locator('.msg-assistant').first()).toBeVisible()
    const card = page.getByRole('region', { name: '持续推理' })
    const renew = card.getByRole('button', { name: '刷新 24 小时' })
    const stop = card.getByRole('button', { name: '停止推理' })
    const time = card.getByRole('timer')
    await togglePanel(page, mobile, true)
    await expect(card).toHaveCount(0) // 显式普通档位优先于模型默认的 persistent。
    if (mobile) await togglePanel(page, mobile, false)
    await selectPersistent(page)
    await page.locator('.chat-turn-label').click()
    if (mobile) await togglePanel(page, mobile, true)
    await expect(card).toContainText('待开始')
    await expect(renew).toHaveCount(0)
    await expect(card.getByRole('switch')).toHaveCount(0)
    await expect(card).toContainText('本地预算 24 小时')
    await emit(page, 8, initial)
    await expect(card).toContainText('每满 12 小时')
    await expect(time).toHaveText('24:00:00')
    await expect(renew).toBeEnabled()
    await expect(stop).toBeEnabled()
    await emit(page, 9, half)
    await expect(card).toContainText('等待工具')
    await expect(time).toHaveText('12:00:00')
    await expect(card.locator('time')).toHaveText('2031-01-02 00:00:00 UTC')
    await expect(card.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '43200')
    await expect(renew).toBeEnabled()
    await page.screenshot({ path: testInfo.outputPath(`${mode}-clock.png`), animations: 'disabled' })
    const bounds = await card.evaluate(el => {
      const rect = el.getBoundingClientRect()
      const panel = el.closest('.context-panel')!.getBoundingClientRect()
      const title = el.closest('.context-panel')!.querySelector('.context-panel-title')!.getBoundingClientRect()
      const main = document.querySelector('.main-pane')!.getBoundingClientRect()
      const [renew, stop] = Array.from(el.querySelectorAll('.reasoning-clock-actions button'), b => b.getBoundingClientRect())
      const bar = el.querySelector('[role=progressbar]')!
      return {
        inside: rect.left >= panel.left && rect.right <= panel.right + 1 && panel.right <= innerWidth + 1 && rect.bottom <= innerHeight,
        aligned: Math.abs(renew.top - stop.top) <= 1 && renew.right < stop.left && stop.right <= rect.right && renew.left >= rect.left,
        page: main.left >= 0 && main.right <= innerWidth + 1 && title.left >= panel.left && title.right <= panel.right,
        ratio: bar.firstElementChild!.getBoundingClientRect().width / bar.getBoundingClientRect().width,
        overflow: Math.max(el.scrollWidth - el.clientWidth, document.documentElement.scrollWidth - innerWidth, document.querySelector('.shell')!.scrollWidth - innerWidth),
      }
    })
    expect(bounds).toMatchObject({ inside: true, aligned: true, page: true })
    expect(bounds.ratio).toBeCloseTo(0.5, 2)
    expect(bounds.overflow).toBeLessThanOrEqual(1)
    await page.clock.setFixedTime(new Date('2031-01-01T12:00:01Z'))
    await expect(time).toHaveText('11:59:59')
    await page.clock.setFixedTime(new Date('2031-01-02T00:00:01Z'))
    await expect(time).toHaveText('00:00:00')
    await expect(stop).toBeEnabled()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => /PersistentReasoning|StopMessage/.test(c.method)))).toEqual([])
    await renew.click()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'RenewPersistentReasoning').map(c => c.args))).toEqual([[sessionId, 7, half.deadline]])
    await expect(time).toHaveText('00:00:00')
    await emit(page, 10, { ...half, reason: 'manual', deadline: '2031-01-03T00:00:01Z' })
    await expect(time).toHaveText('24:00:00')
    await page.clock.setFixedTime(new Date('2031-01-02T12:00:01Z'))
    await emit(page, 12, { ...half, status: 'running', reason: 'automatic', deadline: '2031-01-03T12:00:01Z' })
    await emit(page, 9, half) // 晚到的旧快照不能倒退刚收到的截止时间。
    await emit(page, 42, { ...half, sessionId: 'not-active' })
    await expect(card.locator('time')).toHaveText('2031-01-03 12:00:01 UTC')
    await expect(time).toHaveText('24:00:00')
    await expect(card).not.toContainText('服务端')
    await stop.click()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StopPersistentReasoning').map(c => c.args))).toEqual([[sessionId, 7]])
    await page.evaluate(clock => window.__e2eEmit('agent:done', {
      sessionId: clock.sessionId, userSeq: 9, queueRevision: 13, content: '', stopped: true, persistent: { ...clock, status: 'stopped' },
    }), initial)
    await expect(card).toContainText('已停止')
    await expect(stop).toHaveCount(0)
    await expect(time).toHaveCount(0)
    await emit(page, 14) // 普通回合不从上轮继承卡片。
    await expect(card).toHaveCount(0)
    expect(errors).toEqual([])
  })
}

test('restore active budget by run and reject stale refresh', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: 1320, height: 850 })
  await page.goto('/e2e/app.html?fourTurns=1&switchSessions&persistent')
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
  await togglePanel(page, false, true)
  const clock = { ...half, sessionId: 'second-session', runId: 25 }
  await page.evaluate(async c => {
    const api = window.__e2eHandlers
    const previous = api.SessionRunState
    await api.SetSessionModel(c.sessionId, 'provider-1', 'model-1', '')
    api.SessionRunState = async id => id !== c.sessionId ? previous(id) : {
      running: true, pending: 0, activeUserSeq: 9, persistent: c, queueRevision: 27,
    }
    api.RenewPersistentReasoning = async () => { throw new Error('本轮已结束') }
  }, clock)
  const card = page.locator('.reasoning-clock')
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect(card.locator('time')).toHaveAttribute('datetime', half.deadline!)
  await expect(card.getByRole('switch')).toHaveCount(0)
  await card.getByRole('button', { name: '刷新 24 小时' }).click()
  await expect(page.locator('.ant-message')).toContainText('刷新预算失败：本轮已结束')
  await expect(card.getByRole('button', { name: '刷新 24 小时' })).toBeEnabled()
  await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
  await expect(card).toHaveCount(0)
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect(card).toContainText('等待工具')
  await expect(card.getByRole('switch')).toHaveCount(0)
  await page.evaluate(c => window.__e2eEmit('agent:done', {
    sessionId: c.sessionId, userSeq: 9, queueRevision: 28, content: '', persistent: { ...c, status: 'completed' },
  }), clock)
  await expect(card).toContainText('已完成')
  await expect(card.getByRole('button')).toHaveCount(0)
  expect(errors).toEqual([])
})

test('persistent level enables local tools without a saved clock preference', async ({ page }) => {
  await page.setViewportSize({ width: 1360, height: 880 })
  await page.goto('/e2e/app.html?fourTurns=1&switchSessions&persistent&transport=web')
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
  await selectPersistent(page)
  await page.locator('.chat-turn-label').click()
  await page.evaluate(() => {
    window.__e2eHandlers.ListMessagePage = async () => ({ messages: [], earlierTurns: 0, hasMore: false, nextBeforeSeq: 0 })
  })
  await togglePanel(page, false, true)
  const other = page.locator('.session-row-title').filter({ hasText: '另一段长对话' })
  const first = page.locator('.session-row-title').filter({ hasText: 'E2E 会话' })
  const card = page.getByRole('region', { name: '持续推理' })
  const skills = page.getByRole('switch', { name: '注入技能清单' })
  await other.click()
  await expect(page.locator('.msg-assistant')).toHaveCount(0)
  await selectPersistent(page)
  await page.locator('.context-panel-title').click()
  await expect(card).toContainText('自动启用')
  await expect(card.getByRole('switch')).toHaveCount(0)
  await expect(skills).toBeChecked() // 夹具中 skillsOnDemand=false，对应注入清单开启。
  await skills.click()
  await expect(skills).not.toBeChecked()
  const saves = await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveSessionPreferences').map(c => c.args))
  expect(saves).toEqual([['second-session', expect.objectContaining({ skillsOnDemand: true })]])
  expect(saves[0][1]).not.toHaveProperty('disableClockTool')
  await first.click()
  await expect(card).toContainText('自动启用')
  await expect(skills).toBeChecked()
  await other.click()
  await expect(card).toContainText('自动启用')
  await expect(skills).not.toBeChecked()
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method.startsWith('Send')))).toBe(false)
})

test('Codex native persistent reasoning does not start a local Responses budget', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/e2e/app.html?fourTurns=1&persistent&transport=wails&codex')
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
  await togglePanel(page, false, true)
  await selectPersistent(page)
  await page.locator('.chat-turn-label').click()
  await expect(page.getByRole('region', { name: '持续推理' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: '刷新 24 小时' })).toHaveCount(0)
})
