import { expect, test, type Page } from '@playwright/test'
import type { ExtensionChange, MCPStatus, SkillStatus } from '../src/api/backend'

const workDir = '/workspace/e2e'

async function open(page: Page, transport: 'web' | 'wails') {
  await page.setViewportSize({ width: 1440, height: 860 })
  await page.goto(`/e2e/app.html?fourTurns=short&nativeTools=flash&transport=${transport}`)
  await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
}

test('ask_user: full-width multiline answer above right-aligned actions', async ({ page }) => {
  await open(page, 'web')
  await page.evaluate(() => window.__e2eEmit('agent:ask', {
    sessionId: 'e2e-session', requestId: 'layout', question: '请补充你的回答',
  }))
  const card = page.locator('.ask-inline')
  const input = card.getByRole('textbox')
  await expect(card.locator('.ask-actions button')).toHaveText(['跳过', '回答'])
  await expect(input).toBeVisible()
  const singleLine = await input.evaluate(el => el.clientHeight)
  await input.fill('甲\n乙\n丙\n丁')
  await input.dispatchEvent('keydown', { key: 'Enter', code: 'Enter', isComposing: true })
  for (const width of [1440, 390, 320]) {
    await page.setViewportSize({ width, height: 844 })
    await expect.poll(() => card.evaluate(el => {
      const box = (selector: string) => el.querySelector(selector)!.getBoundingClientRect()
      const area = box('textarea'), row = box('.ask-actions')
      const skip = box('.ask-actions button:first-child'), send = box('.ask-actions button:last-child')
      return area.height > 80 && area.bottom < skip.top && skip.right < send.left &&
        Math.abs(skip.top - send.top) <= 1 && Math.abs(row.right - send.right) <= 1 &&
        Math.abs(area.width - row.width) <= 1 && el.scrollWidth <= el.clientWidth + 1 &&
        el.getBoundingClientRect().right <= innerWidth + 1
    })).toBe(true)
  }
  const fourLines = await input.evaluate(el => el.clientHeight)
  expect(fourLines).toBeGreaterThan(singleLine)
  await input.fill('甲\n乙\n丙\n丁\n戊\n己')
  await expect.poll(() => input.evaluate((el, limit) =>
    Math.abs(el.clientHeight - limit) <= 1 && el.scrollHeight > el.clientHeight, fourLines)).toBe(true)
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'ResolveAsk'))).toBe(false)
})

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

  test(`ask_user ${transport}: restore multiple, retry in option order and keep skip independent`, async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 780 })
    await page.goto(`/e2e/app.html?switchSessions&transport=${transport}`)
    await expect(page.locator('.composer textarea')).toBeVisible()
    await page.evaluate(() => {
      const ask = { sessionId: 'e2e-session', requestId: 'multi', question: '选择方向', options: ['A', 'B', 'C'], multiple: true }
      window.__e2eHandlers.PendingInteractions = async sessionId => ({ sessionId, asks: sessionId === ask.sessionId ? [ask] : [] })
      let fail = true
      window.__e2eHandlers.ResolveAsk = async id => {
        if (id === 'multi' && fail) { fail = false; throw new Error('请重试') }
      }
      window.__e2eEmit('agent:ask', ask)
    })
    const card = page.locator('.ask-inline').filter({ hasText: '选择方向' })
    await expect(card).toContainText('可多选')
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await expect(card).toHaveCount(0)
    await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
    await expect(card).toContainText('可多选')
    await page.setViewportSize({ width: 390, height: 844 })
    const send = card.getByRole('button', { name: /回\s*答/ })
    await expect(send).toBeDisabled()
    for (const name of ['C','B','B','A']) await card.getByRole('button', { name, exact: true }).click()
    await card.getByRole('textbox').fill(' 其他,内容 ')
    await page.evaluate(() => window.__e2eEmit('agent:ask', { sessionId: 'e2e-session', requestId: 'other', question: '其他问题', multiple: true }))
    await page.locator('.ask-inline').filter({ hasText: '其他问题' }).getByRole('button', { name: /跳\s*过/ }).click()
    await send.click()
    await expect(page.getByText(/提交回答失败/)).toBeVisible()
    await expect(card.locator('[aria-pressed=true]')).toHaveCount(2)
    await card.getByRole('textbox').press('Enter')
    await expect(card).toHaveCount(0)
    const answer = ['multi', JSON.stringify(['A','C','其他,内容'])]
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'ResolveAsk').map(c => c.args)))
      .toEqual([['other', '用户跳过此回答'], answer, answer])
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
    await row.getByRole('switch', { name: '匹配项工具启停' }).click()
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
    await mcpBody.getByRole('switch', { name: '全选' }).click()
    await expect(mcpBody.locator('.extension-selection-count')).toHaveText('已选 3 个')
    await mcpBody.getByRole('switch', { name: '批量启停' }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'SetMCPServerEnabled').map(call => call.args))).toEqual([
      ['', 'global', 'batch-json-a', false],
      ['', 'global', 'batch-json-b', false],
      ['', 'global', 'batch-toml', false],
    ])
    await expect(mcpBody.locator('.extension-selection-count')).toHaveText('已选 1 个')

    await mcpBody.getByRole('switch', { name: '全选' }).click()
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
    await skillsBody.getByRole('switch', { name: '全选' }).click()
    await skillsBody.getByRole('switch', { name: '批量启停' }).click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(call => call.method === 'SetSkillEnabled').map(call => call.args))).toEqual([
      ['', 'global', 'batch-skill-a', false],
      ['', 'global', 'batch-skill-b', false],
    ])
    await expect(skillsBody.locator('.extension-selection-count')).toHaveText('已选 0 个')
    await skillsBody.getByRole('switch', { name: '全选' }).click()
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

test.describe('窄屏扩展管理', () => {
  test.use({ hasTouch: true })
  for (const kind of ['skills', 'mcp'] as const) {
    test(`${kind} 长路径、混合启用和批量栏对齐`, async ({ page }) => {
      await open(page, 'web')
      const longDir = `/tmp/${'long-path-'.repeat(18)}`
      await page.evaluate(dir => {
        const api = window.__e2eHandlers
        const mcp = api.MCPStatus, skills = api.SkillStatus
        const active = new Map<string, boolean>()
        api.MCPStatus = async work => {
          const data = await mcp(work) as MCPStatus
          data.servers = ['first', 'second'].map((name, i) => ({ ...data.servers![0], name, source: `${dir}/config.json`, enabled: active.get(name) ?? i === 0 }))
          return data
        }
        api.SkillStatus = async work => {
          const data = await skills(work) as SkillStatus
          data.globalDir = dir
          data.skills = ['first', 'second'].map((name, i) => ({ ...data.skills![0], name, directory: name, path: `${dir}/${name}/SKILL.md`, enabled: active.get(name) ?? i === 0 }))
          return data
        }
        api.SetSkillEnabled = api.SetMCPServerEnabled = async (_, _scope, name, enabled) => { active.set(String(name), Boolean(enabled)) }
      }, longDir)
      await page.getByRole('button', { name: kind === 'mcp' ? 'MCP（全局）' : '技能（全局）', exact: true }).tap()
      const body = page.locator(`.${kind}-body`)
      const bar = body.locator('.extension-selection-bar')
      await bar.getByRole('switch', { name: '全选' }).tap()
      await expect(bar).toContainText('启用 1/2')
      const toggle = bar.getByRole('switch', { name: '批量启停' })
      await expect(toggle).not.toBeChecked()
      for (const width of [320, 390]) {
        await page.setViewportSize({ width, height: 760 })
        await expect.poll(() => body.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
        const bounds = await bar.evaluate(el => {
          const centers = Array.from(el.querySelectorAll('button,.extension-selection-count'), item => {
            const rect = item.getBoundingClientRect()
            return rect.top + rect.height / 2
          })
          return { spread: Math.max(...centers) - Math.min(...centers), extra: el.scrollWidth - el.clientWidth }
        })
        expect(bounds.spread).toBeLessThanOrEqual(1)
        expect(bounds.extra).toBeLessThanOrEqual(1)
      }
      const path = body.locator(kind === 'mcp' ? '.mcp-row-meta .compact-path' : '.skill-row-meta .compact-path').first()
      expect(await path.locator('code').evaluate(el => el.scrollWidth > el.clientWidth && el.scrollHeight <= el.clientHeight + 1)).toBe(true)
      await path.getByRole('button').tap()
      await expect(page.locator('.compact-path-detail')).toContainText(longDir)
      await path.getByRole('button').tap()
      await toggle.tap()
      await expect(bar).toContainText('已选 0 个')
      const method = kind === 'mcp' ? 'SetMCPServerEnabled' : 'SetSkillEnabled'
      expect(await page.evaluate(name => window.__e2eCalls.filter(c => c.method === name).map(c => c.args[3]), method)).toEqual([true, true])
    })
  }
})
