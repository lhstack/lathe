import { expect, test, type Page } from '@playwright/test'

async function open(page: Page, query: string, width = 1360) {
  await page.setViewportSize({ width, height: 820 })
  await page.goto(`/e2e/app.html?fourTurns=1&${query}`)
  await expect(page.locator('.composer textarea')).toBeEditable()
  await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
}
const attachment = { name: 'notes.txt', mimeType: 'text/plain', buffer: Buffer.from('file notes') }

for (const transport of ['web', 'wails']) {
  test(`${transport} Codex uses the configured total even after a smaller live window is reported`, async ({ page }) => {
    await open(page, `transport=${transport}&nativeCodex&switchSessions`)
    await page.getByRole('button', { name: '展开会话状态栏' }).click()
    const panel = page.locator('.context-panel')
    const usage = panel.locator('.context-kv').filter({ hasText: '上下文占用' })
    await expect(usage).toContainText('4.1k / 272k')
    await page.evaluate(() => window.__e2eEmit('agent:usage', {
      sessionId: 'e2e-session', contextUsed: 136000, modelContextWindow: 258400,
      promptTokens: 100, completionTokens: 20, totalPromptTokens: 400, totalCompletionTokens: 21,
    }))
    await expect(usage).toContainText('136k / 272k')
    await expect(panel).not.toContainText('258k')
    await expect(panel.locator('.context-meter-fill')).toHaveAttribute('style', /width: 50%/)
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await expect(usage).toContainText('4.1k / 272k')
    await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
    await expect(usage).toContainText('4.1k / 272k')
  })

  test(`${transport} Codex accepts audio attachments but not video input`, async ({ page }) => {
    await open(page, `transport=${transport}&nativeCodex`)
    const composer = page.locator('.composer')
    await expect(composer.locator('textarea')).not.toHaveAttribute('placeholder', /视频/)
    await composer.locator('input[type=file]').setInputFiles([
      { name: 'clip.mp4', mimeType: 'video/mp4', buffer: Buffer.from('clip') },
      { name: 'voice.webm', mimeType: 'audio/webm', buffer: Buffer.from('sound') },
    ])
    await expect(page.getByText(/Codex CLI 不支持视频输入/)).toBeVisible()
    await expect(composer.getByRole('button', { name: '预览 voice.webm' })).toBeVisible()
    await expect(composer.getByText('clip.mp4')).toHaveCount(0)
    await page.locator('.send-btn').click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls
      .filter(call => /^SendTrackedMessage(WithOptions)?$/.test(call.method)).map(call => call.args[4])))
      .toEqual([[{ name: 'voice.webm', mimeType: 'audio/webm', base64Data: 'data:audio/webm;base64,c291bmQ=' }]])
  })

  test(`${transport} Codex sandbox is a separate session preference`, async ({ page }) => {
    await open(page, `transport=${transport}&nativeCodex`)
    await page.getByRole('button', { name: '展开会话状态栏' }).click()
    const toggle = page.getByRole('switch', { name: 'Codex 沙箱' })
    await expect(toggle).toBeChecked()
    await toggle.click()
    const dialog = page.getByRole('dialog', { name: '关闭 Codex 沙箱？' })
    await expect(dialog).toContainText(transport === 'web' ? '服务器' : '本机')
    await dialog.getByRole('button', { name: /取\s*消/ }).click()
    await expect(toggle).toBeChecked()
    await toggle.click()
    await dialog.getByRole('button', { name: '关闭沙箱' }).click()
    await expect(toggle).not.toBeChecked()
    await toggle.click()
    await expect(toggle).toBeChecked()
    const saved = await page.evaluate(() => window.__e2eCalls.filter(c =>
      ['SetCodexSandbox', 'SetSessionApproval'].includes(c.method)))
    expect(saved).toEqual([
      { method: 'SetCodexSandbox', args: ['e2e-session', 'provider-1', false] },
      { method: 'SetCodexSandbox', args: ['e2e-session', 'provider-1', true] },
    ])
    await open(page, `transport=${transport}`)
    const expand = page.getByRole('button', { name: '展开会话状态栏' })
    if (await expand.isVisible()) await expand.click()
    await expect(page.locator('.context-panel')).toContainText('审批模式')
    await expect(toggle).toHaveCount(0)
  })

  test(`${transport} formula rendering protects code and plain text`, async ({ page }) => {
    await open(page, `math&transport=${transport}`, transport === 'web' ? 360 : 1360)
    const user = page.locator('.msg-user-bubble').last()
    await expect(user.locator('.katex')).toHaveCount(1)
    await expect(user).toContainText('$10 到 $20')
    const answer = page.locator('.msg-assistant').last()
    await expect(answer.locator('.katex')).toHaveCount(4)
    await expect(answer.locator('.katex-display')).toHaveCount(2)
    for (const block of await answer.locator('.chat-equation.block').all()) {
      const bounds = await block.evaluate(el => {
        const formula = el.querySelector('.katex-html > :first-child')!.getBoundingClientRect()
        const container = el.getBoundingClientRect()
        return { offset: formula.left - container.left, width: formula.width, available: container.width }
      })
      expect(bounds.width).toBeGreaterThan(0)
      expect(bounds.width).toBeLessThan(bounds.available)
      expect(Math.abs(bounds.offset)).toBeLessThan(1)
    }
    await expect(answer).toContainText('$code$')
    await expect(answer).toContainText('$no$')
    await expect(answer).toContainText('\\notARealCommand')
    await expect(page.getByRole('button', { name: '润色', exact: true })).toHaveCount(0)
  })

  test(`${transport} pasted script reaches the send binding with its name and bytes`, async ({ page }) => {
    await open(page, `transport=${transport}`)
    const script = 'echo file-contents-42'
    const input = page.locator('.composer textarea')
    await input.fill('读取脚本')
    await input.evaluate((el, source) => {
      const clipboardData = new DataTransfer()
      clipboardData.items.add(new File([source], 'download_models.sh', { type: 'application/octet-stream' }))
      el.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData }))
    }, script)
    await expect(page.getByRole('button', { name: '预览 download_models.sh' })).toBeVisible()
    await page.locator('.send-btn').click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls
      .filter(call => /^SendTrackedMessage(WithOptions)?$/.test(call.method))
      .map(call => [call.args[0], call.args[1], call.args[4]])))
      .toEqual([['e2e-session', '读取脚本', [{ name: 'download_models.sh', mimeType: 'application/octet-stream',
        base64Data: `data:application/octet-stream;base64,${Buffer.from(script).toString('base64')}` }]]])
  })

  test(`${transport} drafts survive session change and successful submission clears them`, async ({ page }) => {
    await open(page, `switchSessions&transport=${transport}`)
    const input = page.locator('.composer textarea')
    await input.fill('第一个草稿')
    await page.locator('.composer input[type=file]').setInputFiles(attachment)
    const preview = page.getByRole('button', { name: '预览 notes.txt' })
    await expect(preview).toBeVisible()
    const switchTo = async (title: string) => page.locator('.session-row-title').filter({ hasText: title }).click()
    await switchTo('另一段长对话')
    await expect(input).toHaveValue('')
    await expect(preview).toHaveCount(0)
    await input.fill('第二个草稿')
    await switchTo('E2E 会话')
    await expect(input).toHaveValue('第一个草稿')
    await expect(preview).toBeVisible()
    await page.locator('.send-btn').click()
    await switchTo('另一段长对话')
    await expect(input).toHaveValue('第二个草稿')
    await switchTo('E2E 会话')
    await expect(input).toHaveValue('')
    await expect(preview).toHaveCount(0)
  })

  test(`${transport} polish five suggestions, retry with additional file, keep and clear original`, async ({ page }) => {
    await open(page, `polish&transport=${transport}`, transport === 'web' ? 360 : 1360)
    const input = page.locator('.composer textarea')
    const polish = page.getByRole('button', { name: '润色', exact: true })
    await expect(polish).toBeDisabled()
    await page.locator('.composer input[type=file]').setInputFiles(attachment)
    await expect(polish).toBeEnabled()
    await input.fill('草稿')
    await polish.click()
    const dialog = page.locator('.polish-modal')
    await expect(dialog.getByRole('tab')).toHaveCount(5)
    await dialog.getByRole('textbox').fill('补充信息')
    await dialog.locator('input[type=file]').setInputFiles({ ...attachment, name: 'extra.txt' })
    await expect(dialog.getByRole('button', { name: '预览 extra.txt' })).toBeVisible()
    await dialog.getByRole('button', { name: '重新生成' }).click()
    await dialog.getByRole('tab').nth(3).click()
    await expect(dialog.locator('.polish-result:visible')).toHaveText('候选4 草稿 补充信息')
    await dialog.getByRole('button', { name: '使用此版本' }).click()
    await page.getByRole('button', { name: '否，保留附件' }).click()
    await expect(input).toHaveValue('候选4 草稿 补充信息')
    await expect(page.locator('.composer').getByRole('button', { name: '预览 notes.txt' })).toBeVisible()
    await expect(page.locator('.composer').getByRole('button', { name: '预览 extra.txt' })).toHaveCount(0)
    await polish.click()
    await dialog.getByRole('button', { name: '使用此版本' }).click()
    await page.getByRole('button', { name: '是，清除附件' }).click()
    await expect(input).toHaveValue(/^候选1/)
    await expect(page.locator('.composer .composer-drafts')).toHaveCount(0)
    const calls = await page.evaluate(() => window.__e2eCalls.filter(c => ['PolishDraft', 'SendTrackedMessage', 'SendTrackedMessageWithOptions'].includes(c.method)))
    expect(calls.map(c => c.method)).toEqual(['PolishDraft', 'PolishDraft', 'PolishDraft'])
    expect(calls[1].args[1]).toMatchObject({ modelId: 'model-1', files: [{ name: 'notes.txt' }, { name: 'extra.txt' }] })
  })

  test(`${transport} polish retries in function mode only on request, preserving draft and both sets of files`, async ({ page }) => {
    await open(page, `polish&transport=${transport}`, transport === 'web' ? 360 : 1360)
    await page.evaluate(transport => {
      window.__e2eHandlers.PolishDraft = async (_, request) => {
        if ((request as { useFunction?: boolean }).useFunction) return ['甲', '乙', '丙', '丁', '戊']
        const reason = '[POLISH_SCHEMA_INVALID] 润色结果不是完整、合法的 JSON，请重新生成或更换模型'
        if (transport === 'web') return new Response(reason + '\n', { status: 400 })
        throw `Error: ${reason}`
      }
    }, transport)
    const input = page.locator('.composer textarea')
    await input.fill('保留我的草稿')
    await page.locator('.composer input[type=file]').setInputFiles(attachment)
    const original = page.locator('.composer').getByRole('button', { name: '预览 notes.txt' })
    await expect(original).toBeVisible()
    await page.getByRole('button', { name: '润色', exact: true }).click()
    const dialog = page.locator('.polish-modal')
    const alert = dialog.getByRole('alert')
    const retry = alert.getByRole('button', { name: '用函数模式重试' })
    await expect(alert).toContainText('生成润色建议失败：润色结果不是完整、合法的 JSON')
    await expect(alert).not.toContainText('POLISH_SCHEMA_INVALID')
    await expect(alert).toContainText('会话上下文、草稿、补充要求和全部附件重新发送')
    await expect(retry).toBeVisible()
    expect(await alert.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await expect(dialog.getByRole('button', { name: '使用此版本' })).toBeDisabled()
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'PolishDraft' || c.method.startsWith('Send')))
    expect(await calls()).toHaveLength(1)
    await dialog.getByRole('textbox').fill('补充说明')
    await dialog.locator('input[type=file]').setInputFiles({ ...attachment, name: 'extra.txt' })
    const reference = dialog.getByRole('button', { name: '预览 extra.txt' })
    await expect(reference).toBeVisible()
    await dialog.getByRole('button', { name: '重新生成' }).click()
    await expect(retry).toBeVisible()
    await expect(dialog.getByRole('textbox')).toHaveValue('补充说明')
    await expect(reference).toBeVisible()
    await expect(input).toHaveValue('保留我的草稿')
    const before = await calls()
    expect(before.map(c => c.method)).toEqual(['PolishDraft', 'PolishDraft'])
    expect(before[1].args[1]).not.toHaveProperty('useFunction')
    await retry.click()
    await expect(dialog.getByRole('tab')).toHaveCount(5)
    await expect(retry).toHaveCount(0)
    await expect(input).toHaveValue('保留我的草稿')
    await expect(reference).toBeVisible()
    const all = await calls()
    expect(all.map(c => c.method)).toEqual(['PolishDraft', 'PolishDraft', 'PolishDraft'])
    expect(all[2].args).toEqual(['e2e-session', { ...(before[1].args[1] as object), useFunction: true }])
    expect(all[2].args[1]).toMatchObject({ text: '保留我的草稿', extra: '补充说明', modelId: 'model-1', files: [{ name: 'notes.txt' }, { name: 'extra.txt' }] })
    await dialog.getByRole('button', { name: /取\s*消/ }).click()
    await expect(dialog).toBeHidden()
    await expect(input).toHaveValue('保留我的草稿')
    await expect(original).toBeVisible()
    await expect(page.locator('.composer .composer-draft')).toHaveCount(1)
  })
}

test('polish ignores a cancelled function retry and does not offer it on unrelated errors', async ({ page }) => {
  await open(page, 'polish&transport=wails')
  await page.evaluate(() => {
    let count = 0
    window.__e2eHandlers.PolishDraft = async () => {
      count++
      if (count === 1) throw new Error('[POLISH_SCHEMA_INVALID] 润色模型返回了空响应，请重新生成或更换模型')
      if (count === 2) {
        await new Promise<void>(resolve => window.addEventListener('finish-polish', () => resolve(), { once: true }))
        return ['甲', '乙', '丙', '丁', '戊']
      }
      if (count === 3) throw new Error('401 Unauthorized')
      throw new Error('润色模型未按要求仅提交一次函数调用，请重新生成或更换模型')
    }
  })
  const input = page.locator('.composer textarea')
  const polish = page.getByRole('button', { name: '润色', exact: true })
  const dialog = page.locator('.polish-modal')
  const retry = dialog.getByRole('button', { name: '用函数模式重试' })
  await input.fill('我的草稿')
  await polish.click()
  await retry.click()
  await expect(dialog.getByRole('status')).toContainText('正在整理')
  await dialog.getByRole('button', { name: /取\s*消/ }).click()
  await expect(dialog).toBeHidden()
  await expect(input).toHaveValue('我的草稿')
  await polish.click()
  await expect(dialog.getByRole('alert')).toContainText('API Key')
  await page.evaluate(() => window.dispatchEvent(new Event('finish-polish')))
  await expect(retry).toHaveCount(0)
  await expect(dialog.getByRole('tab')).toHaveCount(0)
  await expect(dialog.getByRole('alert')).toContainText('API Key')
  await dialog.getByRole('button', { name: '重新生成' }).click()
  await expect(dialog.getByRole('alert')).toContainText('函数调用')
  await expect(retry).toHaveCount(0)
  await expect(input).toHaveValue('我的草稿')
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'PolishDraft' || c.method.startsWith('Send'))
    .map(c => (c.args[1] as { useFunction?: boolean }).useFunction ?? false))).toEqual([false, true, false, false])
})

test('polish rejects incomplete results and keeps the draft until a valid version is selected', async ({ page }) => {
  await open(page, 'polish&transport=web', 360)
  await page.evaluate(() => {
    const results = [['初稿'], ['甲', '乙', null, '丁', '戊'], ['甲', '乙', '  ', '丁', '戊'], ['甲', '乙', ' 甲 ', '丁', '戊'], ['甲', '乙', '丙', '丁', '戊']]
    window.__e2eHandlers.PolishDraft = async () => results.shift()
  })
  const input = page.locator('.composer textarea')
  await input.fill('草稿')
  await page.getByRole('button', { name: '润色', exact: true }).click()
  const dialog = page.locator('.polish-modal')
  for (const hint of ['五个不同的非空版本', '不是字符串', '内容为空', '重复版本']) {
    await expect(dialog.getByRole('alert')).toContainText(hint)
    await expect(dialog.getByRole('tab')).toHaveCount(0)
    await expect(dialog.getByRole('button', { name: '用函数模式重试' })).toHaveCount(0)
    await expect(dialog.getByRole('button', { name: '使用此版本' })).toBeDisabled()
    await expect(input).toHaveValue('草稿')
    await dialog.getByRole('button', { name: '重新生成' }).click()
  }
  await expect(dialog.getByRole('tab')).toHaveCount(5)
  await dialog.getByRole('tab').last().click()
  await dialog.getByRole('button', { name: '使用此版本' }).click()
  await expect(input).toHaveValue('戊')
})

test('mobile: rule order, multiple resources, skills, system tools and token details', async ({ page }) => {
  await open(page, 'transport=web', 360)
  await page.getByRole('button', { name: '打开会话状态面板' }).click()
  const picker = page.locator('.session-prompt .ant-select-selector')
  await expect(picker).toBeVisible()
  expect((await picker.boundingBox())!.height).toBeLessThanOrEqual(28)
  await page.getByRole('button', { name: '上下文占用详情' }).click()
  await expect(page.locator('.token-part')).toHaveCount(11)
  await expect(page.locator('.token-dialog')).toContainText('旧快照，未记录对应总量')
  await expect(page.locator('.token-dialog')).not.toContainText('快照占用 − 分项合计')
  await page.locator('.feature-dialog .ant-modal-close').click()
  await page.getByRole('button', { name: /提示词文件/ }).click()
  await expect(page.locator('.rule-row')).toHaveCount(2)
  await expect(page.getByRole('button', { name: '移除文件' })).toHaveCount(0)
  await page.getByRole('button', { name: '下移' }).first().click()
  await page.getByRole('button', { name: '选择文件' }).click()
  await page.locator('.dir-picker-row').filter({ hasText: 'a.md' }).click()
  await page.locator('.dir-picker-row').filter({ hasText: 'b.txt' }).click()
  await page.getByRole('button', { name: /添加.*2/ }).click()
  await expect(page.locator('.rule-row')).toHaveCount(4)
  await expect(page.locator('.rule-row').getByText('待校验')).toHaveCount(2)
  await page.getByRole('button', { name: '移除文件' }).last().click()
  const save = page.locator('.feature-dialog .ant-modal-footer .ant-btn-primary')
  await save.click()
  await expect(page.getByRole('button', { name: /提示词文件.*3\/3/ })).toBeVisible()
  await page.getByRole('switch', { name: '注入技能清单' }).click()
  await page.getByRole('button', { name: /工具管理/ }).click()
  await page.getByRole('switch', { name: '全部工具启停' }).click()
  await page.getByRole('switch', { name: 'read', exact: true }).click()
  await save.click()
  await expect(page.getByRole('button', { name: /工具管理.*1\/5/ })).toBeVisible()
  const prefs = await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveSessionPreferences').at(-1)?.args[1])
  expect(prefs).toMatchObject({ rules: [{ kind: 'project' }, { kind: 'global' }, { kind: 'custom' }], skillsOnDemand: true, disabledTools: ['write', 'bash', 'read_skill', 'skill_list'] })
})

test('Codex native chat uses reported usage, restores tool cards and hides only Lathe overrides', async ({ page }) => {
  await open(page, 'transport=wails&nativeCodex')
  await page.getByRole('button', { name: '展开会话状态栏' }).click()
  const panel = page.locator('.context-panel')
  await expect(panel).toContainText('Codex 负责前台工具')
  await expect(panel).toContainText('生成模型')
  await expect(panel).toContainText('子代理')
  await expect(panel.getByText('系统工具')).toHaveCount(0)
  await expect(panel.getByText('注入技能清单')).toHaveCount(0)
  await expect(panel.getByRole('radiogroup', { name: '摘要请求模式' })).toHaveCount(0)
  const reasoning = panel.locator('.context-kv').filter({ hasText: '本轮推理' })
  await expect(reasoning).toContainText('17')
  await page.evaluate(() => window.__e2eEmit('agent:usage', { sessionId: 'e2e-session', contextUsed: 321, modelContextWindow: 900,
    promptTokens: 100, completionTokens: 20, totalPromptTokens: 400, totalCompletionTokens: 21, totalCachedTokens: 87, reasoningTokens: 11 }))
  await expect(reasoning).toContainText('11')
  await expect(panel).toContainText('321 / 272k')
  await expect(panel).toContainText('421')
  await expect(panel).toContainText('87')
  const answer = page.locator('.msg-assistant').last()
  await answer.getByRole('button', { name: /1 次工具调用/ }).click()
  await answer.locator('.tool-head').click()
  await expect(answer).toContainText('Codex · 前台命令')
  await expect(answer).toContainText('fixture command output')
  await expect(answer.locator('.tool-card')).toHaveCount(1)
})

test('context details pair estimates with the same snapshot and refresh on usage', async ({ page }) => {
  await open(page, 'transport=wails')
  await page.evaluate(() => {
    const snapshot = { system: 120, tools: 50, calls: 20, results: 10, user: 4, assistant: 16, reasoning: 0, images: 0, audio: 0, video: 0, other: 0, capturedAt: Date.now() }
    let first = true
    window.__e2eHandlers.ContextBreakdown = async () => {
      const result = first ? { ...snapshot, source: 'reported', snapshotUsed: 300 } : { ...snapshot, source: 'estimated', snapshotUsed: 190 }
      first = false
      return result
    }
  })
  await page.getByRole('button', { name: '展开会话状态栏' }).click()
  await page.getByRole('button', { name: '上下文占用详情' }).click()
  const dialog = page.locator('.token-dialog')
  await expect(dialog).toContainText('模型实报')
  await expect(dialog).toContainText('分项合计约 220 tokens')
  await expect(dialog).toContainText('快照占用 − 分项合计：+80 tokens')
  await page.evaluate(() => window.__e2eEmit('agent:usage', { sessionId: 'e2e-session', contextUsed: 800, promptTokens: 1, completionTokens: 2, totalPromptTokens: 3, totalCompletionTokens: 4 }))
  await expect(dialog).toContainText('当前占用 800 tokens')
  await expect(dialog).toContainText('上下文估算')
  await expect(dialog).toContainText('快照占用 190 tokens')
  await expect(dialog).toContainText('快照占用 − 分项合计：-30 tokens')
})

for (const transport of ['web', 'wails']) {
  test(`${transport} system prompt icon opens ordered sources and only the matching request`, async ({ page }) => {
    const mobile = transport === 'web'
    await open(page, `transport=${transport}`, mobile ? 320 : 1360)
    await page.evaluate(() => {
      const api = window.__e2eHandlers
      const breakdown = api.ContextBreakdown
      api.ContextBreakdown = async id => ({ ...await breakdown(id) as object, source: 'reported', promptSnapshotId: 'prompt-1' })
      const first = { label: '内置系统提示词', text: '基础指令', separator: '' }
      const rule = { label: '项目 AGENTS.md', text: '规则新版本\n<img src=x>', path: '/work/' + 'abc'.repeat(60) + '/AGENTS.md', separator: '\n\n' }
      api.SystemPromptPreview = async () => ({
        current: [first, { label: '会话提示词 · 编程', text: '编程规则', separator: '\n\n' }, rule],
        snapshotId: 'prompt-1', snapshot: [first, { ...rule, text: '请求时的旧规则' }],
      })
    })
    await page.getByRole('button', { name: mobile ? '打开会话状态面板' : '展开会话状态栏' }).click()
    await page.getByRole('button', { name: '上下文占用详情' }).click()
    const row = page.locator('.token-part').filter({ hasText: '系统提示词' })
    const entry = row.getByRole('button', { name: '查看系统提示词' })
    await expect(entry).toBeVisible()
    expect(await row.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SystemPromptPreview').map(c => c.args))
    expect(await calls()).toEqual([])
    await entry.click()
    const dialog = page.locator('.system-prompt-dialog')
    await expect(dialog.locator('summary')).toHaveText(['内置系统提示词', '会话提示词 · 编程', '项目 AGENTS.md'])
    await dialog.locator('summary').last().click()
    await expect(dialog.locator('.system-prompt-path')).toBeVisible()
    await expect(dialog.locator('details').last().locator('pre')).toHaveText('规则新版本\n<img src=x>')
    await expect(dialog.locator('img')).toHaveCount(0)
    expect(await dialog.locator('.ant-modal-body').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await dialog.getByRole('switch', { name: '完整原文' }).click()
    expect(await dialog.locator('pre').textContent()).toBe('基础指令\n\n编程规则\n\n规则新版本\n<img src=x>')
    await dialog.getByText('本次请求', { exact: true }).click()
    await expect(dialog.locator('pre')).toHaveText('基础指令\n\n请求时的旧规则')
    await expect(dialog).not.toContainText('规则新版本')
    expect(await calls()).toEqual([['e2e-session']])
    await dialog.locator('.ant-modal-close').click()
    await expect(entry).toBeVisible()
    await page.evaluate(() => {
      window.__e2eHandlers.SystemPromptPreview = async () => ({ current: [{ label: '内置系统提示词', text: '重新读取', separator: '' }],
        snapshotId: 'other-request', snapshot: [{ label: '内置系统提示词', text: '不匹配的请求', separator: '' }] })
    })
    await entry.click()
    await expect(dialog).toContainText('重新读取')
    await expect(dialog).toContainText('没有与该明细匹配的请求原文')
    await expect(dialog).not.toContainText('不匹配的请求')
    await expect(dialog.getByText('本次请求', { exact: true })).toHaveCount(0)
    expect(await calls()).toEqual([['e2e-session'], ['e2e-session']])
  })
}

test('system prompt preview retries a failed read without inventing an old snapshot', async ({ page }) => {
  await open(page, 'transport=wails')
  await page.evaluate(() => {
    let failed = false
    window.__e2eHandlers.SystemPromptPreview = async () => {
      if (!failed) { failed = true; throw new Error('规则文件已改变') }
      return { current: [{ label: '内置系统提示词', text: '最新配置', separator: '' }] }
    }
  })
  await page.getByRole('button', { name: '展开会话状态栏' }).click()
  await page.getByRole('button', { name: '上下文占用详情' }).click()
  await page.getByRole('button', { name: '查看系统提示词' }).click()
  const dialog = page.locator('.system-prompt-dialog')
  await expect(dialog).toContainText('读取系统提示词失败')
  await dialog.getByRole('button', { name: /重\s*试/ }).click()
  await expect(dialog).toContainText('最新配置')
  await expect(dialog).toContainText('当前配置不代表历史请求')
  await expect(dialog.getByText('本次请求', { exact: true })).toHaveCount(0)
})

test('mobile: visible file actions stay aligned at 320 and 390', async ({ page }) => {
  await open(page, 'transport=web', 390)
  const files = page.getByRole('button', { name: '文件', exact: true })
  if (!await files.isVisible()) await page.getByRole('button', { name: /更多/ }).click()
  await files.click()
  const bar = page.locator('.filesystem-toolbar')
  await expect(bar.getByText('新建文件夹', { exact: true })).toBeVisible()
  await expect(bar.getByText('新建文件', { exact: true })).toBeVisible()
  for (const width of [320, 390]) {
    await page.setViewportSize({ width, height: 760 })
    const row = await bar.locator('button').evaluateAll(buttons => buttons.map(b => [b.getBoundingClientRect().y, b.scrollWidth - b.clientWidth]))
    expect(new Set(row.map(([y]) => y)).size).toBe(1)
    expect(row.every(([, overflow]) => overflow <= 1)).toBe(true)
  }
})

test('draft recovery blocks attachment imports until missing files are resolved explicitly', async ({ page }) => {
  await page.goto('/e2e/app.html?fourTurns=1&holdDraft&transport=web&polish')
  const input = page.locator('.composer textarea')
  const add = page.getByRole('button', { name: '添加附件', exact: true })
  await expect(input).toBeVisible()
  await expect(input).not.toBeEditable()
  await expect(add).toBeDisabled()
  await expect(page.locator('.composer input[type=file]')).toBeDisabled()
  await page.evaluate(() => window.dispatchEvent(new Event('release-draft')))
  await expect(input).toHaveValue('恢复的正文')
  await expect(page.locator('.msg-error').filter({ hasText: 'missing.txt' })).toBeVisible()
  await expect(page.locator('.send-btn')).toBeDisabled()
  await input.press('Enter')
  expect(await page.evaluate(() => window.__e2eCalls.some(c => /^(SendTracked|SaveComposerDraft)/.test(c.method)))).toBe(false)
  await page.getByRole('button', { name: '仅保留可用内容' }).click()
  await expect(input).toBeEditable()
  await expect(add).toBeEnabled()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SaveComposerDraft')?.args[1]))
    .toEqual({ text: '恢复的正文', revision: '3', replaceFiles: true, files: [] })
})

test('slow attachment outlives its original panel without leaking to the next session', async ({ page }) => {
  await open(page, 'switchSessions&transport=wails')
  await page.evaluate(() => {
    const read = FileReader.prototype.readAsDataURL
    FileReader.prototype.readAsDataURL = function(file) {
      window.addEventListener('release-file', () => read.call(this, file), { once: true })
    }
  })
  await page.locator('.composer input[type=file]').setInputFiles(attachment)
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await page.locator('.composer textarea').fill('第二个会话')
  await page.evaluate(() => window.dispatchEvent(new Event('release-file')))
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SaveComposerDraft' && c.args[0] === 'e2e-session')?.args[1]))
    .toMatchObject({ files: [{ name: 'notes.txt' }] })
  const file = page.getByRole('button', { name: '预览 notes.txt' })
  await expect(file).toHaveCount(0)
  await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
  await expect(file).toBeVisible()
  await expect(page.locator('.composer textarea')).toHaveValue('')
})

test('failed send does not replace new edits and the original can be restored', async ({ page }) => {
  await open(page, 'transport=wails')
  await page.evaluate(() => {
    window.__e2eHandlers.SendTrackedMessage = window.__e2eHandlers.SendTrackedMessageWithOptions = async () => {
      await new Promise(resolve => window.addEventListener('reject-send', resolve, { once: true }))
      throw new Error('模拟发送失败')
    }
  })
  const input = page.locator('.composer textarea')
  await input.fill('原始文字')
  await page.locator('.composer input[type=file]').setInputFiles(attachment)
  const preview = page.getByRole('button', { name: '预览 notes.txt' })
  await expect(preview).toBeVisible()
  await input.press('Enter')
  await expect(input).toHaveValue('')
  await input.fill('新的文字')
  await page.evaluate(() => window.dispatchEvent(new Event('reject-send')))
  await expect(page.getByText('上一条发送失败，附件 1 个')).toBeVisible()
  await expect(input).toHaveValue('新的文字')
  await expect(preview).toHaveCount(0)
  await input.fill('')
  await page.locator('.stop-btn').filter({ hasText: '恢复' }).click()
  await expect(input).toHaveValue('原始文字')
  await expect(preview).toBeVisible()
})

test('conflicting saves keep local edits until confirmed reload', async ({ page }) => {
  await open(page, 'transport=web')
  await page.evaluate(() => {
    window.__e2eHandlers.SaveComposerDraft = async () => { throw new Error('其他窗口已修改草稿') }
    window.__e2eHandlers.ComposerDraft = async () => ({ text: '另一窗口内容', revision: '8', files: [] })
  })
  const input = page.locator('.composer textarea')
  await input.fill('本地内容')
  const reload = page.locator('.msg-error').getByRole('button', { name: '重新载入' })
  await expect(reload).toBeVisible()
  await expect(input).toHaveValue('本地内容')
  await reload.click()
  await page.getByRole('dialog').getByRole('button', { name: '重新载入' }).click()
  await expect(input).toHaveValue('另一窗口内容')
  await expect(input).toBeEditable()
})

test('mobile formulas protect indented code, embedded ticks and escaped dollars; long blocks scroll locally', async ({ page }) => {
  await open(page, 'math&mathEdges&transport=web', 320)
  const answer = page.locator('.msg-assistant').last()
  await expect(answer).toContainText('$literal$')
  await expect(answer).toContainText('$inner$')
  await expect(answer).toContainText('$escape$')
  await expect(answer).not.toContainText('lathe-equation-')
  await expect(answer.locator('.katex')).toHaveCount(5)
  const block = answer.locator('.chat-equation.block').last()
  expect(await block.evaluate(el => el.scrollWidth > el.clientWidth && el.getBoundingClientRect().right <= innerWidth)).toBe(true)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
})

test('switching sessions keeps one prompt row and previews only the selected prompt', async ({ page }) => {
  await open(page, 'switchSessions&transport=wails')
  await page.evaluate(() => {
    window.__e2eHandlers.PromptOptions = async () => [{ id: 'p1', name: '代码审查' }]
    window.__e2eHandlers.SetSessionPrompt = async () => {}
    window.__e2eHandlers.GetPrompt = async id => ({ id, content: '逐行核对\n' + '只报告实际问题。'.repeat(200) })
  })
  await page.getByRole('button', { name: '展开会话状态栏' }).click()
  for (const title of ['另一段长对话', 'E2E 会话', '另一段长对话']) {
    await expect(page.getByRole('button', { name: /工具管理/ })).toBeVisible()
    await page.locator('.session-row-title').filter({ hasText: title }).click()
    await expect(page.locator('.session-prompt')).toHaveCount(1, { timeout: 2000 })
  }
  await page.locator('.session-prompt .ant-select-selector').click()
  await page.locator('.ant-select-dropdown:visible').getByText('代码审查').click()
  expect(await page.evaluate(() => window.__e2eCalls.some(c => c.method === 'GetPrompt'))).toBe(false)
  await page.locator('.session-prompt').getByText('提示词', { exact: true }).hover()
  await expect(page.locator('.session-prompt-preview')).toContainText('逐行核对')
  expect(await page.locator('.session-prompt-preview').evaluate(el => el.scrollHeight > el.clientHeight)).toBe(true)
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'GetPrompt').at(-1)?.args)).toEqual(['p1'])
})

test('short mobile viewport: token and preferences dialogs have only necessary scroll regions', async ({ page }) => {
  await open(page, 'transport=web', 360)
  await page.setViewportSize({ width: 360, height: 640 })
  await page.evaluate(() => {
    const api = window.__e2eHandlers, runtime = api.RuntimeInfo
    api.RuntimeInfo = async id => ({ ...await runtime(id) as object, systemTools: Array.from({ length: 22 }, (_, i) => `tool_${i}`) })
  })
  await page.getByRole('button', { name: '打开会话状态面板' }).click()
  await page.getByRole('switch', { name: '注入技能清单' }).click()
  await expect(page.getByRole('button', { name: /工具管理.*22/ })).toBeVisible()
  for (const name of [/上下文占用详情/, /工具管理/, /提示词文件/]) {
    await page.getByRole('button', { name }).click()
    const dialog = page.locator('.feature-dialog:visible')
    await expect(dialog).toBeVisible()
    const body = dialog.locator('.ant-modal-body')
    expect.soft(await body.evaluate(el => el.scrollHeight - el.clientHeight), name.source).toBeLessThanOrEqual(1)
    expect(await body.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    if (name.source === '工具管理') {
      const list = dialog.locator('.feature-scroll')
      expect(await list.evaluate(el => el.scrollHeight > el.clientHeight)).toBe(true)
      await list.evaluate(el => { el.scrollTop = el.scrollHeight })
      await expect(list.getByRole('switch', { name: 'tool_21' })).toBeInViewport()
      await expect.poll(() => dialog.evaluate(el => getComputedStyle(el).transform)).toBe('none')
      const position = () => list.evaluate(el => [el.scrollTop, el.clientHeight, el.getBoundingClientRect().top])
      const before = await position()
      await dialog.getByRole('switch', { name: '全部工具启停' }).click()
      await expect(dialog.locator('.tool-batch')).toContainText('已开启 0/22')
      await expect.poll(position).toEqual(before)
      expect(await list.evaluate(el => el.getAnimations({ subtree: true }).length)).toBe(0)
      await dialog.getByPlaceholder('搜索名称或工具 ID').fill('tool_21')
      await dialog.getByRole('switch', { name: '匹配项工具启停' }).click()
      await expect(dialog.locator('.tool-batch')).toContainText('已开启 1/22')
      await expect(list.getByRole('switch')).toBeChecked()
      for (const part of [body, list, dialog.locator('.tool-batch')]) {
        expect(await part.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
      }
    } else if (name.source === '提示词文件') {
      const row = dialog.locator('.rule-row').first()
      expect(await row.evaluate(el => {
        const meta = el.querySelector('.rule-meta')!.getBoundingClientRect()
        const actions = el.querySelector('.rule-actions')!.getBoundingClientRect()
        return Math.abs(meta.top + meta.height / 2 - actions.top - actions.height / 2)
      })).toBeLessThanOrEqual(1)
      await row.getByRole('button', { name: '查看完整路径' }).click()
      await expect(page.locator('.compact-path-detail')).toHaveText(await row.locator('.rule-path code').innerText())
    } else await expect(dialog).toContainText('1,610')
    await dialog.locator('.ant-modal-close').click()
  }
})

test.describe('触屏工具管理', () => {
  test.use({ hasTouch: true, isMobile: true })
  for (const width of [320, 360, 393]) {
    test(`长工具名批量启停全程不横向溢出 ${width}px`, async ({ page }) => {
      await open(page, 'transport=web', width)
      await page.setViewportSize({ width, height: 640 })
      await page.evaluate(() => {
        const api = window.__e2eHandlers, runtime = api.RuntimeInfo
        const systemTools = Array.from({ length: 22 }, (_, i) => `group${i % 2}_${'long_tool_name_'.repeat(6)}${i}`)
        api.RuntimeInfo = async id => ({ ...await runtime(id) as object, systemTools })
      })
      await page.getByRole('button', { name: '打开会话状态面板' }).tap()
      await page.getByRole('switch', { name: '注入技能清单' }).tap()
      await page.getByRole('button', { name: /工具管理.*22/ }).tap()
      const dialog = page.locator('.feature-dialog:visible')
      const all = dialog.getByRole('switch', { name: '全部工具启停' })
      await expect(all).toBeChecked()
      await expect.poll(() => dialog.evaluate(el => getComputedStyle(el).transform)).toBe('none')
      await dialog.evaluate(el => {
        const containers = [document.documentElement, el, ...el.querySelectorAll('.ant-modal-content,.ant-modal-body,.session-extras,.tool-batch,.system-tool-list,.system-tool-row')]
        el.setAttribute('data-sampling', 'true')
        let peak = 0
        const measure = () => {
          peak = Math.max(peak, ...containers.map(c => c.scrollWidth - c.clientWidth))
          el.setAttribute('data-peak', String(peak))
          if (el.hasAttribute('data-sampling')) requestAnimationFrame(measure)
        }
        measure()
      })
      for (const count of [0, 22, 0]) {
        await all.tap()
        await expect(dialog.locator('.tool-batch')).toContainText(`已开启 ${count}/22`)
      }
      await dialog.getByPlaceholder('搜索名称或工具 ID').fill('group1')
      await dialog.getByRole('switch', { name: '匹配项工具启停' }).tap()
      await expect(dialog.locator('.tool-batch')).toContainText('已开启 11/22')
      const peak = await dialog.evaluate(async el => {
        await Promise.all(el.getAnimations({ subtree: true }).filter(a => a.effect?.getComputedTiming().iterations !== Infinity).map(a => a.finished.catch(() => undefined)))
        await new Promise(requestAnimationFrame)
        el.removeAttribute('data-sampling')
        return Number(el.getAttribute('data-peak'))
      })
      expect(peak).toBeLessThanOrEqual(1)
      await dialog.getByRole('button', { name: /保\s*存/ }).tap()
      await expect(page.getByRole('button', { name: /工具管理.*11\/22/ })).toBeVisible()
      const prefs = await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveSessionPreferences').at(-1)?.args[1] as { disabledTools: string[] })
      expect(prefs.disabledTools).toHaveLength(11)
      expect(prefs.disabledTools.every(n => n.startsWith('group0_'))).toBe(true)
    })
  }
})

test('desktop file toolbar creates folders in the displayed directory', async ({ page }) => {
  await open(page, 'transport=wails')
  await page.getByRole('button', { name: '文件', exact: true }).click()
  await page.locator('.filesystem-toolbar').getByText('新建文件夹').click()
  await page.getByPlaceholder('文件夹名称').fill('新目录')
  await page.getByRole('dialog').getByRole('button', { name: /创\s*建/ }).click()
  await expect(page.locator('.filesystem-table').getByText('新目录')).toBeVisible()
})

for (const width of [390, 1360]) test(`tool output hands scrolling back to the list at both boundaries ${width}`, async ({ page }) => {
  await page.setViewportSize({ width, height: 850 })
  await page.goto('/e2e/app.html?transport=web&longTool')
  await page.locator('.tool-group-head').filter({ hasText: '12 次工具调用' }).click()
  const list = page.locator('.tool-group.open .msg-tools').first()
  await expect(list).toBeVisible()
  await list.evaluate(el => {
    const thread = el.closest<HTMLElement>('.thread-virtual')!
    thread.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -80 }))
    thread.scrollTop += el.getBoundingClientRect().top - thread.getBoundingClientRect().top - 10
  })
  await list.locator('.tool-head').first().click()
  const output = list.locator('.tool-output')
  await expect(output).toContainText('最后一行')
  await output.hover()
  await expect(output).toBeInViewport({ ratio: 0.8 })
  await expect.poll(() => output.evaluate(el => el.matches(':hover'))).toBe(true)
  const before = await list.evaluate(el => el.scrollTop)
  await page.mouse.wheel(0, 160)
  await expect.poll(() => output.evaluate(el => el.scrollTop)).toBeGreaterThan(0)
  expect(await list.evaluate(el => el.scrollTop)).toBe(before)
  await output.evaluate(el => { el.scrollTop = el.scrollHeight })
  await page.mouse.wheel(0, 70)
  await expect.poll(() => list.evaluate(el => el.scrollTop)).toBeGreaterThan(before)
  await output.evaluate(el => { el.scrollTop = 0 })
  await page.mouse.wheel(0, -100)
  await expect.poll(() => list.evaluate(el => el.scrollTop)).toBeLessThanOrEqual(before)
  await list.evaluate(el => { el.scrollTop = el.scrollHeight })
  expect(await list.evaluate(el => el.lastElementChild!.getBoundingClientRect().bottom <= el.getBoundingClientRect().bottom + 1)).toBe(true)
})

for (const transport of ['web', 'wails']) test(`${transport} active stream survives switching, overlapping snapshots and final flush`, async ({ page }) => {
  await open(page, `switchSessions&transport=${transport}`)
  const active = { sessionId: 'e2e-session', userSeq: 9 }
  await page.evaluate(active => {
    const api = window.__e2eHandlers, old = api.ListMessagePage, state = api.SessionRunState
    api.ListMessagePage = async (...args) => {
      const result = await old(...args) as { messages: Record<string, unknown>[] }
      if (args[0] === active.sessionId) result.messages.push({ ...result.messages[0], seq: 9, id: 'u9', content: '新问题' })
      return result
    }
    api.SessionRunState = async id => {
      if (id !== active.sessionId) return state(id)
      window.__e2eEmit('agent:delta', { ...active, revision: 2, content: '中' })
      window.__e2eEmit('agent:queued', { sessionId: active.sessionId, running: true, activeUserSeq: 9, queueRevision: 3, pending: 1 })
      window.__e2eEmit('agent:delta', { ...active, revision: 3, content: '后' })
      return { running: true, activeUserSeq: 9, queueRevision: 2, pending: 0,
        preview: { ...active, revision: 2, content: '前中', reasoning: '推理可恢复', replace: true } }
    }
    window.__e2eEmit('agent:user', { sessionId: active.sessionId, seq: 9, messageId: 'u9', content: '新问题' })
    window.__e2eEmit('agent:delta', { ...active, revision: 1, content: '前' })
  }, active)
  const answer = page.locator('.msg-assistant').last()
  await expect(answer).toContainText('前')
  await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
  await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
  await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
  await expect(answer.locator('.md-body')).toHaveText('前中后')
  await answer.locator('.reasoning-toggle').click()
  await expect(answer).toContainText('推理可恢复')
  await page.evaluate(active => {
    window.__e2eEmit('agent:delta', { ...active, revision: 3, content: '后' })
    window.__e2eEmit('agent:delta', { ...active, revision: 4, content: '尾' })
  }, active)
  await expect(answer.locator('.md-body')).toHaveText('前中后尾')
  await page.evaluate(active => {
    window.__e2eEmit('agent:delta', { ...active, revision: 5, replace: true, content: '已确认', reasoning: '新思考' })
    window.__e2eEmit('agent:delta', { ...active, revision: 4, content: '尾' })
    window.__e2eEmit('agent:delta', { ...active, revision: 6, content: '重试' })
  }, active)
  await expect(answer.locator('.md-body')).toHaveText('已确认重试')
  await expect(answer).toContainText('新思考')
  await expect(answer).not.toContainText('推理可恢复')
  await page.evaluate(active => window.__e2eEmit('agent:done', { ...active, messageId: 'a10', seq: 10, content: '前中后尾', reasoning: '推理可恢复', queueRevision: 3 }), active)
  await expect(page.locator('.msg-assistant[data-turn="5"]')).toHaveCount(1)
  await expect(answer.locator('.md-body')).toHaveText('前中后尾')
})

for (const transport of ['web', 'wails']) test(`${transport} subagent debug streams separately and reopens in the original session`, async ({ page }) => {
  const phone = transport === 'web'
  await open(page, `switchSessions&transport=${transport}`, phone ? 360 : 1360)
  const run = { id: 'debug-1', sessionId: 'e2e-session', agentId: 'a', name: '检查者', startedAt: Date.now(), status: 'running',
    revision: 2, content: '第一段', reasoning: '调试推理', prompt: '只用于调试', tools: [
      { index: 0, callId: 'r', toolName: 'read', arguments: '{"path":"."}', status: 'running' },
    ] }
  await page.evaluate(run => {
    const api = window.__e2eHandlers
    let started = false
    api.SessionSubAgents = async session => ({ agents: [{ id: 'c', name: '审阅者' }, { id: 'a', name: '检查者' }, { id: 'b', name: '未启用' }],
      enabled: session === run.sessionId ? ['c', 'a'] : [] })
    api.SubagentDebugRuns = async session => started && session === run.sessionId ? [{ ...run, revision: 4, content: '离开后继续输出' }] : []
    api.StartSubagentDebug = async () => {
      started = true
      window.__e2eEmit('subagent:debug', run)
      return { ...run, revision: 1, content: '', reasoning: '', tools: [] }
    }
    api.StopSubagentDebug = async () => {
      window.__e2eEmit('subagent:debug', { ...run, revision: 5, status: 'stopped', content: '保留已输出内容' })
    }
  }, run)
  await page.getByRole('button', { name: phone ? '打开会话状态面板' : '展开会话状态栏' }).click()
  const row = page.locator('.session-config-agent-head').filter({ hasText: '检查者' })
  const entry = row.getByRole('button', { name: '调试子代理 检查者' })
  await expect(page.getByRole('button', { name: '调试子代理', exact: true })).toHaveCount(0)
  await expect(row.getByRole('button')).toHaveCount(3)
  await expect(row.getByRole('button', { name: '编辑子代理 检查者' })).toBeVisible()
  await expect(row.getByRole('button', { name: '删除子代理 检查者' })).toBeVisible()
  expect(await row.evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
  const dialog = page.locator('.subagent-debug-modal')
  const output = dialog.getByRole('region', { name: '调试输出' })
  const start = dialog.getByRole('button', { name: '开始调试' })
  const close = dialog.getByRole('button', { name: /^关\s*闭$/ })
  await page.getByRole('button', { name: '调试子代理 未启用' }).click()
  await expect(dialog).not.toContainText('请先在本会话勾选启用该子代理')
  await dialog.getByRole('textbox', { name: '调试任务' }).fill('验证提示词')
  await expect(start).toBeEnabled()
  await close.click()
  await entry.click()
  await expect(start).toBeDisabled()
  await expect(dialog).not.toContainText('未启用')
  await expect(dialog.getByLabel('调试目标')).toContainText('检查者')
  await dialog.getByRole('textbox', { name: '调试任务' }).fill(run.prompt)
  await dialog.locator('input[type=file]').setInputFiles(attachment)
  await expect(dialog.getByRole('button', { name: '预览 notes.txt' })).toBeVisible()
  await start.click()
  await expect(output).toContainText('第一段')
  await expect(dialog.getByRole('button', { name: '删除记录' })).toHaveCount(0)
  await expect(dialog.getByRole('button', { name: '清空历史' })).toHaveCount(0)
  await output.locator('.reasoning-toggle').click()
  await expect(output).toContainText('调试推理')
  await output.locator('.tool-group-head').click()
  await expect(output.locator('.tool-head')).toHaveCount(1)
  await page.evaluate(run => {
    window.__e2eEmit('subagent:debug', { ...run, sessionId: 'second-session', revision: 10, content: '不可显示' })
    window.__e2eEmit('subagent:debug', { ...run, revision: 3, content: '第一段第二段', tools: [{ ...run.tools[0], status: 'ok', content: '完成读取' }] })
    window.__e2eEmit('subagent:debug', run)
  }, run)
  await expect(output.locator('.md-body')).toHaveText('第一段第二段')
  await output.locator('.tool-head').click()
  await expect(output).toContainText('完成读取')
  expect(await dialog.locator('.ant-modal-body').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
  await close.click()
  await expect(dialog).toHaveCount(0)
  await expect(page.locator('.msg-assistant')).toHaveCount(4)
  await expect(page.locator('.msg-task')).toHaveCount(0)
  await page.getByRole('button', { name: '调试子代理 审阅者' }).click()
  await expect(dialog.getByLabel('调试目标')).toContainText('审阅者')
  await expect(dialog).toContainText('本会话正在调试「检查者」')
  await expect(output).toHaveCount(0)
  await expect(dialog.getByRole('button', { name: '取消调试' })).toHaveCount(0)
  await expect(start).toBeDisabled()
  await close.click()
  if (!phone) {
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await entry.click()
    await expect(output).toHaveCount(0)
    await expect(start).toBeDisabled()
    await close.click()
    await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
  }
  await entry.click()
  await expect(output).toContainText('离开后继续输出')
  await dialog.getByRole('button', { name: '取消调试' }).click()
  await expect(output).toContainText('已停止')
  await expect(output).toContainText('保留已输出内容')
  await expect(dialog.getByRole('button', { name: '删除记录' })).toBeEnabled()
  const calls = await page.evaluate(() => window.__e2eCalls.filter(c => /^(StartSubagentDebug|StopSubagentDebug|StopSubagentTask|Send.*Message.*)$/.test(c.method)))
  expect(calls).toEqual([
    { method: 'StartSubagentDebug', args: [run.sessionId, { agentId: 'a', prompt: run.prompt,
      files: [{ name: attachment.name, mimeType: attachment.mimeType, base64Data: `data:text/plain;base64,${attachment.buffer.toString('base64')}` }] }] },
    { method: 'StopSubagentDebug', args: [run.sessionId, run.id] },
  ])
})

for (const transport of ['web', 'wails']) test(`${transport} subagent debug deletes selected and finished runs without enabling the agent`, async ({ page }) => {
  const phone = transport === 'web'
  await open(page, `switchSessions&transport=${transport}`, phone ? 360 : 1360)
  const base = { sessionId: 'e2e-session', agentId: 'a', name: '检查者', startedAt: Date.now(), status: 'success', revision: 1 }
  const failed = { ...base, id: 'failed', status: 'failed', content: '失败的记录' }
  const active = { ...base, id: 'new', startedAt: base.startedAt + 3000, status: 'running', content: '正在调试' }
  await page.evaluate(({ base, failed, active }) => {
    const api = window.__e2eHandlers
    let records = [
      { ...base, id: 'old', startedAt: base.startedAt - 1000, status: 'stopped', content: '更早的记录' },
      failed, { ...base, id: 'latest', startedAt: base.startedAt + 1000, content: '最近的记录' },
      { ...base, id: 'other', agentId: 'b', name: '审阅者', content: '其他子代理的记录' },
    ]
    let failOnce = true
    api.SessionSubAgents = async () => ({ agents: [{ id: 'a', name: base.name }, { id: 'b', name: '审阅者' }], enabled: ['b'] })
    api.SubagentDebugRuns = async session => records.filter(item => item.sessionId === session)
    api.StartSubagentDebug = async () => {
      records.push(active)
      return active
    }
    api.StopSubagentDebug = async () => {
      active.status = 'stopped'
      active.revision++
      window.__e2eEmit('subagent:debug', active)
    }
    api.DeleteSubagentDebugRuns = async (sessionId, agentId, ids) => {
      if (failOnce) { failOnce = false; throw new Error('记录已变更') }
      const deleting = records.filter(item => item.sessionId === sessionId && item.agentId === agentId && (ids as string[]).includes(item.id))
      records = records.filter(item => !deleting.includes(item))
      const removed = deleting.map(item => ({ sessionId, id: item.id, removed: true, revision: item.revision + 2 }))
      // 单删仅回传结果；批删先收到事件再收到同版本回执。
      if (removed.length > 1) removed.forEach(item => window.__e2eEmit('subagent:debug', item))
      return removed
    }
  }, { base, failed, active })
  await page.getByRole('button', { name: phone ? '打开会话状态面板' : '展开会话状态栏' }).click()
  const row = page.locator('.session-config-agent-head').filter({ hasText: base.name })
  const entry = row.getByRole('button', { name: '调试子代理 检查者' })
  const dialog = page.locator('.subagent-debug-modal')
  const output = dialog.getByRole('region', { name: '调试输出' })
  const remove = dialog.getByRole('button', { name: '删除记录' })
  const clear = dialog.getByRole('button', { name: '清空历史' })
  const close = dialog.getByRole('button', { name: /^关\s*闭$/ })
  const confirmDelete = page.getByRole('button', { name: '确认删除' })
  await expect(row.getByRole('checkbox')).not.toBeChecked()
  await entry.click()
  await expect(output).toContainText('最近的记录')
  expect(await dialog.locator('.ant-modal-body').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
  await dialog.locator('.ant-select').click()
  await page.locator('.ant-select-item-option').filter({ hasText: '执行失败' }).click()
  await expect(output).toContainText('失败的记录')
  await remove.click()
  await page.locator('.ant-modal-confirm').getByRole('button', { name: /^取\s*消$/ }).click()
  await expect(output).toContainText('失败的记录')
  await remove.click()
  await confirmDelete.click()
  await expect(dialog).toContainText('删除调试记录失败')
  await expect(output).toContainText('失败的记录')
  await remove.click()
  await confirmDelete.click()
  await expect(output).toContainText('最近的记录')
  await page.evaluate(old => window.__e2eEmit('subagent:debug', { ...old, revision: 2 }), failed)
  await dialog.getByRole('textbox', { name: '调试任务' }).fill('检查函数')
  await dialog.getByRole('button', { name: '开始调试' }).click()
  await expect(output).toContainText('正在调试')
  await expect(remove).toHaveCount(0)
  await clear.click()
  await expect(page.locator('.ant-modal-confirm')).toContainText('已结束的 2 条调试记录')
  await page.getByRole('button', { name: '确认清空' }).click()
  await expect(clear).toHaveCount(0)
  await expect(output).toContainText('正在调试')
  await dialog.getByRole('button', { name: '取消调试' }).click()
  await expect(output).toContainText('已停止')
  await remove.click()
  await confirmDelete.click()
  await expect(output).toHaveCount(0)
  await close.click()
  await expect(row.getByRole('checkbox')).not.toBeChecked()
  await page.getByRole('button', { name: '调试子代理 审阅者' }).click()
  await expect(output).toContainText('其他子代理的记录')
  await close.click()
  if (!phone) {
    await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
    await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
  }
  await entry.click()
  await expect(dialog.getByRole('textbox', { name: '调试任务' })).toBeEditable()
  await expect(output).toHaveCount(0)
  const calls = await page.evaluate(() => window.__e2eCalls.filter(c => /^(SetSessionSubAgents|StartSubagentDebug|StopSubagentDebug|DeleteSubagentDebugRuns)$/.test(c.method)))
  const deletion = (...ids: string[]) => ({ method: 'DeleteSubagentDebugRuns', args: [base.sessionId, base.agentId, ids] })
  expect(calls).toEqual([
    deletion('failed'), deletion('failed'),
    { method: 'StartSubagentDebug', args: [base.sessionId, { agentId: 'a', prompt: '检查函数', files: [] }] },
    deletion('latest', 'old'), { method: 'StopSubagentDebug', args: [base.sessionId, 'new'] }, deletion('new'),
  ])
})
