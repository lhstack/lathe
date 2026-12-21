import { expect, test, type Page } from '@playwright/test'
import type { ProviderView, ResponsesOptions } from '../src/api/backend'

async function openPage(page: Page, name: string) {
  const button = page.getByRole('button', { name, exact: true })
  if (!await button.isVisible()) await page.getByRole('button', { name: /更多$/ }).click()
  await button.click()
  await expect(page.locator('.page-title')).toHaveText(name)
  const bounds = await page.locator('.page-pane').evaluate(el => {
    const main = el.getBoundingClientRect()
    const title = el.querySelector('.page-title')!.getBoundingClientRect()
    return {
      fits: main.left >= 0 && main.right <= innerWidth + 1 && title.left >= main.left && title.right <= main.right + 1,
      overflow: Math.max(document.documentElement.scrollWidth, document.querySelector('.shell')!.scrollWidth) - innerWidth,
    }
  })
  expect(bounds.fits).toBe(true)
  expect(bounds.overflow).toBeLessThanOrEqual(1)
}

for (const [mode, width] of [['wails', 1440], ['web', 390]] as const) {
  test(`${mode}: video capability stays aligned when adding and editing a model`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width, height: 860 })
    if (mode === 'wails') await page.addInitScript(() => localStorage.setItem('lathe.theme', 'light'))
    await page.goto(`/e2e/app.html?fourTurns=1&transport=${mode}`)
    await expect(page.locator('.msg-assistant').first()).toBeVisible()
    await page.evaluate(async () => {
      const api = window.__e2eHandlers
      const [provider] = await api.ListProviders() as ProviderView[]
      api.ListProviders = async () => [{ ...provider, protocol: 'openai-responses' }]
    })
    await openPage(page, '供应商')
    const row = page.locator('.provider-row').first()
    const dialog = page.getByRole('dialog')
    for (const action of ['add', 'edit']) {
      if (action === 'add') await row.getByText('手动添加').click()
      else await row.locator('.model-actions button').nth(1).click()
      const option = dialog.locator('.capability-option').filter({ hasText: 'read_video' })
      await option.getByRole('checkbox').check()
      await expect(option).toContainText('单独计费')
      await expect(option).toContainText('请求删除')
      await dialog.screenshot({ path: testInfo.outputPath(`video-${action}.png`), animations: 'disabled' })
      const bounds = await option.evaluate(el => {
        const label = el.querySelector('.capability-label')!.getBoundingClientRect()
        const box = el.querySelector('.ant-checkbox-inner')!.getBoundingClientRect()
        const hint = el.querySelector('.capability-hint')!
        const range = document.createRange()
        range.selectNodeContents(hint)
        const lines = Array.from(range.getClientRects())
        const modal = el.closest('.ant-modal')!
        const content = modal.querySelector('.ant-modal-confirm-content')!.getBoundingClientRect()
        return {
          lines: lines.length,
          alignment: Math.abs((box.top + box.bottom - label.top - label.bottom) / 2),
          fits: lines.every(r => r.left > label.right && r.right <= content.right + 1 && Math.abs(r.left - lines[0].left) < 1),
          overflow: modal.scrollWidth - modal.clientWidth,
        }
      })
      if (mode === 'wails') expect(bounds.lines).toBe(1)
      else expect(bounds.lines).toBeGreaterThan(1)
      expect(bounds.alignment).toBeLessThanOrEqual(1)
      expect(bounds.overflow).toBeLessThanOrEqual(1)
      expect(bounds.fits).toBe(true)
      await dialog.getByRole('button', { name: action === 'add' ? /取\s*消/ : /保\s*存/ }).click()
      await expect(dialog).toBeHidden()
    }
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args[5])).toContain('video')
    expect(errors).toEqual([])
  })

  test(`${mode}: Responses transport, cache settings and usage`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width, height: 900 })
    await page.goto(`/e2e/app.html?fourTurns=1&transport=${mode}`)
    await expect(page.locator('.msg-assistant').first()).toBeVisible()
    await page.evaluate(async () => {
      const api = window.__e2eHandlers
      const providers = await api.ListProviders() as ProviderView[]
      api.ListProviders = async () => providers
      api.CreateProviderWithOptions = async (name, _url, _key, _model, protocol, options) => {
        const models = [{ ...providers[0].models![0], providerId: 'new', reasoning: '', reasoningLevels: ['low', 'persistent'] }]
        const row = { ...providers[0], name: String(name), id: 'new', models, protocol: String(protocol), responses: options as ResponsesOptions }
        providers.push(row)
        return row
      }
      api.UpdateProviderWithOptions = async (id, _name, _url, _key, _protocol, options) => {
        providers.find(p => p.id === id)!.responses = options as ResponsesOptions
      }
      const usage = { promptTokens: 5000, completionTokens: 1000, cachedTokens: 2500, cacheInputTokens: 5000,
        cacheWriteTokens: 450, cacheWrite30m: 150, cacheWrite12h: 300, webSearchRequests: 3 }
      api.UsageTotals = async () => ({ ...usage, sessionCount: 7, usedSessionCount: 5 })
      api.UsageBySession = async () => [{ ...usage, sessionId: 'one', title: '视频与检索', messages: 8, updatedAt: Date.now(),
        cacheDiagnostic: { type: 'cache_miss', reason: 'tools_changed', missedTokens: 80, reusableTokens: 3100 } }]
    })
    await openPage(page, '供应商')
    await page.getByRole('button', { name: /新建供应商/ }).first().click()
    const modal = page.locator('.ant-modal:visible').last()
    const choose = async (index: number, label: string) => {
      await modal.locator('.ant-select-selector').nth(index).click()
      const option = page.locator('.ant-select-dropdown:visible .ant-select-item-option-content:visible').filter({ hasText: label }).first()
      await expect(option).toBeVisible()
      await option.click({ timeout: 4500 })
      await expect(page.locator('.ant-select-dropdown:visible')).toHaveCount(0)
    }
    await modal.getByPlaceholder(/名称，例如/).fill('V4 测试')
    await expect(modal.getByText('传输方式')).toHaveCount(0)
    await choose(0, 'OpenAI Responses')
    await expect(modal.locator('.ant-segmented-item-selected')).toHaveText('SSE（默认）')
    await modal.getByText('WebSocket', { exact: true }).click()
    await choose(1, '整段 · 12 小时')
    await modal.getByRole('checkbox').check()
    await expect(modal.getByRole('checkbox')).toBeChecked()
    await modal.getByPlaceholder('API Key').fill('fixture-only')
    expect(await modal.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await page.screenshot({ path: testInfo.outputPath('responses-options.png') })
    await modal.getByRole('button', { name: /创\s*建/ }).click()
    const row = page.locator('.provider-row').filter({ hasText: 'V4 测试' }).first()
    await expect(row.locator('.provider-protocol')).toHaveText('OpenAI Responses · WS')
    await expect(modal).not.toBeVisible()
    await row.locator('.provider-row-actions button').nth(1).click()
    await expect(modal.getByText('整段 · 12 小时')).toBeVisible()
    await expect(modal.getByRole('checkbox')).toBeChecked()
    await modal.getByText('SSE（默认）', { exact: true }).click()
    await expect(modal.locator('.ant-segmented-item-selected')).toHaveText('SSE（默认）')
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect(row.locator('.provider-protocol')).toHaveText('OpenAI Responses · SSE')
    const calls = await page.evaluate(() => window.__e2eCalls.filter(c => c.method.endsWith('ProviderWithOptions')).map(c => c.args))
    expect(calls[0]).toEqual(['V4 测试', '', 'fixture-only', '', 'openai-responses', { transport: 'ws', cacheTTL: '12h', diagnostics: true }])
    expect(calls[1]).toEqual(['new', 'V4 测试', 'https://api.example.test/v1', '', 'openai-responses', { transport: 'sse', cacheTTL: '12h', diagnostics: true }])
    await expect(modal).not.toBeVisible()
    await row.locator('.model-actions button').nth(1).click()
    await choose(0, '持久化推理')
    await expect(modal.locator('.ant-select-selection-item')).toContainText('24 小时')
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args[4])).toBe('persistent')
    await openPage(page, '用量')
    await expect(page.locator('.usage-report')).toContainText('缓存写入 450 token')
    await expect(page.locator('.usage-report')).toContainText('联网搜索 3 次')
    await expect(page.locator('.usage-report')).toContainText('工具列表变化 · 未命中 80 token · 对比前缀可复用 3100 token')
    await expect(page.locator('.usage-cards')).toContainText('50.0%')
    await expect(page.locator('.usage-cards')).toContainText('30 分钟 150 · 12 小时 300')
    expect(await page.locator('.usage-body').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await expect(page.locator('.ant-message-notice:visible, .ant-drawer-open')).toHaveCount(0, { timeout: 7000 })
    await page.screenshot({ path: testInfo.outputPath('responses-usage.png') })
    expect(errors).toEqual([])
  })
}
