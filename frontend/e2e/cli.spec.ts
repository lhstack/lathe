import { expect, test, type Page } from '@playwright/test'
import type { ProviderView } from '../src/api/backend'

async function open(page: Page, web = false) {
  await page.setViewportSize({ width: 1350, height: 940 })
  await page.goto('/e2e/app.html?fourTurns=short' + (web ? '&transport=web' : ''))
  await expect(page.locator('.msg-assistant').first()).toBeVisible()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const state = [
      { protocol: 'codex-cli', installed: '0.9.0', latest: '0.10.0', update: true, missing: false },
      { protocol: 'claude-cli', installed: '', latest: '2.0.0', update: false, missing: true },
    ]
    const managers = [
      { name: 'npm', installed: '10.0.0', missing: false, latest: '10.1.0', update: true },
      { name: 'pnpm', installed: '9.1.0', missing: false, latest: '9.1.0', update: false },
      { name: 'bun', installed: '', missing: true, latest: '1.2.0', update: false },
    ]
    const snapshot = () => ({ shell: 'Bash', checkedAt: 0, clients: state.map(s => ({ ...s })), managers: managers.map(m => ({
      ...m, ...(m.missing || m.update ? { installer: 'npm', command: `npm install -g ${m.name}@latest` } : {}),
    })) })
    api.CLIStatus = async () => snapshot()
    let job: Record<string, unknown> = { id: '', phase: '' }
    api.CLIInstallStatus = async () => job
    api.StartCLIInstall = async (target, installer, action, privateDir) => {
      const row = managers.find(m => m.name === target) ?? state.find(s => s.protocol === target)!
      row.installed = row.latest
      row.update = row.missing = false
      job = { target, installer, action, privateDir, id: `job-${target}`, phase: 'succeeded' }
      return { ...job, phase: 'running' }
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
  await expect(card.getByText('未安装', { exact: true })).toBeVisible()
  await card.getByRole('button', { name: '检查版本' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'CLIStatus').some(c => c.args[0]))).toBe(true)
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'StartCLIInstall'))).toBe(false)
  await card.locator('.ant-select').click()
  await page.locator('.ant-select-item-option-content').filter({ hasText: /^pnpm · 9.1.0$/ }).click()
  for (const name of [/更\s*新/, /安\s*装$/]) {
    await card.getByRole('button', { name }).filter({ hasNotText: '已安装' }).click()
    await page.getByRole('dialog').getByRole('button', { name }).click()
    await expect(page.getByRole('dialog')).toBeHidden()
  }
  await expect(card.getByText('已安装', { exact: true })).toHaveCount(2)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StartCLIInstall').map(c => c.args))).toEqual([
    ['codex-cli', 'pnpm', 'update', false], ['claude-cli', 'pnpm', 'install', false],
  ])
  expect(await card.evaluate(el => el.scrollWidth <= el.clientWidth + 1)).toBe(true)
})

test('daily check refreshes an open settings page without another registry check or install', async ({ page }) => {
  await open(page)
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await expect(card.getByText('最新 0.10.0')).toBeVisible()
  await page.evaluate(() => {
    window.__e2eHandlers.CLIStatus = async () => ({ shell: 'sh', managers: [{ name: 'npm', installed: '10.0.0' }], clients: [
      { protocol: 'codex-cli', installed: '0.9.0', latest: '0.11.0', update: true },
      { protocol: 'claude-cli', installed: '2.0.0', latest: '2.1.0', update: true },
    ] })
    window.__e2eEmit('cli:checked', null)
  })
  await expect(card.getByText('最新 0.11.0')).toBeVisible()
  await expect(card.getByRole('button', { name: /更\s*新/ })).toHaveCount(2)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c =>
    c.method === 'StartCLIInstall' || (c.method === 'CLIStatus' && c.args[0]),
  ))).toEqual([])
})

test('Web confirms a server manager install separately from CLI installation and exposes CLI providers', async ({ page }) => {
  await open(page, true)
  await page.getByRole('button', { name: '设置', exact: true }).click()
  await expect(page.getByText('新建会话的默认模型', { exact: true })).toBeVisible()
  const card = page.getByRole('region', { name: '服务器 CLI 客户端' })
  await expect(card.getByText(/服务器上 Lathe 运行账号/)).toBeVisible()
  await card.locator('.ant-select').click()
  const missing = page.locator('.ant-select-item-option-content span').filter({ hasText: 'bun · 未安装' })
  await expect(missing).toHaveCSS('color', await missing.evaluate(el => {
    const node = document.createElement('span')
    node.style.color = 'var(--text-muted)'
    el.appendChild(node)
    const color = getComputedStyle(node).color
    node.remove()
    return color
  }))
  await missing.click()
  const install = card.getByRole('button', { name: '安装 bun' })
  await expect(card.getByRole('button', { name: /^安\s*装$/ })).toBeDisabled()
  await install.click()
  const confirm = page.getByRole('dialog')
  await expect(confirm.getByText(/更改发生在服务器上/)).toBeVisible()
  await expect(confirm.getByText('npm install -g bun@latest')).toBeVisible()
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  await expect(confirm).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StartCLIInstall'))).toEqual([])
  await install.click()
  await confirm.getByRole('button', { name: /安\s*装/ }).click()
  await expect(card.getByText('bun · 1.2.0')).toBeVisible()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StartCLIInstall').map(c => c.args))).toEqual([['bun', 'npm', 'install', false]])
  await card.getByRole('button', { name: /^安\s*装$/ }).click()
  await expect(confirm.getByText(/使用 bun 全局安装/)).toBeVisible()
  await confirm.getByRole('button', { name: /安\s*装/ }).click()
  await expect(confirm).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StartCLIInstall').map(c => c.args))).toEqual([['bun', 'npm', 'install', false], ['claude-cli', 'bun', 'install', false]])
  await protocolForm(page)
  await expect(page.getByRole('option', { name: 'Google Gemini' })).toBeVisible()
  await expect(page.getByRole('option', { name: /Codex CLI|Claude Code/ })).toHaveCount(2)
  await page.getByRole('option', { name: 'Codex CLI' }).click()
  await expect(page.getByText(/授权保存在服务器/)).toBeVisible()
  await expect(page.getByRole('radio', { name: '跟随服务器 Codex 登录' })).toBeChecked()
})

test('manager updates are explicit and a failed shell probe invalidates stale installation actions', async ({ page }) => {
  await open(page)
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  await card.getByRole('button', { name: '更新 npm' }).click()
  await page.getByRole('dialog').getByRole('button', { name: /更\s*新/ }).click()
  await expect(card.getByText('npm · 10.1.0')).toBeVisible()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StartCLIInstall').map(c => c.args))).toEqual([['npm', 'npm', 'update', false]])
  await page.evaluate(() => {
    window.__e2eHandlers.CLIStatus = async () => { throw new Error('命令 Shell 环境检测失败') }
    window.dispatchEvent(new Event('focus'))
  })
  await expect(card.getByRole('alert')).toContainText('命令 Shell 环境检测失败')
  await expect(card.getByRole('button', { name: /安\s*装/ })).toHaveCount(0)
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
      api.ListCodexModels = async () => ['gpt-6-astra', 'gpt-6.3-astra', 'gpt-6.3-astra']
      api.SyncModels = async () => []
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
    const fetch = row.getByRole('button', { name: '获取远端模型' })
    expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'ListCodexModels'))).toBe(false)
    if (protocol === 'codex-cli') {
      await fetch.click()
      await expect(dialog.getByText('gpt-6.3-astra')).toHaveCount(1)
      await dialog.getByText('gpt-6-astra', { exact: true }).click()
      await dialog.getByRole('button', { name: '导入 1 个' }).click()
      await expect(dialog).toBeHidden()
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['ListCodexModels', 'SyncModels'].includes(c.method)).map(c => c.args))).toEqual([
        ['cli-provider'], ['cli-provider', ['gpt-6.3-astra']],
      ])
    } else {
      await expect(fetch).toHaveCount(0)
    }
    await row.getByRole('button', { name: '添加模型', exact: true }).click()
    await expect(dialog.getByText('输入模态')).toHaveCount(protocol === 'codex-cli' ? 0 : 1)
    await expect(dialog.getByText(/重复发送/)).toHaveCount(protocol === 'codex-cli' ? 0 : 1)
    await expect(dialog.getByRole('checkbox', { name: /图片/ })).toHaveCount(protocol === 'codex-cli' ? 0 : 1)
    await expect(dialog.getByRole('checkbox', { name: /视频/ })).toHaveCount(0)
    await expect(dialog.getByRole('checkbox', { name: /音频/ })).toHaveCount(0)
    const output = dialog.getByRole('spinbutton', { name: '最大输出 tokens' })
    await expect(output).toBeDisabled()
    await expect(output).toHaveValue('')
    await expect(dialog).toContainText('输出预算由客户端管理')
  })
}

for (const source of ['official', 'key', 'local'] as const) {
  test(`Codex ${source}: only native tools are displayed and editing preserves stored modalities`, async ({ page }) => {
    await open(page, source === 'key')
    await page.evaluate(async cliAuth => {
      const api = window.__e2eHandlers
      const [base] = await api.ListProviders() as ProviderView[]
      const model = {
        ...base.models![0], name: 'gpt-6.3-astra', capabilities: 'text,image,audio,web_search',
        supportedNativeTools: ['web_search'],
      }
      api.ListProviders = async () => [{
        ...base, protocol: 'codex-cli', responses: { cliAuth }, models: [model],
        baseURL: cliAuth === 'key' ? base.baseURL : '', hasAPIKey: cliAuth === 'key',
      }]
      api.NativeToolRules = async () => [{ protocol: 'codex-cli', models: ['gpt-5.4'], tools: ['web_search'] }]
      api.UpdateModel = async (_id, _label, _context, _output, _reasoning, capabilities) => {
        model.capabilities = (capabilities as string[]).join(',')
      }
    }, source)
    await page.getByRole('button', { name: '供应商', exact: true }).click()
    const row = page.locator('.model-row').filter({ hasText: 'gpt-6.3-astra' })
    const caps = row.locator('.model-caps')
    await expect(caps).toContainText('联网搜索')
    await expect(caps).not.toContainText(/文本|图片|音频|模态/)
    await expect(caps).not.toHaveAttribute('title', /read_img|read_audio/)
    const dialog = page.getByRole('dialog')
    await row.getByRole('button', { name: '模型详情' }).click()
    await expect(dialog).toContainText('联网搜索')
    await expect(dialog).not.toContainText(/文本|图片|音频/)
    await dialog.getByRole('button', { name: /^关\s*闭$/ }).last().click()
    await expect(dialog).toBeHidden()

    await row.getByRole('button', { name: '编辑模型' }).click()
    const search = dialog.getByRole('checkbox', { name: /联网搜索/ })
    await expect(search).toBeChecked()
    await expect(dialog.getByRole('checkbox')).toHaveCount(1)
    await expect(dialog).not.toContainText(/输入模态|read_img|read_audio|重复发送/)
    await search.uncheck()
    await dialog.getByRole('button', { name: /^保\s*存$/ }).click()
    await expect(dialog).toBeHidden()
    await expect(caps).toContainText('未启用')
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateModel')?.args[5]))
      .toEqual(['text', 'image', 'audio'])

    await page.getByRole('button', { name: '添加模型', exact: true }).click()
    await dialog.getByRole('textbox', { name: '模型 ID', exact: true }).fill('gpt-5.4')
    await expect(dialog.getByRole('checkbox')).toHaveCount(1)
    await expect(dialog).not.toContainText(/输入模态|read_img|read_audio|重复发送/)
    await search.check()
    await dialog.getByRole('button', { name: /^添\s*加$/ }).click()
    await expect(dialog).toBeHidden()
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'CreateModel')?.args[5]))
      .toEqual(['text', 'web_search'])
  })
}

test('missing npm requires a separate Node.js confirmation or manual setup', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const original = api.CLIStatus
    api.CLIStatus = async () => ({
      ...await original(false) as object,
      managers: [
        { name: 'npm', installed: '', missing: true, installer: 'brew', command: 'brew install node' },
        { name: 'pnpm', installed: '', missing: true, hint: '请先选择 npm 并完成安装或修复。' },
        { name: 'bun', installed: '', missing: false, problem: '版本检测异常' },
      ],
    })
  })
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.getByRole('region', { name: '本机 CLI 客户端' })
  const node = card.getByRole('button', { name: '安装 npm（含 Node.js）' })
  await node.click()
  const confirm = page.getByRole('dialog')
  await expect(confirm.getByText('brew install node')).toBeVisible()
  await expect(confirm.getByText(/不会同时安装 CLI/)).toBeVisible()
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  await expect(confirm).toBeHidden()
  await card.locator('.ant-select').click()
  await page.locator('.ant-select-item-option-content').filter({ hasText: 'pnpm · 未安装' }).click()
  await expect(card.getByText(/请先选择 npm/)).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 pnpm' })).toHaveCount(0)
  await card.locator('.ant-select').click()
  await page.locator('.ant-select-item-option-content').filter({ hasText: 'bun · 检测异常' }).click()
  await expect(card.getByText(/bun 检测异常：版本检测异常/)).toBeVisible()
  await expect(card.getByRole('button', { name: '安装 bun' })).toHaveCount(0)
  await expect(card.getByRole('button', { name: /^安\s*装$/ })).toBeDisabled()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StartCLIInstall'))).toEqual([])
})

test('Codex official: authorize, add, renew and save a provider-specific choice', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const initial = api.ListProviders
    const accounts: { id: string; email: string; plan: string; workspace: string }[] = []
    const rows: { id: string; name: unknown; protocol: unknown; models: unknown[]; responses: unknown; baseURL: string }[] = []
    let login = 0
    api.ListCodexAccounts = async () => [...accounts]
    api.CheckCodexAccount = async id => ({ loggedIn: !!id, account: accounts.find(a => a.id === id) ?? {} })
    api.StartCodexLogin = async () => ({ id: String(++login), url: 'https://auth.openai.com/oauth/authorize?fixture=1' })
    api.OpenExternalURL = async () => undefined
    api.CodexLoginStatus = async id => {
      if (id === '3') return { state: 'failed', problem: '原账号未更改' }
      const account = { id: `account-${id}`, email: `${id}***@example.test`, plan: 'plus', workspace: 'demo' }
      accounts.push(account)
      return { state: 'succeeded', account }
    }
    api.ListProviders = async () => [...await initial() as object[], ...rows]
    api.CreateProviderWithOptions = async (name, _url, _key, _model, protocol, responses) => {
      rows.push({ id: 'codex-provider', name, protocol, models: [], responses, baseURL: '' })
      return rows[0]
    }
    api.UpdateProviderWithOptions = async (_id, _name, _url, _key, _protocol, options) => { rows[0].responses = options }
  })
  const dialog = await protocolForm(page)
  await page.getByRole('option', { name: 'Codex CLI', exact: true }).click()
  await dialog.getByPlaceholder(/^名称/).fill('account-fixture')
  await dialog.getByRole('button', { name: /^授\s*权$/ }).click()
  const first = dialog.getByRole('radio', { name: /1\*\*\*@example.test/ })
  const second = dialog.getByRole('radio', { name: /2\*\*\*@example.test/ })
  await expect(first).toBeChecked()
  await dialog.getByRole('button', { name: '新增授权' }).click()
  await expect(second).toBeChecked()
  await expect(first).not.toBeChecked()
  await dialog.getByRole('button', { name: '重新授权' }).click()
  await expect(dialog.getByRole('alert')).toHaveText('原账号未更改')
  await expect(second).toBeChecked()
  await first.check()
  await dialog.getByRole('button', { name: /创\s*建/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StartCodexLogin').map(c => c.args))).toEqual([['', false], ['', false], ['account-2', true]])
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'OpenExternalURL'))).toHaveLength(3)
  expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'CreateProviderWithOptions')?.args[5])).toMatchObject({ cliAuth: 'official', codexAccountId: 'account-1' })
  const row = page.locator('.provider-row').filter({ hasText: 'account-fixture' })
  await row.getByRole('button', { name: '编辑供应商' }).click()
  await expect(first).toBeChecked()
  await second.check()
  await dialog.getByRole('button', { name: /保\s*存/ }).click()
  await expect(dialog).toBeHidden()
  expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'UpdateProviderWithOptions')?.args[5])).toMatchObject({ cliAuth: 'official', codexAccountId: 'account-2' })
})

test('Codex Web: device flow cancels on demand or leaving official login', async ({ page }) => {
  await open(page, true)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    let login = 0
    api.StartCodexLogin = async () => ({ id: `task-${++login}`, url: 'https://auth.openai.com/codex/device', userCode: 'TEST-CODE' })
    api.CodexLoginStatus = async () => ({ state: 'pending' })
    api.CancelCodexLogin = async () => undefined
  })
  const dialog = await protocolForm(page)
  await page.getByRole('option', { name: 'Codex CLI', exact: true }).click()
  await page.setViewportSize({ width: 390, height: 844 })
  const panel = dialog.getByRole('region', { name: 'Codex 官方账号' })
  const start = panel.getByRole('button', { name: /^授\s*权$/ })
  await start.click()
  await expect(panel.getByText('TEST-CODE')).toBeVisible()
  await expect(panel.getByRole('link', { name: '打开官方授权页' })).toHaveAttribute('href', 'https://auth.openai.com/codex/device')
  expect(await panel.evaluate(el => el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().right <= window.innerWidth)).toBe(true)
  await dialog.getByRole('button', { name: /创\s*建/ }).click()
  await expect(page.getByText('请先完成或取消 Codex 授权')).toBeVisible()
  await panel.getByRole('button', { name: '取消授权' }).click()
  await expect(start).toBeEnabled()
  await start.click()
  await expect(panel.getByText('TEST-CODE')).toBeVisible()
  await dialog.getByText('API Key', { exact: true }).click()
  await expect(panel).toBeHidden()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'CancelCodexLogin').map(c => c.args))).toEqual([['task-1'], ['task-2']])
  expect(await page.evaluate(() => window.__e2eCalls.some(c => ['OpenExternalURL', 'CreateProviderWithOptions'].includes(c.method)))).toBe(false)
})

for (const web of [false, true]) {
  test(`${web ? 'Web' : 'desktop'}: pnpm opt-in, close, restore, cancel, then retry`, async ({ page }) => {
    await open(page, web)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      let job: Record<string, unknown> = { id: '', phase: '' }
      let n = 0
      api.CLIStatus = async () => ({ shell: 'zsh', checkedAt: 0, managers: [
        { name: 'npm', installed: '10.0.0' },
        { name: 'pnpm', installed: '10.26.2', pnpmDir: 'missing' },
      ], clients: [{ protocol: 'codex-cli', installed: '', missing: true }] })
      api.CLIInstallStatus = async () => ({ ...job })
      api.StartCLIInstall = async (target, installer, action, privateDir) => {
        job = { target, installer, action, privateDir, id: `install-${++n}`, phase: 'running' }
        return { ...job }
      }
      api.CancelCLIInstall = async id => {
        if (id !== job.id) throw new Error('wrong job')
        job.phase = 'cancelling'
        await new Promise(resolve => { api.FinishCancellation = async () => resolve(null) })
        job.phase = 'cancelled'
        return { ...job }
      }
    })
    const settings = page.getByRole('button', { name: '设置', exact: true })
    await settings.click()
    const card = page.getByRole('region', { name: /CLI 客户端/ })
    const dialog = page.getByRole('dialog')
    const install = card.getByRole('button', { name: /^安\s*装$/ })
    const selectPNPM = async () => {
      await card.locator('.ant-select').click()
      await page.locator('.ant-select-item-option-content').filter({ hasText: /^pnpm · 10.26.2$/ }).click()
    }
    await selectPNPM()
    await install.click()
    const approve = dialog.getByRole('button', { name: /^安\s*装$/ })
    await expect(approve).toBeDisabled()
    await dialog.getByRole('checkbox', { name: /使用 Lathe 专用目录/ }).check()
    await approve.click()
    await dialog.getByRole('button', { name: /^关\s*闭$/ }).click()
    await expect(dialog).toBeHidden()
    await expect(install).toBeDisabled()
    await expect(card.getByRole('button', { name: '检查版本' })).toBeDisabled()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'CancelCLIInstall'))).toEqual([])
    await page.getByRole('button', { name: '供应商', exact: true }).click()
    await settings.click()
    await card.getByRole('button', { name: '查看进度' }).click()
    await dialog.getByRole('button', { name: '取消安装' }).click()
    await expect(dialog.getByText(/正在取消/)).toBeVisible()
    await expect(dialog.getByRole('button', { name: /取消安装/ })).toBeDisabled()
    await page.evaluate(() => window.__e2eHandlers.FinishCancellation())
    await expect(dialog).toBeHidden()
    await expect(install).toBeEnabled()
    await selectPNPM()
    await install.click()
    await expect(approve).toBeDisabled()
    await dialog.getByRole('checkbox', { name: /使用 Lathe 专用目录/ }).check()
    await approve.click()
    await expect(dialog.getByText(/正在执行/)).toBeVisible()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['StartCLIInstall', 'CancelCLIInstall'].includes(c.method)).map(c => c.args))).toEqual([
      ['codex-cli', 'pnpm', 'install', true], ['install-1'], ['codex-cli', 'pnpm', 'install', true],
    ])
  })
}
