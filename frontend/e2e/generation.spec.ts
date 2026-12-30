import { expect, test, type Page } from '@playwright/test'
import { serveWebDownloads } from './downloads'
import type { GenerationModel, GenerationSelection, GenerationView } from '../src/api/backend'

async function open(page: Page, mobile: boolean, viewport = { width: mobile ? 360 : 1360, height: 850 }) {
  await page.setViewportSize(viewport)
  await page.goto(`/e2e/app.html?fourTurns=1&transport=${mobile ? 'web' : 'wails'}`)
  await expect(page.locator('.composer textarea')).toBeEditable()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const template: GenerationModel = {
      id: 'builtin:fixture', protocol: 'openai-images', providerId: '', name: 'test-image', label: '测试图像', kind: 'image',
      caps: { tools: ['generate_image', 'edit_image'], references: 16, count: 10, mask: true, sizes: ['1024x1024'],
        quality: ['high', 'low'], formats: ['png', 'jpeg', 'svg'], backgrounds: ['opaque', 'transparent'], ratios: null,
        resolutions: null, voices: null, speed: false, pitch: false, duration: 0, loop: false, influence: false, async: false, keyframes: false },
    }
    const presets = [template]
    const providers = [{ id: 'p', name: '示例网关', baseURL: 'https://fixture.invalid/v1', hasAPIKey: true, protocols: ['openai-images'], listAPIs: ['openai', 'gemini'] }]
    const models = [{ ...template, id: 'm', providerId: 'p' }]
    let global: GenerationSelection = { image: 'm' }
    let local: GenerationSelection = {}
    api.GenerationSettings = async () => ({ providers, models, presets, limits: [template], global, local, effective: global, issues: {} })
    api.SaveGenerationSelection = async (session, value) => {
      if (session) local = value as GenerationSelection
      else global = value as GenerationSelection
    }
    api.SaveGenerationModel = async arg => {
      const m = arg as GenerationModel
      const target = m.providerId ? models : presets
      const index = target.findIndex(item => item.id === m.id)
      if (index >= 0) target[index] = m
      else target.push({ ...m, id: `extra-${target.length}` })
    }
    api.SaveGenerationProvider = async (_id, name, baseURL) => providers.push({ id: 'p2', name: String(name), baseURL: String(baseURL), hasAPIKey: true, protocols: ['openai-images'], listAPIs: ['openai'] })
    api.DeleteGenerationPresets = async ids => {
      const keep = presets.filter(p => !(ids as string[]).includes(p.id))
      presets.splice(0, presets.length, ...keep)
    }
    api.RestoreGenerationPresets = async () => { presets.splice(0, presets.length, template, ...presets.filter(p => p.id !== template.id)) }
  })
}

async function nav(page: Page, name: string) {
  const button = page.getByRole('button', { name, exact: true })
  if (!(await button.isVisible())) await page.getByRole('button', { name: /更多$/ }).click()
  await button.click()
}
async function fits(page: Page, selector: string) {
  const elem = page.locator(selector).first()
  await expect(elem).toBeVisible()
  await expect.poll(() => elem.evaluate(el => {
    const box = el.getBoundingClientRect()
    return el.scrollWidth <= el.clientWidth + 1 && box.left >= -1 && box.right <= innerWidth + 1
  })).toBeTruthy()
}
async function saveDialog(page: Page) {
  const dialog = page.locator('.gen-modal')
  await dialog.getByRole('button', { name: /保\s*存/ }).click()
  await expect(dialog).not.toBeVisible()
}

for (const transport of ['web', 'wails']) {
  const mobile = transport === 'web'
  test(`${transport}: generation library and provider capabilities`, async ({ page }) => {
    await open(page, mobile)
    await nav(page, '模型能力库')
    await page.getByRole('tab', { name: '生成模型' }).click()
    await expect(page.locator('.gen-row')).toContainText('参考图 ≤ 16')
    await fits(page, '.gen-bar')
    await page.getByRole('button', { name: /复\s*制/ }).click()
    await page.getByLabel('生成模型 ID').fill('custom-image')
    await page.getByLabel('生成显示名').fill('自定义图像')
    await page.getByLabel('单次生成上限').fill('3')
    const generate = page.getByLabel('图片生成扩展参数')
    await generate.fill('[]')
    await expect(page.locator('.gen-modal [role=alert]')).toContainText('合法的 JSON 对象')
    await expect(page.locator('.gen-modal').getByRole('button', { name: /保\s*存/ })).toBeDisabled()
    await generate.fill('{"seed":123}')
    await page.getByLabel('图片编辑扩展参数').fill('{"watermark":false}')
    await fits(page, '.gen-modal .ant-modal-body')
    await saveDialog(page)
    await expect(page.locator('.gen-row').filter({ hasText: '自定义图像' })).toContainText('单次 ≤ 3 张')
    await nav(page, '供应商')
    await page.getByRole('tab', { name: '生成供应商' }).click()
    await page.getByRole('button', { name: '新建生成供应商' }).click()
    await page.getByLabel('生成供应商名称').fill('本机演示')
    await page.getByLabel('生成 API 根地址').fill('http://127.0.0.1:8765/v1')
    await saveDialog(page)
    const provider = page.locator('.gen-provider').filter({ hasText: '本机演示' })
    await expect(provider).toBeVisible()
    await provider.getByRole('button', { name: '手动添加' }).click()
    await page.locator('.gen-modal .ant-select-selector').first().click()
    await page.locator('.ant-select-item-option').filter({ hasText: '自定义图像' }).click()
    await expect(page.getByLabel('生成模型 ID')).toHaveValue('custom-image')
    await expect(generate).toHaveValue('{"seed":123}')
    await expect(page.getByLabel('图片编辑扩展参数')).toHaveValue('{"watermark":false}')
    await page.locator('.gen-modal').getByText('编辑图片', { exact: true }).click()
    await expect(page.getByLabel('编辑图片')).not.toBeChecked()
    await expect(page.getByLabel('参考图上限')).toHaveCount(0)
    await saveDialog(page)
    await expect(provider).toContainText('custom-image')
    await fits(page, '.gen-list')
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveGenerationModel').at(-1)?.args[0])).toMatchObject({
      providerId: 'p2', name: 'custom-image', caps: { generateExtra: '{"seed":123}', editExtra: '{"watermark":false}', references: 0, count: 3, mask: false, tools: ['generate_image'] },
    })
  })
  test(`${transport}: session can disable, select or inherit independently`, async ({ page }) => {
    await open(page, mobile)
    await page.getByRole('button', { name: mobile ? '打开会话状态面板' : '展开会话状态栏' }).click()
    const picker = page.getByRole('button', { name: '会话生成模型' })
    const row = page.locator('.gen-choice').first()
    await picker.click()
    await expect(row).toContainText('全局：示例网关 / 测试图像')
    await fits(page, '.gen-modal .ant-modal-body')
    await row.getByText('关闭', { exact: true }).click()
    await saveDialog(page)
    await picker.click()
    await row.getByText('开启', { exact: true }).click()
    await expect(page.getByRole('dialog').getByRole('button', { name: /保\s*存/ })).toBeDisabled()
    await row.locator('.ant-select-selector').click()
    await page.locator('.ant-select-item-option').filter({ hasText: '测试图像' }).click()
    await saveDialog(page)
    await picker.click()
    await row.getByText('继承全局', { exact: true }).click()
    await saveDialog(page)
    const calls = await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveGenerationSelection').map(c => c.args))
    expect(calls[0][0]).toBeTruthy()
    expect(calls.map(args => args[1])).toEqual([{ image: '' }, { image: 'm' }, {}])
  })
  test(`${transport}: global configuration and stale references`, async ({ page }) => {
    await open(page, mobile)
    await nav(page, '设置')
    const picker = page.getByRole('button', { name: '配置生成模型' })
    await picker.click()
    const image = page.locator('.gen-choice').first()
    await expect(image).toContainText('示例网关 / 测试图像')
    await image.getByText('关闭', { exact: true }).click()
    await saveDialog(page)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveGenerationSelection').at(-1)?.args)).toEqual(['', { image: '' }])
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      api.GenerationSettings = async () => ({ providers: [], models: [], presets: [], global: { image: 'deleted' }, effective: {}, local: {}, issues: {} })
    })
    await picker.click()
    await expect(image).toContainText('模型不可用')
    await expect(page.getByRole('dialog').getByRole('button', { name: /保\s*存/ })).toBeDisabled()
  })
}

test('generated results: show persisted image outside folded tools, validate paths and download via workspace', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 820 })
  await page.goto('/e2e/app.html?fourTurns=1&transport=web&generatedFixture=1')
  const card = page.locator('.gen-output')
  await expect(card).toHaveCount(1)
  await expect(card.getByRole('img', { name: '生成图片' })).toBeVisible()
  await expect(page.locator('.tool-group-head')).toHaveAttribute('aria-expanded', 'false')
  await fits(page, '.gen-output')
  const path = 'generated/01234567-aaaa-bbbb-cccc-0123456789ab-01.png'
  await serveWebDownloads(page, { workspace: { name: 'image.png', body: 'fixture' } })
  await Promise.all([page.waitForEvent('download'), card.getByRole('button', { name: /下\s*载/ }).click()])
  const calls = await page.evaluate(() => window.__e2eCalls.filter(c => ['ReadWorkspaceBinary', 'PrepareWebDownload'].includes(c.method)))
  expect(calls.filter(c => c.method === 'ReadWorkspaceBinary').every(c => c.args[1] === path)).toBeTruthy()
  expect(calls.find(c => c.method === 'PrepareWebDownload')?.args).toEqual([{ scope: 'workspace', sessionId: 'e2e-session', paths: [path] }])
})

for (const transport of ['wails', 'web']) {
  test(`历史生成图单击直接预览、共享缓存并跟随同名文件更新 (${transport})`, async ({ page }) => {
    await page.goto(`/e2e/app.html?fourTurns=1&transport=${transport}&generatedFixture=1`)
    const card = page.locator('.gen-output')
    const thumb = card.locator('img')
    const large = page.locator('.ant-image-preview-img')
    const reads = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ReadWorkspaceBinary').length)
    await expect(thumb).toHaveJSProperty('naturalWidth', 1)
    for (const trigger of [thumb, card.getByRole('button', { name: /预\s*览/ })]) {
      await trigger.click()
      await expect(large).toBeVisible()
      await expect(page.locator('.ant-modal')).toHaveCount(0)
      expect(await large.getAttribute('src')).toBe(await thumb.getAttribute('src'))
      await page.locator('.ant-image-preview-close').click()
      await expect(large).toBeHidden()
    }
    expect(await reads()).toBe(1)
    await thumb.click({ button: 'right' })
    await expect(page.getByText('复制图片', { exact: true })).toBeVisible()
    await page.keyboard.press('Escape')
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const canvas = document.createElement('canvas')
      canvas.width = 17
      api.WorkspacePathInfo = async () => ({ exists: true, size: 68, version: '2:68', isDir: false })
      api.ReadWorkspaceBinary = async (_, path) => ({ path, version: '2:68', dataUrl: canvas.toDataURL(), truncated: false, mimeType: 'image/png' })
    })
    await thumb.click()
    await expect(large).toHaveJSProperty('naturalWidth', 17)
    await expect(thumb).toHaveJSProperty('naturalWidth', 17)
    expect(await reads()).toBe(2)
  })
}

test('正文同图并发读取合并、失败后可重试', async ({ page }) => {
  await open(page, true)
  await page.evaluate(() => {
    let attempts = 0
    window.__e2eHandlers.ReadWorkspaceBinary = async (_, path) => {
      await new Promise(resolve => setTimeout(resolve, 50))
      if (++attempts === 1) throw new Error('fixture read error')
      return { path, mimeType: 'image/png', dataUrl: document.createElement('canvas').toDataURL(), truncated: false }
    }
    window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', replace: true, content: '![a](retry.png) ![b](retry.png)' })
  })
  const retry = page.getByRole('button', { name: /图片无法显示.*重试/ })
  await expect(retry).toHaveCount(2)
  await retry.first().click()
  await expect(page.locator('.md-media-image')).toHaveCount(1)
  await retry.click()
  await expect(page.locator('.md-media-image')).toHaveCount(2)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ReadWorkspaceBinary').length)).toBe(2)
})

test('同名工作区图和附件按来源与会话隔离，返回原会话复用', async ({ page }) => {
  await page.goto('/e2e/app.html?fourTurns=short&switchSessions&transport=web')
  await expect(page.locator('.msg-assistant')).toHaveCount(4)
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const image = (width: number) => {
      const canvas = document.createElement('canvas')
      canvas.width = width
      return canvas.toDataURL()
    }
    api.ReadWorkspaceBinary = async (id, path) => ({ path, mimeType: 'image/png', dataUrl: image(id === 'second-session' ? 22 : 11), truncated: false })
    api.ReadAttachment = async () => image(33)
    const list = api.ListMessagePage
    api.ListMessagePage = async (...args) => {
      const result = await list(...args) as { messages: { role: string; content: string; attachments?: unknown[] }[] }
      return { ...result, messages: result.messages.map((m, i, all) => i === all.length - 1 ? { ...m, content: '![同名](shared.png)' }
        : i === 0 ? { ...m, attachments: [{ id: 'a', name: 'shared.png', path: 'shared.png', mimeType: 'image/png', bytes: 68 }] } : m) }
    }
  })
  const rows = page.locator('.session-row-title')
  for (const [index, width] of [[1, 22], [0, 11], [1, 22]]) {
    await rows.nth(index).click()
    await expect(page.locator('.md-media-image')).toHaveJSProperty('naturalWidth', width)
    await expect(page.locator('img.msg-attachment')).toHaveJSProperty('naturalWidth', 33)
  }
  const counts = await page.evaluate(() => ['ReadWorkspaceBinary', 'ReadAttachment'].map(method => window.__e2eCalls.filter(c => c.method === method).length))
  expect(counts).toEqual([2, 2])
})

test('optional generation warning does not interrupt an active reply', async ({ page }) => {
  await open(page, false)
  await page.evaluate(() => {
    const active = { sessionId: 'e2e-session', userSeq: 9 }
    window.__e2eEmit('agent:user', { sessionId: active.sessionId, seq: 9, messageId: 'u9', content: '新问题' })
    window.__e2eEmit('agent:delta', { ...active, revision: 1, content: '开始' })
    window.__e2eEmit('generation:warning', { sessionId: active.sessionId, message: '生成模型已失效' })
    window.__e2eEmit('agent:delta', { ...active, revision: 2, content: '继续' })
  })
  await expect(page.locator('.ant-message')).toContainText('生成模型已失效')
  await expect(page.locator('.msg-assistant').last().locator('.md-body')).toHaveText('开始继续')
})

async function fitsDialog(page: Page) {
  await fits(page, '.gen-modal .ant-modal-body')
  await expect.poll(() => page.locator('.gen-modal .ant-modal-content').first().evaluate(el => {
    const box = el.getBoundingClientRect()
    return box.top >= -1 && box.bottom <= innerHeight + 1 && el.scrollWidth <= el.clientWidth + 1
  })).toBeTruthy()
}

for (const [width, height] of [[320, 568], [390, 844], [768, 440], [1360, 850]]) {
  test(`生成供应商：匹配、筛选与导入 ${width}x${height}`, async ({ page }) => {
    await open(page, width < 1024, { width, height })
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const get = api.GenerationSettings
      api.GenerationSettings = async (...args) => {
        const view = await get(...args) as GenerationView
        view.providers[0].name = '供应商' + 'z'.repeat(90)
        return view
      }
      api.ProbeGenerationModels = async () => ({ total: 5, matches: ['TEST-IMAGE', 'vendor/test-image-v1', 'test-image-' + 'x'.repeat(135)].map(name => ({ name, presetId: 'builtin:fixture' })) })
      api.ImportGenerationModels = async (id, _, __, picks) => {
        const view = await get('') as GenerationView
        for (const pick of picks as { name: string }[]) view.models.push({ ...view.presets[0], id: pick.name, providerId: String(id), name: pick.name })
      }
    })
    await nav(page, '供应商')
    await page.getByRole('tab', { name: '生成供应商' }).click()
    await fits(page, '.gen-provider')
    await page.getByRole('button', { name: '获取远端模型' }).click()
    const dialog = page.locator('.gen-modal')
    await expect(dialog).toContainText('远端共 5 个，匹配 3 个')
    await fitsDialog(page)
    await expect(dialog.locator('.gen-remote-row input').first()).toBeDisabled()
    await dialog.locator('.ant-select[aria-label="远端模型类型"] .ant-select-selector').click()
    await page.locator('.ant-select-item-option').filter({ hasText: '视频' }).click()
    await expect(dialog).toContainText('无匹配的生成模型')
    await dialog.locator('.ant-select[aria-label="远端模型类型"] .ant-select-selector').click()
    await page.locator('.ant-select-item-option').filter({ hasText: '图片' }).click()
    await dialog.getByLabel('搜索远端模型').fill('vendor')
    await dialog.getByText('全选结果').click()
    await dialog.getByLabel('搜索远端模型').fill('')
    await expect(dialog).toContainText('已选 1 个')
    await dialog.getByText('全选结果').click()
    await dialog.getByRole('button', { name: '导入 2 个' }).click()
    await expect(dialog).not.toBeVisible()
    await expect(page.locator('.gen-provider')).toContainText('vendor/test-image-v1')
    await fits(page, '.gen-list')
    const calls = await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ImportGenerationModels' || c.method === 'ProbeGenerationModels').map(c => c.args))
    expect(calls[0]).toEqual(['p', 'https://fixture.invalid/v1', 'openai'])
    expect(calls[1][3]).toEqual([{ name: 'vendor/test-image-v1', presetId: 'builtin:fixture' }, { name: 'test-image-' + 'x'.repeat(135), presetId: 'builtin:fixture' }])
  })

  test(`生成预设：编辑、跨页批量删除与恢复 ${width}x${height}`, async ({ page }) => {
    await open(page, width < 1024, { width, height })
    await page.evaluate(async () => {
      const view = await window.__e2eHandlers.GenerationSettings('') as GenerationView
      for (let i = 1; i <= 12; i++) view.presets.push({ ...view.presets[0], name: `custom-${i}-` + 'x'.repeat(140), id: `c${i}`, label: `自定义${i}` })
    })
    await nav(page, '模型能力库')
    await page.getByRole('tab', { name: '生成模型' }).click()
    await expect(page.locator('.gen-preset')).toHaveCount(10)
    for (const selector of ['.gen-page', '.gen-bar', '.gen-catalog-bar', '.gen-pagination', '.gen-list']) await fits(page, selector)
    await page.getByRole('button', { name: '编辑 测试图像' }).click()
    await fitsDialog(page)
    await page.getByLabel('生成模型别名').fill('new-alias')
    await expect(page.locator('.gen-modal')).toContainText('SVG')
    await saveDialog(page)
    await expect(page.locator('.gen-preset').first()).toContainText('new-alias')
    await page.getByLabel('选择 测试图像').check()
    await page.locator('.gen-pagination .ant-pagination-next').click()
    await expect(page.locator('.gen-preset')).toHaveCount(3)
    await page.getByText('全选本页').click()
    await page.getByLabel('搜索生成模型').fill('new-alias')
    await expect(page.locator('.gen-preset')).toHaveCount(1)
    await expect(page.locator('.gen-catalog-bar')).toContainText('3 条不在本页')
    await page.getByRole('button', { name: '批量删除' }).click()
    await fitsDialog(page)
    await page.getByRole('button', { name: '确认删除' }).click()
    await expect(page.locator('.gen-preset')).toHaveCount(0)
    await page.getByLabel('搜索生成模型').fill('')
    await expect(page.locator('.gen-preset')).toHaveCount(9)
    await page.getByRole('button', { name: '恢复内置预设' }).click()
    await page.getByRole('button', { name: '确认恢复' }).click()
    await expect(page.locator('.gen-preset')).toHaveCount(10)
    await page.getByRole('button', { name: '删除 测试图像' }).click()
    await page.getByRole('button', { name: '确认删除' }).click()
    await expect(page.locator('.gen-preset')).toHaveCount(9)
    const calls = await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'DeleteGenerationPresets').map(c => c.args))
    expect(calls).toEqual([[['builtin:fixture', 'c10', 'c11', 'c12']], [['builtin:fixture']]])
  })
}

test('SVG 历史预览只作为图片显示，可直接下载', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 620 })
  await page.goto('/e2e/app.html?fourTurns=1&transport=web&generatedFixture=svg')
  const card = page.locator('.gen-output')
  await fits(page, '.gen-output')
  await expect(card.locator('img')).toHaveJSProperty('naturalWidth', 32)
  await card.locator('img').click()
  await expect(page.locator('.ant-image-preview-img')).toHaveJSProperty('naturalWidth', 32)
  await expect(page.locator('.ant-image-preview-body svg')).toHaveCount(0)
  await page.locator('.ant-image-preview-close').click()
  await serveWebDownloads(page, { workspace: { name: 'image.svg', body: '<svg/>' } })
  await Promise.all([page.waitForEvent('download'), card.getByRole('button', { name: /下\s*载/ }).click()])
  expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'PrepareWebDownload')?.args)).toEqual([
    { scope: 'workspace', sessionId: 'e2e-session', paths: ['.lathe/generated/images/01234567-aaaa-bbbb-cccc-0123456789ab-01.svg'] },
  ])
})

test('窗口缩放后保留生成预设编辑，删空预设可重新新增', async ({ page }) => {
  await open(page, false)
  await nav(page, '模型能力库')
  await page.getByRole('tab', { name: '生成模型' }).click()
  await page.getByRole('button', { name: '删除 测试图像' }).click()
  await page.getByRole('button', { name: '确认删除' }).click()
  await expect(page.locator('.gen-preset')).toHaveCount(0)
  await page.getByRole('button', { name: '新建生成预设' }).click()
  await page.getByLabel('生成模型 ID').fill('my-image')
  await page.getByLabel('生成显示名').fill('缩放测试')
  for (const [width, height] of [[320, 640], [740, 360], [1100, 480], [1440, 900]]) {
    await page.setViewportSize({ width, height })
    await fitsDialog(page)
    await expect(page.getByLabel('生成模型 ID')).toHaveValue('my-image')
    await expect(page.locator('.gen-modal .ant-modal-footer')).toBeInViewport({ ratio: 1 })
  }
  await saveDialog(page)
  await expect(page.locator('.gen-preset')).toContainText('缩放测试')
})

test('生成供应商：空匹配不写入，导入失败保留用户选择', async ({ page }) => {
  await open(page, true)
  await page.evaluate(() => {
    let count = 0
    const api = window.__e2eHandlers
    api.ProbeGenerationModels = async () => ({ total: 2, matches: count++ === 0 ? [] : [{ name: 'example-image', presetId: 'builtin:fixture' }] })
    api.ImportGenerationModels = async () => { throw new Error('模型列表已变化') }
  })
  await nav(page, '供应商')
  await page.getByRole('tab', { name: '生成供应商' }).click()
  const p = page.locator('.gen-provider')
  await p.locator('.gen-provider-name').click()
  await expect(p.locator('.gen-row')).toHaveCount(0)
  await p.locator('.gen-provider-name').click()
  await expect(p.locator('.gen-row')).toHaveCount(1)
  const probe = p.getByRole('button', { name: '获取远端模型' })
  await probe.click()
  await expect(page.locator('.ant-message')).toContainText('未匹配生成预设')
  await expect(page.locator('.gen-modal')).toHaveCount(0)
  await probe.click()
  await page.locator('.gen-remote-row').click()
  await page.getByRole('button', { name: '导入 1 个' }).click()
  await expect(page.locator('.ant-message')).toContainText('导入生成模型失败')
  await expect(page.locator('.gen-remote-row input')).toBeChecked()
  await expect(p.locator('.gen-row')).toHaveCount(1)
})

test('新目录实时结果仍在折叠工具下、助手正文上，拒绝目录与格式不符的路径', async ({ page }) => {
  await open(page, true)
  const file = '01234567-aaaa-bbbb-cccc-0123456789ab-01'
  const image = `.lathe/generated/images/${file}.png`
  const audio = `.lathe/generated/audio/${file}.wav`
  const video = `.lathe/generated/videos/${file}.mp4`
  await page.evaluate(({ image, audio, video }) => {
    const turn = { sessionId: 'e2e-session', userSeq: 9 }
    window.__e2eHandlers.ReadWorkspaceBinary = async (_, path) => path === image
      ? { path, truncated: false, mimeType: 'image/png', dataUrl: 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' }
      : { path, truncated: true }
    window.__e2eHandlers.OpenMediaPreview = async () => { throw new Error('音视频文件超过 200 MB 预览上限') }
    window.__e2eEmit('agent:user', { sessionId: turn.sessionId, seq: 9, messageId: 'media-9', content: '生成素材' })
    for (const [index, [toolName, path]] of [['generate_image', image], ['generate_speech', audio], ['generate_video', video]].entries()) {
      const call = { ...turn, index, callId: `call-${index}`, toolName }
      window.__e2eEmit('agent:tool', { ...call, status: 'running' })
      const generated = [path, image.replace('images/', 'videos/'), audio.replace('audio/', 'images/'), video.replace('videos/', 'audio/'), image.replace('images/', '../images/'), image.replace('generated/images/', 'attachments/')]
      window.__e2eEmit('agent:tool', { ...call, status: 'ok', content: JSON.stringify({ generated }) })
    }
  }, { image, audio, video })
  const reply = page.locator('.msg-assistant').last()
  await expect(reply.locator('.gen-path')).toHaveText([image, audio, video])
  await expect(reply.locator('.tool-group-head')).toHaveAttribute('aria-expanded', 'false')
  await expect(reply.locator('.gen-output img')).toHaveJSProperty('naturalWidth', 1)
  await expect(reply.locator('.gen-hint').filter({ hasText: '200 MB' })).toHaveCount(2)
  await page.evaluate(() => window.__e2eEmit('agent:delta', { sessionId: 'e2e-session', userSeq: 9, revision: 1, content: '生成完成' }))
  await expect(reply.locator('.md-body')).toHaveText('生成完成')
  const order = await reply.locator('.tool-group-head, .gen-outputs, .md-body').evaluateAll(nodes => nodes.map(el => el.classList[0]))
  expect(order).toEqual(['tool-group-head', 'gen-outputs', 'md-body'])
})
