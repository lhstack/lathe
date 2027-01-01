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
    expect(request).toEqual({ progressId: id, modelId: 'model-1', personal: true, history: [], text: '核对资料', nativeTools: ['web_search', 'read_url'] })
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

  test(`${transport} 供应商凭据单独提交，不进入主控聊天或草稿`, async ({ page }) => {
    await open(page, `transport=${transport}`)
    await setupProgress(page)
    await page.evaluate(() => {
      const w = window as any
      w.progress = { revision: 1, providerInput: { requestId: 'input-1', name: '本地推理', protocol: 'openai', baseURL: 'http://127.0.0.1:1' } }
      w.__e2eHandlers.SubmitControlProviderKey = async () => w.complete({ text: '供应商已创建', progress: { revision: 2, tools: [{ name: 'control_admin', status: 'ok', callId: 'call' }] } })
    })
    await send(page, '新增本地推理供应商')
    await expect(log(page)).toContainText('http://127.0.0.1:1')
    const field = page.getByLabel('供应商 API Key')
    await expect(field).toHaveAttribute('type', 'password')
    await field.fill('fixture-value')
    await button(page, '保存供应商').click()
    await expect(log(page)).toContainText('供应商已创建')
    const requests = await calls(page, 'ControlChat')
    expect(await calls(page, 'SubmitControlProviderKey')).toEqual([[requests[0][0].progressId, 'input-1', 'fixture-value']])
    expect(JSON.stringify(requests)).not.toContain('fixture-value')
    await expect(log(page)).not.toContainText('fixture-value')
    await expect(draft(page)).toHaveValue('')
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
    await button(page, '新建主控对话').click()
    await expect(log(page)).toHaveCount(0)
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

test('Codex 主控未声明搜索时隐藏入口，附件仍可独立发送', async ({ page }) => {
  await open(page, 'nativeCodex&nativeTools=none')
  await expect(button(page, '联网搜索')).toHaveCount(0)
  await page.locator('.cc-core input[type=file]').setInputFiles({ name: 'memo.txt', mimeType: 'text/plain', buffer: Buffer.from('note') })
  await expect(page.getByText(/先向模型发送附件清单.*绝对路径.*历史附件/)).toBeVisible()
  await expect(page.getByText(/CLI 可能多次上传/)).toBeVisible()
  await send(page, '核对文件')
  await expect(log(page)).toContainText('主控回答：核对文件')
  const requests = await calls(page, 'ControlChat')
  expect(requests).toHaveLength(1)
  const request = requests[0][0]
  expect(request.personal).toBe(true)
  expect(request.nativeTools).toBeUndefined()
  expect(request.files.map((file: { name: string }) => file.name)).toEqual(['memo.txt'])
})

for (const transport of ['wails', 'web']) {
  test(`${transport} Codex 主控联网搜索随本轮发送，关闭和换模型不继承`, async ({ page }) => {
    await open(page, `transport=${transport}&nativeCodex&nativeTools=pro&defaultSessionModel`)
    await chooseControlModel(page, 'E2E Model')
    const search = button(page, '联网搜索')
    await expect(search).toBeVisible()
    await expect(search).toHaveAttribute('aria-pressed', 'false')
    await search.click()
    await expect(search).toHaveAttribute('aria-pressed', 'true')
    // 即使是本地快捷指令，联网时也必须进入模型请求。
    await send(page, '运行状态')
    await expect(log(page)).toContainText('主控回答：运行状态')
    await search.click()
    await expect(search).toHaveAttribute('aria-pressed', 'false')
    await draft(page).fill('仅离线回答')
    await button(page, '发送主控消息').click()
    await expect(log(page)).toContainText('主控回答：仅离线回答')
    const requests = await calls(page, 'ControlChat')
    expect(requests).toHaveLength(2)
    expect(requests[0][0]).toMatchObject({ personal: true, modelId: 'model-1', text: '运行状态', nativeTools: ['web_search'] })
    expect(requests[1][0].nativeTools).toBeUndefined()
    await search.click()
    await chooseControlModel(page, 'Claude 测试')
    await expect(search).toHaveCount(0)
    await chooseControlModel(page, 'E2E Model')
    await expect(search).toHaveAttribute('aria-pressed', 'false')
    for (const method of ['SetSessionNativeTools', 'SetSessionWebSearch', 'SetSessionModel']) {
      expect(await calls(page, method)).toEqual([])
    }
  })
}

test('桌面联网、附件和润色使用主控统一入口，不重复上传', async ({ page }) => {
  await open(page, 'polish&nativeTools=read')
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
  expect(await calls(page, 'ControlChatWithBash')).toEqual([])
  await send(page, '纯文字')
  const common = { modelId: 'model-1', progressId: id, personal: true, history: [] }
  await expect.poll(() => calls(page, 'ControlChat')).toEqual([
    [{ ...common, text: '网页内容', nativeTools: ['read_url'], files: [{ name: 'memo.txt', mimeType: 'text/plain', base64Data: 'data:text/plain;base64,bm90ZQ==' }] }],
    [{ ...common, text: '主控候选1 执行命令' }],
    [{ ...common, text: '纯文字' }],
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
      const model = rect('.cc-model'), running = rect('.cc-running'), clear = rect('[aria-label="新建主控对话"]')
      const items = [model, running, clear, rect('.composer'), rect('.send-btn'), rect('.polish-button'), rect('[aria-label="联网搜索"]')]
      const issues = items.filter(b => b.width <= 0 || b.left < pane.left - 1 || b.right > pane.right + 1 || b.bottom > pane.bottom + 1).length
      const overflow = Array.from(el.querySelectorAll('.cc-head,.cc-log,.composer,.composer-actions')).filter(node => node.scrollWidth > node.clientWidth + 1).map(node => node.className)
      const position = (running.left >= model.right || running.top >= model.bottom) && clear.right >= pane.right - 38 && clear.top <= pane.top + 24
      const covered = ['.cc-running button', '.send-btn', '.polish-button', '[aria-label="联网搜索"]', '[aria-label="新建主控对话"]'].filter(selector => {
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
  await expect(button(page, '新建主控对话')).toBeEnabled()
})

for (const transport of ['wails', 'web']) {
  test(`${transport} 主控重开沿用对话消息列表，恢复原件、工具详情和旧回执`, async ({ page }) => {
    await page.addInitScript(() => {
      const w = window as any
      let handlers: any
      Object.defineProperty(w, '__e2eHandlers', {
        get: () => handlers,
        set(api) {
          handlers = api
          const attachment = { name: '相同.png', mimeType: 'image/png', bytes: 68 }
          const tool = { callId: 'control-1', index: 0, name: 'bash', arguments: '{"command":"echo ok"}',
            content: '历史输出 [已隐藏]', durationMs: 58, error: '', status: 'ok' }
          const record = (seq: number) => ({ seq, id: 'turn-' + seq, created: 1000 + seq, status: 'ok', question: '提问 ' + seq, answer: '回答 ' + seq })
          api.ControlHistory = async (before: number) => before ? [
            { ...record(1), status: 'interrupted', receipts: [{ callId: 'legacy', name: 'read', target: 'path="旧文档.txt"', status: 'ok', summary: '' }] },
          ] : [
            ...Array.from({ length: 39 }, (_, i) => record(i + 2)),
            { ...record(41), question: '［附件］', attachments: ['a', 'b'].map(id => ({ ...attachment, id, path: 'attachments/' + id + '.png' })),
              receipts: [{ callId: 'private-id', name: 'bash', target: '', status: 'ok', summary: '', tool }] },
          ]
          api.ReadAttachment = async () => 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jRZkAAAAASUVORK5CYII='
          api.ControlChat = async () => ({
            text: '新回复', progress: { revision: 1, tools: [tool] },
            receipts: [{ callId: 'source', name: 'bash', target: '', status: 'ok', summary: '', tool }],
          })
        },
      })
    })
    await open(page, `transport=${transport}`)
    const thread = log(page)
    await expect(thread.locator('.thread-inner > .msg-user')).toHaveCount(40)
    const last = thread.locator('.msg-user').last()
    await expect(last.locator('.msg-attachment-item')).toHaveCount(2)
    await expect(last.locator('img')).toHaveCount(2)
    await expect(last.locator('.msg-user-bubble')).toHaveCount(0)
    await expect.poll(async () => (await calls(page, 'ReadAttachment')).map((args: string[]) => args[0]).sort())
      .toEqual(['attachments/a.png', 'attachments/b.png'])
    const reply = thread.locator('.msg-assistant').last()
    await reply.locator('.tool-group-head').click()
    await reply.locator('.tool-head').click()
    await expect(reply).toContainText('历史输出 [已隐藏]')
    await expect(reply).toContainText('echo ok')
    await thread.getByRole('button', { name: '加载更早消息' }).click()
    await expect(thread.locator('.msg-user')).toHaveCount(41)
    const first = thread.locator('.msg-assistant').first()
    await expect(first.locator('.turn-status')).toHaveText('已停止')
    await first.locator('.tool-group-head').click()
    await first.locator('.tool-head').click()
    await expect(first).toContainText('旧文档.txt')
    expect((await calls(page, 'ControlHistory')).filter(([cursor]: number[]) => cursor > 0)).toEqual([[2]])
    await send(page, '现在执行')
    await expect(reply).toContainText('新回复')
    await expect(reply.locator('.tool-group-title')).toHaveText('1 次工具调用')
    await reply.locator('.tool-group-head').click()
    await expect(reply.locator('.tool-card')).toHaveCount(1)
    await page.reload()
    await expect(thread.locator('.msg-user')).toHaveCount(40)
    await expect(last.locator('.msg-attachment-item')).toHaveCount(2)
    await expect(reply.locator('.tool-group-title')).toHaveText('1 次工具调用')
  })
}
