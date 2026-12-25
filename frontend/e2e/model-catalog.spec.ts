import { expect, test, type Page } from '@playwright/test'
import type { ModelCapabilityPreset } from '../src/api/backend'

const templateName = 'model-capability-template.csv'
const templateHeader = '\ufeffmodel_id,label,aliases,context_window,max_output_tokens,capabilities,reasoning_levels,native_tools\r\n'
const templateCSV = templateHeader + 'example-provider/example-model,示例模型,"example-model,example-latest",252000,32768,"text,image,audio,video","low,medium,high,xhigh,max,persistent","{""openai-responses"":[""web_search""]}"\r\n'
const importCSV = templateHeader + 'glm-5.3-flash,导入后名称,,64000,0,text,high,\r\nimported,导入新增,,64000,0,text,,\r\n'
const desktopHome = 'C:\\Users\\test'
const desktopDownloads = `${desktopHome}\\Downloads`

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
    await page.evaluate(({ first, expectedCSV, downloadData, filename, home, downloads }) => {
      const api = window.__e2eHandlers
      let data = [first, ...Array.from({ length: 12 }, (_, i) => ({
        ...first, modelId: `gpt-${i + 1}`, label: `OpenAI GPT ${i + 1}`, aliases: '',
      }))]
      api.ListModelCapabilityPresets = async () => data
      api.CreateModelCapabilityPreset = async (value) => {
        const created = value as ModelCapabilityPreset
        if (data.some((p) => p.modelId.toLowerCase() === created.modelId.toLowerCase())) throw new Error('模型 ID 已存在')
        data = [created, ...data]
      }
      api.SyncModelCapabilityPresets = async () => {
        data = [{ ...first, label: '内置 GLM' }, { ...first, modelId: 'restored', label: '已恢复模型' }, ...data.slice(1)]
        return { added: 1, updated: 1 }
      }
      const applyImport = () => {
        data = [
          { ...first, modelId: 'imported', label: '导入新增', aliases: '', reasoningLevels: '', capabilities: 'text' },
          ...data.map((p) => p.modelId === first.modelId ? { ...p, label: '导入后名称' } : p),
        ]
        return { added: 1, updated: 1 }
      }
      api.ImportModelCapabilityPresets = async (text) => {
        if (text !== expectedCSV) throw new Error('CSV 第 2 行格式错误')
        return applyImport()
      }
      api.ImportModelCapabilityPresetFile = async (path) => {
        if (path !== `${downloads}\\models.csv`) throw new Error('CSV 第 2 行格式错误')
        return applyImport()
      }
      api.BrowseModelCapabilityCSV = async (path) => path === downloads ? {
        path: downloads, parent: home, dirs: [],
        files: ['invalid.csv', 'models.csv'].map(name => ({ name, path: `${downloads}\\${name}` })),
      } : {
        path: home, parent: 'C:\\Users', dirs: [{ name: 'Downloads', path: downloads }], files: [],
      }
      api.DownloadModelCapabilityTemplate = async () => ({ name: filename, mimeType: 'text/csv;charset=utf-8', data: downloadData })
      api.SaveModelCapabilityTemplateDownload = async (directory) => ({ path: `${directory}/${filename}`, conflictToken: 'csv' })
      api.ResolveDownloadConflict = async () => {}
      api.BrowseDirectories = async (path) => ({
        path: path || '/home/test', parent: '/', dirs: [{ name: 'Downloads', path: '/home/test/Downloads' }],
      })
      api.UpdateModelCapabilityPreset = async (value) => {
        const edited = value as ModelCapabilityPreset
        data = data.map((preset) => preset.modelId === edited.modelId ? edited : preset)
      }
      api.DeleteModelCapabilityPresets = async (ids) => {
        data = data.filter((p) => !(ids as string[]).includes(p.modelId))
      }
    }, { first, expectedCSV: importCSV.slice(1), downloadData: Buffer.from(templateCSV).toString('base64'), filename: templateName, home: desktopHome, downloads: desktopDownloads })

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
    const deepseek = dialog.getByRole('group', { name: 'DeepSeek Responses' })
    await expect(deepseek.getByRole('checkbox', { name: '联网搜索' })).toBeEnabled()
    await expect(deepseek).toContainText('兼容网关可用自定义 ID')
    await expect(deepseek).toContainText('deepseek-flash（联网搜索、读取链接）')
    await expect(deepseek).toContainText('deepseek-v4-pro（联网搜索）')
    const geometry = () => dialog.evaluate(el => {
      const content = el.querySelector('.ant-modal-content')!.getBoundingClientRect()
      const body = el.querySelector('.ant-modal-body')!
      const header = el.querySelector('.ant-modal-title')!.getBoundingClientRect()
      const footer = el.querySelector('.ant-modal-footer')!.getBoundingClientRect()
      return {
        centered: Math.abs(content.top + content.bottom - innerHeight) < 3,
        fits: content.top >= 10 && content.bottom <= innerHeight - 10 && content.left >= 0 && content.right <= innerWidth &&
          header.top >= content.top && footer.bottom <= content.bottom && footer.top >= body.getBoundingClientRect().bottom - 1,
        overflow: Math.max(...[document.documentElement, el, body].map(node => node.scrollWidth - node.clientWidth)),
        height: content.height, scroll: body.scrollHeight - body.clientHeight,
      }
    })
    for (const height of [840, 480]) {
      await page.setViewportSize({ width, height })
      await expect.poll(geometry).toMatchObject({ centered: true, fits: true })
      const bounds = await geometry()
      expect(bounds.overflow).toBeLessThanOrEqual(1)
      if (height === 480) expect(bounds.scroll).toBeGreaterThan(0)
      else if (layout === 'desktop') {
        expect(bounds.height).toBeLessThan(680)
        expect(bounds.scroll).toBeLessThanOrEqual(1)
      }
      await page.screenshot({ path: testInfo.outputPath(`preset-${layout}-${height}.png`), animations: 'disabled' })
    }
    await deepseek.scrollIntoViewIfNeeded()
    await expect(dialog.getByRole('button', { name: /保\s*存/ })).toBeInViewport()
    await page.setViewportSize({ width, height: 840 })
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
      .toEqual([{ ...first, label: '智谱视觉预设', maxOutputTokens: 49152, reasoningLevels: 'low,high,max,persistent', nativeTools: {} }])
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
    const toolbar = catalog.locator('.model-catalog-toolbar')
    const before = await toolbar.evaluate(el => el.clientHeight)
    await all.check()
    await expect(catalog.getByText('已选 10 条')).toBeVisible()
    if (page.viewportSize()!.width < 768) {
      await expect(catalog.getByRole('button', { name: '清空选择' })).toHaveCount(0)
      expect(await toolbar.evaluate(el => el.clientHeight)).toBe(before)
      await all.uncheck()
    } else await catalog.getByRole('button', { name: '清空选择' }).click()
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

  test(`model catalog: ${layout} create and reject a duplicate without overwriting`, async ({ page }) => {
    const { catalog, first, rows, errors } = await openCatalog(page)
    await catalog.getByRole('button', { name: '新增', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '新增模型预设' })
    const id = dialog.getByRole('textbox', { name: /模型 ID$/ })
    const label = dialog.getByRole('textbox', { name: /名称$/ })
    const submit = dialog.getByRole('button', { name: /新\s*增/ })
    await id.fill(first.modelId.toUpperCase())
    await label.fill('不应覆盖原始预设')
    await submit.click()
    await expect(dialog.getByRole('alert')).toContainText('模型 ID 已存在')
    await expect(rows.first()).toContainText(first.label)
    await id.fill('vendor/new-model')
    await label.fill('新增模型预设')
    await submit.click()
    await expect(dialog).toBeHidden()
    await expect(rows.first()).toContainText('vendor/new-model')
    await expect(catalog.getByText('共 14 条')).toBeVisible()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'CreateModelCapabilityPreset').map(c => c.args[0])))
      .toEqual([
        { modelId: first.modelId.toUpperCase(), label: '不应覆盖原始预设', aliases: '', contextWindow: 64000, maxOutputTokens: 0, capabilities: 'text', reasoningLevels: '', webSearchProtocol: '', nativeTools: {} },
        { modelId: 'vendor/new-model', label: '新增模型预设', aliases: '', contextWindow: 64000, maxOutputTokens: 0, capabilities: 'text', reasoningLevels: '', webSearchProtocol: '', nativeTools: {} },
      ])
    expect(errors).toEqual([])
  })

  test(`model catalog: ${layout} selects independent protocol tools using the model ID`, async ({ page }) => {
    const { catalog, rows, errors } = await openCatalog(page)
    await catalog.getByRole('button', { name: '新增', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '新增模型预设' })
    const id = dialog.getByRole('textbox', { name: /模型 ID$/ })
    const deepseek = dialog.getByRole('group', { name: 'DeepSeek Responses' })
    const search = deepseek.getByRole('checkbox', { name: '联网搜索' })
    const read = deepseek.getByRole('checkbox', { name: '读取链接' })
    await expect(search).toBeEnabled()
    await id.fill('deepseek-flash')
    await read.check()
    await id.fill('deepseek-v4-pro')
    await expect(read).toBeDisabled()
    await expect(read).not.toBeChecked()
    await search.check()
    await id.fill('gateway/custom-dsf')
    await expect(search).toBeEnabled()
    await expect(search).toBeChecked()
    await search.uncheck()
    await expect(read).not.toBeChecked()
    await dialog.getByRole('textbox', { name: /名称$/ }).fill('Flash 测试')
    await deepseek.getByRole('checkbox', { name: '读取链接' }).check()
    await dialog.getByRole('group', { name: 'OpenAI Responses' }).getByRole('checkbox', { name: '联网搜索' }).check()
    await dialog.getByRole('button', { name: /新\s*增/ }).click()
    await expect(rows.first()).toContainText('DeepSeek Responses · 读取链接')
    await expect(rows.first()).toContainText('OpenAI Responses · 联网搜索')
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'CreateModelCapabilityPreset')?.args[0])).toMatchObject({
      modelId: 'gateway/custom-dsf',
      nativeTools: { 'deepseek-responses': ['read_url'], 'openai-responses': ['web_search'] },
    })
    expect(errors).toEqual([])
  })

  test(`model catalog: ${layout} explicit sync confirms overwrites and refreshes all presets`, async ({ page }, info) => {
    const { catalog, rows, errors } = await openCatalog(page)
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SyncModelCapabilityPresets'))
    const sync = catalog.getByRole('button', { name: '同步内置预设' })
    const dialog = page.getByRole('dialog').filter({ hasText: '同步内置预设？' })
    await rows.first().getByRole('checkbox').check()
    await catalog.getByRole('button', { name: /刷\s*新/ }).click()
    await sync.click()
    await expect(dialog).toContainText('本地修改会被覆盖')
    await dialog.getByRole('button', { name: /取\s*消/ }).click()
    await expect(dialog).toBeHidden()
    expect(await calls()).toEqual([])
    await expect(rows.first().getByRole('checkbox')).toBeChecked()
    await sync.click()
    await page.screenshot({ path: info.outputPath('sync-confirm.png'), animations: 'disabled' })
    await dialog.getByRole('button', { name: '确认同步' }).click()
    await expect(page.getByText('同步完成：新增 1 条，更新 1 条')).toBeVisible()
    await expect(catalog.getByText('共 14 条')).toBeVisible()
    await expect(rows.first()).toContainText('内置 GLM')
    await expect(rows.nth(1)).toContainText('已恢复模型')
    await expect(rows.first().getByRole('checkbox')).not.toBeChecked()
    expect(await calls()).toEqual([{ method: 'SyncModelCapabilityPresets', args: [] }])
    expect(errors).toEqual([])
  })

  test(`model catalog: ${layout} import CSV and handle a validation failure`, async ({ page }, testInfo) => {
    const { catalog, rows, errors } = await openCatalog(page)
    await catalog.getByRole('button', { name: '批量导入' }).click()
    const dialog = page.getByRole('dialog', { name: '批量导入模型预设' })
    await dialog.getByText('可选字段、工具与填写示例').click()
    await expect(dialog).toContainText('deepseek-responses')
    await expect(dialog).toContainText('no_think')
    await expect(dialog).toContainText('read_url')
    await expect(dialog.getByRole('button', { name: '开始导入' })).toBeInViewport()
    await dialog.getByText('可选字段、工具与填写示例').click()
    const openPicker = dialog.getByRole('button', { name: '选择 CSV 文件' })
    const picker = page.getByRole('dialog', { name: '选择 CSV 文件' })
    const choose = picker.getByRole('button', { name: '选择此文件' })
    const selectCSV = async (name: string, text: string) => {
      if (layout === 'phone') {
        await dialog.getByLabel('选择 CSV 文件').setInputFiles({ name, mimeType: 'text/csv', buffer: Buffer.from(text) })
        return
      }
      await openPicker.click()
      await picker.getByRole('button', { name: /Downloads$/ }).click()
      await picker.getByRole('button', { name, exact: true }).click()
      await expect(picker.getByRole('button', { name, pressed: true })).toBeVisible()
      await choose.click()
      await expect(picker).toBeHidden()
      await expect(dialog.getByText(name, { exact: true })).toBeVisible()
    }
    const importCalls = () => page.evaluate(() => window.__e2eCalls.filter(c =>
      ['ImportModelCapabilityPresets', 'ImportModelCapabilityPresetFile', 'PickDirectory', 'Quit'].includes(c.method)))
    const importButton = dialog.getByRole('button', { name: '开始导入' })
    await expect(importButton).toBeDisabled()
    if (layout === 'desktop') {
      await expect(dialog.locator('input[type="file"]')).toHaveCount(0)
      await openPicker.click()
      await expect(picker).toBeVisible()
      await expect(choose).toBeDisabled()
      await expect(picker.getByRole('button', { name: '系统选择框' })).toHaveCount(0)
      await picker.getByRole('button', { name: /Downloads$/ }).click()
      await picker.getByRole('button', { name: 'models.csv' }).click()
      await expect(choose).toBeEnabled()
      await picker.screenshot({ path: testInfo.outputPath('desktop-csv-picker.png'), animations: 'disabled' })
      await picker.getByRole('button', { name: /取\s*消/ }).click()
      await expect(picker).toBeHidden()
      await expect(dialog).toBeVisible()
      await expect(importButton).toBeDisabled()
      expect(await importCalls()).toEqual([])
    }
    await selectCSV('invalid.csv', 'wrong')
    await importButton.click()
    await expect(dialog.getByRole('alert')).toContainText('CSV 第 2 行格式错误')
    await expect(catalog.getByText('共 13 条')).toBeVisible()
    await selectCSV('models.csv', importCSV)
    await importButton.click()
    await expect(dialog).toBeHidden()
    await expect(page.getByText('导入完成：新增 1 条，更新 1 条')).toBeVisible()
    await expect(rows.first()).toContainText('导入新增')
    await expect(rows.nth(1)).toContainText('导入后名称')
    expect(await importCalls()).toEqual(layout === 'phone' ? [
      { method: 'ImportModelCapabilityPresets', args: ['wrong'] },
      { method: 'ImportModelCapabilityPresets', args: [importCSV.slice(1)] },
    ] : [
      { method: 'ImportModelCapabilityPresetFile', args: [`${desktopDownloads}\\invalid.csv`] },
      { method: 'ImportModelCapabilityPresetFile', args: [`${desktopDownloads}\\models.csv`] },
    ])
    expect(errors).toEqual([])
  })

  test(`model catalog: ${layout} responsive actions and CSV template download`, async ({ page }, testInfo) => {
    const { catalog, errors } = await openCatalog(page)
    const toolbar = catalog.getByRole('group', { name: '模型预设操作' })
    const exportButton = toolbar.getByRole('button', { name: '导出模板' })
    for (const name of ['新增', '批量导入', '导出模板', '批量删除']) {
      await expect(toolbar.getByRole('button', { name, exact: true })).toBeVisible()
    }
    for (const size of layout === 'phone' ? [320, 390, 767] : [768, 920, 921, 1280]) {
      await page.setViewportSize({ width: size, height: 840 })
      const label = exportButton.locator('.catalog-action-label')
      await (size <= 920 ? expect(label).toBeHidden() : expect(label).toBeVisible())
      const geometry = await toolbar.evaluate((el) => {
        const pane = el.closest('.model-catalog')!
        const { left, right } = pane.getBoundingClientRect()
        const buttons = [...el.querySelectorAll('button')].map((b) => b.getBoundingClientRect())
        return {
          fit: buttons.every((b, i) => b.left >= (i ? buttons[i - 1].right : left) && b.right <= right),
          overflow: Math.max(...[document.documentElement, document.querySelector('.app-shell')!, pane].map(x => x.scrollWidth - x.clientWidth)),
        }
      })
      expect(geometry.fit).toBe(true)
      expect(geometry.overflow).toBeLessThanOrEqual(1)
    }
    await page.setViewportSize({ width, height: 840 })
    await catalog.screenshot({ path: testInfo.outputPath(`toolbar-${layout}.png`), animations: 'disabled' })
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method.includes('ModelCapabilityTemplate')))
    const picker = page.getByRole('dialog', { name: '选择下载目录' })
    if (layout === 'phone') {
      const [download] = await Promise.all([page.waitForEvent('download'), exportButton.click()])
      expect(download.suggestedFilename()).toBe(templateName)
      const chunks: Buffer[] = []
      for await (const chunk of await download.createReadStream()) chunks.push(Buffer.from(chunk))
      expect(Buffer.concat(chunks).toString('utf8')).toBe(templateCSV)
      await expect(picker).toHaveCount(0)
      expect(await calls()).toEqual([{ method: 'DownloadModelCapabilityTemplate', args: [] }])
    } else {
      await exportButton.click()
      await picker.getByRole('button', { name: /Downloads$/ }).click()
      await picker.getByRole('button', { name: '保存到此目录' }).click()
      const conflict = page.getByRole('dialog').filter({ hasText: '文件已存在，是否覆盖？' })
      await expect(conflict).toContainText(`/home/test/Downloads/${templateName}`)
      await expect(conflict.getByRole('button', { name: /取\s*消/ })).toBeFocused()
      await page.screenshot({ path: testInfo.outputPath('template-overwrite.png'), animations: 'disabled' })
      await conflict.getByRole('button', { name: '确认覆盖' }).click()
      await expect(conflict).toBeHidden()
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ResolveDownloadConflict').map(c => c.args))).toEqual([['csv', true]])
      await expect(picker).toBeHidden()
      await expect(page.getByText(`已保存到：/home/test/Downloads/${templateName}`)).toBeVisible()
      expect(await calls()).toEqual([{ method: 'SaveModelCapabilityTemplateDownload', args: ['/home/test/Downloads'] }])
    }
    expect(errors).toEqual([])
  })
}
