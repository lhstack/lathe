import { expect, test, type Locator, type Page } from '@playwright/test'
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

async function editModel(page: Page, row: Locator, mode: 'wails' | 'web') {
  if (mode === 'web') {
    await row.getByRole('button', { name: 'e2e-model 操作' }).click()
    await page.getByRole('menuitem', { name: '编辑模型' }).click()
  } else {
    await row.getByRole('button', { name: '编辑模型' }).click()
  }
}

async function editProvider(page: Page, row: Locator, mode: 'wails' | 'web') {
  if (mode === 'web') {
    await row.getByRole('button', { name: '供应商操作' }).click()
    await page.getByRole('menuitem', { name: '编辑供应商' }).click()
  } else {
    await row.getByRole('button', { name: '编辑供应商' }).click()
  }
}

async function mockProviderOptions(page: Page) {
  await page.evaluate(async () => {
    const api = window.__e2eHandlers
    const providers = await api.ListProviders() as ProviderView[]
    api.ListProviders = async () => providers.map(p => ({ ...p }))
    api.CreateProviderWithOptions = async (name, _url, _key, _model, protocol, options) => {
      const models = [{ ...providers[0].models![0], providerId: 'new', reasoning: '', reasoningLevels: ['low', 'persistent'] }]
      const row = { ...providers[0], name: String(name), id: 'new', models, protocol: String(protocol), responses: options as ResponsesOptions }
      providers.push(row)
      return row
    }
    api.UpdateProviderWithOptions = async (id, _name, _url, _key, protocol, options) => {
      Object.assign(providers.find(p => p.id === id)!, { protocol, responses: options })
    }
  })
}

test('mobile provider forms fill the dialog and delete confirmation stays centered', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 })
  await page.goto('/e2e/app.html?fourTurns=short&transport=web')
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
  await openPage(page, '供应商')
  const row = page.locator('.provider-row').first()
  const dialog = page.getByRole('dialog')
  for (const action of ['create', 'edit']) {
    if (action === 'create') await page.getByRole('button', { name: /新建供应商/ }).first().click()
    else await editProvider(page, row, 'web')
    const input = dialog.getByPlaceholder(/^名称/)
    await expect(input).toBeVisible()
    await expect.poll(() => dialog.evaluate(el => {
      const body = el.querySelector('.ant-modal-body')!
      const width = body.getBoundingClientRect().width
      const controls = el.querySelectorAll('input[placeholder^="名称"], .ant-select, input[placeholder^="Base URL"], .ant-input-password')
      return { overflow: body.scrollWidth - body.clientWidth, found: controls.length >= 4,
        narrow: Array.from(controls).filter(c => c.getBoundingClientRect().width < width - 2).map(c => [c.className, c.getBoundingClientRect().width, width]) }
    })).toEqual({ overflow: 0, found: true, narrow: [] })
    await dialog.getByRole('button', { name: /取\s*消/ }).click()
    await expect(dialog).toBeHidden()
  }
  await row.getByRole('button', { name: '供应商操作' }).click()
  await page.getByRole('menuitem', { name: '删除供应商' }).click()
  await expect(dialog.locator('.ant-modal-confirm-title')).toContainText('删除供应商')
  await expect.poll(() => dialog.evaluate(el => {
    const rect = (selector: string) => el.querySelector(selector)!.getBoundingClientRect()
    const panel = rect('.ant-modal-content'), icon = rect('.ant-modal-confirm-body > .anticon')
    const title = rect('.ant-modal-confirm-title'), body = rect('.ant-modal-confirm-content'), buttons = rect('.ant-modal-confirm-btns')
    return Math.abs(panel.top + panel.bottom - innerHeight) < 3 && Math.abs(panel.left + panel.right - innerWidth) < 3 &&
      icon.right <= title.left && icon.bottom > title.top && icon.top < title.bottom && body.top >= title.bottom &&
      Math.abs(body.left - icon.left) < 2 && Math.abs(body.right - buttons.right) < 2
  })).toBe(true)
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'DeleteProvider'))).toBe(false)
})

test('desktop: Responses and CLI keep separate instruction, transport and authorization settings', async ({ page }) => {
  await page.goto('/e2e/app.html?fourTurns=short&transport=wails')
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
  await mockProviderOptions(page)
  await openPage(page, '供应商')
  await page.getByRole('button', { name: /新建供应商/ }).first().click()
  const modal = page.getByRole('dialog')
  const choose = async (label: string) => {
    await modal.locator('.ant-select-selector').first().click()
    await page.getByRole('option', { name: label, exact: true }).click()
  }
  const selected = modal.locator('.responses-options .ant-segmented-item-selected')
  const url = modal.getByPlaceholder(/^Base URL/)
  const key = modal.getByPlaceholder('API Key')
  await modal.getByPlaceholder(/^名称/).fill('CLI 切换测试')
  await choose('OpenAI Responses')
  await modal.getByText('WebSocket', { exact: true }).click()
  await modal.getByRole('checkbox').check()
  await url.fill('https://gateway.example.test')
  await key.fill('http-fixture')
  await page.evaluate(() => {
    window.__e2eHandlers.ListCodexAccounts = async () => [{ id: 'fixture-account', email: 'fixture@example.test' }]
    window.__e2eHandlers.CheckCodexAccount = async () => ({ loggedIn: false, account: {} })
  })
  await choose('Codex CLI')
  await modal.getByRole('radio', { name: /fixture@example.test/ }).check()
  await expect(selected).toHaveText(['原生'])
  await expect(modal.locator('.responses-options .ant-segmented-item')).toHaveText(['原生', '兼容'])
  await modal.getByText('API Key', { exact: true }).click()
  await expect(url).toHaveValue('')
  await expect(key).toHaveValue('')
  await key.fill('cli-fixture')
  await choose('OpenAI 兼容（chat completions）')
  await expect(selected).toHaveText(['Developer'])
  await expect(url).toHaveValue('')
  await expect(key).toHaveValue('')
  await expect(modal.getByText('传输方式')).toHaveCount(0)
  await choose('OpenAI Responses')
  await expect(selected).toHaveText(['Developer', 'WebSocket'])
  await expect(modal.getByRole('checkbox')).toBeChecked()
  await expect(key).toHaveValue('')
  await choose('Codex CLI')
  await expect(modal.getByRole('radio', { name: '跟随系统 Codex 登录' })).toBeChecked()
  await modal.getByRole('button', { name: /创\s*建/ }).click()
  await expect(modal).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'CreateProviderWithOptions')?.args)).toEqual([
    'CLI 切换测试', '', '', '', 'codex-cli', { cliAuth: 'official', instructionMode: 'native', transport: 'sse', cacheTTL: '', diagnostics: false },
  ])
})

for (const [mode, width] of [['wails', 1440], ['web', 390]] as const) {
  test(`${mode}: cache hit rate excludes unreported input and refreshes after background usage`, async ({ page }, info) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.setViewportSize({ width, height: 860 })
    await page.goto(`/e2e/app.html?fourTurns=short&transport=${mode}`)
    await expect(page.locator('.msg-assistant').first()).toBeVisible()
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const base = { promptTokens: 100, completionTokens: 10, cachedTokens: 0, cacheInputTokens: 0, messages: 2, updatedAt: Date.now() }
      api.UsageTotals = async () => ({ ...base, promptTokens: 300, cachedTokens: 40, cacheInputTokens: 200 })
      api.UsageBySession = async () => [
        { ...base, sessionId: 'a', title: '命中', cacheInputTokens: 100, cachedTokens: 40 },
        { ...base, sessionId: 'b', title: '未上报' },
        { ...base, sessionId: 'c', title: '零命中', cacheInputTokens: 100 },
      ]
    })
    await openPage(page, '用量')
    const hit = page.locator('.usage-card').filter({ hasText: '缓存命中率' })
    const write = page.locator('.usage-card').filter({ hasText: '缓存写入 token' })
    await expect(hit).toContainText('20.0%')
    await expect(hit).toContainText('40 命中 / 200 已知输入')
    await expect(hit).toHaveAttribute('title', /100 输入 token 未上报/)
    await expect(write).toContainText('未上报缓存写入量')
    await expect(page.locator('.usage-cache')).toHaveText([/40\.0%.*40 \/ 100/, /—.*未上报/, /0\.0%.*0 \/ 100/])
    await page.screenshot({ path: info.outputPath('cache-usage.png') })
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const totals = { promptTokens: 400, completionTokens: 50, cachedTokens: 90, cacheInputTokens: 300, cacheWriteTokens: 0 }
      api.UsageTotals = async () => totals
      api.UsageBySession = async () => [{ ...totals, sessionId: 'd', title: '后台更新', messages: 4, updatedAt: Date.now() }]
      for (let i = 0; i < 3; i++) window.__e2eEmit('agent:usage', { sessionId: 'd', contextUsed: 1000 })
    })
    await expect(hit).toContainText('30.0%')
    await expect(write.locator('.usage-card-value')).toHaveText('0')
    await expect(page.locator('.usage-cache')).toContainText('30.0%')
    expect(await page.locator('.usage-body').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    expect(errors).toEqual([])
  })

  for (const [protocol, label] of [['codex-cli', 'Codex CLI'], ['claude-cli', 'Claude Code']] as const) {
    test(`${mode}: ${label} manages output budget without losing the Responses limit`, async ({ page }) => {
      await page.setViewportSize({ width, height: 860 })
      await page.goto(`/e2e/app.html?fourTurns=short&transport=${mode}`)
      await expect(page.locator('.msg-assistant').first()).toBeVisible()
      await page.evaluate(async () => {
        const api = window.__e2eHandlers
        const [provider] = await api.ListProviders() as ProviderView[]
        provider.protocol = 'openai-responses'
        const model = provider.models![0]
        model.maxOutputTokens = 32768
        // 故意保留旧数字，确保即使拿到切换前的模型副本，CLI 也不会展示或提交 HTTP 上限。
        api.ListProviders = async () => [{ ...provider, models: [{ ...model }] }]
        api.UpdateProviderWithOptions = async (_id, _name, baseURL, _key, protocol, responses) => {
          Object.assign(provider, { baseURL, protocol, responses })
        }
        api.UpdateModel = async (_id, label, _ctx, limit) => {
          model.label = String(label)
          if (provider.protocol === 'openai-responses') model.maxOutputTokens = Number(limit)
        }
      })
      await openPage(page, '供应商')
      const row = page.locator('.provider-row').first()
      const output = row.locator('.model-out')
      const dialog = page.getByRole('dialog')
      const field = dialog.getByRole('spinbutton', { name: '最大输出 tokens' })
      const save = async () => {
        await dialog.getByRole('button', { name: /保\s*存/ }).click()
        await expect(dialog).toBeHidden()
      }
      const changeProtocol = async (name: string) => {
        await editProvider(page, row, mode)
        await dialog.locator('.ant-select-selector').first().click()
        await page.getByRole('option', { name, exact: true }).click()
        if (name === 'OpenAI Responses') {
          await dialog.getByPlaceholder(/^Base URL/).fill('https://example.test/v1')
          await dialog.getByPlaceholder('API Key').fill('fixture-only')
        }
        await save()
      }
      const checkDetail = async (text: string) => {
        if (mode === 'web') {
          await row.getByRole('button', { name: 'e2e-model 操作' }).click()
          await page.getByRole('menuitem', { name: '模型详情' }).click()
        } else await row.getByRole('button', { name: '模型详情' }).click()
        await expect(dialog.locator('.detail-row').filter({ hasText: '输出预算' })).toContainText(text)
        await dialog.getByRole('button', { name: /关\s*闭/ }).click()
        await expect(dialog).toBeHidden()
      }

      await expect(output).toContainText('32,768')
      await changeProtocol(label)
      await expect(output).toContainText('由客户端管理')
      await expect(output).not.toContainText('32,768')
      expect(await output.evaluate(el => el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= innerWidth + 1)).toBe(true)
      await checkDetail('由客户端管理')
      await editModel(page, row, mode)
      await expect(field).toBeDisabled()
      await expect(field).toHaveValue('')
      await expect(dialog).toContainText('输出预算由客户端管理')
      await expect(dialog).toContainText('切回 HTTP')
      await dialog.getByPlaceholder('显示名称').fill('CLI label')
      await save()
      await expect(row.locator('.model-label')).toHaveText('CLI label')
      expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args.slice(0, 4))).toEqual(['model-1', 'CLI label', 64000, 0])
      await changeProtocol('OpenAI Responses')
      await expect(output).toContainText('32,768')
      await checkDetail('32,768 tokens')
      await editModel(page, row, mode)
      await expect(field).toBeEnabled()
      await expect(field).toHaveValue('32768')
      await field.fill('0')
      await save()
      await expect(output).toContainText('默认')
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'UpdateProviderWithOptions').map(c => c.args[4]))).toEqual([protocol, 'openai-responses'])
    })
  }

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
      else await editModel(page, row, mode)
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

  for (const [protocol, label] of [
    ['openai-chat', 'OpenAI 兼容（chat completions）'], ['openai-responses', 'OpenAI Responses'],
    ['deepseek-responses', 'DeepSeek Responses'],
    ['anthropic', 'Anthropic Messages'], ['gemini', 'Google Gemini'],
  ]) {
    test(`${mode}: ${protocol} saves instruction defaults and manual choices when creating and editing`, async ({ page }) => {
      await page.setViewportSize({ width, height: 900 })
      await page.goto(`/e2e/app.html?fourTurns=short&transport=${mode}`)
      await expect(page.locator('.msg-assistant').first()).toBeVisible()
      await mockProviderOptions(page)
      await openPage(page, '供应商')
      await page.getByRole('button', { name: /新建供应商/ }).first().click()
      const modal = page.getByRole('dialog')
      const control = modal.locator('.responses-options').filter({ hasText: '系统指令' })
      const selected = control.locator('.ant-segmented-item-selected')
      await modal.getByPlaceholder(/名称，例如/).fill('通用指令测试')
      if (protocol !== 'openai-chat') {
        await modal.locator('.ant-select-selector').first().click()
        await page.getByRole('option', { name: label, exact: true }).click()
      }
      const supportsDeveloper = ['openai-chat', 'openai-responses', 'deepseek-responses'].includes(protocol)
      await expect(modal.getByText('传输方式')).toHaveCount(protocol === 'openai-responses' ? 1 : 0)
      await expect(modal.getByText('提示词前缀缓存', { exact: true })).toHaveCount(protocol === 'openai-responses' ? 1 : 0)
      if (protocol === 'openai-chat') await expect(modal.getByText(/原生使用 system 消息.*developer 或 user 消息/)).toBeVisible()
      await expect(control.locator('.ant-segmented-item')).toHaveText(supportsDeveloper ? ['原生', 'Developer', '兼容'] : ['原生', '兼容'])
      await expect(selected).toHaveText(supportsDeveloper ? 'Developer' : '原生')
      if (supportsDeveloper) {
        await expect.poll(() => selected.locator('.ant-segmented-item-label').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
      } else {
        await control.getByText('兼容', { exact: true }).click()
      }
      await modal.getByPlaceholder('API Key').fill('fixture-only')
      await modal.getByRole('button', { name: /创\s*建/ }).click()
      await expect(modal).toBeHidden()
      const row = page.locator('.provider-row').filter({ hasText: '通用指令测试' })
      for (const [before, after] of [[supportsDeveloper ? 'Developer' : '兼容', '原生'], ['原生', '兼容']]) {
        await editProvider(page, row, mode)
        await expect(selected).toHaveText(before)
        await control.getByText(after, { exact: true }).click()
        await modal.getByRole('button', { name: /保\s*存/ }).click()
        await expect(modal).toBeHidden()
      }
      await editProvider(page, row, mode)
      await expect(selected).toHaveText('兼容')
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => /^(Create|Update)Provider/.test(c.method))
        .map(c => [c.method, c.args[4], (c.args[5] as ResponsesOptions)?.instructionMode]))).toEqual([
        ['CreateProviderWithOptions', protocol, supportsDeveloper ? 'developer' : 'compat'],
        ['UpdateProviderWithOptions', protocol, 'native'],
        ['UpdateProviderWithOptions', protocol, 'compat'],
      ])
    })
  }

  test(`${mode}: legacy Chat stays native until edited and never sends Responses transport options`, async ({ page }) => {
    await page.setViewportSize({ width: mode === 'web' ? 320 : width, height: 900 })
    await page.goto(`/e2e/app.html?fourTurns=short&transport=${mode}`)
    await expect(page.locator('.msg-assistant').first()).toBeVisible()
    await mockProviderOptions(page)
    await page.evaluate(async () => {
      const api = window.__e2eHandlers
      const [existing] = await api.ListProviders() as ProviderView[]
      await api.UpdateProviderWithOptions(existing.id, existing.name, existing.baseURL, '', 'openai-chat',
        { transport: 'sse', cacheTTL: '', diagnostics: false })
    })
    await openPage(page, '供应商')
    const row = page.locator('.provider-row').first()
    const modal = page.getByRole('dialog')
    const control = modal.locator('.responses-options').filter({ hasText: '系统指令' })
    const selected = control.locator('.ant-segmented-item-selected')
    const switchProtocol = async (name: string) => {
      await modal.locator('.ant-select-selector').first().click()
      await page.getByRole('option', { name, exact: true }).click()
    }
    await editProvider(page, row, mode)
    await expect(selected).toHaveText('原生')
    await control.getByText('Developer', { exact: true }).click()
    await switchProtocol('OpenAI Responses')
    await expect(selected).toHaveText('Developer')
    await modal.getByText('WebSocket', { exact: true }).click()
    await modal.getByRole('checkbox').check()
    await switchProtocol('OpenAI 兼容（chat completions）')
    await expect(selected).toHaveText('Developer')
    await expect(modal.getByText('传输方式')).toHaveCount(0)
    await expect(modal.getByRole('checkbox')).toHaveCount(0)
    await expect.poll(() => selected.locator('.ant-segmented-item-label').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect(modal).toBeHidden()
    await editProvider(page, row, mode)
    await expect(selected).toHaveText('Developer')
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'UpdateProviderWithOptions').map(c => c.args.slice(4))))
      .toEqual([['openai-chat', { instructionMode: 'developer', transport: 'sse', cacheTTL: '', diagnostics: false }]])
  })

  test(`${mode}: existing Responses keeps native until Developer is saved and preserves it across transports`, async ({ page }) => {
    await page.setViewportSize({ width: mode === 'web' ? 320 : width, height: 900 })
    await page.goto(`/e2e/app.html?fourTurns=short&transport=${mode}`)
    await expect(page.locator('.msg-assistant').first()).toBeVisible()
    await mockProviderOptions(page)
    await page.evaluate(async () => {
      const api = window.__e2eHandlers
      const [existing] = await api.ListProviders() as ProviderView[]
      await api.UpdateProviderWithOptions(existing.id, existing.name, existing.baseURL, '', 'openai-responses',
        { transport: 'sse', cacheTTL: '', diagnostics: false })
    })
    await openPage(page, '供应商')
    const row = page.locator('.provider-row').first()
    const modal = page.getByRole('dialog')
    const control = modal.locator('.responses-options').filter({ hasText: '系统指令' })
    const selected = control.locator('.ant-segmented-item-selected')
    await editProvider(page, row, mode)
    await expect(selected).toHaveText('原生')
    await control.getByText('Developer', { exact: true }).click()
    await modal.getByText('WebSocket', { exact: true }).click()
    await expect(selected).toHaveText('Developer')
    await expect.poll(() => selected.locator('.ant-segmented-item-label').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect(modal).toBeHidden()
    await expect(row.locator('.provider-protocol')).toHaveText('OpenAI Responses · WS')
    await editProvider(page, row, mode)
    await expect(selected).toHaveText('Developer')
    await modal.getByText('SSE（默认）', { exact: true }).click()
    await expect(selected).toHaveText('Developer')
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect(modal).toBeHidden()
    const options = await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'UpdateProviderWithOptions').map(c => c.args[5]))
    expect(options).toEqual(['ws', 'sse'].map(transport => ({ instructionMode: 'developer', transport, cacheTTL: '', diagnostics: false })))
  })

  test(`${mode}: Responses transport, cache settings and usage`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    await page.setViewportSize({ width, height: 900 })
    await page.goto(`/e2e/app.html?fourTurns=1&transport=${mode}`)
    await expect(page.locator('.msg-assistant').first()).toBeVisible()
    await mockProviderOptions(page)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const usage = { promptTokens: 5000, completionTokens: 1000, cachedTokens: 2500, cacheInputTokens: 5000,
        cacheWriteTokens: 450, cacheWrite30m: 150, cacheWrite12h: 300, webSearchRequests: 3, webFetchRequests: 2, imageSearchRequests: 0 }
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
    const instructions = modal.locator('.responses-options').filter({ hasText: '系统指令' })
    const selectedMode = instructions.locator('.ant-segmented-item-selected')
    await expect(instructions.locator('.ant-segmented-item')).toHaveText(['原生', 'Developer', '兼容'])
    await expect(selectedMode).toHaveText('Developer')
    await expect(modal.getByText(/原生使用 system 消息/)).toBeVisible()
    await instructions.getByText('兼容', { exact: true }).click()
    await choose(0, 'OpenAI Responses')
    await expect(selectedMode).toHaveText('Developer')
    await instructions.getByText('原生', { exact: true }).click()
    await choose(0, 'DeepSeek Responses')
    await expect(selectedMode).toHaveText('Developer')
    await choose(0, 'Google Gemini')
    await expect(instructions.locator('.ant-segmented-item')).toHaveText(['原生', '兼容'])
    await expect(selectedMode).toHaveText('原生')
    await expect(modal.getByText(/兼容模式不发送系统字段/)).toBeVisible()
    await choose(0, 'OpenAI 兼容（chat completions）')
    await expect(selectedMode).toHaveText('兼容')
    await choose(0, 'OpenAI Responses')
    await expect(selectedMode).toHaveText('原生')
    await instructions.getByText('兼容', { exact: true }).click()
    await expect(selectedMode).toHaveText('兼容')
    await expect(modal.locator('.responses-options').nth(1).locator('.ant-segmented-item-selected')).toHaveText('SSE（默认）')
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
    await editProvider(page, row, mode)
    await expect(modal.getByText('整段 · 12 小时')).toBeVisible()
    await expect(modal.getByRole('checkbox')).toBeChecked()
    await modal.getByText('SSE（默认）', { exact: true }).click()
    await expect(selectedMode).toHaveText('兼容')
    await instructions.getByText('原生', { exact: true }).click()
    await expect(selectedMode).toHaveText('原生')
    await expect(modal.locator('.responses-options').nth(1).locator('.ant-segmented-item-selected')).toHaveText('SSE（默认）')
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect(row.locator('.provider-protocol')).toHaveText('OpenAI Responses · SSE')
    const calls = await page.evaluate(() => window.__e2eCalls.filter(c => c.method.endsWith('ProviderWithOptions')).map(c => c.args))
    expect(calls[0]).toEqual(['V4 测试', '', 'fixture-only', '', 'openai-responses', { instructionMode: 'compat', transport: 'ws', cacheTTL: '12h', diagnostics: true }])
    expect(calls[1]).toEqual(['new', 'V4 测试', 'https://api.example.test/v1', '', 'openai-responses', { instructionMode: 'native', transport: 'sse', cacheTTL: '12h', diagnostics: true }])
    await expect(modal).not.toBeVisible()
    await editModel(page, row, mode)
    await choose(0, '持久化推理')
    await expect(modal.locator('.ant-select-selection-item')).toContainText('24 小时滚动预算，满 12 小时后在下次请求前自动刷新')
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args[4])).toBe('persistent')
    await openPage(page, '用量')
    await expect(page.locator('.usage-report')).toContainText('缓存写入 450 token')
    await expect(page.locator('.usage-report')).toContainText('联网搜索 3 次')
    await expect(page.locator('.usage-report')).toContainText('网页抓取 2 次')
    await expect(page.locator('.usage-report')).toContainText('图片搜索 0 次')
    await expect(page.locator('.usage-card').filter({ hasText: '网页抓取' })).toContainText('2 次')
    await expect(page.locator('.usage-card').filter({ hasText: '图片搜索' })).toContainText('0 次')
    await expect(page.locator('.usage-report')).toContainText('工具列表变化 · 未命中 80 token · 对比前缀可复用 3100 token')
    await expect(page.locator('.usage-cards')).toContainText('50.0%')
    await expect(page.locator('.usage-cards')).toContainText('30 分钟 150 · 12 小时 300')
    expect(await page.locator('.usage-body').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await expect(page.locator('.ant-message-notice:visible, .ant-drawer-open')).toHaveCount(0, { timeout: 7000 })
    await page.screenshot({ path: testInfo.outputPath('responses-usage.png') })
    expect(errors).toEqual([])
  })
}
