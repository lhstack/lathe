import { expect, test, type Page } from '@playwright/test'
import { chooseControlModel } from './control-picker'

const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true })
const toggle = (page: Page, name: string) => page.getByRole('switch', { name, exact: true })
const draft = (page: Page) => page.getByRole('textbox', { name: '主控输入' })
const log = (page: Page) => page.locator('.cc-log')
const id = expect.stringMatching(/^[0-9a-f]{32}$/)
const calls = (page: Page, method: string) => page.evaluate(name => (window as any).__e2eCalls.filter((c: any) => c.method === name).map((c: any) => c.args), method)

async function open(page: Page, options: string) {
  await page.goto(`/e2e/app.html?home&${options}`)
  await expect(draft(page)).toBeVisible()
}

async function send(page: Page, text: string) {
  await draft(page).fill(text)
  await draft(page).press('Enter')
}

async function setupProgress(page: Page) {
  await page.evaluate(() => {
    const w = window as any
    const api = w.__e2eHandlers
    const tool = { index: 0, callId: 'menu-1', name: 'control', arguments: '{"command":"status"}', content: '', error: '', status: 'running', durationMs: 0 }
    const search = { id: 's1', revision: 1, steps: [{ kind: 'search', query: '真实查询' }], status: 'running' }
    w.progress = { revision: 1, reasoning: '首个片段', text: '生成中', tools: [tool], searches: [search] }
    w.doneProgress = {
      revision: 3, reasoning: '完整推理', tools: [{ ...tool, status: 'ok', content: '运行会话数：2', durationMs: 15 }],
      searches: [{ ...search, revision: 2, status: 'ok', citations: [{ title: '测试来源', url: 'https://example.org/docs', refIds: ['turn0search0'] }] }],
    }
    api.ControlChat = (request: any) => new Promise(resolve => {
      w.progressID = request.progressId
      w.complete = (value: any) => resolve({ text: '最终回答\uE200cite\uE202turn0search0\uE201 ![图片](https://example.org/a.png) <img src="file:///tmp/a">', progress: w.doneProgress, ...value })
    })
    api.ControlProgress = async (key: string, revision: number) => {
      if (key !== w.progressID) throw new Error('跨轮次读取')
      return w.progress.revision > revision ? w.progress : null
    }
    api.StopControlReasoning = async () => w.complete({ stopped: true, text: '', progress: {
      ...w.doneProgress, tools: [{ ...tool, status: 'interrupted' }],
    } })
  })
}

for (const transport of ['wails', 'web']) {
  test(`${transport} 主控 ask_user 在本轮回答、跳过或停止，不调用项目会话接口`, async ({ page }) => {
    await open(page, `transport=${transport}`)
    await setupProgress(page)
    await page.evaluate(() => {
      const w = window as any
      w.progress = { revision: 1, ask: { sessionId: '', requestId: 'question-1', question: '请选择处理方式', options: ['保留', '导出'] } }
      w.__e2eHandlers.ResolveControlAsk = async (key: string, request: string, answer: string) => {
        if (key !== w.progressID || request !== 'question-1') throw new Error('跨轮次回答')
        w.complete({ text: `收到：${answer}` })
      }
    })
    for (const action of ['保留', '跳过', '停止推理']) {
      await send(page, `主控选择 ${action}`)
      await expect(log(page).locator('.ask-question')).toHaveText('请选择处理方式')
      await button(page, action).click()
      await expect(log(page).locator('.ask-question')).toHaveCount(0)
      await expect(button(page, '停止推理')).toHaveCount(0)
    }
    await expect(log(page)).toContainText('收到：保留')
    await expect(log(page)).toContainText('收到：用户跳过此回答')
    expect(await calls(page, 'ResolveControlAsk')).toEqual([[id, 'question-1', '保留'], [id, 'question-1', '用户跳过此回答']])
    expect(await calls(page, 'ResolveAsk')).toEqual([])
    expect(await calls(page, 'StopControlReasoning')).toEqual([[id]])
  })

  test(`${transport} 主控全局润色五版只替换草稿，隔离模型、参考附件与主控历史`, async ({ page }) => {
    await open(page, `transport=${transport}&polish&defaultSessionModel`)
    await chooseControlModel(page, 'Claude 测试')
    await send(page, '不要回放这条消息')
    await expect(log(page)).toContainText('主控回答')
    await draft(page).fill('原稿')
    await page.locator('.cc-core input[type=file]').setInputFiles({ name: 'draft.txt', mimeType: 'text/plain', buffer: Buffer.from('hello') })
    await expect(page.locator('.cc-core .composer-drafts')).toContainText('draft.txt')
    await button(page, '润色').click()
    const modal = page.getByRole('dialog', { name: '润色消息' })
    await expect(modal).toContainText('E2E Provider · E2E Model')
    await expect(modal.getByRole('tab')).toHaveCount(5)
    await modal.getByPlaceholder(/补充要求/).fill('易懂')
    await modal.locator('input[type=file]').setInputFiles({ name: 'ref.txt', mimeType: 'text/plain', buffer: Buffer.from('ref') })
    await expect(modal).toContainText('ref.txt')
    await modal.getByRole('button', { name: /重新生成/ }).click()
    await modal.getByRole('tab').nth(2).click()
    await expect(modal.locator('.polish-result:visible')).toHaveText('主控候选3 原稿 易懂')
    await button(page, '使用此版本').click()
    await button(page, '否，保留附件').click()
    await expect(draft(page)).toHaveValue('主控候选3 原稿 易懂')
    await expect(page.locator('.cc-core .composer-drafts')).not.toContainText('ref.txt')
    const sent = await calls(page, 'PolishControlDraft')
    const file = { name: 'draft.txt', mimeType: 'text/plain', base64Data: 'data:text/plain;base64,aGVsbG8=' }
    expect(sent).toEqual([
      [{ modelId: 'model-1', text: '原稿', extra: '', files: [file] }],
      [{ modelId: 'model-1', text: '原稿', extra: '易懂', files: [file, { name: 'ref.txt', mimeType: 'text/plain', base64Data: 'data:text/plain;base64,cmVm' }] }],
    ])
    expect(await calls(page, 'PolishDraft')).toEqual([])
    expect(await calls(page, 'ControlChat')).toHaveLength(1)
  })

  test(`${transport} 联网授权只属主控模型，实时推理搜索工具和引用在切页后保留`, async ({ page }) => {
    await open(page, `transport=${transport}&nativeTools=both&defaultSessionModel`)
    await expect(button(page, '润色')).toHaveCount(0)
    await chooseControlModel(page, 'E2E Model')
    const network = page.locator('.cc-core .native-tools-btn')
    await expect(network).toHaveAttribute('aria-pressed', 'false')
    await network.click()
    await toggle(page, '联网搜索').click()
    await toggle(page, '读取链接').click()
    await expect(page.locator('.native-tools-menu:visible')).toContainText('深度搜索')
    await draft(page).click()
    await setupProgress(page)
    await send(page, '核对资料')
    const request = (await calls(page, 'ControlChat'))[0][0]
    expect(request).toEqual({ progressId: id, modelId: 'model-1', history: [], text: '核对资料', nativeTools: ['web_search', 'read_url'] })
    await expect(log(page)).toContainText('生成中')
    await log(page).locator('.reasoning-toggle').click()
    await expect(log(page)).toContainText('首个片段')
    await log(page).locator('.search-card button').click()
    await expect(log(page)).toContainText('真实查询')
    await expect(log(page)).toContainText('1 个运行中')
    await page.locator('nav.rail').getByRole('button', { name: '对话', exact: true }).click()
    await expect(page.locator('.chat-head-title')).toBeVisible()
    await expect(page.locator('body')).not.toContainText('首个片段')
    await page.evaluate(() => { const w = window as any; w.progress = { ...w.doneProgress, text: '仍在生成' } })
    await page.locator('nav.rail').getByRole('button', { name: '主控中心', exact: true }).click()
    await expect(log(page)).toContainText('仍在生成')
    await log(page).locator('.tool-group > .tool-group-head').click()
    await log(page).locator('.tool-head').click()
    await expect(log(page)).toContainText('运行会话数：2')
    await page.evaluate(() => (window as any).complete({}))
    await expect(log(page).locator('.md-body a')).toHaveAttribute('href', 'https://example.org/docs')
    await expect(log(page).locator('.md-body a')).toHaveText('[1]')
    await expect(log(page).locator('img')).toHaveCount(0)
    await expect(log(page)).not.toContainText('仍在生成')
    await expect(log(page).locator('.tool-card')).toHaveCount(1)
    await log(page).locator('.search-card button').click()
    await expect(log(page)).toContainText('测试来源')
    await chooseControlModel(page, 'Claude 测试')
    await expect(network).toHaveCount(0)
    await chooseControlModel(page, 'E2E Model')
    await expect(network).toHaveAttribute('aria-pressed', 'false')
    expect((await calls(page, 'ControlProgress')).every(([key]: string[]) => key === request.progressId)).toBe(true)
    for (const method of ['SetSessionNativeTools', 'SetSessionWebSearch', 'SetSessionModel', 'ControlChatWithBash']) expect(await calls(page, method)).toEqual([])
  })

  test(`${transport} 终态失败保留已完成步骤，迟到进度不会覆盖快速完成或清空结果`, async ({ page }) => {
    await open(page, `transport=${transport}&nativeTools=pro`)
    await button(page, '联网搜索').click()
    await setupProgress(page)
    await page.evaluate(() => {
      const w = window as any
      w.__e2eHandlers.ControlProgress = () => new Promise(resolve => { w.late = () => resolve(w.progress) })
    })
    await send(page, '按轮隔离')
    await page.waitForFunction(() => !!(window as any).late)
    await page.evaluate(() => (window as any).complete({ failure: '模型断流', text: '' }))
    await expect(log(page)).toContainText('模型断流')
    await expect(log(page)).toContainText('1 次工具调用')
    await expect(draft(page)).toHaveValue('按轮隔离')
    await button(page, '清空主控记录').click()
    await page.evaluate(() => {
      const w = window as any
      w.__e2eHandlers.ControlChat = async () => ({ text: '快速完成', progress: { revision: 1, searches: w.doneProgress.searches } })
    })
    await send(page, '下一轮')
    await expect(log(page)).toContainText('快速完成')
    await page.evaluate(() => (window as any).late())
    await expect(log(page).locator('.search-card')).toHaveCount(1)
    await expect(log(page).locator('.reasoning, .tool-group')).toHaveCount(0)
    await expect(log(page)).not.toContainText('生成中')
    const requests = await calls(page, 'ControlChat')
    expect(requests[0][0].progressId).not.toBe(requests[1][0].progressId)
    expect(requests[1][0].history).toEqual([])
  })
}

test('桌面联网、附件和润色保留已开启的 Bash，不回放这些轮次', async ({ page }) => {
  await open(page, 'polish&nativeTools=read')
  await page.evaluate(() => {
    const api = (window as any).__e2eHandlers
    api.EnableControlBash = async () => ({ id: 'fixture-grant', shell: 'zsh', workDir: '/fixture' })
    api.ControlChatWithBash = async (_: string, req: any) => ({ text: `主控回答：${req.text}` })
  })
  await toggle(page, '主控 Bash').click()
  await button(page, '开启免审批 Bash').click()
  await button(page, '读取链接').click()
  await expect(page.locator('.cc-safe-turn')).toHaveCount(0)
  await page.locator('.cc-core input[type=file]').setInputFiles({ name: 'memo.txt', mimeType: 'text/plain', buffer: Buffer.from('note') })
  await expect(page.locator('.cc-core')).toContainText('memo.txt')
  await send(page, '网页内容')
  await expect(log(page)).toContainText('主控回答：网页内容')
  await button(page, '读取链接').click()
  await draft(page).fill('执行命令')
  await button(page, '润色').click()
  await button(page, '使用此版本').click()
  await expect(draft(page)).toHaveValue('主控候选1 执行命令')
  await draft(page).press('Enter')
  await expect(log(page)).toContainText('主控回答：主控候选1 执行命令')
  await expect(page.locator('.cc-core')).not.toContainText('此轮不启用')
  expect(await calls(page, 'ControlChat')).toEqual([])
  await send(page, '纯文字')
  const common = { modelId: 'model-1', progressId: id, history: [] }
  await expect.poll(() => calls(page, 'ControlChatWithBash')).toEqual([
    ['fixture-grant', { ...common, text: '网页内容', nativeTools: ['read_url'], files: [{ name: 'memo.txt', mimeType: 'text/plain', base64Data: 'data:text/plain;base64,bm90ZQ==' }] }],
    ['fixture-grant', { ...common, text: '主控候选1 执行命令' }],
    ['fixture-grant', { ...common, text: '纯文字' }],
  ])
})

test('长推理时模型右侧状态、清空入口和输入按钮在横竖屏可用', async ({ page }, info) => {
  await open(page, 'persistent&polish&webSearch')
  await setupProgress(page)
  await button(page, '联网搜索').click()
  await send(page, '长推理布局')
  await expect(log(page)).toContainText('生成中')
  await page.mouse.move(1, 1)
  for (const [width, height] of [[1440, 900], [1000, 680], [890, 680], [740, 320], [360, 780], [320, 568]]) {
    await page.setViewportSize({ width, height })
    await page.evaluate(() => new Promise<void>(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))))
    await expect.poll(() => page.locator('.cc-console').evaluate(el => {
      const pane = el.getBoundingClientRect()
      const rect = (selector: string) => el.querySelector(selector)!.getBoundingClientRect()
      const model = rect('.cc-model'), running = rect('.cc-running'), clear = rect('[aria-label="清空主控记录"]')
      const items = [model, running, clear, rect('.composer'), rect('.send-btn'), rect('.polish-button'), rect('[aria-label="联网搜索"]')]
      const issues = items.filter(b => b.width <= 0 || b.left < pane.left - 1 || b.right > pane.right + 1 || b.bottom > pane.bottom + 1).length
      const overflow = Array.from(el.querySelectorAll('.cc-head,.cc-log,.composer,.composer-actions')).filter(node => node.scrollWidth > node.clientWidth + 1).map(node => node.className)
      const position = (running.left >= model.right || running.top >= model.bottom) && clear.right >= pane.right - 38 && clear.top <= pane.top + 24
      const covered = ['.cc-running button', '.send-btn', '.polish-button', '[aria-label="联网搜索"]', '[aria-label="清空主控记录"]'].filter(selector => {
        const b = rect(selector)
        const hit = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2)
        return !hit?.closest(selector)
      })
      return { issues, overflow, position, covered }
    }), { message: `主控布局 ${width}×${height}` }).toEqual({ issues: 0, overflow: [], position: true, covered: [] })
    await page.screenshot({ path: info.outputPath(`activity-${width}.png`) })
  }
  await button(page, '停止推理').click()
  await expect(log(page)).toContainText('主控推理已停止')
  await expect(log(page)).toContainText('已中断')
  await expect(page.locator('.cc-running')).toHaveCount(0)
  await expect(button(page, '清空主控记录')).toBeEnabled()
})
