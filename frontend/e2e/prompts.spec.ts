import { expect, test } from '@playwright/test'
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
      api.ListPrompts = async (keyword, page, size) => {
        const filtered = rows.filter(item => `${item.name} ${item.content}`.toLowerCase().includes(String(keyword).toLowerCase()))
          .sort((a, b) => b.updatedAt - a.updatedAt || b.id.localeCompare(a.id))
        return { items: filtered.slice((Number(page) - 1) * Number(size), Number(page) * Number(size)), total: filtered.length }
      }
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
      api.ExportPrompts = async () => {
        const bytes = new TextEncoder().encode(JSON.stringify(rows))
        const binary = Array.from(bytes, byte => String.fromCharCode(byte)).join('')
        return { name: 'prompts.json', mimeType: 'application/json', data: btoa(binary) }
      }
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
      await page.getByRole('button', { name: '批量导出' }).click()
      await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'ExportPrompts').at(-1)?.args)).toEqual([['p2']])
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
}
