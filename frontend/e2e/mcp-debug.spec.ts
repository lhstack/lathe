import { expect, test, type Page } from '@playwright/test'
import type { MCPDebugRequest, MCPStatus } from '../src/api/backend'

async function open(page: Page, transport: 'web' | 'wails') {
  await page.setViewportSize({ width: 1440, height: 860 })
  await page.goto(`/e2e/app.html?fourTurns=short&nativeTools=flash&transport=${transport}`)
  await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const status = api.MCPStatus
    api.MCPStatus = async dir => {
      const data = await status(dir) as MCPStatus
      const server = data.servers![0]
      const [read, search] = data.tools!
      read.configId = search.configId = dir ? 'inherited' : 'global'
      read.inputSchema = { type: 'object', properties: {}, additionalProperties: false }
      search.inputSchema = {
        type: 'object', default: {}, required: ['query'], properties: {
          query: { type: 'string', examples: ['示例关键字'], default: '默认' },
          limit: { type: 'integer', default: 10 },
          mode: { enum: ['all', 'any'] },
          tags: { type: 'array', items: { $ref: '#/$defs/tag' } },
          enabled: { type: 'boolean', default: false },
          page: { anyOf: [{ type: 'null' }, { type: 'integer', minimum: 1 }] },
        }, $defs: { tag: { type: 'object', properties: { name: { example: '示例标签' } } } },
      }
      data.servers = [server]
      data.tools = [read, search, { ...read, name: 'disabled', enabled: false }]
      if (dir) {
        data.servers.push({ ...server, scope: 'project', name: 'local' })
        data.tools.push({ ...read, server: 'local', name: '查询', configId: 'project',
          exposedName: 'mcp__local__query', inputSchema: { type: 'object', examples: [{ id: 7 }] } })
      }
      return data
    }
    api.DebugMCPTool = async (_, raw) => {
      const req = raw as MCPDebugRequest
      if (req.name === '查询') throw new Error('服务器已停用，请刷新列表')
      if (req.name === 'read_doc') return { content: '403\n服务返回的具体错误', isError: true }
      if (req.arguments === '{"wait":true}') {
        await new Promise(resolve => window.addEventListener('finish-debug', resolve, { once: true }))
        return { content: '迟到的旧结果', isError: false }
      }
      return { content: '<b>结果</b>\n' + 'x'.repeat(1600) + '\n完成', isError: false }
    }
  })
  const dialog = page.getByRole('dialog', { name: '调试 MCP 工具' })
  return {
    dialog,
    debug: (name: string) => page.getByRole('button', { name: `调试 MCP 工具 ${name}` }).click(),
    execute: dialog.getByRole('button', { name: /执\s*行/ }),
    close: dialog.getByRole('button', { name: /关\s*闭/ }),
    input: dialog.getByRole('textbox', { name: '输入参数（JSON）' }),
    output: dialog.locator('.mcp-debug-output'),
    calls: () => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'DebugMCPTool').map(call => call.args)),
  }
}

for (const transport of ['web', 'wails'] as const) {
  test(`MCP debug ${transport}: examples, validation, explicit calls and late results`, async ({ page }) => {
    const { dialog, debug, input, output, execute, close, calls } = await open(page, transport)
    await page.getByRole('button', { name: 'MCP（全局）' }).click()
    await page.locator('.mcp-tool-list summary').click()
    await debug('project-tools search_code')
    await expect(dialog).toContainText('project-tools / search_code')
    const example = await input.inputValue()
    expect(JSON.parse(example)).toEqual({
      query: '示例关键字', limit: 10, mode: 'all', tags: [{ name: '示例标签' }], enabled: false, page: 1,
    })
    await expect(output).toHaveText('尚未执行')
    for (const bad of ['{', 'null', '[]', '42']) {
      await input.fill(bad)
      await execute.click()
      await expect(dialog.getByRole('alert')).toContainText('JSON')
    }
    expect(await calls()).toEqual([])
    await dialog.getByText('恢复示例').click()
    await expect(input).toHaveValue(example)
    const edited = '{"query":"手动输入", "limit":2}'
    await input.fill(edited)
    await execute.click()
    await expect(dialog).toContainText('执行成功')
    await expect(output).toContainText('<b>结果</b>')
    await expect(output.locator('b')).toHaveCount(0)
    await expect(output).toContainText('完成')
    expect(await calls()).toEqual([['', { configId: 'global', server: 'project-tools', name: 'search_code', arguments: edited }]])
    expect(await output.evaluate(el => el.scrollHeight > el.clientHeight && el.scrollWidth <= el.clientWidth + 1)).toBe(true)

    await input.fill('{"wait":true}')
    await execute.click()
    await expect(execute).toBeDisabled()
    await expect(output).toContainText('正在执行')
    await close.click()
    await debug('project-tools read_doc')
    await expect(input).toHaveCount(0)
    await expect(output).toHaveText('尚未执行')
    expect(await calls()).toHaveLength(2)
    await execute.click()
    await expect(dialog).toContainText('执行失败')
    await page.evaluate(() => window.dispatchEvent(new Event('finish-debug')))
    await expect(output).toHaveText('403\n服务返回的具体错误')
    expect((await calls()).slice(2)).toEqual([['', { configId: 'global', server: 'project-tools', name: 'read_doc', arguments: '{}' }]])
    await close.click()
    await debug('project-tools disabled')
    await expect(execute).toBeDisabled()
    await expect(dialog).toContainText('已停用')
    expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'SetExtensionPreference'))).toBe(false)
  })

  test(`MCP debug ${transport}: project and inherited targets use the project directory on mobile`, async ({ page }) => {
    const { dialog, debug, input, output, execute, close, calls } = await open(page, transport)
    await page.getByRole('button', { name: '这个项目的 MCP 服务器' }).click()
    const drawer = page.locator('.project-config-drawer')
    await drawer.locator('summary').click()
    await debug('local 查询')
    expect(JSON.parse(await input.inputValue())).toEqual({ id: 7 })
    await input.fill('{"id":8}')
    await execute.click()
    await expect(output).toContainText('服务器已停用')
    await expect(input).toHaveValue('{"id":8}')
    await close.click()
    await drawer.getByText('全局MCP', { exact: true }).click()
    await drawer.locator('summary').click()
    await page.setViewportSize({ width: 390, height: 844 })
    const row = drawer.locator('.mcp-tool-row').filter({ hasText: 'search_code' })
    await expect(row.getByRole('combobox')).toBeVisible()
    expect(await row.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await debug('project-tools search_code')
    await input.fill('{"query":"移动端"}')
    await execute.click()
    await expect(output).toContainText('完成')
    await expect(execute).toBeInViewport()
    await expect.poll(() => dialog.evaluate(el => {
      const box = el.getBoundingClientRect()
      return Math.max(-box.left, box.right - innerWidth, -box.top, box.bottom - innerHeight, el.scrollWidth - el.clientWidth)
    })).toBeLessThanOrEqual(1)
    expect(await output.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    expect(await calls()).toEqual([
      ['/workspace/e2e', { configId: 'project', server: 'local', name: '查询', arguments: '{"id":8}' }],
      ['/workspace/e2e', { configId: 'inherited', server: 'project-tools', name: 'search_code', arguments: '{"query":"移动端"}' }],
    ])
  })
}
