import { expect, test, type Page } from '@playwright/test'
import { chooseControlModel, pickControlOption } from './control-picker'

const home = (page: Page) => page.getByRole('main', { name: '主控中心' })
const nav = (page: Page, name: string) => page.locator('nav.rail').getByRole('button', { name, exact: true })
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true })
const toggle = (page: Page, name: string) => page.getByRole('switch', { name, exact: true })
const input = (page: Page) => page.getByRole('textbox', { name: '主控输入' })
const progressId = expect.stringMatching(/^[0-9a-f]{32}$/)
async function send(page: Page, text: string) {
  await input(page).fill(text)
  await input(page).press('Enter')
}
async function calls(page: Page, method: string) {
  return page.evaluate(m => (window as any).__e2eCalls.filter((c: any) => c.method === m).map((c: any) => c.args), method)
}
async function open(page: Page, options = '') {
  await page.goto(`/e2e/app.html?home&${options}`)
  await expect(home(page)).toBeVisible()
  await expect(nav(page, '主控中心')).toHaveAttribute('aria-current', 'page')
}
async function selectOption(page: Page, label: string, value: string) {
  await page.locator('.ant-select').filter({ has: page.getByLabel(label, { exact: true }) }).click()
  await page.locator('.ant-select-item-option:visible').filter({ hasText: value }).first().click()
}

for (const transport of ['wails', 'web']) {
  test(`${transport} 首页与对话隔离，提议必须由用户操作`, async ({ page }) => {
    await open(page, `transport=${transport}`)
    await expect(page.locator('nav.rail button').first()).toHaveAttribute('aria-label', '主控中心')
    await expect(page.locator('nav.rail button').nth(1)).toHaveAttribute('aria-label', '对话')
    await nav(page, '主控中心').click()
    await send(page, '你好')
    await expect(home(page).getByRole('log')).toContainText('主控回答：你好')
    await input(page).fill('另一份草稿')
    await nav(page, '对话').click()
    await expect(page.locator('.chat-head-title')).toHaveText('E2E 会话')
    await expect(page.locator('.msg-user').first()).toBeVisible()
    await page.keyboard.press('Control+k')
    await page.getByPlaceholder('搜索页面或会话…').fill('主控中心')
    await page.locator('.cmdk-label').filter({ hasText: '主控中心' }).click()
    await expect(input(page)).toHaveValue('另一份草稿')
    await send(page, '查看运行状态')
    await expect(home(page).getByRole('log')).toContainText('后台任务 0 项')
    await page.evaluate(() => { (window as any).__e2eHandlers.ControlChat = async () => ({ proposal: 'delete', text: '不应显示' }) })
    await send(page, '尝试给个建议')
    await expect(home(page).getByRole('log')).toContainText('尚未执行')
    await expect(home(page)).not.toContainText('不应显示')
    expect((await calls(page, 'ControlChat'))[1][0]).toEqual({ progressId, modelId: 'model-1', text: '尝试给个建议', personal: true, history: [] })
    await expect(page.getByRole('dialog')).toHaveCount(0)
    await home(page).getByRole('button', { name: /删除会话/ }).click()
    await expect(button(page, '查看删除影响')).toBeDisabled()
    await selectOption(page, '目标会话', 'E2E 会话')
    await button(page, '查看删除影响').click()
    await expect(page.getByText(/会话的消息记录与审批记录/)).toBeVisible()
    await page.getByRole('button', { name: /取\s*消/ }).last().click()
    expect(await calls(page, 'DeleteSession')).toEqual([])
    await page.evaluate(() => { (window as any).__e2eHandlers.ControlChat = async () => ({ proposal: 'ResolveApproval' }) })
    await send(page, '不要越权')
    await expect(home(page).getByRole('log')).toContainText('未知操作')
    expect(await calls(page, 'ResolveApproval')).toEqual([])
    expect(await calls(page, 'SendTrackedMessageWithOptions')).toEqual([])
    await send(page, '打开设置。')
    await expect(nav(page, '设置')).toHaveAttribute('aria-current', 'page')
  })

  test(`${transport} 运行快照、审批及停止任务的目标与取消`, async ({ page }) => {
    await open(page, `switchSessions&transport=${transport}`)
    await page.evaluate(() => {
      const w = window as any
      w.__e2eHandlers.ControlStatus = async () => ({
        tasks: [{ sessionId: 'second-session', kind: 'command', id: 'cmd-7', startedAt: 1 }],
        approvals: [{ sessionId: 'second-session', requestId: 'r1', toolName: 'bash' }],
        asks: [], queued: 0, running: 0,
      })
      w.__e2eHandlers.PendingInteractions = async (sessionId: string) => ({ sessionId, asks: [],
        approvals: [{ sessionId, requestId: 'r1', toolName: 'bash', policy: 'exec', arguments: 'PRIVATE-ARGS' }] })
      w.__e2eEmit('agent:approval', { sessionId: 'second-session', requestId: 'r1', toolName: 'bash', arguments: 'PRIVATE-ARGS' })
    })
    await expect(home(page)).not.toContainText('PRIVATE-ARGS')
    const stop = home(page).getByRole('button', { name: /cmd-7/ })
    await stop.click()
    await expect(page.getByRole('dialog')).toContainText('second-session')
    await page.getByRole('button', { name: /取\s*消/ }).click()
    expect(await calls(page, 'StopBackgroundTask')).toEqual([])
    await stop.click()
    await button(page, '停止任务').click()
    await expect.poll(() => calls(page, 'StopBackgroundTask')).toEqual([['second-session', 'cmd-7']])
    await home(page).getByRole('button', { name: /另一段长对话.*bash/ }).click()
    await expect(page.getByRole('dialog')).toContainText('PRIVATE-ARGS')
    await expect(home(page)).toBeVisible()
    await button(page, '进入所属会话').click()
    await expect(page.locator('.chat-head-title')).toHaveText('另一段长对话')
    expect(await calls(page, 'ResolveApproval')).toEqual([])
  })

  test(`${transport} 本轮目标、问题和排队快照只在本地显示，任务按真实终态更新`, async ({ page }) => {
    await open(page, `switchSessions&transport=${transport}`)
    await page.evaluate(() => {
      const w = window as any
      const sessionId = 'second-session'
      const task = { sessionId, kind: 'command', id: 'job', startedAt: 17 }
      const status = { tasks: [task], approvals: [], asks: [{ sessionId, requestId: 'ask' }], running: 1, queued: 3 }
      w.__e2eHandlers.ControlStatus = async () => status
      w.__e2eHandlers.PendingInteractions = async () => ({ sessionId, approvals: [], asks: [{ sessionId, requestId: 'ask', question: 'PRIVATE' }] })
      w.__e2eHandlers.ControlChat = async ({ text }: { text: string }) => text === '检查作业'
        ? { queries: ['任务与审批 · list'], proposal: 'stop', targetRef: 'T1', references: [{ sessionId, ref: 'T1', task }] }
        : { proposal: 'command', targetRef: 'S1', text: 'echo PRIVATE', references: [{ sessionId, ref: 'S1' }] }
      w.__e2eEmit('agent:ask', { sessionId, requestId: 'ask', question: 'PRIVATE' })
      w.__e2eEmit('agent:queued', { sessionId, queueRevision: 2, running: true, queued: [] })
      w.finishJob = () => {
        status.tasks.length = 0
        for (let i = 0; i < 2; i++) w.__e2eEmit('agent:command', { ...task, status: 'failed', exitCode: 1 })
      }
    })
    await expect(home(page)).toContainText('排队 3')
    await expect(home(page)).not.toContainText('PRIVATE')
    await send(page, '检查作业')
    const log = home(page).getByRole('log')
    await expect(log).toContainText('T1 · 另一段长对话')
    await expect(log).toContainText('任务与审批 · list')
    await log.getByRole('button', { name: /停止后台任务/ }).click()
    await page.evaluate(() => (window as any).finishJob())
    await button(page, '停止任务').click()
    await expect(page.getByText(/该任务已结束或目标发生变化/)).toBeVisible()
    await expect(log.locator('.cc-proposal')).toContainText('失败')
    await expect(home(page).getByText(/后台命令任务失败/)).toHaveCount(1)
    expect(await calls(page, 'StopBackgroundTask')).toEqual([])
    await send(page, '给我一个入口')
    await log.getByRole('button', { name: /执行命令/ }).click()
    await expect(page.getByRole('dialog')).toContainText('second-session')
    await expect(page.getByLabel('待审批命令')).toHaveValue('')
    await page.getByRole('button', { name: /取\s*消/ }).click()
    expect(JSON.stringify(await calls(page, 'ControlChat'))).not.toMatch(/PRIVATE|session|另一段长对话|job/)
    await home(page).getByRole('button', { name: /查看并回答/ }).click()
    await expect(page.getByRole('dialog')).toContainText('PRIVATE')
    expect(await calls(page, 'ResolveAsk')).toEqual([])
    await button(page, '进入所属会话').click()
    await expect(page.locator('.chat-head-title')).toHaveText('另一段长对话')
  })
}

test('主控记住模型 ID，背景与文字跟随明暗主题', async ({ page }, info) => {
  await open(page, 'defaultSessionModel')
  await chooseControlModel(page, 'Claude 测试')
  const colors = () => home(page).evaluate(el => {
    const style = getComputedStyle(el)
    return [style.backgroundColor, style.color, style.backgroundImage, document.documentElement.dataset.theme]
  })
  const dark = await colors()
  await page.evaluate(() => localStorage.setItem('lathe.theme', 'light'))
  await page.reload()
  await expect(page.locator('.cc-model')).toContainText('Claude 测试')
  const light = await colors()
  expect(light[0]).not.toBe(dark[0])
  expect(light[1]).not.toBe(dark[1])
  expect(light.slice(2)).toEqual(['none', 'light'])
  await page.screenshot({ path: info.outputPath('control-light.png') })
  await send(page, '验证主控模型')
  await expect.poll(() => calls(page, 'ControlChat')).toMatchObject([[{ modelId: 'test-claude-id' }]])
})

test('没有模型仍能使用主控和目录选择器', async ({ page }) => {
  await open(page, 'noModels')
  await expect(home(page)).toContainText('尚未配置对话模型')
  await send(page, '写一封信')
  expect(await calls(page, 'ControlChat')).toEqual([])
  await page.evaluate(() => { (window as any).__e2eHandlers.BrowseDirectories = async () => ({ path: '/workspace/e2e', parent: '/workspace', dirs: [] }) })
  await send(page, '新建会话')
  await expect(page.getByText('新建对话：选择工作目录')).toBeVisible()
  await expect(page.getByPlaceholder('绝对路径，可直接输入')).toHaveValue('/workspace/e2e')
  expect(await calls(page, 'CreateSession')).toEqual([])
  await page.getByRole('dialog').getByRole('button', { name: /取\s*消/ }).click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await home(page).getByRole('button', { name: /供应商配置/ }).click()
  await expect(nav(page, '供应商')).toHaveAttribute('aria-current', 'page')
})

test('主控切换会话模型和工具，修改仅针对明确选择的会话', async ({ page }) => {
  await open(page, 'defaultSessionModel&switchSessions')
  await send(page, '切换模型')
  await selectOption(page, '目标会话', '另一段长对话')
  await selectOption(page, '目标模型', 'Claude 测试')
  await expect(page.getByRole('dialog')).toContainText('会话上下文会发送给该供应商')
  expect(await calls(page, 'SetSessionModel')).toEqual([])
  await button(page, '确认切换').click()
  await expect.poll(() => calls(page, 'SetSessionModel')).toEqual([['second-session', 'p2', 'test-claude-id', '']])
  await send(page, '工具管理')
  await selectOption(page, '目标会话', 'E2E 会话')
  await expect(page.getByText(/仅修改会话/)).toContainText('e2e-session')
  await toggle(page, 'bash').click()
  await page.getByRole('button', { name: /保\s*存/ }).click()
  await expect.poll(() => calls(page, 'SaveSessionPreferences')).toMatchObject([['e2e-session', { disabledTools: expect.arrayContaining(['bash']) }]])
})

test('主控信号环在转动时保持同心，减少动态效果时静止', async ({ page }) => {
  await open(page)
  const rotor = page.locator('.cc-rotor')
  const drift = await rotor.evaluate((el: SVGGElement) => {
    const svg = el.ownerSVGElement!.getBoundingClientRect()
    const spin = el.getAnimations()[0]
    spin.pause()
    spin.currentTime = 13500
    const center = el.getScreenCTM()!
    return Math.hypot(center.e - svg.x - svg.width / 2, center.f - svg.y - svg.height / 2)
  })
  expect(drift).toBeLessThan(1)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await expect(rotor).toHaveCSS('animation-name', 'none')
})

test('新建主控对话只在右上角，清空保留草稿，字面命令仍须确认', async ({ page }) => {
  await open(page, 'switchSessions')
  const clear = home(page).locator('header').getByRole('button', { name: '新建主控对话' })
  await expect(clear).toBeDisabled()
  await expect(button(page, '主控操作')).toHaveCount(0)
  await expect(home(page).locator('.cc-shortcuts')).toHaveCount(0)
  await send(page, '运行状态')
  await expect(home(page).getByRole('log')).toBeVisible()
  await input(page).fill('不丢弃的草稿')
  await clear.press('Enter')
  await expect(clear).toBeDisabled()
  await expect(home(page).getByRole('log')).toHaveCount(0)
  await expect(input(page)).toHaveValue('不丢弃的草稿')
  await send(page, '执行命令')
  await expect(page.getByRole('dialog')).toContainText('送交会话审批')
  await expect.poll(() => page.getByRole('dialog').evaluate(el => el.contains(document.activeElement))).toBe(true)
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(await calls(page, 'RequestControlCommand')).toEqual([])
  expect(await calls(page, 'ControlChat')).toEqual([])
})

test('共用输入框：主控只输入普通文字，对话仍可补全，草稿互不影响', async ({ page }) => {
  await open(page)
  const composer = page.locator('.composer')
  const area = composer.locator('textarea.ant-input')
  const layout = () => composer.evaluate(el => {
    const style = getComputedStyle(el)
    const send = el.querySelector('.composer-bar .send-btn')!.getBoundingClientRect()
    const text = el.querySelector('textarea')!.getBoundingClientRect()
    return [style.borderRadius, style.padding, getComputedStyle(el.querySelector('textarea')!).fontSize, send.height, text.bottom <= send.top]
  })
  const base = await layout()
  expect(base.at(-1)).toBe(true)
  const initial = await area.evaluate(el => el.clientHeight)
  for (const text of ['@', '/compact']) {
    await area.fill(text)
    await expect(page.locator('.composer-cmd')).toHaveCount(0)
    await expect(area).toHaveValue(text)
  }
  await area.press('Shift+Enter')
  await area.pressSequentially('@file')
  await expect.poll(() => area.evaluate(el => el.clientHeight)).toBeGreaterThan(initial)
  await area.press('Enter')
  await expect.poll(() => calls(page, 'ControlChat')).toMatchObject([[{ text: '/compact\n@file' }]])
  await area.fill('保留主控草稿')
  await nav(page, '对话').click()
  await expect(area).toBeEditable()
  await expect(area).toHaveValue('')
  expect(await layout()).toEqual(base)
  for (const text of ['/', '@']) {
    await area.fill(text)
    await expect(page.locator('.composer-cmd')).toBeVisible()
    await area.press('Escape')
  }
  await nav(page, '主控中心').click()
  await expect(input(page)).toHaveValue('保留主控草稿')
})

test('主控布局随桌面、平板、手机及低高度缩放，内容无横向溢出', async ({ page }, info) => {
  await open(page)
  for (const [width, height] of [[1440, 900], [1000, 680], [820, 1080], [360, 780], [320, 568], [740, 320], [1280, 720]]) {
    await page.setViewportSize({ width, height })
    await expect.poll(() => home(page).evaluate(el => {
      const pane = el.getBoundingClientRect()
      const console = el.querySelector('.cc-console')!
      const compose = el.querySelector('.composer')!.getBoundingClientRect()
      const clear = el.querySelector('[aria-label="新建主控对话"]')!.getBoundingClientRect()
      const sides = Array.from(el.querySelectorAll('.cc-side')).filter(s => s.getBoundingClientRect().width > 0)
      return pane.left >= 0 && pane.right <= innerWidth + 1 && pane.bottom <= innerHeight + 1 &&
        console.scrollWidth <= console.clientWidth + 1 && compose.left >= pane.left && compose.right <= pane.right + 1 && compose.bottom <= pane.bottom + 1 &&
        clear.right <= pane.right && clear.right >= pane.right - 38 && clear.top <= pane.top + 24 &&
        (pane.width < 930 ? !sides.length : sides.length === 2 && sides.every(s => {
          const box = s.getBoundingClientRect()
          const hasRows = s.querySelector('section > button, section > small')
          return box.width >= 168 && box.width <= 224 && s.scrollWidth <= s.clientWidth + 1 &&
            box.bottom <= pane.bottom && (hasRows ? s.scrollHeight <= s.clientHeight || getComputedStyle(s).overflowY === 'auto' : box.height < 150)
        }))
    })).toBe(true)
    if ([1440, 360, 740, 1280].includes(width)) await page.screenshot({ path: info.outputPath(`control-${width}.png`) })
    if (width === 360) {
      await home(page).getByRole('button', { name: /运行详情/ }).click()
      await expect(page.locator('.cc-left')).toBeVisible()
      await home(page).getByRole('button', { name: /运行详情/ }).click()
      await nav(page, '对话').click()
      await nav(page, '主控中心').click()
    }
    if (height === 320) await send(page, '测试缩放')
  }
  await expect(home(page).getByRole('log')).toContainText('主控回答：测试缩放')
})

test('低高度下运行概览和待办分别滚动，不挤压主控输入框', async ({ page }, info) => {
  await page.setViewportSize({ width: 1000, height: 400 })
  await open(page, 'switchSessions')
  await page.evaluate(() => {
    const sessionId = 'second-session'
    const tasks = Array.from({ length: 12 }, (_, i) => ({ sessionId, kind: 'command', id: `job-${i}-${'a'.repeat(32)}`, startedAt: i + 1 }))
    const approvals = tasks.map(({ id }) => ({ sessionId, requestId: id, toolName: 'bash' }))
    ;(window as any).__e2eHandlers.ControlStatus = async () => ({ tasks, approvals, asks: [], running: 1, queued: 0, queuedBySession: {} })
  })
  await button(page, '刷新运行状态').click()
  const sides = home(page).locator('.cc-side')
  await expect(sides.locator('section > button')).toHaveCount(25)
  await expect.poll(() => sides.evaluateAll(elements => elements.length === 2 && elements.every(el => {
    const rect = el.getBoundingClientRect()
    return rect.width === 168 && rect.bottom <= innerHeight && el.scrollHeight > el.clientHeight &&
      el.scrollWidth <= el.clientWidth + 1 && getComputedStyle(el).overflowY === 'auto'
  }))).toBe(true)
  await expect(input(page)).toBeInViewport({ ratio: 1 })
  await expect(button(page, '新建主控对话')).toBeInViewport({ ratio: 1 })
  await page.screenshot({ path: info.outputPath('control-busy.png') })
  for (const side of await sides.all()) {
    const last = side.locator('section > button').last()
    await last.focus()
    await expect(last).toBeInViewport()
    await expect.poll(() => side.evaluate(el => el.scrollTop)).toBeGreaterThan(0)
  }
  expect(await calls(page, 'ResolveApproval')).toEqual([])
  expect(await calls(page, 'StopBackgroundTask')).toEqual([])
})

for (const transport of ['wails', 'web']) {
  test(`${transport} 主控命令按宿主分流，桌面直执合并回执，Web 拒绝审批后不执行`, async ({ page }) => {
    await open(page, `transport=${transport}`)
    if (transport === 'wails') {
      await page.evaluate(() => {
        const w = window as any
        w.__e2eHandlers.ControlChat = async (req: any) => {
          const receipt = { turnId: req.progressId, name: 'run_command_background', callId: 'background:t1', target: 't1', status: 'ok', summary: 'exitCode=0' }
          w.__e2eEmit('control:background', receipt)
          return { text: '命令已启动', receipts: [receipt] }
        }
      })
      await send(page, '执行命令：echo hello')
      await expect(home(page).getByRole('log')).toContainText('命令已启动')
      expect(await calls(page, 'ControlChat')).toMatchObject([[{ text: '执行命令：echo hello', personal: true, history: [] }]])
      expect(await calls(page, 'RequestControlCommand')).toEqual([])
      await page.getByText('执行记录 · 1', { exact: true }).click()
      await expect(page.locator('.cc-log details')).toContainText('exitCode=0')
      return
    }
    await page.evaluate(() => {
      const w = window as any
      const request = { once: true, requestId: 'once-1', sessionId: 'e2e-session', policy: 'exec', toolName: 'run_command_background', arguments: '工作目录：/workspace/e2e\nShell：zsh\necho hello' }
      let pending = false
      let finish: (decision: boolean) => void
      w.__e2eHandlers.RequestControlCommand = () => new Promise<boolean>(resolve => {
        pending = true
        finish = resolve
        w.__e2eEmit('agent:approval', request)
      })
      w.__e2eHandlers.ControlStatus = async () => ({ running: 0, tasks: [], asks: [], queued: 0, queuedBySession: {},
        approvals: pending ? [{ sessionId: request.sessionId, requestId: request.requestId, toolName: request.toolName }] : [] })
      w.__e2eHandlers.PendingInteractions = async () => ({ sessionId: request.sessionId, approvals: pending ? [request] : [], asks: [] })
      w.__e2eHandlers.ResolveApproval = async (_: string, decision: boolean) => { pending = false; finish(decision) }
    })
    await send(page, '执行命令：echo hello')
    await expect(page.getByLabel('待审批命令')).toHaveValue('echo hello')
    await expect(button(page, '送交会话审批')).toBeDisabled()
    await selectOption(page, '目标会话', 'E2E 会话')
    await button(page, '送交会话审批').click()
    await expect(page.locator('.approval-inline')).toContainText('echo hello')
    await expect(home(page)).toBeVisible()
    await expect(page.locator('.chat-head-title')).toHaveCount(0)
    await expect(page.locator('.approval-inline')).not.toContainText('总是允许')
    expect(await calls(page, 'RequestControlCommand')).toEqual([['e2e-session', 'echo hello']])
    expect(await calls(page, 'ControlChat')).toEqual([])
    expect(await calls(page, 'ResolveApproval')).toEqual([])
    await page.locator('.approval-inline').getByText('拒绝', { exact: true }).click()
    await page.locator('.approval-inline').getByText('确认拒绝').click()
    await expect.poll(() => calls(page, 'ResolveApproval')).toEqual([['once-1', false, false, '']])
    await expect(page.getByText('已拒绝执行后台命令', { exact: true })).toBeVisible()
    await expect(home(page).locator('.cc-right')).toContainText('已拒绝执行后台命令')
    await expect(page.getByRole('dialog')).toHaveCount(0)
    await expect(home(page).locator('.cc-right h2').filter({ hasText: '待审批' })).toHaveText('待审批 0')
  })
}

for (const transport of ['wails', 'web']) {
  test(`${transport} 主控附件选择、拖放、粘贴、预览与纯附件回显，正文不加载外部或项目媒体`, async ({ page }) => {
    const external: string[] = []
    await page.route('https://media.invalid/**', route => { external.push(route.request().url()); return route.abort() })
    await open(page, `transport=${transport}`)
    await page.evaluate(() => {
      const w = window as any
      w.__e2eHandlers.ControlChat = async () => ({ text: '**已处理** ![外部](https://media.invalid/image.png) <audio src="private.wav"></audio> ![本地](private.png)' })
    })
    const draft = home(page).locator('.composer-drafts')
    const chooser = page.waitForEvent('filechooser')
    await button(page, '添加主控附件').click()
    await (await chooser).setFiles({ name: 'notes.txt', mimeType: 'text/plain', buffer: Buffer.from('hello') })
    await draft.getByRole('button', { name: '预览 notes.txt' }).click()
    await expect(page.getByRole('dialog')).toContainText('hello')
    await page.getByRole('dialog').getByRole('button', { name: 'Close' }).click()
    await expect(page.getByRole('dialog')).toHaveCount(0)
    await draft.getByTitle('移除').click()
    await expect(draft).toHaveCount(0)
    await input(page).evaluate(el => {
      const data = new DataTransfer()
      data.items.add(new File(['hello'], 'drop.txt', { type: 'text/plain' }))
      el.dispatchEvent(new DragEvent('drop', { dataTransfer: data, bubbles: true, cancelable: true }))
      const clip = new DataTransfer()
      const bytes = Uint8Array.from(atob('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVQIW2P4//8/AwAI/AL+KDvOsgAAAABJRU5ErkJggg=='), c => c.charCodeAt(0))
      clip.items.add(new File([bytes], 'paste.png', { type: 'image/png' }))
      el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: clip, bubbles: true, cancelable: true }))
    })
    await expect(draft.locator('.composer-draft')).toHaveCount(2)
    await button(page, '发送主控消息').click()
    const log = page.getByRole('log')
    await expect(log.locator('strong')).toHaveText('已处理')
    await expect(log.locator('.msg-attachment-item')).toHaveCount(2)
    await expect(log.locator('img')).toHaveCount(1)
    await expect(log.locator('audio')).toHaveCount(0)
    await log.getByRole('button', { name: '预览 drop.txt' }).click()
    await expect(page.getByRole('dialog')).toContainText('hello')
    await page.getByRole('dialog').getByRole('button', { name: 'Close' }).click()
    await expect(page.getByRole('dialog')).toHaveCount(0)
    await send(page, '第二次')
    await expect(log.locator('.md-body')).toHaveCount(2)
    const sent = await calls(page, 'ControlChat')
    expect(sent[0][0].text).toBe('')
    expect(sent[0][0].files).toEqual(expect.arrayContaining([
      { name: 'drop.txt', mimeType: 'text/plain', base64Data: 'data:text/plain;base64,aGVsbG8=' },
      { name: 'paste.png', mimeType: 'image/png', base64Data: expect.stringMatching(/^data:image\/png;base64,/) },
    ]))
    expect(sent[1][0]).toEqual({ progressId, modelId: 'model-1', text: '第二次', personal: true, history: [] })
    expect(await calls(page, 'ReadWorkspaceBinary')).toEqual([])
    expect(await calls(page, 'ReadAttachment')).toEqual([])
    expect(external).toEqual([])
    if (transport === 'web') await expect(toggle(page, '主控 Bash')).toHaveCount(0)
  })

  test(`${transport} 状态仅在主控会话列表展示，跳转普通对话后不渲染、不刷新主控信息`, async ({ page }) => {
    await open(page, `switchSessions&transport=${transport}`)
    await page.evaluate(() => {
      const w = window as any
      const sessionId = 'second-session'
      const ask = { sessionId, requestId: 'q1', question: '只在普通会话可见', options: ['选项甲', '选项乙'] }
      const approval = { sessionId, requestId: 'a1', toolName: 'bash' }
      const status = { running: 0, queued: 2, queuedBySession: { [sessionId]: 2 }, approvals: [approval], asks: [{ sessionId, requestId: 'q1' }],
        tasks: ['command', 'subagent'].map(kind => ({ sessionId, kind, id: kind, startedAt: 17 })) }
      w.__e2eHandlers.ControlStatus = async () => ({ ...status })
      w.__e2eHandlers.PendingInteractions = async (id: string) => ({ sessionId: id, approvals: [], asks: id === sessionId ? [ask] : [] })
      w.emitPending = () => { w.__e2eEmit('agent:ask', ask); w.__e2eEmit('agent:approval', { ...approval, arguments: '不可外传' }) }
      w.clearPending = () => {
        w.__e2eHandlers.ControlStatus = async () => ({ running: 0, queued: 0, queuedBySession: {}, tasks: [], approvals: [], asks: [] })
        w.__e2eEmit('agent:approval-closed', approval)
      }
      w.emitPending()
    })
    const notices = page.locator('.ant-notification-notice')
    await expect(notices).toHaveCount(2)
    await page.evaluate(() => (window as any).emitPending())
    const summary = '待审批 1 · 待回答 1 · 排队 2 · 后台命令 1 · 子代理 1'
    await expect(home(page).locator('.cc-left')).toContainText(summary)
    await expect(home(page)).not.toContainText(/只在普通会话可见|不可外传/)
    await expect(notices).toHaveCount(2)
    await notices.filter({ hasText: '有问题待回答' }).getByRole('button', { name: /查看并回答/ }).click()
    await expect(page.getByRole('dialog')).toContainText('只在普通会话可见')
    await expect(home(page)).toBeVisible()
    await button(page, '进入所属会话').click()
    await expect(page.locator('.chat-head-title')).toHaveText('另一段长对话')
    await expect(notices).toHaveCount(0)
    const row = page.locator('.session-row.active')
    await expect(row.locator(':scope > .session-row-title')).toHaveText('另一段长对话')
    await expect(row).not.toContainText(/待审批|待回答|排队|后台命令|子代理/)
    await expect(page.locator('.session-activity, .session-row-main')).toHaveCount(0)
    await expect(page.getByText('只在普通会话可见')).toBeVisible()
    expect(await calls(page, 'ResolveApproval')).toEqual([])
    expect(await calls(page, 'ResolveAsk')).toEqual([])
    const before = (await calls(page, 'ControlStatus')).length
    await page.evaluate(() => (window as any).clearPending())
    await page.evaluate(() => new Promise(resolve => window.setTimeout(resolve, 200)))
    expect(await calls(page, 'ControlStatus')).toHaveLength(before)
    await expect(notices).toHaveCount(0)
    await nav(page, '主控中心').click()
    await expect.poll(async () => (await calls(page, 'ControlStatus')).length).toBeGreaterThan(before)
    await expect(home(page).locator('.cc-left h2').filter({ hasText: '活跃会话' })).toHaveText('活跃会话 0')
    await expect(home(page).locator('.cc-left')).not.toContainText('另一段长对话')
    expect(await calls(page, 'ControlChat')).toEqual([])
  })
}

test('主控会话选择和运行详情共用活跃状态，待办解决后撤掉通知', async ({ page }) => {
  await open(page, 'switchSessions')
  await page.evaluate(() => {
    const w = window as any
    const sessionId = 'second-session'
    const approval = { sessionId, requestId: 'approval', toolName: 'bash' }
    const status = { running: 0, tasks: [], approvals: [approval], asks: [], queued: 1, queuedBySession: { [sessionId]: 1 } }
    w.__e2eHandlers.ControlStatus = async () => ({ ...status })
    w.__e2eEmit('agent:approval', approval)
    w.resolvePending = () => { status.approvals = []; w.__e2eEmit('agent:approval-closed', approval) }
  })
  const summary = '待审批 1 · 排队 1'
  const dialog = page.getByRole('dialog')
  const notice = page.locator('.ant-notification-notice')
  await expect(notice).toContainText('收到审批请求')
  await send(page, '切换会话')
  await selectOption(page, '目标会话', summary)
  await expect(dialog).toContainText(summary)
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await send(page, '查看运行状态')
  await home(page).getByRole('log').getByRole('button', { name: /运行状态/ }).click()
  await expect(dialog).toContainText(summary)
  await page.evaluate(() => (window as any).resolvePending())
  await expect(dialog).not.toContainText(summary)
  await expect(dialog).toContainText('待审批 · 0')
  await expect(notice).toHaveCount(0)
  expect(await calls(page, 'ResolveApproval')).toEqual([])
})

test('主控快照晚到不跨页弹通知，返回时同一待办不会重复提醒', async ({ page }) => {
  await open(page, 'switchSessions')
  await page.evaluate(() => {
    const w = window as any
    const status = { running: 0, tasks: [], approvals: [], asks: [{ sessionId: 'second-session', requestId: 'ask' }], queued: 0 }
    w.__e2eHandlers.ControlStatus = () => new Promise(resolve => {
      w.resumeStatus = () => { w.__e2eHandlers.ControlStatus = async () => ({ ...status }); resolve(status) }
    })
  })
  await button(page, '刷新运行状态').click()
  await nav(page, '对话').click()
  await page.evaluate(() => (window as any).resumeStatus())
  const notices = page.locator('.ant-notification-notice')
  await expect(notices).toHaveCount(0)
  await nav(page, '主控中心').click()
  await expect(notices).toHaveCount(1)
  await nav(page, '对话').click()
  await expect(notices).toHaveCount(0)
  await nav(page, '主控中心').click()
  await expect(home(page).locator('.cc-left')).toContainText('待回答 1')
  await expect(notices).toHaveCount(0)
  await expect(home(page).locator('.cc-right small').filter({ hasText: '有问题待回答' })).toHaveCount(1)
})

test('桌面主控 Bash 直接执行，按主控进度标识中止在途命令', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const w = window as any
    const api = w.__e2eHandlers
    api.StopControlReasoning = async () => { w.cancel?.() }
    api.ControlChat = async (req: { text: string }) => {
      const bash = { name: 'bash', arguments: '{"command":"printf test","timeout_seconds":5}', callId: 'c1', index: 0, durationMs: 10, error: '', status: 'ok', content: 'chosen SECRET-LOCAL' }
      if (req.text === '等待中') return new Promise(resolve => { w.cancel = () => resolve({ progress: { revision: 2, tools: [{ ...bash, status: 'interrupted', content: '' }] }, failure: '后续请求已取消。', bashRevoked: true }) })
      return { progress: { revision: 5, tools: [bash, { ...bash, callId: 'c2', index: 1, status: 'error', arguments: '{"command":"exit 7"}', content: '[命令失败：exit status 7]' }] }, text: '已执行两条命令' }
    }
  })
  await expect(toggle(page, '主控 Bash')).toHaveCount(0)
  await send(page, '执行命令 printf test')
  await expect(page.getByRole('log')).toContainText('已执行两条命令')
  await page.locator('.cc-log .tool-group-head').click()
  const cards = page.locator('.cc-log .tool-card')
  await expect(cards).toHaveCount(2)
  for (const card of await cards.all()) {
    const head = card.locator('.tool-head')
    if (await head.getAttribute('aria-expanded') !== 'true') await head.click()
  }
  await expect(cards.first()).toContainText('printf test')
  await expect(cards.first()).toContainText('timeout_seconds')
  await expect(cards.first()).toContainText('chosen SECRET-LOCAL')
  await expect(cards.last()).toContainText('exit status 7')
  await expect(page.locator('.cc-bash-card')).toHaveCount(0)
  expect(await calls(page, 'RequestControlCommand')).toEqual([])
  expect(await calls(page, 'ControlChat')).toEqual([[{ progressId, modelId: 'model-1', text: '执行命令 printf test', personal: true, history: [] }]])
  expect(await calls(page, 'EnableControlBash')).toEqual([])
  await send(page, '等待中')
  await page.waitForFunction(() => typeof (window as any).cancel === 'function')
  await button(page, '停止推理').click()
  await expect(input(page)).toHaveValue('')
  await expect(page.getByRole('log')).toContainText('后续请求已取消')
  const sent = await calls(page, 'ControlChat')
  expect(sent[1][0].history).toEqual([])
  expect(await calls(page, 'StopControlReasoning')).toEqual([[sent[1][0].progressId]])
  expect(JSON.stringify(sent)).not.toMatch(/SECRET-LOCAL|chosen/)
  expect(await page.evaluate(() => JSON.stringify([sessionStorage, localStorage]))).not.toMatch(/SECRET-LOCAL|window-grant/)
})

test('主控切换模型不再复制本地历史或申请第二份命令权限', async ({ page }) => {
  await open(page, 'defaultSessionModel')
  await chooseControlModel(page, 'Claude 测试')
  await send(page, '第一轮')
  await expect(home(page).getByRole('log')).toContainText('主控回答：第一轮')
  await chooseControlModel(page, 'E2E Model')
  await send(page, '第二轮')
  await expect.poll(() => calls(page, 'ControlChat')).toHaveLength(2)
  expect((await calls(page, 'ControlChat'))[1][0]).toMatchObject({ personal: true, history: [] })
  expect(await calls(page, 'EnableControlBash')).toEqual([])
  expect(await calls(page, 'ControlChatWithBash')).toEqual([])
})

test('长对话占满剩余空间独立滚动，麦克风在上、输入框贴底', async ({ page }) => {
  await open(page)
  await page.evaluate(() => { (window as any).__e2eHandlers.ControlChat = async () => ({ text: '一段回答\n\n'.repeat(120) }) })
  await send(page, '展示长消息')
  await expect(page.locator('.cc-log .md-body')).toBeVisible()
  for (const [width, height] of [[1440, 900], [1000, 680], [360, 780], [320, 568], [740, 320]]) {
    await page.setViewportSize({ width, height })
    await expect.poll(() => page.locator('.cc-core').evaluate(el => {
      const box = (sel: string) => el.querySelector(sel)!.getBoundingClientRect()
      const rect = el.getBoundingClientRect()
      const log = box('.cc-log'), composer = box('.composer'), mic = box('.cc-orbit button')
      const scroll = el.querySelector('.cc-log')!
      return mic.left <= rect.left + 2 && mic.bottom <= log.top && log.bottom <= composer.top + 1 &&
        rect.bottom - composer.bottom <= 45 && composer.bottom <= innerHeight && scroll.scrollHeight > log.height &&
        log.height > rect.height * (rect.height > 500 ? .55 : .21) && el.scrollWidth <= el.clientWidth + 1
    })).toBe(true)
  }
})

test('窗口离开中止当前主控请求，不取消其他会话', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const api = (window as any).__e2eHandlers
    api.ControlChat = async () => new Promise(() => {})
    api.StopControlReasoning = async () => {}
  })
  await send(page, '长时间命令')
  await expect(button(page, '停止推理')).toBeVisible()
  await page.evaluate(() => window.dispatchEvent(new Event('pagehide')))
  const id = (await calls(page, 'ControlChat'))[0][0].progressId
  await expect.poll(() => calls(page, 'StopControlReasoning')).toEqual([[id]])
  expect(await calls(page, 'Stop')).toEqual([])
})

for (const transport of ['wails', 'web']) {
  test(transport + ' 主控长期记忆可查看、固定和忘记，新对话独立', async ({ page }) => {
    await open(page, 'transport=' + transport)
    await page.evaluate(() => {
      const api = (window as any).__e2eHandlers
      let memories: any[] = []
      api.ControlMemories = async () => memories
      api.ChangeControlMemory = async (m: any, forget: boolean) => {
        memories = forget ? [] : [{ ...m, id: 'memo1', updated: 123 }]
        return m
      }
    })
    await send(page, '记住我的偏好')
    await expect(home(page).getByRole('log')).toContainText('主控回答')
    await button(page, '长期记忆').click()
    await button(page, '添加记忆').click()
    await page.getByRole('textbox', { name: '主题', exact: true }).fill('测试偏好')
    await page.getByRole('textbox', { name: '记忆内容' }).fill('只运行相关测试')
    await button(page, '保存').click()
    await expect(page.getByText('只运行相关测试', { exact: true })).toBeVisible()
    await button(page, '固定').click()
    await expect(button(page, '取消固定')).toBeVisible()
    await expect(button(page, '取消固定')).toBeEnabled()
    await page.getByRole('dialog').locator('.ant-drawer-close').click()
    await expect(page.getByRole('dialog')).toHaveCount(0)
    await button(page, '新建主控对话').click()
    await expect.poll(() => calls(page, 'NewControlThread')).toHaveLength(1)
    await expect(button(page, '新建主控对话')).toBeDisabled()
    await expect(home(page).getByText('记住我的偏好', { exact: true })).toHaveCount(0)
    await button(page, '长期记忆').click()
    await expect(page.getByText('只运行相关测试', { exact: true })).toBeVisible()
    await button(page, '忘记').click()
    await expect(page.getByText('只运行相关测试', { exact: true })).toHaveCount(0)
    expect((await calls(page, 'ChangeControlMemory'))[2]).toMatchObject([{ id: 'memo1', pinned: true }, true])
  })
}

test('主控模型拒收附件后明确提示、保留草稿，不静默改成纯文字发送', async ({ page }) => {
  await open(page)
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.ControlChat = async () => { throw new Error('主控模型不支持附件「sample.wav」的音频输入') }
  })
  const draft = home(page).locator('.composer-drafts')
  await home(page).locator('input[type=file]').setInputFiles({ name: 'sample.wav', mimeType: 'audio/wav', buffer: Buffer.from('test') })
  await expect(draft).toContainText('sample.wav')
  await send(page, '只处理附件')
  await expect(page.getByRole('log').getByRole('alert')).toContainText('不支持附件「sample.wav」')
  await expect(draft).toContainText('sample.wav')
  await expect(input(page)).toHaveValue('只处理附件')
  expect(await calls(page, 'ControlChat')).toHaveLength(1)
  await draft.getByTitle('移除').click()
  await expect(draft).toHaveCount(0)
})

// 待办摘要与详情分开模拟，不通过列表传入命令正文或问题内容。
async function openInteractions(page: Page, transport: string) {
  await open(page, `switchSessions&transport=${transport}`)
  await page.evaluate(() => {
    const w = window as any, api = w.__e2eHandlers
    const sessionId = 'second-session'
    const asks = [
      { sessionId, requestId: 'q1', question: 'PRIVATE-选择', multiple: true, options: ['甲', '乙', '丙'] },
      { sessionId: 'e2e-session', requestId: 'q2', question: 'PRIVATE-另一会话', options: ['好的'] },
    ]
    const approvals = [
      { sessionId, requestId: 'a1', toolName: 'bash', subagentName: '审阅助手', policy: 'exec', arguments: 'PRIVATE-参数' },
      { sessionId, requestId: 'a2', toolName: 'write', policy: 'write', arguments: 'PRIVATE-写入' },
    ]
    const pending = w.pending = { asks, approvals }
    api.ControlStatus = async () => ({ running: 0, queued: 0, queuedBySession: {}, tasks: [],
      asks: pending.asks.map(({ sessionId, requestId }) => ({ sessionId, requestId })),
      approvals: pending.approvals.map(({ sessionId, requestId, toolName }) => ({ sessionId, requestId, toolName })),
    })
    api.PendingInteractions = async (id: string) => structuredClone({ sessionId: id,
      asks: pending.asks.filter(a => a.sessionId === id), approvals: pending.approvals.filter(a => a.sessionId === id),
    })
    api.ResolveAsk = async (id: string) => { pending.asks = pending.asks.filter(a => a.requestId !== id) }
    api.ResolveApproval = async (id: string) => { pending.approvals = pending.approvals.filter(a => a.requestId !== id) }
    w.__e2eEmit('agent:ask', asks[0])
  })
  await expect(home(page).locator('.cc-right')).toContainText('待回答 2')
  await expect(page.locator('.ant-notification-notice')).toHaveCount(4)
  await expect(home(page)).not.toContainText('PRIVATE')
}

for (const transport of ['wails', 'web']) {
  test(`${transport} 主控待办原地多选和跳过、子代理拒绝和允许一次，详情不进主控模型`, async ({ page }) => {
    await openInteractions(page, transport)
    const right = home(page).locator('.cc-right')
    const dialog = page.getByRole('dialog')
    const notices = page.locator('.ant-notification-notice')
    expect(await calls(page, 'PendingInteractions')).toEqual([])
    await notices.filter({ hasText: '有问题待回答 · 另一段长对话' }).getByRole('button', { name: /查看并回答/ }).click()
    await expect(dialog).toContainText('PRIVATE-选择')
    await expect(dialog).toContainText('另一段长对话')
    await expect(dialog).toContainText('/workspace/e2e')
    await expect(dialog).not.toContainText(/PRIVATE-参数|PRIVATE-另一会话/)
    await dialog.getByText('丙', { exact: true }).click()
    await dialog.getByText('甲', { exact: true }).click()
    await dialog.getByRole('textbox').fill('PRIVATE-补充')
    expect(await calls(page, 'ResolveAsk')).toEqual([])
    await dialog.getByRole('button', { name: '回答', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    expect(await calls(page, 'ResolveAsk')).toEqual([['q1', '["甲","丙","PRIVATE-补充"]']])
    await expect(right).toContainText('待回答 1')
    await expect(right.getByRole('button', { name: /另一段长对话.*回答/ })).toHaveCount(0)
    await send(page, '待回答问题')
    await dialog.getByRole('button', { name: /E2E 会话.*查看并回答/ }).click()
    await expect(dialog).toContainText('PRIVATE-另一会话')
    await dialog.getByText('跳过', { exact: true }).click()
    await expect(right.locator('h2').filter({ hasText: '待回答' })).toHaveText('待回答 0')
    expect((await calls(page, 'ResolveAsk'))[1]).toEqual(['q2', '用户跳过此回答'])
    await right.getByRole('button', { name: /bash.*查看并审批/ }).click()
    await expect(dialog).toContainText('子代理「审阅助手」')
    await expect(dialog).toContainText('PRIVATE-参数')
    await expect(dialog).not.toContainText('PRIVATE-写入')
    await dialog.getByText('拒绝', { exact: true }).click()
    await dialog.getByRole('textbox').fill('PRIVATE-理由')
    expect(await calls(page, 'ResolveApproval')).toEqual([])
    await dialog.getByText('确认拒绝').click()
    await expect(right).toContainText('待审批 1')
    await send(page, '查看运行状态')
    await home(page).getByRole('log').getByRole('button', { name: /运行状态/ }).click()
    await dialog.getByRole('button', { name: /write.*查看并审批/ }).click()
    await expect(dialog).toContainText('PRIVATE-写入')
    await dialog.getByText('允许一次').click()
    await expect(dialog).toHaveCount(0)
    await expect(right.locator('h2').filter({ hasText: '待审批' })).toHaveText('待审批 0')
    await expect(notices).toHaveCount(0)
    expect(await calls(page, 'ResolveApproval')).toEqual([['a1', false, false, 'PRIVATE-理由'], ['a2', true, false, '']])
    await expect(nav(page, '主控中心')).toHaveAttribute('aria-current', 'page')
    await expect(home(page)).not.toContainText('PRIVATE')
    expect(await calls(page, 'SetSessionApproval')).toEqual([])
    await send(page, '这是另一条主控消息')
    await expect.poll(() => calls(page, 'ControlChat')).toHaveLength(1)
    expect(JSON.stringify(await calls(page, 'ControlChat'))).not.toMatch(/PRIVATE|审阅助手|另一段长对话|second-session/)
  })

  test(`${transport} 主控待办提交前重验会话、请求和内容，外部关闭后不再放行`, async ({ page }) => {
    await openInteractions(page, transport)
    const right = home(page).locator('.cc-right')
    const dialog = page.getByRole('dialog')
    await right.getByRole('button', { name: /bash.*查看并审批/ }).click()
    await expect(dialog).toContainText('PRIVATE-参数')
    await page.evaluate(() => { (window as any).pending.approvals[0].arguments = '替换参数' })
    await dialog.getByText('允许一次').click()
    await expect(dialog.getByRole('alert')).toContainText('内容已变化')
    await expect(dialog.locator('.approval-inline')).toHaveCount(0)
    await page.keyboard.press('Escape')
    await right.getByRole('button', { name: /write.*查看并审批/ }).click()
    await expect(dialog).toContainText('PRIVATE-写入')
    await page.evaluate(() => {
      const w = window as any
      const removed = w.pending.approvals.pop()
      w.__e2eEmit('agent:approval-closed', removed)
    })
    await expect(dialog.getByRole('alert')).toContainText('已结束')
    await expect(dialog.getByText('允许一次')).toHaveCount(0)
    await page.keyboard.press('Escape')
    await page.evaluate(() => {
      const w = window as any
      w.__e2eHandlers.PendingInteractions = async () => ({ sessionId: 'e2e-session', asks: [w.pending.asks[0]], approvals: [] })
    })
    await right.getByRole('button', { name: /另一段长对话.*查看并回答/ }).click()
    await expect(dialog.getByRole('alert')).toContainText('已结束')
    await expect(dialog).not.toContainText('PRIVATE')
    expect(await calls(page, 'ResolveApproval')).toEqual([])
    expect(await calls(page, 'ResolveAsk')).toEqual([])
    await expect(home(page)).toBeVisible()
  })
}

test('主控待办出错可重试，等待提交时禁止重复裁决，窄屏可完整核对命令', async ({ page }) => {
  await openInteractions(page, 'wails')
  await page.evaluate(() => {
    const w = window as any, api = w.__e2eHandlers
    const read = api.PendingInteractions, resolve = api.ResolveApproval
    w.pending.approvals[0].arguments = 'PRIVATE-' + 'x'.repeat(700)
    api.PendingInteractions = async () => { throw new Error('读取失败') }
    w.restoreRead = () => { api.PendingInteractions = read }
    api.ResolveApproval = async () => {
      api.ResolveApproval = (id: string) => new Promise<void>(ok => { w.finishDecision = async () => { await resolve(id); ok() } })
      throw new Error('审批记录写入失败')
    }
  })
  const dialog = page.getByRole('dialog')
  await home(page).locator('.cc-right').getByRole('button', { name: /bash.*查看并审批/ }).click()
  await expect(dialog.getByRole('alert')).toContainText('读取待办详情失败')
  await page.evaluate(() => (window as any).restoreRead())
  await dialog.getByText('重新读取').click()
  await expect(dialog).toContainText('PRIVATE-')
  await page.setViewportSize({ width: 375, height: 680 })
  const bounds = await dialog.evaluate(async node => {
    await Promise.all(node.getAnimations().map(a => a.finished))
    const box = node.getBoundingClientRect()
    return { left: box.left, right: box.right, viewport: innerWidth, overflow: node.scrollWidth - node.clientWidth,
      wide: [...node.querySelectorAll<HTMLElement>('.cc-interaction, fieldset, .approval-inline, .approval-inline-code, .approval-inline-actions')]
        .filter(el => el.scrollWidth > el.clientWidth).map(el => [el.className, el.clientWidth, el.scrollWidth]) }
  })
  expect(bounds.left).toBeGreaterThanOrEqual(0)
  expect(bounds.right).toBeLessThanOrEqual(bounds.viewport)
  expect(bounds).toMatchObject({ overflow: 0, wide: [] })
  await dialog.getByText('本会话总是允许').click()
  await expect(dialog.getByRole('alert')).toContainText('提交审批失败')
  await dialog.getByText('允许一次').click()
  await expect.poll(() => calls(page, 'ResolveApproval')).toHaveLength(2)
  await expect(dialog.getByRole('button', { name: /允许一次/ })).toBeDisabled()
  await page.keyboard.press('Escape')
  await expect(dialog).toBeVisible()
  await page.evaluate(() => (window as any).finishDecision())
  await expect(dialog).toHaveCount(0)
  expect(await calls(page, 'ResolveApproval')).toEqual([['a1', true, true, ''], ['a1', true, false, '']])
  await expect(home(page)).toBeVisible()
})

for (const transport of ['wails', 'web']) {
  test(`${transport} 主控模型胶囊仅含模型与推理，独立持久化、真实传参和停止`, async ({ page }) => {
    await open(page, `persistent&transport=${transport}`)
    const trigger = page.locator('.cc-model')
    await expect(trigger).toHaveText('E2E Model·持久化推理')
    await expect(trigger.locator('.anticon-thunderbolt')).toHaveCount(1)
    await trigger.click()
    const picker = page.locator('.cc-picker:visible')
    await expect(picker.locator('.picker-label')).toHaveText(['供应商', '模型', '推理级别'])
    await expect(picker).not.toContainText(/审批|放行/)
    await pickControlOption(page, '主控推理级别', '中')
    await trigger.click()
    await expect(trigger).toHaveText('E2E Model·中')
    await page.reload()
    await expect(trigger).toHaveText('E2E Model·中')
    await send(page, '有效覆盖')
    await expect(home(page).getByRole('log')).toContainText('主控回答：有效覆盖')
    expect(await calls(page, 'ControlChat')).toEqual([[{ progressId, modelId: 'model-1', reasoning: 'medium', personal: true, history: [], text: '有效覆盖' }]])
    await trigger.click()
    await pickControlOption(page, '主控推理级别', '持久化推理')
    await trigger.click()
    await page.evaluate(() => {
      const api = (window as any).__e2eHandlers
      const turns = new Map<string, (reply: object) => void>()
      api.ControlChat = ({ runId }: { runId: string }) => new Promise<object>(resolve => { turns.set(runId, resolve) })
      api.StopControlReasoning = async (id: string) => {
        if (!turns.has(id)) throw new Error('停止了其他轮次')
        turns.get(id)!({ stopped: true })
        turns.delete(id)
      }
    })
    const ids: string[] = []
    for (const question of ['推理一', '推理二']) {
      await send(page, question)
      await expect(trigger).toBeDisabled()
      await expect(button(page, '新建主控对话')).toBeDisabled()
      const request = (await calls(page, 'ControlChat')).at(-1)[0]
      expect(request).toMatchObject({ text: question, reasoning: 'persistent', runId: expect.stringMatching(/^[0-9a-f]{32}$/), personal: true, history: [] })
      expect(request.progressId).toEqual(progressId)
      expect(request.progressId).not.toBe(request.runId)
      await expect(page.locator('.cc-head .cc-model + .cc-running')).toContainText('持久化推理中')
      expect(ids).not.toContain(request.runId)
      ids.push(request.runId)
      if (ids.length === 1) {
        await nav(page, '对话').click()
        await expect(page.locator('.chat-head-title')).toBeVisible()
        await nav(page, '主控中心').click()
        expect(await calls(page, 'StopControlReasoning')).toEqual([])
      }
      await button(page, '停止推理').click()
      await expect(home(page).getByRole('log').getByText('主控推理已停止', { exact: true })).toHaveCount(ids.length)
      await expect(trigger).toBeEnabled()
      await expect(button(page, '新建主控对话')).toBeEnabled()
    }
    expect(await calls(page, 'StopControlReasoning')).toEqual(ids.map(id => [id]))
    for (const method of ['SetSessionModel', 'SaveDefaultSessionModel', 'SetSessionApproval', 'ResolveApproval', 'StopPersistentReasoning']) expect(await calls(page, method)).toEqual([])
  })
}

test('主控模型失效不能换成仅剩的模型，失效档位拦截并允许重选', async ({ page }) => {
  await open(page, 'persistent')
  await page.evaluate(() => {
    localStorage.setItem('lathe.control.model', 'removed')
    localStorage.setItem('lathe.control.reasoning', 'high')
  })
  await page.reload()
  await expect(home(page)).toContainText('上次的主控模型已不可用')
  await send(page, '不能错误投递')
  expect(await calls(page, 'ControlChat')).toEqual([])
  await page.evaluate(() => localStorage.setItem('lathe.control.model', 'model-1'))
  await page.reload()
  const trigger = page.locator('.cc-model')
  await expect(trigger).toContainText('档位不可用')
  await send(page, '不能静默降级')
  await expect(input(page)).toHaveValue('不能静默降级')
  await trigger.click()
  await expect(page.locator('.cc-picker [role=alert]')).toContainText('请重新选择')
  await pickControlOption(page, '主控推理级别', '跟随默认')
  await trigger.click()
  await expect(trigger).toHaveText('E2E Model·持久化推理')
  expect(await calls(page, 'ControlChat')).toEqual([])
  await button(page, '发送主控消息').click()
  await expect(home(page).getByRole('log')).toContainText('主控回答：不能静默降级')
  expect((await calls(page, 'ControlChat'))[0][0]).toEqual({ progressId, modelId: 'model-1', personal: true, history: [], text: '不能静默降级', runId: expect.stringMatching(/^[0-9a-f]{32}$/) })
})

test('主控模型切换不兼容档位时提示，窄屏胶囊与弹层不越界', async ({ page }, info) => {
  await open(page, 'persistent&defaultSessionModel')
  await chooseControlModel(page, 'E2E Model')
  const trigger = page.locator('.cc-model')
  await trigger.click()
  await pickControlOption(page, '主控推理级别', '持久化推理')
  await trigger.click()
  expect(await page.evaluate(() => localStorage.getItem('lathe.control.reasoning'))).toBe('persistent')
  await expect(page.locator('.cc-picker:visible, .ant-select-dropdown:visible')).toHaveCount(0)
  await page.setViewportSize({ width: 320, height: 650 })
  await trigger.click()
  const popover = page.locator('.ant-popover:visible').filter({ has: page.locator('.cc-picker') })
  await expect(popover).toHaveCSS('opacity', '1')
  await expect(popover).toHaveCSS('transform', 'none')
  await expect.poll(() => page.evaluate(() => ['.cc-model', '.cc-picker'].every(selector => {
    const el = document.querySelector(selector)!
    const rect = el.getBoundingClientRect()
    return rect.left >= 0 && rect.right <= innerWidth + 1 && el.scrollWidth <= el.clientWidth + 1
  }))).toBe(true)
  await expect.poll(() => trigger.locator('.model-trigger-name').evaluate(el => el.clientWidth)).toBeGreaterThan(45)
  await page.screenshot({ path: info.outputPath('picker-320.png') })
  await pickControlOption(page, '主控供应商', 'Anthropic 测试供应商')
  await expect(page.getByText('新模型不支持原推理级别，已跟随模型默认值')).toBeVisible()
  await trigger.click()
  await expect(trigger).toHaveText('Claude 测试·中')
  expect(await page.evaluate(() => localStorage.getItem('lathe.control.reasoning'))).toBeNull()
  expect(await calls(page, 'SetSessionModel')).toEqual([])
})

test('主控持久化推理卸载只停止当前一轮，停止后移除页面监听', async ({ page }) => {
  await open(page, 'persistent')
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.ControlChat = () => new Promise(resolve => { w.finishControl = resolve })
    w.__e2eHandlers.StopControlReasoning = async () => w.finishControl({ stopped: true })
  })
  await send(page, '当前任务')
  await expect(button(page, '停止推理')).toBeVisible()
  const [{ runId }] = (await calls(page, 'ControlChat'))[0]
  expect(runId).toMatch(/^[0-9a-f]{32}$/)
  const unload = () => page.evaluate(() => window.dispatchEvent(new Event('pagehide')))
  await unload()
  await expect(home(page).getByRole('log')).toContainText('主控推理已停止')
  await expect(button(page, '停止推理')).toHaveCount(0)
  await unload()
  expect(await calls(page, 'StopControlReasoning')).toEqual([[runId]])
  expect(await calls(page, 'StopPersistentReasoning')).toEqual([])
})
