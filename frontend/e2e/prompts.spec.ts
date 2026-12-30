import { expect, test } from '@playwright/test'
import { serveWebDownloads } from './downloads'
import type { Prompt } from '../src/api/backend'

declare global {
  interface Window {
    __e2eHandlers: Record<string, (...args: unknown[]) => Promise<unknown>>
    __e2eCalls: Array<{ method: string; args: unknown[] }>
  }
}

for (const [kind, width, transport] of [['desktop', 1280, 'wails'], ['tablet', 800, 'web'], ['phone', 390, 'web']] as const) {
  test(`prompt CRUD, bulk IO and session picker fit ${kind}`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', error => errors.push(error.message))
    await page.setViewportSize({ width, height: kind === 'phone' ? 720 : 900 })
    await page.goto(`/e2e/app.html?fourTurns=1${transport === 'web' ? '&transport=web' : ''}`)
    const first: Prompt = { id: 'p1', name: '代码审查', content: '寻找有证据的问题。', createdAt: 1700000000000, updatedAt: 1700000000000 }
    const second: Prompt = { id: 'p2', name: '翻译', content: '翻译成中文。', createdAt: 1700000001000, updatedAt: 1700000001000 }
    const olderPrompts = Array.from({ length: 9 }, (_, index): Prompt => ({
      id: `extra-${index + 1}`, name: `示例 ${index + 1}`, content: '示例正文',
      createdAt: 1600000000000, updatedAt: 1600000000000,
    }))
    await page.evaluate(({ seed }) => {
      const api = window.__e2eHandlers
      let rows = seed
      let options = rows.map(({ id, name }) => ({ id, name }))
      api.ListPromptPreviews = async (keyword, page, size) => {
        const filtered = rows.filter(item => `${item.name} ${item.content}`.toLowerCase().includes(String(keyword).toLowerCase()))
          .sort((a, b) => b.updatedAt - a.updatedAt || b.id.localeCompare(a.id))
        const items = filtered.slice((Number(page) - 1) * Number(size), Number(page) * Number(size))
          .map(({ content, ...item }) => ({ ...item, excerpt: content.slice(0, 120), charCount: Array.from(content).length }))
        return { items, total: filtered.length }
      }
      api.GetPrompt = async id => rows.find(item => item.id === id)
      api.PromptOptions = async () => options
      api.SavePrompt = async value => {
        const prompt = value as Prompt
        if (rows.some(item => item.name === prompt.name && item.id !== prompt.id)) throw new Error('提示词名称重复')
        if (prompt.id) rows = rows.map(item => item.id === prompt.id ? { ...prompt, updatedAt: Date.now() } : item)
        else rows = [...rows, { ...prompt, id: `new-${Date.now()}`, createdAt: Date.now(), updatedAt: Date.now() }]
        options = rows.map(({ id, name }) => ({ id, name }))
        return prompt
      }
      api.DeletePrompts = async ids => {
        rows = rows.filter(item => !(ids as string[]).includes(item.id))
        options = rows.map(({ id, name }) => ({ id, name }))
      }
      api.ImportPrompts = async text => {
        const imported = JSON.parse(String(text)) as Prompt[]
        rows = [...rows, ...imported.map((item, index) => ({ ...item, id: `import-${index}`, createdAt: Date.now(), updatedAt: Date.now() }))]
        options = rows.map(({ id, name }) => ({ id, name }))
        return imported.length
      }
      api.ImportPromptFile = async () => {
        rows = [...rows, { id: 'import-native', name: '新提示', content: '新增正文', createdAt: Date.now(), updatedAt: Date.now() }]
        options = rows.map(({ id, name }) => ({ id, name }))
        return 1
      }
      api.BrowsePromptJSON = async path => ({
        path: String(path || '/tmp'), parent: '', dirs: [], truncated: false,
        files: [{ name: 'prompts.json', path: '/tmp/prompts.json' }], filesTruncated: false,
      })
      api.SetSessionPrompt = async () => {}
    }, { seed: [first, second, ...olderPrompts] })

    if (kind === 'phone') {
      await page.getByRole('button', { name: /更多/ }).click()
      await page.getByRole('button', { name: '提示词管理' }).click()
    } else {
      await page.getByRole('button', { name: '提示词管理' }).click()
    }
    await expect(page.getByRole('heading', { name: '提示词管理' })).toBeVisible()
    await expect(page.getByText('代码审查')).toBeVisible()
    if (kind === 'phone') {
      const toolbar = page.locator('.model-catalog-toolbar')
      const height = await toolbar.evaluate(el => el.clientHeight)
      const toggle = toolbar.getByRole('checkbox', { name: '全选本页' })
      await toggle.check()
      await expect(toolbar.getByText('清空选择')).toBeHidden()
      expect(await toolbar.evaluate(el => el.clientHeight)).toBe(height)
      await toggle.uncheck()
      await expect(toolbar.getByText('已选 0 条')).toBeVisible()
    }
    const listing = page.getByRole('list', { name: '提示词列表' })
    const pagination = page.locator('.model-catalog-pagination')
    const secondPage = pagination.getByRole('listitem', { name: '2' })
    await expect(secondPage).toBeVisible()
    await secondPage.click()
    await expect(listing.getByRole('listitem')).toHaveCount(1)
    await pagination.getByRole('listitem', { name: '1' }).click()
    const search = page.getByRole('textbox', { name: '搜索提示词' })
    await search.fill('翻译成中文')
    await expect(listing.getByRole('listitem')).toHaveCount(1)
    await expect(page.getByText('翻译', { exact: true })).toBeVisible()
    await page.getByRole('checkbox', { name: '选择 翻译' }).check()
    await expect(page.getByText('已选 1 条')).toBeVisible()
    if (transport === 'web') {
      await serveWebDownloads(page, { prompts: { name: 'prompts.json', body: JSON.stringify([second]) } })
      const [download] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: '批量导出' }).click()])
      expect(download.suggestedFilename()).toBe('prompts.json')
      expect(await page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'PrepareWebDownload').at(-1)?.args)).toEqual([{ scope: 'prompts', ids: ['p2'] }])
    }
    const confirmation = page.getByRole('dialog', { name: '删除选中的 1 条提示词？' })
    await page.getByRole('button', { name: '批量删除' }).click()
    await confirmation.getByRole('button', { name: '删 除' }).click()
    await expect(page.getByText('翻译', { exact: true })).toHaveCount(0)
    await search.fill('')
    await expect(page.getByText('代码审查')).toBeVisible()
    await page.getByRole('button', { name: '新增' }).click()
    const creator = page.getByRole('dialog', { name: '新增提示词' })
    const editorBounds = await creator.evaluate(el => {
      const rect = el.getBoundingClientRect()
      return { left: rect.left, right: rect.right, client: el.clientWidth, scroll: el.scrollWidth, document: document.documentElement.scrollWidth }
    })
    expect(editorBounds.left).toBeGreaterThanOrEqual(0)
    expect(editorBounds.right).toBeLessThanOrEqual(width + 1)
    expect(editorBounds.scroll - editorBounds.client).toBeLessThanOrEqual(1)
    expect(editorBounds.document).toBeLessThanOrEqual(width + 1)
    await creator.getByLabel('提示词名称').fill('写作助手')
    await creator.getByLabel('提示词内容').fill('用简洁中文回答。')
    await creator.getByRole('button', { name: /保\s?存/ }).click()
    await expect(page.getByText('写作助手', { exact: true })).toBeVisible()
    await page.getByRole('button', { name: '编辑 代码审查' }).click()
    const editor = page.getByRole('dialog', { name: '编辑提示词' })
    await expect(editor.getByLabel('提示词内容')).toHaveValue(first.content)
    await editor.getByLabel('提示词内容').fill('只报告能定位的问题。')
    await editor.getByRole('button', { name: /保\s?存/ }).click()
    await expect(editor).toBeHidden()
    await page.getByRole('button', { name: '批量导入' }).click()
    const importer = page.getByRole('dialog', { name: '批量导入提示词' })
    if (transport === 'web') {
      await importer.locator('input[type=file]').setInputFiles({
        name: 'prompts.json', mimeType: 'application/json',
        buffer: Buffer.from(JSON.stringify([{ name: '新提示', content: '新增正文' }])),
      })
    } else {
      await importer.getByRole('button', { name: '选择 JSON 文件' }).click()
      const filePicker = page.getByRole('dialog', { name: '选择 JSON 文件' })
      await filePicker.getByRole('button', { name: 'prompts.json' }).click()
      await filePicker.getByRole('button', { name: '选择此文件' }).click()
    }
    await importer.getByRole('button', { name: /导\s?入/ }).click()
    await expect(page.getByText('已导入 1 条提示词')).toBeVisible()
    if (transport === 'wails') {
      await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'ImportPromptFile').at(-1)?.args)).toEqual(['/tmp/prompts.json'])
    }
    await expect(page.locator('.ant-message-notice')).toHaveCount(0)
    await expect(page.getByText('新提示')).toBeVisible()

    await page.getByRole('button', { name: '对话', exact: true }).click()
    if (width <= 800) await page.getByRole('button', { name: '打开会话状态面板' }).click()
    else await page.getByRole('button', { name: '展开会话状态栏' }).click()
    const picker = page.getByRole('combobox', { name: '会话提示词' })
    await expect(picker).toBeVisible()
    await page.locator('.session-prompt .ant-select-selector').click()
    await picker.fill('代码审查')
    const dropdown = page.locator('.ant-select-dropdown:visible')
    await dropdown.getByText('代码审查', { exact: true }).click()
    await expect(page.locator('.session-prompt .ant-select-selection-item')).toHaveText('代码审查')
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'SetSessionPrompt').at(-1)?.args)).toEqual(['e2e-session', 'p1'])
    const box = await page.locator('.session-prompt').evaluate(node => {
      const rect = node.getBoundingClientRect()
      return { width: rect.width, right: rect.right, document: document.documentElement.scrollWidth }
    })
    expect(box.width).toBeGreaterThan(160)
    expect(box.right).toBeLessThanOrEqual(width + 1)
    expect(box.document).toBeLessThanOrEqual(width + 1)
    expect(errors).toEqual([])
  })

  test(`long prompts load on demand, wrap, copy and edit in full on ${kind}`, async ({ page }) => {
    const height = 660
    await page.setViewportSize({ width, height })
    await page.goto(`/e2e/app.html?fourTurns=1${transport === 'web' ? '&transport=web' : ''}`)
    const name = `长提示${'A'.repeat(90)}`
    const text = `首行📝\n\n  ${'1'.repeat(12000)}\n关键词\n${'字'.repeat(2000)}\n最后一行`
    const charCount = Array.from(text).length
    await page.evaluate(({ name, text, charCount }) => {
      let clipboard = ''
      Object.defineProperty(navigator, 'clipboard', { value: {
        writeText: async (s: string) => { clipboard = s }, readText: async () => clipboard,
      } })
      const api = window.__e2eHandlers
      const dates = { createdAt: 1700000000000, updatedAt: 1700000000000 }
      api.ListPromptPreviews = async (keyword, page, size) => ({
        total: keyword ? 20 : 24,
        items: Array.from({ length: Number(size) }, (_, i) => {
          const id = String((Number(page) - 1) * Number(size) + i + 1)
          return { id, name: id === '20' ? name : `长提示 ${id}`, charCount, ...dates,
            excerpt: `${keyword ? '…关键词' : '首行📝'} ${'1'.repeat(100)}…` }
        }),
      })
      api.GetPrompt = async id => ({ id, name, content: text, ...dates })
      api.SavePrompt = async item => item
    }, { name, text, charCount })
    if (kind === 'phone') await page.getByRole('button', { name: /更多/ }).click()
    await page.getByRole('button', { name: '提示词管理' }).click()
    const search = page.getByRole('textbox', { name: '搜索提示词' })
    await search.fill('关键词')
    await expect(page.locator('.catalog-search')).toContainText('共 20 条')
    const pagination = page.locator('.model-catalog-pagination')
    await pagination.getByRole('listitem', { name: '2' }).click()
    const list = page.locator('.prompts-page .model-catalog-content')
    const view = list.getByRole('button', { name: `查看全文 ${name}` })
    await expect(view).toContainText(`${charCount} 字符`)
    await expect(view).toContainText('…关键词')
    await expect(list).not.toContainText('最后一行')
    expect(await page.evaluate(() => window.__e2eCalls.some(c => ['ListPrompts', 'GetPrompt'].includes(c.method)))).toBe(false)
    const selection = list.getByRole('checkbox', { name: `选择 ${name}` })
    await selection.check()
    const scrollTop = await list.evaluate(el => {
      el.scrollTop = el.scrollHeight
      return el.scrollTop
    })
    expect(scrollTop).toBeGreaterThan(0)
    expect(await list.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    expect(await view.evaluate(el => el.clientHeight)).toBeLessThan(76)
    await view.click()
    const dialog = page.getByRole('dialog', { name: '提示词详情' })
    const body = dialog.getByRole('region', { name: '提示词全文' })
    await expect(body).toBeVisible()
    expect(await body.textContent()).toBe(text)
    expect(await dialog.locator('.ant-modal-body').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    expect(await dialog.locator('strong').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'GetPrompt').at(-1)?.args)).toEqual(['20'])
    const bounds = await body.evaluate(el => {
      el.scrollTop = el.scrollHeight
      return { overflow: el.scrollWidth - el.clientWidth, scroll: el.scrollTop, wrap: getComputedStyle(el).whiteSpace }
    })
    expect(bounds.scroll).toBeGreaterThan(0)
    expect(bounds.overflow).toBeLessThanOrEqual(1)
    expect(bounds.wrap).toBe('pre-wrap')
    await expect(dialog.getByRole('button', { name: '复制全文' })).toBeInViewport({ ratio: 1 })
    await dialog.getByRole('button', { name: '复制全文' }).click()
    await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(text)
    await dialog.getByRole('button', { name: /关\s*闭/ }).click()
    await expect(dialog).toBeHidden()
    await expect(search).toHaveValue('关键词')
    await expect(selection).toBeChecked()
    await expect(pagination.locator('.ant-pagination-item-active')).toHaveText('2')
    expect(await list.evaluate(el => el.scrollTop)).toBe(scrollTop)

    await view.click()
    await dialog.getByRole('button', { name: /编\s*辑/ }).click()
    const editor = page.getByRole('dialog', { name: '编辑提示词' })
    const field = editor.getByLabel('提示词内容')
    await expect(field).toHaveValue(text)
    expect(await field.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    expect(await editor.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    const save = editor.getByRole('button', { name: /保\s*存/ })
    await expect(save).toBeInViewport({ ratio: 1 })
    await editor.getByLabel('提示词名称').fill('改名不截断')
    await save.click()
    await expect(editor).toBeHidden()
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SavePrompt').at(-1)?.args[0])).toMatchObject({ id: '20', name: '改名不截断', content: text })
    await expect(search).toHaveValue('关键词')
  })
}

test('closed, failed or stale full-text requests cannot overwrite another prompt', async ({ page }) => {
  await page.goto('/e2e/app.html?fourTurns=1')
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const items = ['加载中', '已删除', '正常'].map(id => ({ id, name: id, excerpt: '片段…', charCount: 100, createdAt: 1, updatedAt: 1 }))
    api.ListPromptPreviews = async () => ({ items, total: items.length })
    let finish: () => void
    const wait = new Promise<void>(resolve => { finish = resolve })
    api.FinishRead = async () => finish()
    api.GetPrompt = async id => {
      if (id === '加载中') await wait
      if (id === '已删除') throw new Error('提示词已不存在，请刷新后重试')
      return { id, name: id, content: `${id}的完整正文`, createdAt: 1, updatedAt: 1 }
    }
  })
  await page.getByRole('button', { name: '提示词管理' }).click()
  await page.getByRole('button', { name: '查看全文 加载中' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByText('正在读取提示词…')).toBeVisible()
  await dialog.getByRole('button', { name: /关\s*闭/ }).click()
  await page.getByRole('button', { name: '编辑 已删除' }).click()
  await expect(dialog.getByText(/提示词已不存在/)).toBeVisible()
  await expect(dialog.getByRole('button', { name: /保\s*存/ })).toHaveCount(0)
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await page.getByRole('button', { name: '编辑 正常' }).click()
  const field = dialog.getByLabel('提示词内容')
  await expect(field).toHaveValue('正常的完整正文')
  await field.fill('正在编辑')
  await page.evaluate(() => window.__e2eHandlers.FinishRead())
  await expect(field).toHaveValue('正在编辑')
})
