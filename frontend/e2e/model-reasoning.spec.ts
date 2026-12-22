import { expect, test, type Page } from '@playwright/test'
import type { ModelCapabilityPreset, ProviderView } from '../src/api/backend'

async function navigate(page: Page, label: string) {
  const button = page.getByRole('button', { name: label, exact: true })
  if (!await button.isVisible()) await page.getByRole('button', { name: /更多$/ }).click()
  await button.click()
}

const options = (page: Page) => page.locator('.ant-select-dropdown:visible .ant-select-item-option-content')
const sessionCalls = (page: Page) => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SetSessionModel').map(c => c.args))

for (const [transport, width] of [['wails', 1440], ['web', 390]] as const) {
  test(`${transport}: provider, session and new-session settings use model-specific reasoning levels`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    await page.setViewportSize({ width, height: 900 })
    await page.goto(`/e2e/app.html?fourTurns=short&persistent&transport=${transport}`)
    const trigger = page.locator('.model-trigger')
    await expect(trigger).toBeVisible()
    await page.evaluate(async () => {
      const api = window.__e2eHandlers
      const [provider] = await api.ListProviders() as ProviderView[]
      const base = provider.models![0]
      const models = [
        { ...base, name: 'glm-5.3', label: 'GLM', reasoningLevels: ['low', 'high'] },
        { ...base, id: 'm2', name: 'extended', label: 'Extended', reasoning: '', reasoningLevels: ['high', 'persistent'] },
        { ...base, id: 'm3', name: 'mimo-v2.6-pro', label: 'MiMo', reasoning: '', reasoningLevels: [] },
      ]
      api.ListProviders = async () => [{ ...provider, models }]
      api.UpdateModel = async (_id, _label, _context, _output, reasoning) => { models[0].reasoning = String(reasoning) }
      api.GetDefaultSessionModel = async () => ({ modelId: 'model-1', reasoning: 'persistent' })
    })

    // 协议支持 medium 和 persistent，但此模型不支持；旧默认值不能混进选项。
    await navigate(page, '供应商')
    const row = page.locator('.model-row').filter({ has: page.getByText('glm-5.3', { exact: true }) })
    if (width < 768) {
      await row.getByRole('button', { name: 'glm-5.3 操作' }).click()
      await page.getByRole('menuitem', { name: '编辑模型' }).click()
    } else {
      await row.getByRole('button', { name: '编辑模型' }).click()
    }
    const dialog = page.getByRole('dialog')
    await expect(dialog).toContainText('原推理级别已不可用')
    await dialog.locator('.ant-select-selector').first().click()
    await expect(options(page)).toHaveText(['跟随默认', /^低 — /, /^高 — /])
    await options(page).nth(1).click()
    await dialog.getByRole('button', { name: /^保\s*存$/ }).click()
    await expect(dialog).toBeHidden()
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args[4])).toBe('low')

    await navigate(page, '设置')
    const defaults = page.getByRole('region', { name: '新建会话的默认模型' })
    await expect(defaults.getByRole('alert')).toContainText('原推理级别不适用于当前模型')
    await defaults.locator('.settings-model-actions .ant-select-selector').click()
    await expect(options(page)).toHaveText(['跟随模型设置', '低', '高'])
    await options(page).last().click()
    await defaults.getByRole('button', { name: /^保\s*存$/ }).click()
    await expect(page.getByText('新会话默认模型已保存')).toBeVisible()
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SaveDefaultSessionModel')?.args))
      .toEqual([{ modelId: 'model-1', reasoning: 'high' }])
    const defaultModel = defaults.getByRole('combobox', { name: '新会话默认模型' })
    await defaultModel.fill('extended')
    await options(page).filter({ hasText: 'Extended' }).click()
    await expect(defaults.locator('.settings-model-actions')).toContainText('高')
    await defaultModel.fill('mimo')
    await options(page).filter({ hasText: 'MiMo' }).click()
    await expect(defaults.locator('.settings-model-actions')).toContainText('跟随模型设置')
    await defaults.locator('.settings-model-actions .ant-select-selector').click()
    await expect(options(page)).toHaveText(['跟随模型设置'])
    await page.keyboard.press('Escape')

    await navigate(page, '对话')
    await expect(trigger).toContainText('档位不可用')
    await trigger.click()
    const picker = page.locator('.model-picker-panel:visible')
    const model = picker.locator('.model-picker-section').nth(1).locator('.ant-select-selector')
    const level = picker.locator('.model-picker-section').nth(2).locator('.ant-select-selector')
    await level.click()
    await expect(options(page)).toHaveText(['跟随默认', '低', '高'])
    expect(await sessionCalls(page)).toEqual([])
    await options(page).last().hover()
    const layout = await page.locator('.ant-select-dropdown:visible').evaluate(menu => {
      const rect = (selector: string) => document.querySelector(selector)!.getBoundingClientRect()
      const popover = document.querySelector('.model-picker-panel')!.closest('.ant-popover-inner')!
      const panel = popover.getBoundingClientRect()
      const main = rect('.main-pane')
      const trigger = rect('.model-trigger')
      const dropdown = menu.getBoundingClientRect()
      return {
        overflow: Math.max(...[document.documentElement, document.querySelector('.app-shell')!, popover, menu].map(node => node.scrollWidth - node.clientWidth)),
        fits: [main, panel, dropdown].every(box => box.left >= 0 && box.right <= innerWidth + 1),
        aligned: trigger.left >= main.left && trigger.right <= main.right + 1 && dropdown.left >= panel.left && dropdown.right <= panel.right + 1,
      }
    })
    expect(layout.overflow).toBeLessThanOrEqual(1)
    expect(layout).toMatchObject({ fits: true, aligned: true })
    await page.screenshot({ path: testInfo.outputPath('model-reasoning.png'), animations: 'disabled' })
    await options(page).last().click()
    await expect(trigger).toContainText('高')
    await model.click()
    await options(page).filter({ hasText: 'Extended' }).click()
    await expect(trigger).toContainText('Extended')
    await level.click()
    await expect(options(page)).toHaveText(['跟随默认', '高', '持久化推理'])
    await options(page).last().click()
    await expect(trigger).toContainText('持久化推理')
    await model.click()
    await options(page).filter({ hasText: 'MiMo' }).click()
    await expect(trigger).toContainText('跟随默认')
    await level.click()
    await expect(options(page)).toHaveText(['跟随默认'])
    expect(await sessionCalls(page)).toEqual([
      ['e2e-session', 'provider-1', 'model-1', 'high'],
      ['e2e-session', 'provider-1', 'm2', 'high'],
      ['e2e-session', 'provider-1', 'm2', 'persistent'],
      ['e2e-session', 'provider-1', 'm3', ''],
    ])
    expect(errors).toEqual([])
  })
}

test('editing and deleting a preset refreshes choices for an existing session without import', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/e2e/app.html?fourTurns=short&persistent')
  const trigger = page.locator('.model-trigger')
  const level = page.locator('.model-picker-section').filter({ hasText: '推理级别' }).locator('.ant-select-selector')
  // 先通过正常入口选择跟随模型默认，校验之后编辑和删除预设都不会改写会话。
  await trigger.click()
  await level.click()
  await expect(options(page)).toHaveText(['跟随默认', '中', '持久化推理'])
  await options(page).first().click()
  await expect(trigger).toContainText('跟随默认')
  await page.locator('.chat-turn-label').click()
  const initialCalls = await sessionCalls(page)
  expect(initialCalls).toEqual([['e2e-session', 'provider-1', 'model-1', '']])
  await page.evaluate(async () => {
    const api = window.__e2eHandlers
    const [provider] = await api.ListProviders() as ProviderView[]
    const model = provider.models![0]
    let preset: ModelCapabilityPreset | undefined = {
      modelId: model.name, label: model.label, aliases: '', contextWindow: 64000, maxOutputTokens: 0,
      capabilities: 'text', reasoningLevels: 'medium,persistent', webSearchProtocol: '',
    }
    api.ListModelCapabilityPresets = async () => preset ? [preset] : []
    api.UpdateModelCapabilityPreset = async (edited) => { preset = edited as ModelCapabilityPreset }
    api.DeleteModelCapabilityPresets = async () => { preset = undefined }
    // 固定各阶段的后端响应，实际匹配和协议交集由 Go 测试验证。
    api.ListProviders = async () => [{ ...provider, models: [{ ...model,
      reasoningLevels: preset ? preset.reasoningLevels.split(',') : ['none', 'low', 'medium', 'high', 'persistent'],
    }] }]
  })
  await navigate(page, '模型能力库')
  await page.getByRole('button', { name: '编辑 E2E Model' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.locator('.ant-select-selector').filter({ has: page.getByRole('combobox', { name: '支持的推理档位' }) }).click()
  await page.getByRole('option', { name: '持久化推理' }).click()
  await dialog.getByRole('textbox', { name: /名称$/ }).click()
  await dialog.getByRole('button', { name: /^保\s*存$/ }).click()
  await expect(dialog).toBeHidden()
  await expect(page.getByText('推理档位：中', { exact: true })).toBeVisible()
  const checkLevels = async (expected: string[]) => {
    await navigate(page, '对话')
    await trigger.click()
    const warning = page.getByText(/模型默认档位已不可用/)
    if (expected.includes('持久化推理')) await expect(warning).toHaveCount(0)
    else await expect(warning).toBeVisible()
    await level.click()
    await expect(options(page)).toHaveText(expected)
    await page.locator('.chat-turn-label').click()
    await page.getByRole('button', { name: '展开会话状态栏' }).click()
    await expect(page.locator('.context-panel-title')).toBeVisible()
    const clock = page.getByRole('region', { name: '持续推理' })
    if (expected.includes('持久化推理')) await expect(clock).toContainText('待开始')
    else await expect(clock).toHaveCount(0)
    await page.getByRole('button', { name: '收起会话状态栏' }).click()
  }
  await checkLevels(['跟随默认', '中'])
  await navigate(page, '模型能力库')
  await page.getByRole('button', { name: '删除 E2E Model' }).click()
  await dialog.getByRole('button', { name: '确认删除' }).click()
  await expect(dialog).toBeHidden()
  await checkLevels(['跟随默认', '关闭', '低', '中', '高', '持久化推理'])
  expect(await sessionCalls(page)).toEqual(initialCalls)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['SyncModels', 'UpdateModel'].includes(c.method)))).toEqual([])
  expect(errors).toEqual([])
})

test('a rejected level is reported without retrying with a blank level', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/e2e/app.html?fourTurns=short&persistent')
  const trigger = page.locator('.model-trigger')
  await trigger.click()
  await page.locator('.model-picker-section').filter({ hasText: '推理级别' }).locator('.ant-select-selector').click()
  await page.evaluate(() => {
    window.__e2eHandlers.SetSessionModel = async () => { throw new Error('原档位已不可用，请重新选择') }
  })
  await options(page).filter({ hasText: '持久化推理' }).click()
  await expect(page.locator('.ant-message')).toContainText('切换模型失败：原档位已不可用，请重新选择')
  await expect(trigger).toContainText('中')
  expect(await sessionCalls(page)).toEqual([['e2e-session', 'provider-1', 'model-1', 'persistent']])
  expect(errors).toEqual([])
})
