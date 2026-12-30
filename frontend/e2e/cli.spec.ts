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

async function selectTool(page: Page, option: string) {
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await card.locator('.ant-select').click()
  await page.getByRole('option', { name: option, exact: true }).click()
  await expect(card.locator('.cli-tool-option')).toHaveText(option)
}

test('desktop shows versions, checks only, and installs explicitly via selected manager', async ({ page }) => {
  await open(page)
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.getByText('0.9.0', { exact: true })).toBeVisible()
  await expect(card.getByText('未检测到')).toBeVisible()
  await card.getByRole('button', { name: '检查更新' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'CLIStatus').some(c => c.args[0]))).toBe(true)
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'InstallCLI'))).toBe(false)
  await expect(card.locator('.cli-tool-option')).toHaveText('npm 10.1.0')
  await expect(card.locator('.cli-tool-picker button')).toHaveCount(0)
  await card.locator('.ant-select').click()
  await expect(page.getByRole('option')).toHaveText(['npm 10.1.0', 'pnpm 10.0.0', 'Bun 1.2.0'])
  await page.getByRole('option', { name: 'pnpm 10.0.0' }).click()
  for (const [name, confirm] of [['更新 Codex CLI', /^更\s*新$/], ['安装 Claude Code', /^安\s*装$/]] as const) {
    await card.getByRole('button', { name }).click()
    await page.getByRole('dialog').getByRole('button', { name: confirm }).click()
    await expect(page.getByRole('dialog')).toBeHidden()
  }
  await expect(card.getByText('已安装', { exact: true })).toHaveCount(2)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'InstallCLI').map(c => c.args))).toEqual([
    ['codex-cli', 'pnpm', 'update', 'bash'], ['claude-cli', 'pnpm', 'install', 'bash'],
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
  await expect(card.getByRole('button', { name: /^更新 (Codex CLI|Claude Code)$/ })).toHaveCount(2)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c =>
    c.method === 'InstallCLI' || c.method === 'RefreshCLILocal' || (c.method === 'CLIStatus' && c.args[0]),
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
  await expect(page.getByRole('button', { name: '使用 ChatGPT 授权' })).toHaveCount(0)
  expect(await page.evaluate(() => window.__e2eCalls.some(c => ['InstallCLI', 'CLIStatus', 'CLIToolchain', 'InstallCLITool', 'RefreshCLILocal', 'ListCLIModels', 'CodexAudioSupported', 'LoginCodex', 'CancelCodexLogin'].includes(c.method)))).toBe(false)
})

test('Codex official login is explicit, cancellable and independent from provider persistence', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const pending = new Map<unknown, (error: Error) => void>()
    api.LoginCodex = id => new Promise<void>((resolve, reject) => {
      pending.set(id, reject)
      window.addEventListener('login-done', () => resolve(), { once: true })
    })
    api.CancelCodexLogin = async id => { pending.get(id)?.(new Error('已停止等待 ChatGPT 授权')) }
  })
  const dialog = await protocolForm(page)
  await page.getByRole('option', { name: 'Codex CLI', exact: true }).click()
  const login = dialog.getByRole('button', { name: '使用 ChatGPT 授权' })
  const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => ['LoginCodex', 'CancelCodexLogin'].includes(c.method)))
  await expect(login).toBeVisible()
  expect(await calls()).toHaveLength(0)
  await login.click()
  await expect(login).toBeDisabled()
  await expect(dialog.getByText('请在系统浏览器中完成授权')).toBeVisible()
  await dialog.getByRole('button', { name: '取消授权' }).click()
  await expect(login).toBeEnabled()
  await expect(page.getByText(/ChatGPT 授权失败/)).toHaveCount(0)
  await login.click()
  await dialog.getByText('API Key', { exact: true }).click()
  await expect(login).toHaveCount(0)
  await expect.poll(calls).toHaveLength(4)
  const seen = await calls()
  expect(seen.map(c => c.method)).toEqual(['LoginCodex', 'CancelCodexLogin', 'LoginCodex', 'CancelCodexLogin'])
  expect(seen[1].args).toEqual(seen[0].args)
  expect(seen[3].args).toEqual(seen[2].args)
  expect(seen[0].args).not.toEqual(seen[2].args)
  await dialog.getByText('官方登录', { exact: true }).click()
  await login.click()
  await expect.poll(calls).toHaveLength(5)
  await page.evaluate(() => window.dispatchEvent(new Event('login-done')))
  await expect(dialog.getByText('已确认 Codex 登录，供应商尚未保存')).toBeVisible()
  await login.click()
  await dialog.getByRole('button', { name: /^取\s*消$/ }).click()
  await expect.poll(calls).toHaveLength(7)
  expect(await page.evaluate(() => window.__e2eCalls.some(c => /^(CreateProvider|UpdateProvider|TestProvider|ListCLIModels)/.test(c.method)))).toBe(false)
})

test('editing a Codex provider can retry official login without changing the saved provider', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    api.ListProviders = async () => [{ id: 'p1', name: 'Official', protocol: 'codex-cli', baseURL: '', responses: { cliAuth: 'official' }, models: [] }]
    let first = true
    api.LoginCodex = async () => {
      if (first) { first = false; throw new Error('等待 ChatGPT 授权超时，请重试') }
    }
  })
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  await page.getByRole('button', { name: '编辑供应商', exact: true }).click()
  const dialog = page.getByRole('dialog')
  const login = dialog.getByRole('button', { name: '使用 ChatGPT 授权' })
  await login.click()
  await expect(page.getByText(/等待 ChatGPT 授权超时/)).toBeVisible()
  await login.click()
  await expect(dialog.getByText('已确认 Codex 登录，供应商尚未保存')).toBeVisible()
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method.startsWith('UpdateProvider')))).toBe(false)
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
    await expect(dialog.getByRole('button', { name: '使用 ChatGPT 授权' })).toHaveCount(protocol === 'codex-cli' ? 1 : 0)
    await dialog.getByText('API Key', { exact: true }).click()
    await expect(dialog.getByRole('button', { name: '使用 ChatGPT 授权' })).toHaveCount(0)
    await dialog.getByPlaceholder(/^Base URL/).fill('https://example.org')
    await dialog.getByPlaceholder('API Key').fill('unused-synthetic-key')
    await dialog.getByText('本地配置', { exact: true }).click()
    if (protocol === 'codex-cli') await expect(dialog.getByText(/experimental_bearer_token/)).toBeVisible()
    await expect(dialog.getByPlaceholder('API Key')).toHaveCount(0)
    await dialog.getByRole('button', { name: /创\s*建/ }).click()
    await expect(dialog).toBeHidden()
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'CreateProviderWithOptions')?.args)).toEqual([
      'fixture', '', '', '', protocol, expect.objectContaining({ cliAuth: 'local' }),
    ])
    const row = page.locator('.provider-row').filter({ hasText: 'fixture' })
    await row.getByRole('button', { name: '检查客户端' }).click()
    await expect(page.getByText(/已检查本机客户端/)).toBeVisible()
    expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'ListCLIModels'))).toBe(false)
    await expect(row.getByRole('button', { name: '获取模型列表' })).toBeVisible()
    await row.getByRole('button', { name: /手动添加$/ }).click()
    await expect(dialog.getByText(/重复发送/)).toBeVisible()
    await expect(dialog.getByRole('checkbox', { name: /音频|视频/ })).toHaveCount(0)
    await expect(dialog.getByRole('spinbutton').last()).toBeDisabled()
    if (protocol === 'codex-cli') {
      await page.evaluate(() => {
        window.__e2eHandlers.CodexAudioSupported = async (_, names) => (names as string[]).every(name => name === 'gpt-6.3-astra')
      })
      const search = dialog.getByRole('checkbox', { name: /联网搜索/ })
      await expect(search).not.toBeChecked()
      await search.check()
      await expect(dialog.getByText(/使用 Codex 原生搜索.*发送前停止/)).toBeVisible()
      const input = dialog.getByRole('textbox', { name: '模型 ID', exact: true })
      await input.fill('gpt-6.3-astra')
      await dialog.getByRole('checkbox', { name: /音频/ }).check()
      await input.fill('gpt-6.3-astra\ngpt-6.2-astra')
      await expect(dialog.getByRole('checkbox', { name: /音频|视频/ })).toHaveCount(0)
      await expect(search).toBeChecked()
      await input.fill('gpt-6.3-astra')
      await expect(dialog.getByRole('checkbox', { name: /音频/ })).toBeVisible()
      await expect(dialog.getByRole('checkbox', { name: /音频/ })).not.toBeChecked()
    } else {
      await expect(dialog.getByRole('checkbox', { name: /联网搜索/ })).toHaveCount(0)
    }
  })
}

test('Codex refresh updates existing model options without importing or changing saved declarations', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    let known = false
    api.ListProviders = async () => [{ id: 'p1', name: 'Codex fixture', protocol: 'codex-cli', responses: { cliAuth: 'official' },
      models: [{ id: 'a', name: 'gpt-6.3-astra', label: 'Astra', capabilities: 'text,image', contextWindow: 128000, maxOutputTokens: 0, reasoning: '',
        reasoningLevels: known ? ['low', 'medium', 'high', 'xhigh', 'max', 'persistent'] : ['high'], codexAudio: known, supportedNativeTools: ['web_search'] }] }]
    api.ListCLIModels = async () => { known = true; return ['gpt-6.3-astra'] }
    api.UpdateModel = async () => undefined
  })
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  await page.getByRole('button', { name: '获取模型列表' }).click()
  await expect(page.getByText(/全部已在本地/)).toBeVisible()
  expect(await page.evaluate(() => window.__e2eCalls.some(c => ['UpdateModel', 'SyncModels'].includes(c.method)))).toBe(false)
  await page.getByRole('button', { name: '编辑模型' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByRole('checkbox', { name: /视频|读取链接/ })).toHaveCount(0)
  const search = dialog.getByRole('checkbox', { name: /联网搜索/ })
  await expect(search).not.toBeChecked()
  const audio = dialog.getByRole('checkbox', { name: /音频/ })
  await expect(audio).not.toBeChecked()
  await audio.check()
  await search.check()
  await dialog.locator('.ant-select-selector').first().click()
  const levels = page.locator('.ant-select-dropdown:visible .ant-select-item-option-content')
  await expect(levels).toHaveText(['跟随默认', /^低 — /, /^中 — /, /^高 — /, /^超高 — /, /^最高 — /, /^持久化推理 — /])
  await levels.last().click()
  await dialog.getByRole('button', { name: /^保\s*存$/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args)).toEqual(['a', 'Astra', 128000, 0, 'persistent', ['text', 'image', 'audio', 'web_search']])
})

test('CLI candidates are read-only until confirmed; existing IDs are locked and search preserves selection', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const provider = { id: 'cli-catalog', name: 'catalog-fixture', protocol: 'codex-cli', baseURL: '', responses: { cliAuth: 'official' },
      models: [{ id: 'saved', name: 'existing', label: 'existing', capabilities: 'text', reasoningLevels: [] }] }
    api.ListProviders = async () => [provider]
    api.ListCLIModels = async () => ['existing', 'first', 'second', 'second', 'third']
    api.SyncModels = async (_, names) => {
      for (const name of names as string[]) provider.models.push({ id: name, name, label: name, capabilities: 'text', reasoningLevels: [] })
      return provider.models
    }
  })
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  const row = page.locator('.provider-row').filter({ hasText: 'catalog-fixture' })
  await expect(row.getByRole('button', { name: /catalog-fixture Codex CLI/ })).toHaveAttribute('aria-expanded', 'true')
  const list = row.getByRole('button', { name: '获取模型列表' })
  await list.click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByText(/共 4 个候选模型/)).toBeVisible()
  await expect(dialog.getByRole('checkbox', { name: /existing/ })).toBeDisabled()
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.some(c => ['TestProvider', 'SyncModels'].includes(c.method)))).toBe(false)
  await page.setViewportSize({ width: 375, height: 812 })
  await expect(list).toBeVisible()
  expect(await row.locator('.provider-model-add-actions').evaluate(el => el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= innerWidth)).toBe(true)
  await list.click()
  await dialog.getByPlaceholder('搜索远端模型').fill('sec')
  await dialog.getByRole('checkbox', { name: 'second' }).uncheck()
  await dialog.getByRole('button', { name: '导入 2 个' }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SyncModels').map(c => c.args))).toEqual([['cli-catalog', ['first', 'third']]])
  await expect(row.getByText('third', { exact: true }).first()).toBeVisible()
})

test('package manager falls back before confirmation and preserves a working standalone pnpm', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    window.__e2eHandlers.CLIToolchain = async () => ({ shellId: 'windows-pwsh', shell: 'PowerShell 7', tools: [
      { name: 'node', version: '', method: 'winget', plan: '使用 WinGet 安装 Node.js LTS' },
      { name: 'npm', version: '', problem: '请先安装 Node.js' },
      { name: 'pnpm', version: '12.1.0' }, { name: 'bun', version: '1.2.0' },
    ] })
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.getByRole('status')).toContainText('PowerShell 7 · 实际使用：pnpm（首选 npm 不可用，已回落）')
  await expect(card.locator('.cli-tool-option')).toHaveText('npm 未安装')
  await expect(card.getByText('请先安装 Node.js')).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 Node.js' })).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 pnpm' })).toHaveCount(0)
  await card.getByRole('button', { name: '更新 Codex CLI' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('使用 pnpm 全局更新')
  await dialog.getByRole('button', { name: /^更\s*新$/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('Install')).map(c => c.args))).toEqual([['codex-cli', 'pnpm', 'update', 'windows-pwsh']])
  await selectTool(page, 'pnpm 12.1.0')
  await expect(card.locator('.cli-tool-picker button')).toHaveCount(0)
  await selectTool(page, 'Bun 1.2.0')
  await expect(card.getByText('请先安装 Node.js')).toHaveCount(0)
  await expect(card.locator('.cli-tool-picker button')).toHaveCount(0)
  await expect(card.getByRole('status')).toContainText('实际使用：Bun')
  await expect(card.getByRole('status')).not.toContainText('回落')
  await card.getByRole('button', { name: '安装 Claude Code' }).click()
  await expect(dialog).toContainText('使用 Bun 全局安装')
  await dialog.getByRole('button', { name: /^安\s*装$/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'InstallCLI').at(-1)?.args)).toEqual(['claude-cli', 'bun', 'install', 'windows-pwsh'])
})

test('package manager setup needs confirmation, checks results and never retries another installer', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const chain = { shellId: 'cmd', shell: 'CMD', tools: [
      { name: 'node', version: '', method: 'winget', plan: '使用 WinGet 安装 Node.js LTS' },
      { name: 'npm', version: '', problem: '请先安装 Node.js' },
      { name: 'pnpm', version: '', problem: '请先安装 Node.js' },
      { name: 'bun', version: '', method: 'winget', plan: '使用 WinGet 独立安装 Bun' },
    ] }
    api.CLIToolchain = async () => chain
    api.InstallCLITool = async name => {
      if (name !== 'bun') throw new Error('WinGet 安装失败，未尝试其他方式')
      chain.tools[3].version = '1.2.9'
      return chain
    }
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  const dialog = page.getByRole('dialog')
  const installs = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('Install')).map(c => c.args))
  await expect(card.getByRole('status')).toContainText('没有可用的包管理器')
  await expect(card.getByRole('button', { name: '更新 Codex CLI' })).toBeDisabled()
  await expect(card.getByText('请先安装 Node.js')).toBeVisible()
  await selectTool(page, 'pnpm 未安装')
  await expect(card.getByText('请先安装 Node.js')).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 pnpm' })).toHaveCount(0)
  await expect(card.locator('.cli-tool-option')).toHaveText('pnpm 未安装')
  await expect(card.getByRole('button', { name: '安装 Bun' })).toHaveCount(0)
  const node = card.getByRole('button', { name: '安装 Node.js' })
  await node.click()
  await expect(dialog).toContainText('使用 WinGet 安装 Node.js LTS')
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await expect(dialog).toBeHidden()
  expect(await installs()).toEqual([])
  await node.click()
  await dialog.getByRole('button', { name: '确认安装' }).click()
  await expect(dialog).toBeHidden()
  await expect(page.getByText(/未尝试其他方式/)).toBeVisible()
  expect(await installs()).toEqual([['node', 'winget', 'cmd']])
  await selectTool(page, 'Bun 未安装')
  await expect(node).toHaveCount(0)
  await card.getByRole('button', { name: '安装 Bun' }).click()
  await expect(dialog).toContainText('使用 WinGet 独立安装 Bun')
  await dialog.getByRole('button', { name: '确认安装' }).click()
  await expect(dialog).toBeHidden()
  await expect(card.getByRole('status')).toContainText('实际使用：Bun')
  await expect(card.getByText('1.2.9')).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 Bun' })).toHaveCount(0)
  await expect(card.getByRole('button', { name: '更新 Codex CLI' })).toBeEnabled()
  expect(await installs()).toEqual([['node', 'winget', 'cmd'], ['bun', 'winget', 'cmd']])
  await page.setViewportSize({ width: 390, height: 844 })
  expect(await card.evaluate(el => el.scrollWidth <= el.clientWidth + 1)).toBe(true)
})

test('missing Node is an npm prerequisite, never a manager or a second automatic install', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    let ready = false
    let installed = false
    const chain = () => ({ shellId: 'cmd', shell: 'CMD', tools: [
      { name: 'node', version: installed ? '22.11.0' : '', ...(ready
        ? { method: 'winget', plan: '安装 Node.js LTS（含 npm）' }
        : { problem: 'WinGet 不可用，请手动安装后重新检测' }) },
      { name: 'npm', version: installed ? '10.9.0' : '', problem: installed ? '' : '请先安装 Node.js' },
    ] })
    api.CLIToolchain = async () => chain()
    api.RefreshCLILocal = async () => { ready = true }
    api.InstallCLITool = async () => { installed = true; return chain() }
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.getByText(/请先安装 Node.js.*WinGet 不可用/)).toBeVisible()
  await expect(card.locator('.cli-tool-picker button')).toHaveCount(0)
  await card.getByRole('button', { name: '重新检测' }).click()
  await card.getByRole('button', { name: '安装 Node.js' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('安装 Node.js LTS（含 npm）')
  await dialog.getByRole('button', { name: '确认安装' }).click()
  await expect(dialog).toBeHidden()
  await expect(card.locator('.cli-tool-option')).toHaveText('npm 10.9.0')
  await expect(card.locator('.cli-tool-picker button')).toHaveCount(0)
  await expect(card.getByRole('status')).toContainText('实际使用：npm')
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('Install')).map(c => c.args))).toEqual([['node', 'winget', 'cmd']])
})

test('local detection exposes npm repair and pnpm setup without triggering an install', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    api.CLIToolchain = async () => ({ shellId: 'bash', shell: 'Bash', tools: [
      { name: 'node', version: '22.0.0' },
      { name: 'npm', version: '', method: 'brew', plan: '重新安装 Node.js 以修复 npm' },
      { name: 'pnpm', version: '', method: 'brew', plan: '使用 Homebrew 安装 pnpm' },
      { name: 'bun', version: '1.0.0' },
    ] })
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  const reads = () => page.evaluate(() => window.__e2eCalls.filter(c => ['CLIStatus', 'CLIToolchain', 'RefreshCLILocal'].includes(c.method)).length)
  await expect(card.getByRole('button', { name: '修复 npm' })).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 pnpm' })).toHaveCount(0)
  const before = await reads()
  await selectTool(page, 'pnpm 未安装')
  await expect(card.getByRole('button', { name: '修复 npm' })).toHaveCount(0)
  await expect(card.getByRole('button', { name: '安装 pnpm' })).toBeVisible()
  await expect(card.getByRole('status')).toContainText('实际使用：Bun（首选 pnpm 不可用，已回落）')
  expect(await reads()).toBe(before)
  await card.getByRole('button', { name: '重新检测' }).click()
  await expect(card.getByRole('status')).toContainText('实际使用：Bun')
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'RefreshCLILocal'))).toHaveLength(1)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('Install') || (c.method === 'CLIStatus' && c.args[0])))).toEqual([])
})

test('settings and focus use cached state, local and registry checks have independent loading indicators', async ({ page }) => {
  await open(page)
  const settings = page.getByRole('button', { name: '设置', exact: true })
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  const local = card.getByRole('button', { name: '重新检测' })
  const online = card.getByRole('button', { name: '检查更新' })
  await settings.click()
  await expect(card.getByText('最新 0.10.0')).toBeVisible()
  const reads = () => page.evaluate(() => window.__e2eCalls.filter(c => ['CLIStatus', 'CLIToolchain', 'RefreshCLILocal'].includes(c.method)).length)
  const initial = await reads()
  await page.evaluate(() => window.dispatchEvent(new Event('focus')))
  expect(await reads()).toBe(initial)
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  await expect(card).toBeHidden()
  await settings.click()
  await expect(card.getByText('最新 0.10.0')).toBeVisible()
  await expect(online).not.toHaveClass(/ant-btn-loading/)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'RefreshCLILocal' || (c.method === 'CLIStatus' && c.args[0])))).toEqual([])
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const cached = api.CLIStatus
    const delay = () => new Promise<void>(resolve => window.addEventListener('fixture-release', () => resolve(), { once: true }))
    api.RefreshCLILocal = delay
    api.CLIStatus = async refresh => { if (refresh) await delay(); return cached(false) }
  })
  await page.setViewportSize({ width: 320, height: 844 })
  await local.click()
  await expect(local).toHaveClass(/ant-btn-loading/)
  await expect(online).toBeDisabled()
  await expect(card.getByRole('combobox', { name: 'CLI 包管理器' })).toBeDisabled()
  await expect(online).not.toHaveClass(/ant-btn-loading/)
  await page.evaluate(() => window.dispatchEvent(new Event('fixture-release')))
  await expect(online).toBeEnabled()
  const before = await reads()
  await online.click()
  await expect(online).toHaveClass(/ant-btn-loading/)
  await expect(local).toBeDisabled()
  await expect(local).not.toHaveClass(/ant-btn-loading/)
  await page.evaluate(() => window.dispatchEvent(new Event('fixture-release')))
  await expect(local).toBeEnabled()
  expect(await reads()).toBe(before + 1)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'RefreshCLILocal' || (c.method === 'CLIStatus' && c.args[0])).map(c => c.method))).toEqual(['RefreshCLILocal', 'CLIStatus'])
})

test('Bun setup confirms npm and unavailable installers have guidance but no action', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const chain = { shellId: 'windows-pwsh', shell: 'PowerShell 7', tools: [
      { name: 'node', version: '22.11.0' }, { name: 'npm', version: '10.9.0' },
      { name: 'bun', version: '', method: 'npm', plan: '使用 npm 全局安装 Bun（npm install -g bun）' },
    ] }
    api.CLIToolchain = async () => chain
    api.InstallCLITool = async () => { chain.tools[2].version = '1.4.0'; return chain }
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await selectTool(page, 'pnpm 状态未知')
  await expect(card.getByText('未获取到该工具的状态，请重新检测')).toBeVisible()
  await expect(card.locator('.cli-tool-picker button')).toHaveCount(0)
  await selectTool(page, 'Bun 未安装')
  await card.getByRole('button', { name: '安装 Bun' }).click()
  const confirm = page.getByRole('dialog')
  await expect(confirm).toContainText('npm install -g bun')
  await expect(confirm).toContainText('PowerShell 7')
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method.startsWith('Install')))).toBe(false)
  await confirm.getByRole('button', { name: '确认安装' }).click()
  await expect(card.getByText('1.4.0')).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 Bun' })).toHaveCount(0)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'InstallCLITool').map(c => c.args))).toEqual([['bun', 'npm', 'windows-pwsh']])
  await page.evaluate(() => {
    window.__e2eHandlers.CLIToolchain = async () => ({ shellId: 'cmd', shell: 'CMD', tools: [
      { name: 'bun', version: '', problem: 'WinGet 不可用，请手动安装' },
    ] })
  })
  await card.getByRole('button', { name: '重新检测' }).click()
  await expect(card.getByText(/WinGet 不可用/)).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 Bun' })).toHaveCount(0)
})

test('CLI actions fit wide and narrow settings cards and keep the installer beside the picker', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    window.__e2eHandlers.CLIToolchain = async () => ({ shellId: 'cmd', shell: 'CMD', tools: [
      { name: 'node', version: '', method: 'winget', plan: '使用 WinGet 安装 Node.js LTS' },
      { name: 'npm', version: '', problem: '请先安装 Node.js' },
      { name: 'pnpm', version: '12.1.0' }, { name: 'bun', version: '1.2.0' },
    ] })
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.locator('.cli-tool-option')).toHaveText('npm 未安装')
  const install = card.getByRole('button', { name: '安装 Node.js' })
  // 1100px 时双栏卡片较窄，960px 时切回单栏，反而能放下文字按钮。
  for (const [width, compact] of [[1680, false], [1100, true], [960, false], [375, true], [320, true]] as const) {
    await page.setViewportSize({ width, height: 900 })
    await expect(card.locator('.cli-action-label:visible')).toHaveCount(compact ? 0 : 5)
    const picker = await card.locator('.ant-select').boundingBox()
    const action = await install.boundingBox()
    expect(picker!.width).toBeGreaterThanOrEqual(128)
    expect(action!.x - picker!.x - picker!.width).toBeGreaterThanOrEqual(0)
    expect(action!.x - picker!.x - picker!.width).toBeLessThanOrEqual(8)
    expect(Math.abs(action!.y - picker!.y)).toBeLessThanOrEqual(2)
    expect(await card.evaluate(el => el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= window.innerWidth)).toBe(true)
    for (const name of ['安装 Node.js', '重新检测', '检查更新', '更新 Codex CLI', '安装 Claude Code']) {
      const button = card.getByRole('button', { name, exact: true })
      await expect(button.locator('svg')).toBeVisible()
      if (compact) {
        const box = await button.boundingBox()
        expect(box!.width).toBeGreaterThanOrEqual(36)
        expect(box!.height).toBeGreaterThanOrEqual(36)
        expect(box!.width).toBeLessThanOrEqual(44)
      }
    }
  }
  await install.hover()
  await expect(page.getByRole('tooltip', { name: '安装 Node.js' })).toBeVisible()
  await install.click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('使用 WinGet 安装 Node.js LTS')
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method.startsWith('Install')))).toBe(false)
  await card.locator('.ant-select').click()
  const menu = page.getByRole('listbox')
  await expect(menu.getByRole('option')).toHaveText(['npm 未安装', 'pnpm 12.1.0', 'Bun 1.2.0'])
  expect(await menu.evaluate(el => el.getBoundingClientRect().right <= window.innerWidth &&
    Array.from(el.querySelectorAll('.cli-tool-version')).every(version => version.scrollWidth <= version.clientWidth))).toBe(true)
  await menu.getByRole('option', { name: 'pnpm 12.1.0' }).click()
  await expect(install).toHaveCount(0)
})

test('saving settings refreshes local tools only after a change of effective shell', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const choices = [{ id: 'bash', label: 'Bash', available: true, isDefault: true }, { id: 'zsh', label: 'Zsh', available: true }]
    let effective = choices[0]
    let detected = effective
    const save = api.SaveSettings
    api.SaveSettings = async next => {
      effective = choices.find(item => item.id === (next as { commandShell: string }).commandShell) ?? choices[0]
      return save(next)
    }
    api.ShellCatalog = async () => ({ configuredId: effective.id, effective, choices, fallback: false })
    api.RefreshCLILocal = async () => { detected = effective }
    api.CLIToolchain = async () => ({ shellId: detected.id, shell: detected.label, tools: [] })
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.getByRole('status')).toContainText('生效 Shell：Bash')
  const section = page.locator('.settings-card').filter({ has: page.getByText('命令 shell', { exact: true }) })
  await section.locator('.ant-select').click()
  await page.locator('.ant-select-item-option-content').filter({ hasText: /^Zsh$/ }).click()
  await expect(card.getByRole('status')).toContainText('生效 Shell：Bash')
  const save = section.getByRole('button', { name: /保\s*存/ })
  await save.click()
  await expect(card.getByRole('status')).toContainText('生效 Shell：Zsh')
  await save.click()
  await expect(save).not.toHaveClass(/ant-btn-loading/)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'RefreshCLILocal' || (c.method === 'CLIStatus' && c.args[0])).map(c => c.method))).toEqual(['RefreshCLILocal'])
})

test('empty or failed CLI discovery never imports or falls back to checking another source', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    api.ListProviders = async () => [{ id: 'claude', name: 'Claude fixture', protocol: 'claude-cli', baseURL: '', responses: { cliAuth: 'official' }, models: [] }]
    api.ListCLIModels = async () => []
  })
  await page.getByRole('button', { name: '供应商', exact: true }).click()
  const list = page.getByRole('button', { name: '获取模型列表' })
  await list.click()
  await expect(page.getByText(/未返回任何模型/)).toBeVisible()
  await page.evaluate(() => {
    window.__e2eHandlers.ListCLIModels = async () => { throw new Error('模型目录格式或分页异常') }
  })
  await list.click()
  await expect(page.getByText(/模型目录格式或分页异常/)).toBeVisible()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await expect(page.getByRole('button', { name: /手动添加$/ })).toBeEnabled()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['TestProvider', 'SyncModels'].includes(c.method)))).toEqual([])
})
