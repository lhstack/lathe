import { expect, test, type Page } from '@playwright/test'
import type { ModelCapabilityPreset } from '../src/api/backend'

for (const [layout, width] of [['desktop', 1280], ['phone', 390]] as const) {
  const openCatalog = async (page: Page) => {
    const errors: string[] = []
    page.on('pageerror', (err) => errors.push(err.message))
    await page.setViewportSize({ width, height: 840 })
    if (layout === 'phone') await page.addInitScript(() => localStorage.setItem('lathe.theme', 'light'))
    await page.goto(`/e2e/app.html?fourTurns=1${layout === 'phone' ? '&transport=web' : ''}`)
    const first: ModelCapabilityPreset = {
      modelId: 'glm-5.3-flash', label: '智谱 GLM-5.3 Flash', aliases: 'vision-demo', capabilities: 'text,image',
      contextWindow: 252000, maxOutputTokens: 32768, reasoningLevels: 'low,high,max', webSearchProtocol: '',
    }
    await page.evaluate((first) => {
      const api = window.__e2eHandlers
      let data = [first, ...Array.from({ length: 12 }, (_, i) => ({
        ...first, modelId: `gpt-${i + 1}`, label: `OpenAI GPT ${i + 1}`, aliases: '',
      }))]
      api.ListModelCapabilityPresets = async () => data
      api.UpdateModelCapabilityPreset = async (value) => {
        const edited = value as ModelCapabilityPreset
        data = data.map((preset) => preset.modelId === edited.modelId ? edited : preset)
      }
      api.DeleteModelCapabilityPresets = async (ids) => {
        data = data.filter((p) => !(ids as string[]).includes(p.modelId))
      }
    }, first)

    if (layout === 'phone') await page.getByRole('button', { name: /更多$/ }).click()
    await page.getByRole('button', { name: '模型能力库', exact: true }).click()
    const catalog = page.getByRole('region', { name: '模型能力库' })
    await expect(catalog.getByText('共 13 条')).toBeVisible()
    const rows = catalog.getByRole('list', { name: '模型预设' }).getByRole('listitem')
    await expect(rows).toHaveCount(10)
    return { catalog, rows, first, errors }
  }

  test(`model catalog: ${layout} navigation, paging, fuzzy search and editing`, async ({ page }, testInfo) => {
    const { catalog, rows, first, errors } = await openCatalog(page)
    await catalog.locator('.ant-pagination-item-2').click()
    await expect(rows).toHaveCount(3)
    const search = catalog.getByRole('textbox', { name: '搜索模型能力库' })
    await search.fill(' 不存在 ')
    await expect(catalog.getByText('没有匹配的模型')).toBeVisible()
    await search.fill('智谱 VISION-DeMo')
    await expect(rows).toHaveCount(1)
    await expect(rows).toContainText(first.label)
    const edges = await catalog.evaluate((el) => ({
      page: document.documentElement.scrollWidth - document.documentElement.clientWidth,
      shell: document.querySelector('.app-shell')!.scrollWidth - document.querySelector('.app-shell')!.clientWidth,
      title: el.querySelector('h1')!.getBoundingClientRect().left - el.getBoundingClientRect().left,
      row: el.querySelector('article')!.getBoundingClientRect().left - el.getBoundingClientRect().left,
      right: el.querySelector('article')!.getBoundingClientRect().right - el.getBoundingClientRect().right,
    }))
    expect(edges.page).toBeLessThanOrEqual(1)
    expect(edges.shell).toBeLessThanOrEqual(1)
    expect(edges.title).toBeGreaterThanOrEqual(0)
    expect(edges.row).toBeGreaterThanOrEqual(0)
    expect(edges.right).toBeLessThanOrEqual(0)
    await catalog.screenshot({ path: testInfo.outputPath(`model-catalog-${layout}.png`), animations: 'disabled' })

    await catalog.getByRole('button', { name: `编辑 ${first.label}` }).click()
    const dialog = page.getByRole('dialog', { name: '编辑模型预设' })
    await dialog.getByRole('textbox', { name: /名称$/ }).fill('智谱视觉预设')
    await dialog.getByRole('spinbutton', { name: '最大输出 tokens' }).fill('49152')
    const levels = page.getByRole('combobox', { name: '支持的推理档位' })
    await dialog.locator('.ant-select-selector').filter({ has: levels }).click({ timeout: 4000 })
    const persistent = page.getByRole('option', { name: '持久化推理' })
    await expect(persistent).toBeVisible()
    await persistent.click({ timeout: 4000 })
    await dialog.getByRole('textbox', { name: /名称$/ }).click()
    await dialog.getByRole('button', { name: /保\s*存/ }).click()
    await expect(dialog).toBeHidden()
    await expect(rows).toContainText('智谱视觉预设')
    await expect(rows).toContainText((49152).toLocaleString('en-US'))
    await expect(rows).toContainText('持久化推理')
    expect(await page.evaluate(() => window.__e2eCalls.filter((entry) => entry.method === 'UpdateModelCapabilityPreset').map((entry) => entry.args[0])))
      .toEqual([{ ...first, label: '智谱视觉预设', maxOutputTokens: 49152, reasoningLevels: 'low,high,max,persistent' }])
    expect(errors).toEqual([])
  })

  test(`model catalog: ${layout} confirm single and cross-page batch deletion`, async ({ page }, testInfo) => {
    const { catalog, rows, first, errors } = await openCatalog(page)
    const search = catalog.getByRole('textbox', { name: '搜索模型能力库' })
    const batch = catalog.getByRole('button', { name: /批量删除/ })
    const all = catalog.getByRole('checkbox', { name: '全选本页' })
    const dialog = page.getByRole('dialog')
    const confirm = dialog.getByRole('button', { name: '确认删除' })
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('Delete')).map(c => [c.method, ...c.args]))

    await expect(batch).toBeDisabled()
    await all.check()
    await expect(catalog.getByText('已选 10 条')).toBeVisible()
    await catalog.getByRole('button', { name: '清空选择' }).click()
    await expect(batch).toBeDisabled()
    await catalog.getByRole('checkbox', { name: `选择 ${first.label}` }).check()
    await expect(all).toHaveJSProperty('indeterminate', true)
    await catalog.locator('.ant-pagination-item-2').click()
    await all.check()
    await expect(catalog.locator('.catalog-selection')).toContainText('已选 4 条')
    await expect(catalog.getByText('其中 1 条不在本页')).toBeVisible()
    await search.fill('GPT 12')
    await expect(catalog.getByText('其中 3 条不在本页')).toBeVisible()
    await batch.click()
    const ids = [first.modelId, 'gpt-10', 'gpt-11', 'gpt-12']
    await expect(dialog.locator('.model-delete-list code')).toHaveText(ids)
    await expect(dialog).toContainText('删除不可撤销，不会删除已有模型和会话。可选推理档位将按剩余预设重新匹配。')
    await dialog.screenshot({ path: testInfo.outputPath(`confirm-${layout}.png`), animations: 'disabled' })
    await dialog.getByRole('button', { name: /取\s*消/ }).click()
    await expect(dialog).toBeHidden()
    expect(await calls()).toEqual([])

    await search.clear()
    const geometry = () => catalog.evaluate((el) => {
      const box = (selector: string) => el.querySelector(selector)!.getBoundingClientRect()
      const pane = el.getBoundingClientRect()
      const buttons = box('.model-preset-actions')
      const title = box('.page-title')
      return {
        overflow: Math.max(...[document.documentElement, document.querySelector('.app-shell')!, el, el.querySelector('.model-catalog-content')!].map(x => x.scrollWidth - x.clientWidth)),
        titleFits: title.left >= pane.left && title.right <= pane.right,
        offset: Math.abs(box('.catalog-page-check .ant-checkbox').left - box('.model-preset-check .ant-checkbox').left),
        actionsFit: buttons.left >= box('.model-preset-name').right && buttons.right <= box('article').right && box('.catalog-selection').right <= pane.right,
      }
    })
    for (const size of layout === 'phone' ? [480, 481, width] : [767, 768, width]) {
      await page.setViewportSize({ width: size, height: 840 })
      await expect.poll(geometry).toMatchObject({ titleFits: true, actionsFit: true })
      const bounds = await geometry()
      expect(bounds.overflow).toBeLessThanOrEqual(1)
      expect(bounds.offset).toBeLessThanOrEqual(1)
    }
    await catalog.screenshot({ path: testInfo.outputPath(`selected-${layout}.png`), animations: 'disabled' })

    // 单删只处理这行，即便另有勾选；随后删空末页，应回到有效页。
    await catalog.getByRole('button', { name: `删除 ${first.label}` }).click()
    await expect(dialog.locator('.model-delete-list code')).toHaveText([first.modelId])
    await confirm.click()
    await expect(dialog).toBeHidden()
    await expect(catalog.getByText(first.label)).toHaveCount(0)
    await expect(catalog.locator('.catalog-selection')).toContainText('已选 3 条')
    await catalog.locator('.ant-pagination-item-2').click()
    await batch.click()
    await expect(dialog.locator('.model-delete-list code')).toHaveText(ids.slice(1))
    await confirm.click()
    await expect(dialog).toBeHidden()
    await expect(rows).toHaveCount(9)
    await expect(batch).toBeDisabled()
    await catalog.getByRole('button', { name: /刷\s*新/ }).click()
    await expect(catalog.getByText('共 9 条')).toBeVisible()
    await expect(all).toBeEnabled()
    expect(await calls()).toEqual([['DeleteModelCapabilityPresets', [first.modelId]], ['DeleteModelCapabilityPresets', ids.slice(1)]])
    await all.check()
    await batch.click()
    await confirm.click()
    await expect(catalog.getByText('暂无模型预设')).toBeVisible()
    await expect(all).toBeDisabled()
    await expect(batch).toBeDisabled()
    expect(errors).toEqual([])
  })

  test(`model catalog: ${layout} failed deletion keeps the selected presets`, async ({ page }) => {
    const { catalog, rows, errors } = await openCatalog(page)
    await page.evaluate(() => {
      window.__e2eHandlers.DeleteModelCapabilityPresets = async () => { throw new Error('部分预设已不存在，请刷新后重试') }
    })
    await rows.first().getByRole('checkbox').check()
    await catalog.getByRole('button', { name: /批量删除/ }).click()
    await page.getByRole('button', { name: '确认删除' }).click()
    await expect(page.getByText(/删除模型预设失败：部分预设已不存在/)).toBeVisible()
    await expect(catalog.getByText('共 13 条')).toBeVisible()
    await expect(rows.first().getByRole('checkbox')).toBeChecked()
    expect(errors).toEqual([])
  })
}
