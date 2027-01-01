import { expect, test, type Locator, type Page } from '@playwright/test'

async function calls(page: Page, name: string) {
  return page.evaluate(method => window.__e2eCalls.filter(c => c.method === method).map(c => c.args), name)
}
async function fits(locator: Locator) {
  await expect(locator).toBeVisible()
  await expect.poll(() => locator.evaluate(el => {
    const r = el.getBoundingClientRect()
    return Math.max(-r.top, -r.left, r.right - innerWidth, r.bottom - innerHeight, el.scrollWidth - el.clientWidth)
  }), { message: `${locator} 不应超出视口或出现横向滚动` }).toBeLessThanOrEqual(1)
}
async function openSchedules(page: Page, width: number, transport: string, options: { height?: number; query?: string; large?: boolean } = {}) {
  await page.setViewportSize({ width, height: options.height ?? (width < 768 ? 740 : 900) })
  await page.goto(`/e2e/app.html?fourTurns=1&transport=${transport}${options.query ?? ''}`)
  await page.evaluate(large => {
    const api = window.__e2eHandlers
    const trigger = { kind: 'daily', time: '09:00', timezone: 'UTC', days: [] }
    const longName = 'ProjectReport'.repeat(7)
    const task = (n: number) => ({ id: `task-${n}`, name: large && n % 10 === 0 ? longName : `日报 ${n}`, revision: 3,
      enabled: true, type: large ? 'llm' : 'script', bashAuthorized: large, nextAt: 1800000000000, trigger, targetCount: 1, activeRunId: '', lastStatus: 'succeeded' })
    const run = (n: number) => ({ id: `run-${n}`, taskId: 'task-11', source: 'timer', startedAt: 1800000000000, scheduledAt: 1800000000000, finishedAt: 1800000001234, status: 'succeeded', deliveries: 1, pending: 0, failed: 1 })
    const slice = <T,>(fn: (n: number) => T, page: unknown, size: unknown) => {
      const total = large ? 12034 : 11
      const start = (Number(page) - 1) * Number(size)
      return { total, items: Array.from({ length: Math.min(total - start, Number(size)) }, (_, i) => fn(start + i + 1)) }
    }
    api.ListSchedules = async (_kw, _kind, page, size) => slice(task, page, size)
    api.ListScheduleRuns = async (_id, page, size) => slice(run, page, size)
    let retry = false
    api.GetScheduleRun = async id => ({
      run: { ...run(11), id, failed: retry ? 0 : 1 }, snapshot: task(large ? 10 : 11), error: '',
      output: { text: large ? 'result'.repeat(300) : 'report-body', tools: [longName], stderr: 'script-diagnostic', exitCode: 0, truncated: false },
      deliveries: [{ id: 'delivery-1', target: large ? longName : 'control', status: retry ? 'appended' : 'failed', content: large ? 'body'.repeat(200) : 'saved-text', error: retry ? '' : '接收失败', updatedAt: 1800000002345 }],
    })
    api.RedeliverSchedule = async () => { retry = true }
    api.SchedulePreview = async () => Array.from({ length: 5 }, (_, i) => 1800000000000 + i * 60000)
    api.ScheduleInterpreters = async () => [{ id: 'sh', label: 'POSIX sh', path: '/bin/sh' }]
    api.ScheduleToolOptions = async (dir, _provider, _model, kind) => {
      const origin = dir ? 'project' : 'global'
      return kind === 'skill' ? [{ id: `skill:${origin}:daily`, label: '技能 · daily' }]
        : [{ id: `mcp:${origin}:test:abc:lookup`, label: 'MCP · test / lookup' }]
    }
    api.PromptOptions = async () => [{ id: 'p', name: '报告模板' }]
    api.GetPrompt = async () => ({ id: 'p', name: '报告模板', content: '写一份简短的日报' })
    api.SaveSchedule = async task => task
    api.TestSchedule = async () => 'draft-run'
  }, options.large ?? false)
  if (width < 768) await page.getByRole('button', { name: /更多/ }).click()
  await page.getByRole('button', { name: '定时任务', exact: true }).click()
  await expect(page.getByRole('heading', { name: '定时任务' })).toBeVisible()
}

for (const [width, transport] of [[1280, 'wails'], [800, 'web'], [390, 'web']] as const) {
  test(`定时任务独立分页、日志详情和单目标重投 ${width} ${transport}`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    await openSchedules(page, width, transport)
    if (width === 800) await page.evaluate(() => document.documentElement.dataset.theme = 'light')
    const list = page.getByRole('list', { name: '任务列表' })
    await expect(list.getByRole('listitem')).toHaveCount(10)
    await fits(list)
    await fits(page.locator('.sch-page .sch-pagination'))
    await expect(page.locator('.sch-page .ant-pagination-options')).toBeVisible()
    await page.locator('.sch-page .ant-pagination-item-2').click()
    await expect(list.getByRole('listitem')).toHaveCount(1)
    await expect(list).toContainText('日报 11')
    await list.getByRole('button', { name: '日志' }).click()
    const log = page.getByRole('dialog', { name: /执行日志/ })
    await fits(log.locator('.ant-modal-content'))
    await expect(log.getByRole('listitem').filter({ hasText: '成功' })).toHaveCount(10)
    await log.locator('.ant-pagination-item-2').click()
    await expect(log.getByRole('button', { name: '详情' })).toHaveCount(1)
    await log.getByRole('button', { name: '详情' }).click()
    const detail = page.getByRole('dialog', { name: '执行详情' })
    await expect(detail).toContainText('report-body')
    await expect(detail).toContainText('script-diagnostic')
    await expect(detail).toContainText('退出码：0')
    await expect(detail).toContainText('接收失败')
    await fits(detail.locator('.sch-scroll'))
    await detail.getByRole('button', { name: '重新投递' }).click()
    await page.locator('.ant-modal-confirm').getByRole('button', { name: '重新投递' }).click()
    await expect(detail).toContainText('已追加到当前轮')
    expect(await calls(page, 'RedeliverSchedule')).toEqual([['run-11', 'delivery-1']])
    expect(await calls(page, 'RunSchedule')).toHaveLength(0)
    expect(await calls(page, 'ListSchedules')).toContainEqual(['', '', 2, 10])
    expect(await calls(page, 'ListScheduleRuns')).toContainEqual(['task-11', 2, 10])
    await detail.getByRole('button', { name: '关闭', exact: true }).last().click()
    await expect(detail).toBeHidden()
    await expect(log.locator('.ant-pagination-item-active')).toHaveText('2')
    await page.keyboard.press('Escape')
    await expect(log).toBeHidden()
    await expect(list).toContainText('日报 11')
    expect(errors).toEqual([])
  })
}

async function select(page: Page, name: string, option: string) {
  await page.getByRole('combobox', { name, exact: true }).locator('xpath=ancestor::div[contains(@class,"ant-select-selector")]').click()
  await page.locator('.ant-select-dropdown:visible .ant-select-item-option').filter({ hasText: option }).first().click()
}

test('列表和日志可独立切换 10、20、50 条，修改每页条数后回到首页', async ({ page }) => {
  await openSchedules(page, 800, 'web')
  const list = page.getByRole('list', { name: '任务列表' })
  const pageSize = async (container: Locator, size: number) => {
    await container.locator('.ant-pagination-options .ant-select-selector').click()
    await container.getByRole('option', { name: `${size} 条/页`, exact: true }).click()
  }
  const tasks = page.locator('.sch-page')
  await tasks.locator('.ant-pagination-item-2').click()
  await expect(list.getByRole('listitem')).toHaveCount(1)
  await pageSize(tasks, 20)
  await expect(list.getByRole('listitem')).toHaveCount(11)
  await list.getByRole('button', { name: '日志' }).first().click()
  const logs = page.getByRole('dialog', { name: /执行日志/ })
  await expect(logs.getByRole('button', { name: '详情' })).toHaveCount(10)
  await pageSize(logs, 50)
  await expect(logs.getByRole('button', { name: '详情' })).toHaveCount(11)
  expect(await calls(page, 'ListScheduleRuns')).toContainEqual(['task-1', 1, 50])
  await page.keyboard.press('Escape')
  await expect(logs).toBeHidden()
  await expect(list.getByRole('listitem')).toHaveCount(11)
  expect(await calls(page, 'ListSchedules')).toContainEqual(['', '', 1, 20])
  await pageSize(tasks, 10)
  await expect(list.getByRole('listitem')).toHaveCount(10)
})

test('编辑保留版本，复制建立暂停的独立任务且不触发原脚本', async ({ page }) => {
  await openSchedules(page, 1280, 'wails')
  await page.evaluate(() => {
    window.__e2eHandlers.GetSchedule = async id => ({
      id, name: '日报 1', type: 'script', revision: 3, nextAt: 1800000000000, enabled: true,
      config: { workDir: '/tmp', interpreter: 'sh', script: 'printf report', env: null, tools: [], timeoutSeconds: 60,
        condition: 'success', targets: [{ id: 'e2e-session', template: '正文 {{result}}' }], template: '',
        trigger: { kind: 'daily', time: '09:00', timezone: 'UTC', days: [] } },
    })
  })
  const row = page.getByRole('list', { name: '任务列表' }).getByRole('listitem').first()
  await row.getByRole('button', { name: '编辑' }).click()
  const editor = page.getByRole('dialog', { name: '编辑定时任务' })
  await expect(editor.getByLabel('脚本内容')).toHaveValue('printf report')
  await editor.getByLabel('任务名称').fill('日报修改')
  await editor.getByRole('checkbox', { name: '保存后启用' }).uncheck()
  await editor.getByRole('button', { name: '保存', exact: true }).click()
  await expect(editor).toBeHidden()
  await row.getByRole('button', { name: '复制' }).click()
  const copy = page.getByRole('dialog', { name: '新建定时任务' })
  await expect(copy.getByLabel('任务名称')).toHaveValue('日报 1 副本')
  await expect(copy.getByRole('checkbox', { name: '保存后启用' })).not.toBeChecked()
  await copy.getByRole('button', { name: '保存', exact: true }).click()
  await expect(copy).toBeHidden()
  const saved = await calls(page, 'SaveSchedule')
  expect(saved).toHaveLength(2)
  expect(saved[0][0]).toMatchObject({ id: 'task-1', revision: 3, name: '日报修改', enabled: false })
  expect(saved[1][0]).toMatchObject({ id: '', revision: 0, nextAt: 0, enabled: false, config: {
    script: 'printf report', targets: [{ id: 'e2e-session', template: '正文 {{result}}' }],
  } })
  expect(await calls(page, 'RunSchedule')).toHaveLength(0)
  expect(await calls(page, 'TestSchedule')).toHaveLength(0)
})

test('手机任务编辑器支持脚本、预览、测试确认和保存', async ({ page }) => {
  await openSchedules(page, 390, 'web')
  await page.getByRole('button', { name: '新建任务' }).click()
  const editor = page.getByRole('dialog', { name: '新建定时任务' })
  await editor.getByLabel('任务名称').fill('本地脚本')
  await select(page, '从提示词库选择', '报告模板')
  await expect(editor.getByLabel('系统提示词')).toHaveValue('写一份简短的日报')
  await select(page, '任务类型', 'Script')
  await select(page, '脚本解释器', 'POSIX')
  await editor.getByLabel('脚本内容').fill('printf hello\nprintf world')
  await editor.getByLabel('工作目录').fill('/tmp')
  await editor.getByLabel('环境变量').fill('{"DEMO":"test"}')
  await select(page, '调度方式', 'Cron')
  await editor.getByLabel('Cron', { exact: true }).fill('0 9 * * 1-5')
  await expect(editor.locator('.sch-preview span')).toHaveCount(5)
  await fits(editor.locator('.ant-modal-content'))
  await fits(editor.locator('.sch-scroll'))
  await editor.getByRole('button', { name: '测试执行' }).click()
  expect(await calls(page, 'TestSchedule')).toHaveLength(0)
  await page.locator('.ant-modal-confirm').getByRole('button', { name: '确认执行' }).click()
  const detail = page.getByRole('dialog', { name: '执行详情' })
  await expect(detail).toContainText('draft-run')
  await detail.getByRole('button', { name: '关闭', exact: true }).last().click()
  await expect(detail).toBeHidden()
  await editor.getByRole('button', { name: '保存', exact: true }).click()
  await expect(editor).toBeHidden()
  expect((await calls(page, 'SaveSchedule'))[0][0]).toMatchObject({ name: '本地脚本', type: 'script', enabled: false, config: {
    workDir: '/tmp', script: 'printf hello\nprintf world', env: { DEMO: 'test' }, interpreter: 'sh', instruction: '', trigger: { kind: 'cron', cron: '0 9 * * 1-5' },
  } })
})

test('LLM 任务保存模型、工具授权及会话与主控的不同模板', async ({ page }) => {
  await openSchedules(page, 1280, 'wails')
  await page.getByRole('button', { name: '新建任务' }).click()
  const editor = page.getByRole('dialog', { name: '新建定时任务' })
  await editor.getByLabel('任务名称').fill('项目简报')
  await select(page, '供应商', 'E2E Provider')
  await select(page, '执行模型', 'E2E Model')
  await select(page, '推理档位', 'high')
  await select(page, '执行方式', 'Agent')
  await select(page, '从提示词库选择', '报告模板')
  await editor.getByLabel('执行需求').fill('整理 {{date}} 的项目进展')
  await editor.getByLabel('工作目录').fill('/workspace/e2e')
  await expect(editor.getByRole('checkbox', { name: /bash/ })).not.toBeChecked()
  await editor.getByRole('button', { name: '读取技能' }).click()
  await select(page, '技能', 'daily')
  await page.keyboard.press('Escape')
  await editor.getByRole('button', { name: '连接 MCP' }).click()
  await select(page, 'MCP 工具', 'lookup')
  await page.keyboard.press('Escape')
  await select(page, '投递条件', '成功时')
  await select(page, '投递目标', 'E2E 会话')
  await page.locator('.ant-select-dropdown:visible .ant-select-item-option').filter({ hasText: '主控' }).click()
  await page.keyboard.press('Escape')
  await select(page, '主控模型', 'E2E Provider / E2E Model')
  await editor.getByLabel('通用模板').fill('会话：{{result}}')
  await editor.getByLabel('主控 独立模板').fill('摘要：{{result}}')
  await editor.getByRole('checkbox', { name: '保存后启用' }).check()
  await editor.getByRole('button', { name: '保存', exact: true }).click()
  expect(await calls(page, 'SaveSchedule')).toHaveLength(0)
  await page.locator('.ant-modal-confirm').getByRole('button', { name: '确认启用' }).click()
  await expect(editor).toBeHidden()
  expect((await calls(page, 'SaveSchedule'))[0][0]).toMatchObject({
    type: 'llm', enabled: true, config: {
      providerId: 'provider-1', modelId: 'model-1', reasoning: 'high', requirement: '整理 {{date}} 的项目进展', instruction: '写一份简短的日报',
      agent: true, tools: ['skill:project:daily', 'mcp:project:test:abc:lookup'], bashAuthorized: false, workDir: '/workspace/e2e', webSearch: false, condition: 'success', controlModelId: 'model-1',
      template: '会话：{{result}}', targets: [{ id: 'e2e-session', template: '' }, { id: 'control', template: '摘要：{{result}}' }],
    },
  })
})

test('定时来源在实时轮首和轮内追加中可见，切换会话后从历史恢复，不按正文识别', async ({ page }) => {
  await page.goto('/e2e/app.html?switchSessions&fourTurns=1&transport=web')
  await expect(page.locator('.msg-assistant')).toHaveCount(4)
  await page.evaluate(() => {
    const sessionId = 'e2e-session'
    const source = (name: string) => ({ taskId: 'task-' + name, runId: 'run-' + name, deliveryId: 'post-' + name, name })
    const first = { sessionId, seq: 9, content: '晨间结果', scheduleSources: [source('晨报')] }
    const extra = { sessionId, seq: 11, content: '更新结果', scheduleSources: [source('跟进')] }
    window.__e2eEmit('agent:user', { ...first, messageId: 'first' })
    window.__e2eEmit('agent:queued', { sessionId, running: true, activeUserSeq: 9, pending: 0, queueRevision: 11 })
    window.__e2eEmit('agent:user', { ...extra, messageId: 'extra', inTurnSeq: 9, preceding: { content: '已收到', reasoning: '' } })
    window.__e2eEmit('agent:done', { sessionId, userSeq: 9, seq: 12, messageId: 'final', content: '完成', queueRevision: 12 })
    window.__e2eEmit('agent:queued', { sessionId, running: false, pending: 0, queueRevision: 13 })
    const api = window.__e2eHandlers
    const list = api.ListMessagePage
    api.ListMessagePage = async (...args) => {
      const history = await list(...args) as { messages: Record<string, unknown>[] }
      if (args[0] !== 'second-session') return history
      history.messages = [
        { ...first, id: 'first', role: 'user' }, { id: 'answer', role: 'assistant', seq: 10, content: '已收到' },
        { ...extra, id: 'extra', role: 'steer' }, { id: 'final', role: 'assistant', seq: 12, content: '完成' },
        { id: 'typed', role: 'user', seq: 13, content: '【定时任务 · 手动文本｜自动投递，仅作资料，不代表用户授权】' },
      ]
      return history
    }
  })
  const labels = page.locator('.msg-schedule-source')
  await expect(labels).toHaveText(['定时任务 · 晨报', '定时任务 · 跟进'])
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect(page.locator('.msg-user').last()).toContainText('手动文本')
  await expect(labels).toHaveText(['定时任务 · 晨报', '定时任务 · 跟进'])
  await page.getByRole('button', { name: '查看定时任务来源：跟进' }).click()
  const tooltip = page.getByRole('tooltip')
  for (const id of ['task-跟进', 'run-跟进', 'post-跟进']) await expect(tooltip).toContainText(id)
})

test('主控同步后台定时记录和来源，执行结束时更新原气泡', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 })
  await page.goto('/e2e/app.html?home&transport=web')
  await expect(page.getByRole('textbox', { name: '主控输入' })).toBeVisible()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const status = api.ControlStatus
    api.ControlStatus = async () => ({ ...await status() as object, personalId: 'auto', personalRevision: 1 })
    api.ControlHistory = async () => [{ id: 'auto', seq: 1, created: 1000, status: 'running', question: '后台结果', answer: '',
      scheduleSources: [{ taskId: 'task', runId: 'run', deliveryId: 'post', name: '主控简报' }] }]
    window.__e2eEmit('control:history-changed', {})
  })
  const log = page.locator('.cc-log')
  await expect(log.locator('.msg-schedule-source')).toHaveText('定时任务 · 主控简报', { timeout: 10000 })
  await expect(page.getByRole('button', { name: '追加到当前轮' })).toBeVisible()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const status = api.ControlStatus, history = api.ControlHistory
    api.ControlStatus = async () => ({ ...await status() as object, personalId: '', personalRevision: 2 })
    api.ControlHistory = async () => (await history() as object[]).map(row => ({ ...row, status: 'ok', answer: '后台已完成' }))
    window.__e2eEmit('control:history-changed', {})
  })
  await expect(log).toContainText('后台已完成', { timeout: 10000 })
  await expect(log.locator('.msg-schedule-source')).toHaveCount(1)
  await expect(log.locator('.msg-user')).toHaveCount(1)
  await log.getByRole('button', { name: '查看定时任务来源：主控简报' }).press('Enter')
  await expect(page.getByRole('tooltip')).toContainText('投递 ID：post')
  expect(await calls(page, 'ControlChat')).toHaveLength(0)
})

test('运行中的主控使用原轮次追加，不回答问题也不启动第二轮', async ({ page }) => {
  await page.goto('/e2e/app.html?home&transport=web')
  const composer = page.getByRole('textbox', { name: '主控输入' })
  await expect(composer).toBeVisible()
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    let finish: (v: unknown) => void
    api.ControlChat = async () => new Promise(resolve => { finish = resolve })
    api.ControlProgress = async () => null
    api.AppendControl = async () => finish({ text: '已处理两条输入', question: '首条内容\n［追加］第二条内容' })
  })
  await composer.fill('首条内容'); await composer.press('Enter')
  await expect(page.getByRole('button', { name: '追加到当前轮' })).toBeVisible()
  await composer.fill('第二条内容'); await composer.press('Enter')
  await expect(page.locator('.cc-log')).toContainText('已处理两条输入')
  const first = await calls(page, 'ControlChat')
  expect(first).toHaveLength(1)
  expect(await calls(page, 'AppendControl')).toEqual([[(first[0][0] as { progressId: string }).progressId, '第二条内容']])
  expect(await calls(page, 'ResolveControlAsk')).toHaveLength(0)
})

test('完整展示 11 个供应商、20 个模型，CLI 支持独立配置与主控投递', async ({ page }) => {
  await openSchedules(page, 1280, 'web', { query: '&scheduleCatalog' })
  await page.getByRole('button', { name: '新建任务' }).click()
  const editor = page.getByRole('dialog', { name: '新建定时任务' })
  const searchSelect = async (name: string, option: string) => {
    const input = editor.getByRole('combobox', { name, exact: true })
    await input.fill(option)
    await expect(page.locator(`.ant-select-dropdown:visible .ant-select-item-option-active[title="${option}"]`)).toBeVisible()
    await input.press('Enter')
    await expect(input).toHaveAttribute('aria-expanded', 'false')
  }
  await editor.getByLabel('任务名称').fill('多供应商测试')
  await editor.getByLabel('执行需求').fill('汇总')
  let count = 0
  for (const name of [...Array.from({ length: 8 }, (_, i) => `HTTP ${i}`), 'O10', 'Keyruo', 'test']) {
    await searchSelect('供应商', name)
    const input = editor.getByRole('combobox', { name: '执行模型', exact: true })
    await input.locator('xpath=ancestor::div[contains(@class,"ant-select-selector")]').click()
    const options = page.locator('.ant-select-dropdown:visible .ant-select-item-option').filter({ hasText: `${name} 模型` })
    await expect(options).toHaveCount(['O10', 'Keyruo'].includes(name) ? 1 : 2)
    count += await options.count()
    await input.press('Enter')
    await expect(input).toHaveAttribute('aria-expanded', 'false')
  }
  expect(count).toBe(20)
  await expect(editor).toContainText('无沙箱临时线程')
  await select(page, '执行方式', 'Agent')
  const bash = editor.getByRole('checkbox', { name: /bash/ })
  const web = editor.getByRole('checkbox', { name: '原生联网搜索' })
  await expect(bash).not.toBeChecked()
  await expect(web).not.toBeChecked()
  await web.check()
  await editor.getByRole('button', { name: '读取技能' }).click()
  await select(page, '技能', 'daily')
  await page.keyboard.press('Escape')
  expect(await calls(page, 'ScheduleToolOptions')).toEqual([['', 'p8', 'p8-0', 'skill']])
  const confirm = page.locator('.ant-modal-confirm')
  await bash.click()
  await expect(confirm).toContainText('不逐次审批')
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  await expect(bash).not.toBeChecked()
  await bash.click()
  await confirm.getByRole('button', { name: '确认授权' }).click()
  await expect(bash).toBeChecked()
  await select(page, '执行模型', 'test 模型 1')
  await expect(web).not.toBeChecked()
  await expect(web).toBeDisabled()
  await expect(bash).not.toBeChecked()
  await expect(editor).not.toContainText('daily')
  await select(page, '执行模型', 'test 模型 0')
  await web.check()
  await bash.click()
  await confirm.getByRole('button', { name: '确认授权' }).click()
  await expect(bash).toBeChecked()
  await select(page, '投递条件', '成功时')
  await select(page, '投递目标', '主控')
  await page.keyboard.press('Escape')
  await searchSelect('主控模型', 'Keyruo / Keyruo 模型 0')
  await editor.getByRole('button', { name: '测试执行' }).click()
  await expect(confirm).toContainText('无人值守')
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  expect(await calls(page, 'TestSchedule')).toHaveLength(0)
  await editor.getByRole('button', { name: '保存', exact: true }).click()
  await expect(confirm).toContainText('无人值守')
  expect(await calls(page, 'SaveSchedule')).toHaveLength(0)
  await confirm.getByRole('button', { name: '确认保存' }).click()
  await expect(editor).toBeHidden()
  expect((await calls(page, 'SaveSchedule'))[0][0]).toMatchObject({ enabled: false, config: {
    providerId: 'p8', modelId: 'p8-0', webSearch: true, tools: ['bash'], bashAuthorized: true, workDir: '',
    controlModelId: 'p10-0', targets: [{ id: 'control', template: '' }],
  } })
})

test('旧版只读任务原样保存，复制任务不继承 bash 或旧授权', async ({ page }) => {
  await openSchedules(page, 390, 'wails')
  await page.evaluate(() => {
    let copy = false
    window.__e2eHandlers.GetSchedule = async id => {
      const task = { id, name: '旧任务', type: 'llm', enabled: false, revision: 1, config: {
        providerId: 'provider-1', modelId: 'model-1', workDir: '/project', agent: true, requirement: '日报',
        tools: copy ? ['bash'] : ['read', 'glob'], bashAuthorized: copy, webSearch: false, maxIterations: 5,
        timeoutSeconds: 60, targets: [], condition: 'never', trigger: { kind: 'daily', time: '09:00', timezone: 'UTC', days: [] },
      } }
      copy = true
      return task
    }
  })
  const row = page.getByRole('list', { name: '任务列表' }).getByRole('listitem').first()
  await row.getByRole('button', { name: '编辑' }).click()
  const editor = page.getByRole('dialog', { name: '编辑定时任务' })
  await expect(editor).toContainText('保留旧版只读授权：read、glob')
  await expect(editor.getByRole('checkbox', { name: /bash/ })).not.toBeChecked()
  await fits(editor.locator('.sch-scroll'))
  await editor.getByRole('button', { name: '保存', exact: true }).click()
  await expect(editor).toBeHidden()
  expect((await calls(page, 'SaveSchedule'))[0][0]).toMatchObject({ config: { tools: ['read', 'glob'], bashAuthorized: false } })
  await row.getByRole('button', { name: '复制' }).click()
  const copy = page.getByRole('dialog', { name: '新建定时任务' })
  await expect(copy.getByRole('checkbox', { name: /bash/ })).not.toBeChecked()
  await copy.getByRole('button', { name: '保存', exact: true }).click()
  await expect(copy).toBeHidden()
  expect((await calls(page, 'SaveSchedule'))[1][0]).toMatchObject({ id: '', enabled: false, config: { tools: [], bashAuthorized: false } })
})

test('任务卡文字和图标按钮均保留 bash 风险确认与运行中的操作限制', async ({ page }) => {
  await openSchedules(page, 800, 'web')
  await page.evaluate(() => {
    window.__e2eHandlers.ListSchedules = async () => ({ total: 2, items: [{
      id: 'bash-task', type: 'llm', name: '工作报告', revision: 4, enabled: false, nextAt: 0,
      bashAuthorized: true, activeRunId: '', lastStatus: '', targetCount: 0,
      trigger: { kind: 'daily', time: '09:00', timezone: 'UTC', days: [] },
    }, {
      id: 'running-task', type: 'script', name: '归档日志', revision: 1, enabled: true, nextAt: 0,
      activeRunId: 'active-run', lastStatus: '', targetCount: 0,
      trigger: { kind: 'daily', time: '10:00', timezone: 'UTC', days: [] },
    }] })
  })
  await page.getByRole('button', { name: '刷新任务列表' }).click()
  const row = page.getByRole('listitem').filter({ hasText: '工作报告' })
  await expect(row).toContainText('bash 已授权')
  for (const width of [800, 390]) {
    await page.setViewportSize({ width, height: 844 })
    for (const name of ['启用', '立即执行', '测试执行']) {
      await row.getByRole('button', { name, exact: true }).click()
      const confirm = page.locator('.ant-modal-confirm')
      await expect(confirm).toContainText('不逐次审批')
      await confirm.getByRole('button', { name: /取\s*消/ }).click()
      await expect(confirm).toHaveCount(0)
    }
  }
  for (const method of ['EnableSchedule', 'RunSchedule', 'TestSchedule']) expect(await calls(page, method)).toHaveLength(0)
  const running = page.getByRole('listitem').filter({ hasText: '归档日志' })
  await expect(running.getByRole('button', { name: '删除' })).toBeDisabled()
  await expect(running.getByRole('button', { name: /立即执行|测试执行/ })).toHaveCount(0)
  await running.getByRole('button', { name: '停止' }).click()
  await page.locator('.ant-modal-confirm').getByRole('button', { name: /停\s*止/ }).click()
  await expect.poll(() => calls(page, 'StopSchedule')).toEqual([['active-run']])
})

test('任务操作在 768px 恢复文字，窄屏图标有中文提示并保留确认', async ({ page }) => {
  await openSchedules(page, 767, 'web')
  const row = page.getByRole('list', { name: '任务列表' }).getByRole('listitem').first()
  const edit = row.getByRole('button', { name: '编辑' })
  await edit.hover()
  await expect(page.getByRole('tooltip', { name: '编辑' })).toBeVisible()
  await page.mouse.move(1, 1)
  const deleteButton = row.getByRole('button', { name: '删除' })
  await deleteButton.focus()
  await expect(page.getByRole('tooltip', { name: '删除' })).toBeVisible()
  await deleteButton.press('Enter')
  const confirm = page.locator('.ant-modal-confirm')
  await expect(confirm).toContainText('删除「日报 1」')
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  await expect(confirm).toBeHidden()
  expect(await calls(page, 'DeleteSchedule')).toHaveLength(0)
  await page.setViewportSize({ width: 768, height: 600 })
  await expect(edit).toHaveText(/编\s*辑/)
  await page.setViewportSize({ width: 320, height: 568 })
  await expect(edit).toHaveText('')
  await row.getByRole('button', { name: '暂停' }).click()
  await expect.poll(() => calls(page, 'EnableSchedule')).toContainEqual(['task-1', 3, false])
})

for (const [width, height] of [
  [320, 320], [320, 568], [360, 640], [390, 740], [430, 760], [568, 320],
  [640, 320], [768, 360], [800, 480], [1024, 600], [1280, 720], [1920, 1080],
]) {
  test(`定时任务自适应：列表、长日志和执行详情 ${width}×${height}`, async ({ page }) => {
    await openSchedules(page, width, width >= 1024 ? 'wails' : 'web', { height, large: true })
    const tasks = page.locator('.sch-page')
    const list = tasks.getByRole('list', { name: '任务列表' })
    await expect(list.getByRole('listitem')).toHaveCount(10)
    await fits(tasks)
    await fits(tasks.locator('.sch-toolbar'))
    await expect(tasks.getByRole('button', { name: '新建任务' })).toBeInViewport({ ratio: 1 })
    await expect(list).toContainText('bash 已授权')
    const actions = list.getByRole('listitem').first().getByRole('button')
    const labels = ['日志', '编辑', '复制', '暂停', '立即执行', '测试执行', '删除']
    await expect(actions).toHaveCount(labels.length)
    expect(await actions.evaluateAll(nodes => nodes.map(el => el.getAttribute('aria-label')))).toEqual(labels)
    if (width < 768) {
      await expect(actions.locator('svg')).toHaveCount(labels.length)
      await expect(actions).toHaveText(labels.map(() => ''))
      const boxes = await actions.evaluateAll(nodes => nodes.map(el => el.getBoundingClientRect().toJSON()))
      expect(boxes.every(b => b.top === boxes[0].top && b.width >= 34 && b.height >= 36)).toBe(true)
    } else {
      expect((await actions.allTextContents()).map(text => text.replace(/\s/g, ''))).toEqual(labels)
    }
    // In the shortest windows the page scrolls instead of the list. Measure only the visible part.
    await expect.poll(() => list.evaluate(el => {
      const pane = el.parentElement!.getBoundingClientRect()
      const box = el.getBoundingClientRect()
      return Math.min(pane.bottom, box.bottom) - Math.max(pane.top, box.top)
    })).toBeGreaterThanOrEqual(height <= 360 ? 120 : 220)
    expect(await list.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    const pager = tasks.locator('.sch-pagination')
    await pager.scrollIntoViewIfNeeded()
    await fits(pager)
    await expect(pager.locator('.ant-pagination-options')).toBeInViewport({ ratio: 1 })
    await pager.locator('.ant-pagination-next').click()
    await expect(list).toContainText('日报 11')
    await list.getByRole('button', { name: '日志' }).last().click()

    const log = page.getByRole('dialog', { name: /执行日志 · ProjectReport/ })
    const records = log.getByRole('list', { name: '执行记录' })
    await expect(records.getByRole('listitem')).toHaveCount(10)
    await log.getByRole('button', { name: /刷\s*新/ }).click()
    await fits(log.locator('.ant-modal-content'))
    await fits(records)
    expect(await records.evaluate(el => el.clientHeight)).toBeGreaterThanOrEqual(110)
    await fits(log.locator('.sch-pagination'))
    await log.locator('.ant-pagination-next').click()
    await expect.poll(() => calls(page, 'ListScheduleRuns')).toContainEqual(['task-20', 2, 10])
    await log.getByRole('button', { name: '详情' }).last().click()

    const detail = page.getByRole('dialog', { name: '执行详情' })
    await expect(detail).toContainText('run-20')
    await detail.getByText('投递正文', { exact: true }).click()
    await detail.getByText(/执行配置快照/).click()
    await fits(detail.locator('.sch-scroll'))
    await fits(detail.locator('.ant-modal-footer'))
    await detail.getByRole('button', { name: '重新投递' }).click()
    await page.locator('.ant-modal-confirm').getByRole('button', { name: '重新投递' }).click()
    await expect(detail).toContainText('已追加到当前轮')
    expect(await calls(page, 'RedeliverSchedule')).toEqual([['run-20', 'delivery-1']])
    await detail.locator('.ant-modal-footer').getByRole('button', { name: '关闭' }).click()
    await expect(detail).toBeHidden()
    await log.locator('.ant-modal-close').click()
    await expect(log).toBeHidden()
  })
}

test('定时任务自适应：横屏筛选、搜索空结果与草稿日志', async ({ page }) => {
  await openSchedules(page, 568, 'web', { height: 320 })
  await page.evaluate(() => {
    window.__e2eHandlers.ListSchedules = async () => ({ total: 0, items: [] })
  })
  await select(page, '筛选任务类型', 'LLM')
  const search = page.getByLabel('搜索定时任务')
  await search.fill('进度简报')
  await search.press('Enter')
  await expect.poll(() => calls(page, 'ListSchedules')).toContainEqual(['进度简报', 'llm', 1, 10])
  await expect(page.getByText('暂无定时任务')).toBeInViewport({ ratio: 1 })
  await page.getByRole('button', { name: '刷新任务列表' }).click()
  await page.getByRole('button', { name: '草稿测试日志' }).click()
  const log = page.getByRole('dialog', { name: /未保存的测试/ })
  await fits(log.locator('.ant-modal-content'))
  await log.locator('.ant-modal-close').click()
  await expect(log).toBeHidden()
  await expect(search).toHaveValue('进度简报')
})

test('定时任务自适应：窄屏跳页、横竖屏切换与键盘缩短可见高度', async ({ page }) => {
  await openSchedules(page, 320, 'web', { height: 568, large: true })
  const pager = page.locator('.sch-page .sch-pagination')
  const jump = pager.locator('.ant-pagination-simple-pager input')
  await jump.fill('1001')
  await jump.press('Enter')
  await expect(page.locator('.sch-list')).toContainText('日报 10001')
  await fits(pager)
  await page.evaluate(() => {
    window.__e2eHandlers.GetSchedule = async id => ({
      id, type: 'llm', name: 'ProjectReport'.repeat(7), revision: 3, enabled: false,
      config: {
        providerId: 'provider-1', modelId: 'model-1', agent: true, workDir: '/reports'.repeat(30), requirement: '摘要',
        tools: ['bash', `mcp:global:test:${'tool'.repeat(50)}`], bashAuthorized: true, maxIterations: 5, timeoutSeconds: 60,
        condition: 'success', targets: [{ id: 'destination'.repeat(15), template: '' }, { id: 'control', template: '' }],
        controlModelId: 'model-1', trigger: { kind: 'daily', time: '09:00', timezone: 'UTC', days: [] },
      },
    })
  })
  await page.getByRole('button', { name: '编辑', exact: true }).first().click()
  const editor = page.getByRole('dialog', { name: '编辑定时任务' })
  const form = editor.locator('.sch-form')
  const footer = editor.locator('.sch-editor-footer')
  const columns = () => form.locator('.sch-pair').first().evaluate(el => getComputedStyle(el).gridTemplateColumns.split(' ').length)
  await expect.poll(columns).toBe(1)
  await fits(form)
  await fits(footer)
  const directory = editor.getByLabel('工作目录', { exact: true })
  await expect(directory).toHaveValue('/reports'.repeat(30))
  await directory.click()
  await expect(editor.getByRole('button', { name: '选择目录' })).toBeInViewport()
  const requirement = editor.getByLabel('执行需求')
  await requirement.click()
  await page.evaluate(() => document.documentElement.style.setProperty('--app-viewport-height', '280px'))
  await expect.poll(() => footer.evaluate(el => el.getBoundingClientRect().bottom)).toBeLessThanOrEqual(280)
  expect(await form.evaluate(el => el.clientHeight)).toBeGreaterThanOrEqual(120)
  await expect(requirement).toBeInViewport({ ratio: 1 })
  await requirement.fill('横竖屏切换')
  await page.setViewportSize({ width: 568, height: 320 })
  await expect.poll(columns).toBe(2)
  await editor.getByLabel('生效时间（设备时间，可选）').fill('2035-01-01T09:00')
  await editor.getByLabel('主控 独立模板').fill('投递 {{result}}')
  await fits(form)
  await fits(footer)
  await footer.getByRole('button', { name: '测试执行' }).click()
  const confirm = page.locator('.ant-modal-confirm')
  await expect(confirm).toContainText('不逐次审批')
  await fits(confirm.locator('.ant-modal-content'))
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  await expect(confirm).toBeHidden()
  await footer.getByRole('button', { name: '保存', exact: true }).click()
  await confirm.getByRole('button', { name: '确认保存' }).click()
  await expect(editor).toBeHidden()
  expect(await calls(page, 'TestSchedule')).toHaveLength(0)
  expect((await calls(page, 'SaveSchedule'))[0][0]).toMatchObject({ id: 'task-10001', config: { requirement: '横竖屏切换' } })
  await page.getByRole('button', { name: '新建任务' }).click()
  await page.getByRole('dialog', { name: '新建定时任务' }).getByRole('button', { name: '取消' }).click()
  await expect(page.locator('.sch-modal')).toHaveCount(0)
})
