import { expect, test } from '@playwright/test'
import type { DefaultSessionModel, ProviderView, Session } from '../src/api/backend'

for (const transport of ['wails', 'web'] as const) {
  test(`default session model is configured in Settings and read on new sessions (${transport})`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    page.setDefaultTimeout(6000)
    await page.setViewportSize(transport === 'web' ? { width: 390, height: 844 } : { width: 1440, height: 960 })
    await page.goto(`/e2e/app.html?fourTurns=short&defaultSessionModel&transport=${transport}`)
    await expect(page.locator('.model-trigger')).toContainText('E2E Model')
    await page.evaluate(async () => {
      const api = window.__e2eHandlers
      const providers = await api.ListProviders() as ProviderView[]
      const original = await api.GetSession('e2e-session') as Session
      const model = providers[1].models![0]
      const protocolLevels = await api.ProtocolReasoningLevels() as Record<string, string[]>
      api.ProtocolReasoningLevels = async () => ({ ...protocolLevels, anthropic: ['none', 'low', 'medium', 'high'] })
      const active: Session[] = [original]
      api.ListSessions = async () => active.map(item => ({ ...item }))
      api.GetSession = async id => active.find(item => item.id === id)
      api.CreateSession = async title => {
        // 确定性夹具，只模拟绑定返回的会话；实际选择规则由 Go 测试覆盖。
        const preference = await api.GetDefaultSessionModel() as DefaultSessionModel
        const created = { ...original, id: 'new-mock-session', title, providerId: model.providerId, modelId: preference.modelId, reasoning: preference.reasoning, useDefaultDir: true }
        active.unshift(created as Session)
        return created
      }
    })

    const settings = page.getByRole('button', { name: '设置', exact: true })
    const card = page.getByRole('region', { name: '新建会话的默认模型' })
    await settings.click()
    await expect(card.getByText('自动选择（首个可用模型）')).toBeVisible()
    const approval = page.locator('.settings-card').filter({ hasText: '新建会话的默认审批档位' })
    const [modelBox, approvalBox] = await Promise.all([card.boundingBox(), approval.boundingBox()])
    expect(modelBox!.y + modelBox!.height).toBeLessThanOrEqual(approvalBox!.y)
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
    await card.screenshot({ path: testInfo.outputPath('default-session-model.png') })

    const option = (name: string) => page.locator('.ant-select-dropdown:visible .ant-select-item-option-content').getByText(name, { exact: true })
    const modelPicker = card.getByRole('combobox', { name: '新会话默认模型' })
    const reasoning = card.getByRole('combobox', { name: '新会话推理级别' })
    // 保存后图标淡出期间，可访问名称会带 loading 前缀。
    const save = card.getByRole('button', { name: /保\s*存$/ })
    await expect(reasoning).toBeDisabled()
    await modelPicker.fill('claude-test-model')
    await option('Claude 测试').click()
    await expect(card.getByTitle('Anthropic 测试供应商 / Claude 测试')).toBeVisible()
    await expect(card.getByTitle('跟随模型设置')).toBeVisible()
    await card.locator('.settings-model-actions .ant-select-selector').click()
    await expect(reasoning).toHaveAttribute('aria-expanded', 'true')
    await expect(option('最少')).toHaveCount(0)
    await option('高').click()
    await save.click()
    await expect(page.getByText('新会话默认模型已保存')).toBeVisible()
    await expect(reasoning).toBeEnabled()
    await expect(save).toBeDisabled()
    expect(await page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'SaveDefaultSessionModel'))).toEqual([
      { method: 'SaveDefaultSessionModel', args: [{ modelId: 'test-claude-id', reasoning: 'high' }] },
    ])

    await page.getByRole('button', { name: '对话', exact: true }).click()
    await expect(page.locator('.model-trigger')).toContainText('E2E Model')
    await settings.click()
    await expect(card.getByTitle('Anthropic 测试供应商 / Claude 测试')).toBeVisible()
    await expect(card.getByTitle('高', { exact: true })).toBeVisible()

    // 通过命令面板触发正常的新建入口，在移动布局也不依赖侧栏是否展开。
    await page.keyboard.press('Control+k')
    await page.getByRole('button', { name: /新建对话.*以当前默认模型开始/ }).click()
    await page.getByRole('dialog', { name: '新建对话：选择工作目录' }).getByRole('button', { name: '使用默认目录' }).click()
    await expect(page.locator('.model-trigger')).toContainText('Claude 测试')
    await expect(page.locator('.model-trigger')).toContainText('高')
    expect(errors).toEqual([])
  })
}

test('unavailable default can be reset without changing other settings', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', error => errors.push(error.message))
  await page.setViewportSize({ width: 1440, height: 960 })
  await page.goto('/e2e/app.html?fourTurns=short')
  await expect(page.locator('.model-trigger')).toContainText('E2E Model')
  await page.evaluate(async () => {
    await window.__e2eHandlers.SaveDefaultSessionModel({ modelId: 'deleted-id', reasoning: 'high' })
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '新建会话的默认模型' })
  await expect(card.getByRole('alert')).toContainText('原默认模型已不可用')
  const save = card.getByRole('button', { name: /^保\s*存$/ })
  await expect(save).toBeDisabled()
  const modelPicker = card.getByRole('combobox', { name: '新会话默认模型' })
  await modelPicker.press('ArrowDown')
  await expect(modelPicker).toHaveAttribute('aria-expanded', 'true')
  await page.locator('.ant-select-dropdown:visible .ant-select-item-option-content').getByText('自动选择（首个可用模型）', { exact: true }).click()
  await save.click()
  await expect(page.getByText('新会话默认模型已保存')).toBeVisible()
  expect(await page.evaluate(() => window.__e2eCalls.filter(call => /^Save/.test(call.method)))).toEqual([
    { method: 'SaveDefaultSessionModel', args: [{ modelId: '', reasoning: '' }] },
  ])
  expect(errors).toEqual([])
})
