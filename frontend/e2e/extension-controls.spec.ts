import { expect, test, type Page } from '@playwright/test'
import type { ExtensionChange, MCPStatus, SkillStatus } from '../src/api/backend'

const workDir = '/workspace/e2e'

async function open(page: Page, transport: 'web' | 'wails') {
  await page.setViewportSize({ width: 1440, height: 860 })
  await page.goto(`/e2e/app.html?fourTurns=short&nativeTools=flash&transport=${transport}`)
  await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
}

for (const transport of ['web', 'wails'] as const) {
  test(`ask_user ${transport}: skip, choice, custom answer, failed retry`, async ({ page }) => {
    await open(page, transport)
    await page.setViewportSize({ width: 390, height: 844 })
    await page.evaluate(() => {
      let fail = true
      window.__e2eHandlers.ResolveAsk = async id => {
        if (id === 'custom' && fail) {
          fail = false
          throw new Error('稍后重试')
        }
      }
      for (const id of ['custom', 'skip', 'choice']) {
        window.__e2eEmit('agent:ask', { sessionId: 'e2e-session', requestId: id, callId: `call-${id}`,
          question: `问题 ${id}`, options: id === 'skip' ? [] : ['A', 'B'] })
      }
    })
    const card = (id: string) => page.locator('.ask-inline').filter({ hasText: `问题 ${id}` })
    const custom = card('custom').getByRole('textbox')
    await custom.fill('自己的答案')
    await custom.press('Shift+Enter')
    await custom.pressSequentially('custom')
    await page.locator('.ask-drawer-head').click()
    await page.locator('.ask-drawer-head').click()
    await expect(custom).toHaveValue('自己的答案\ncustom')
    await card('skip').getByRole('button', { name: /跳\s*过/ }).click()
    await expect(card('skip')).toHaveCount(0)
    await card('choice').getByRole('button', { name: 'B', exact: true }).click()
    await custom.press('Enter')
    await expect(page.getByText(/提交回答失败/)).toBeVisible()
    await expect(custom).toHaveValue('自己的答案\ncustom')
    expect(await card('custom').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await card('custom').getByRole('button', { name: /回\s*答/ }).click()
    await expect(page.locator('.ask-drawer')).toHaveCount(0)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ResolveAsk').map(c => c.args)))
      .toEqual([['skip', '用户跳过此回答'], ['choice', 'B'], ['custom', '自己的答案\ncustom'], ['custom', '自己的答案\ncustom']])
  })

  test(`MCP and skills ${transport}: tool switches and independent project overrides`, async ({ page }) => {
    await open(page, transport)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const mcp = api.MCPStatus, skills = api.SkillStatus
      const prefs = new Map<string, string>()
      const state = (dir: unknown, source: string, kind: string, name: string, server = '') => {
        const key = `${kind}:${source}:${server}:${name}`
        const base = source === 'project' || prefs.get(`:${key}`) !== 'off'
        const mode = prefs.get(`${dir}:${key}`) ?? 'inherit'
        return { enabled: mode === 'inherit' ? base : mode === 'on', defaultEnabled: base, mode }
      }
      api.MCPStatus = async dir => {
        const result = await mcp(dir) as MCPStatus
        const servers = result.servers!, tools = result.tools!
        if (dir) {
          servers.push({ ...servers[0], scope: 'project', name: 'local' })
          tools.push({ ...tools[0], server: 'local', exposedName: 'mcp__local__read_doc' })
        }
        for (const server of servers) {
          Object.assign(server, state(dir, server.scope, 'server', server.name))
          server.active = server.enabled
          for (const tool of tools.filter(t => t.server === server.name)) {
            Object.assign(tool, state(dir, server.scope, 'tool', tool.name, server.name))
          }
        }
        return result
      }
      api.SkillStatus = async dir => {
        const result = await skills(dir) as SkillStatus
        for (const skill of result.skills!) Object.assign(skill, state(dir, skill.scope, 'skill', skill.name))
        return result
      }
      api.SetExtensionPreference = async (dir, args) => {
        const change = args as ExtensionChange
        for (const name of change.names) prefs.set(`${dir}:${change.kind}:${change.source}:${change.server ?? ''}:${name}`, change.mode)
      }
      api.ResetProjectOverrides = async (dir, section) => {
        for (const key of prefs.keys()) if (key.startsWith(`${dir}:`) && key.includes(':global:') && key.includes(':skill:') === (section === 'skills')) prefs.delete(key)
      }
    })
    const nav = (name: string) => page.getByRole('button', { name, exact: true }).click()
    const changes = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SetExtensionPreference').map(c => c.args))
    await nav('MCP（全局）')
    const row = page.locator('.mcp-row').filter({ hasText: 'project-tools' })
    const summary = row.locator('summary')
    await expect(summary).toContainText('2/2')
    await summary.click()
    await row.getByPlaceholder('搜索工具名称或描述').fill('read_doc')
    await row.getByText('匹配项关闭').click()
    await expect(summary).toContainText('1/2')
    await expect(row.getByRole('switch', { name: /read_doc/ })).not.toBeChecked()
    await nav('对话')
    await nav('这个项目的 MCP 服务器')
    const drawer = page.getByRole('dialog')
    await drawer.locator('summary').click()
    await drawer.getByRole('switch', { name: '启用 MCP 工具 local read_doc' }).click()
    await expect(drawer.locator('summary')).toContainText('0/1')
    await drawer.getByText('全局MCP', { exact: true }).click()
    await expect(drawer.getByText('添加服务器')).toHaveCount(0)
    await expect(drawer.locator('.anticon-edit, .anticon-delete')).toHaveCount(0)
    await summary.click()
    const select = async (label: string, option: string) => {
      const input = drawer.getByRole('combobox', { name: label })
      await drawer.locator('.ant-select').filter({ has: page.getByRole('combobox', { name: label }) }).click()
      await expect(input).toHaveAttribute('aria-expanded', 'true')
      const list = await input.getAttribute('aria-controls')
      await page.locator(`[id="${list}"]`).getByRole('option', { name: option, exact: true }).click()
    }
    await select('本项目使用工具 project-tools read_doc', '仅本项目开启')
    await expect(summary).toContainText('2/2')
    await select('本项目使用服务器 project-tools', '仅本项目关闭')
    await expect(summary).toHaveCount(0)
    await drawer.getByText('恢复全部跟随全局').click()
    await page.locator('.ant-popconfirm').getByRole('button', { name: /恢\s*复/ }).click()
    await expect(summary).toContainText('1/2')
    await drawer.locator('.ant-drawer-close').click()
    await expect(drawer).toBeHidden()
    await nav('这个项目的技能包')
    await drawer.getByText('全局技能', { exact: true }).click()
    await expect(drawer.locator('.anticon-edit, .anticon-delete')).toHaveCount(0)
    await select('本项目使用技能 code-review', '仅本项目关闭')
    await expect(drawer.locator('.skill-row').first()).toContainText('已停用')
    expect(await changes()).toEqual([
      ['', { scope: 'global', source: 'global', kind: 'tool', server: 'project-tools', names: ['read_doc'], mode: 'off' }],
      [workDir, { scope: 'project', source: 'project', kind: 'tool', server: 'local', names: ['read_doc'], mode: 'off' }],
      [workDir, { scope: 'project', source: 'global', kind: 'tool', server: 'project-tools', names: ['read_doc'], mode: 'on' }],
      [workDir, { scope: 'project', source: 'global', kind: 'server', names: ['project-tools'], mode: 'off' }],
      [workDir, { scope: 'project', source: 'global', kind: 'skill', names: ['code-review'], mode: 'off' }],
    ])
    expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'ResetProjectOverrides')?.args)).toEqual([workDir, 'mcp'])
    await page.setViewportSize({ width: 390, height: 844 })
    await expect.poll(() => drawer.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    const title = drawer.locator('.project-panel-title')
    const titleLayout = () => title.evaluate(el => ({
      height: el.getBoundingClientRect().height,
      labelHeight: el.querySelector('.project-panel-title-label')!.getBoundingClientRect().height,
      labelScroll: el.querySelector('.project-panel-title-label')!.scrollWidth,
      labelClient: el.querySelector('.project-panel-title-label')!.clientWidth,
      overflow: el.scrollWidth - el.clientWidth,
    }))
    const singleLine = await titleLayout()
    expect(singleLine.labelHeight).toBeLessThan(34)
    expect(singleLine.labelScroll).toBeLessThanOrEqual(singleLine.labelClient + 1)
    expect(singleLine.overflow).toBeLessThanOrEqual(1)
    await drawer.locator('.ant-drawer-close').click()
    await page.getByRole('button', { name: '打开会话列表' }).click()
    await nav('这个项目的 MCP 服务器')
    await expect(drawer.locator('.project-panel-title-label')).toHaveText('MCP（项目）')
    const mcpTitle = await titleLayout()
    expect(mcpTitle.labelHeight).toBeLessThan(34)
    expect(mcpTitle.labelScroll).toBeLessThanOrEqual(mcpTitle.labelClient + 1)
    expect(mcpTitle.overflow).toBeLessThanOrEqual(1)
    expect(await page.locator('.project-config-drawer').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
  })
}

for (const transport of ['web', 'wails'] as const) {
  test(`extension batch actions ${transport}: retain failures and skip TOML deletion`, async ({ page }) => {
    await open(page, transport)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      let servers = [
        { name: 'batch-json-a', transport: 'stdio', command: 'node', args: ['a.js'], url: '', scope: 'global', source: 'global', enabled: true, defaultEnabled: true, mode: 'inherit', shadowed: false, active: true, envKeys: [], headerKeys: [] },
        { name: 'batch-json-b', transport: 'stdio', command: 'node', args: ['b.js'], url: '', scope: 'global', source: 'global', enabled: true, defaultEnabled: true, mode: 'inherit', shadowed: false, active: true, envKeys: [], headerKeys: [] },
        { name: 'batch-toml', transport: 'stdio', command: 'node', args: ['toml.js'], url: '', scope: 'global', source: '/tmp/mcp.toml', enabled: true, defaultEnabled: true, mode: 'inherit', shadowed: false, active: true, envKeys: [], headerKeys: [] },
      ]
      let skills = [
        { name: 'batch-skill-a', directory: 'batch-skill-a', description: '批量测试 A', body: '# A', scope: 'global', path: '/tmp/skills/batch-skill-a/SKILL.md', enabled: true, defaultEnabled: true, mode: 'inherit', active: true },
        { name: 'batch-skill-b', directory: 'batch-skill-b', description: '批量测试 B', body: '# B', scope: 'global', path: '/tmp/skills/batch-skill-b/SKILL.md', enabled: true, defaultEnabled: true, mode: 'inherit', active: true },
      ]
      api.MCPStatus = async dir => ({ workDir: String(dir), servers: servers.map(item => ({ ...item })), tools: [], failures: {}, configErrors: [] })
      api.SetMCPServerEnabled = async (_, _scope, name, enabled) => {
        if (name === 'batch-json-b' && !enabled) throw new Error('模拟单项失败')
        servers = servers.map(item => item.name === name ? { ...item, enabled, active: enabled } : item)
      }
      api.DeleteMCPServer = async (_, _scope, name) => { servers = servers.filter(item => item.name !== name) }
      api.SkillStatus = async dir => ({ workDir: String(dir), globalDir: '/tmp/skills', projectDir: '', skills: skills.map(item => ({ ...item })), errors: [] })
      api.SetSkillEnabled = async (_, _scope, name, enabled) => {
        skills = skills.map(item => item.name === name ? { ...item, enabled } : item)
      }
      api.DeleteSkill = async (_, _scope, name) => { skills = skills.filter(item => item.name !== name) }
    })

    await page.getByRole('button', { name: 'MCP（全局）', exact: true }).click()
    const mcpBody = page.locator('.mcp-body')
    await expect(mcpBody.locator('.mcp-row')).toHaveCount(3)
    await mcpBody.getByRole('checkbox', { name: '全选' }).check()
    await expect(mcpBody.locator('.extension-selection-count')).toHaveText('已选 3 个')
    await mcpBody.getByRole('button', { name: '批量关闭', exact: true }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'SetMCPServerEnabled').map(call => call.args))).toEqual([
      ['', 'global', 'batch-json-a', false],
      ['', 'global', 'batch-json-b', false],
      ['', 'global', 'batch-toml', false],
    ])
    await expect(mcpBody.locator('.extension-selection-count')).toHaveText('已选 1 个')

    await mcpBody.getByRole('checkbox', { name: '全选' }).check()
    await mcpBody.getByRole('button', { name: '批量删除', exact: true }).click()
    const mcpConfirm = page.getByRole('dialog').filter({ hasText: '删除全局中选中的 2 台 MCP 服务器？' })
    await mcpConfirm.getByRole('button', { name: /删\s*除/ }).click()
    await expect(mcpBody.locator('.mcp-row')).toHaveCount(1)
    await expect(mcpBody.locator('.mcp-row')).toContainText('batch-toml')
    await expect(mcpBody.locator('.extension-selection-count')).toHaveText('已选 1 个')
    await expect(mcpBody.getByRole('button', { name: '批量删除', exact: true })).toBeDisabled()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'DeleteMCPServer').map(call => call.args))).toEqual([
      ['', 'global', 'batch-json-a'],
      ['', 'global', 'batch-json-b'],
    ])

    await page.getByRole('button', { name: '技能（全局）', exact: true }).click()
    const skillsBody = page.locator('.skills-body')
    await expect(skillsBody.locator('.skill-row')).toHaveCount(2)
    await skillsBody.getByRole('checkbox', { name: '全选' }).check()
    await skillsBody.getByRole('button', { name: '批量关闭', exact: true }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'SetSkillEnabled').map(call => call.args))).toEqual([
      ['', 'global', 'batch-skill-a', false],
      ['', 'global', 'batch-skill-b', false],
    ])
    await expect(skillsBody.locator('.extension-selection-count')).toHaveText('已选 0 个')
    await skillsBody.getByRole('checkbox', { name: '全选' }).check()
    await skillsBody.getByRole('button', { name: '批量删除', exact: true }).click()
    const skillConfirm = page.getByRole('dialog').filter({ hasText: '删除全局中选中的 2 个技能？' })
    await skillConfirm.getByRole('button', { name: /删\s*除/ }).click()
    await expect(skillsBody.locator('.skill-row')).toHaveCount(0)
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'DeleteSkill').map(call => call.args))).toEqual([
      ['', 'global', 'batch-skill-a'],
      ['', 'global', 'batch-skill-b'],
    ])
  })
}
