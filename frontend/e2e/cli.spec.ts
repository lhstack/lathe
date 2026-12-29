import { expect, test, type Page } from '@playwright/test'

async function open(page: Page, web = false) {
  await page.setViewportSize({ width: 1350, height: 940 })
  await page.goto('/e2e/app.html?fourTurns=short' + (web ? '&transport=web' : ''))
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const state = [
      { protocol: 'codex-cli', installed: '0.9.0', latest: '0.10.0', update: true },
      { protocol: 'claude-cli', installed: '', latest: '2.0.0', update: false },
    ]
    api.CLIStatus = async () => state.map(s => ({ ...s }))
    api.InstallCLI = async protocol => {
      const s = state.find(row => row.protocol === protocol)!
      s.installed = s.latest
      s.update = false
      return state.map(s => ({ ...s }))
    }
  })
}

async function protocolForm(page: Page) {
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  await page.getByRole('button', { name: /新建供应商/ }).first().click()
  const dialog = page.getByRole('dialog')
  await dialog.locator('.ant-select').first().click()
  return dialog
}

test('desktop shows versions, checks only, and installs explicitly via selected manager', async ({ page }) => {
  await open(page)
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.getByText('0.9.0', { exact: true })).toBeVisible()
  await expect(card.getByText('未检测到')).toBeVisible()
  await card.getByRole('button', { name: '检查版本' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'CLIStatus').some(c => c.args[0]))).toBe(true)
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'InstallCLI'))).toBe(false)
  await card.locator('.ant-select').click()
  await page.locator('.ant-select-item-option-content').filter({ hasText: /^pnpm$/ }).click()
  for (const name of [/更\s*新/, /安\s*装$/]) {
    await card.getByRole('button', { name }).filter({ hasNotText: '已安装' }).click()
    await page.getByRole('dialog').getByRole('button', { name }).click()
    await expect(page.getByRole('dialog')).toBeHidden()
  }
  await expect(card.getByText('已安装', { exact: true })).toHaveCount(2)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'InstallCLI').map(c => c.args))).toEqual([
    ['codex-cli', 'pnpm', 'update'], ['claude-cli', 'pnpm', 'install'],
  ])
  expect(await card.evaluate(el => el.scrollWidth <= el.clientWidth + 1)).toBe(true)
})

test('daily check refreshes an open settings page without another registry check or install', async ({ page }) => {
  await open(page)
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.getByText('最新 0.10.0')).toBeVisible()
  await page.evaluate(() => {
    window.__e2eHandlers.CLIStatus = async () => [
      { protocol: 'codex-cli', installed: '0.9.0', latest: '0.11.0', update: true },
      { protocol: 'claude-cli', installed: '2.0.0', latest: '2.1.0', update: true },
    ]
    window.__e2eEmit('cli:checked', null)
  })
  await expect(card.getByText('最新 0.11.0')).toBeVisible()
  await expect(card.getByRole('button', { name: /更\s*新/ })).toHaveCount(2)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c =>
    c.method === 'InstallCLI' || (c.method === 'CLIStatus' && c.args[0]),
  ))).toEqual([])
})

test('Web has neither desktop settings nor selectable local clients', async ({ page }) => {
  await open(page, true)
  await page.getByRole('button', { name: '设置', exact: true }).click()
  await expect(page.getByText('新建会话的默认模型', { exact: true })).toBeVisible()
  await expect(page.getByText(/Codex CLI|Claude Code|本机 CLI 客户端/)).toHaveCount(0)
  await protocolForm(page)
  await expect(page.getByRole('option', { name: 'Google Gemini' })).toBeVisible()
  await expect(page.getByRole('option', { name: /Codex CLI|Claude Code/ })).toHaveCount(0)
  expect(await page.evaluate(() => window.__e2eCalls.some(c => ['InstallCLI', 'CLIStatus'].includes(c.method)))).toBe(false)
})

for (const [label, protocol] of [['Codex CLI', 'codex-cli'], ['Claude Code', 'claude-cli']]) {
  test(`${label}: switch sources, clear credentials and limit media`, async ({ page }) => {
    await open(page)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const original = api.ListProviders
      api.CreateProviderWithOptions = async (name, baseURL, _key, _model, protocol, responses) => {
        const provider = { name, id: 'cli-provider', baseURL, protocol, responses, models: [] }
        api.ListProviders = async () => [...await original() as object[], provider]
        return provider
      }
      api.TestProvider = async () => []
    })
    const dialog = await protocolForm(page)
    await page.getByRole('option', { name: label, exact: true }).click()
    await dialog.getByPlaceholder(/^名称/).fill('fixture')
    await expect(dialog.getByPlaceholder(/^Base URL/)).toHaveCount(0)
    await dialog.getByText('API Key', { exact: true }).click()
    await dialog.getByPlaceholder(/^Base URL/).fill('https://example.org')
    await dialog.getByPlaceholder('API Key').fill('unused-synthetic-key')
    await dialog.getByText('本地配置', { exact: true }).click()
    await expect(dialog.getByPlaceholder('API Key')).toHaveCount(0)
    await dialog.getByRole('button', { name: /创\s*建/ }).click()
    await expect(dialog).toBeHidden()
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'CreateProviderWithOptions')?.args)).toEqual([
      'fixture', '', '', '', protocol, expect.objectContaining({ cliAuth: 'local' }),
    ])
    const row = page.locator('.provider-row').filter({ hasText: 'fixture' })
    await row.getByRole('button', { name: '检查客户端' }).click()
    await expect(page.getByText(/已检查本机客户端/)).toBeVisible()
    await row.getByRole('button', { name: '添加模型', exact: true }).click()
    await expect(dialog.getByText(/重复发送/)).toBeVisible()
    await expect(dialog.getByRole('checkbox', { name: /音频|视频/ })).toHaveCount(0)
    await expect(dialog.getByRole('spinbutton').last()).toBeDisabled()
  })
}
