import { expect, test, type Page } from '@playwright/test'

const stop = (page: Page) => page.locator('.composer-actions .stop-btn').filter({ hasText: '停止' })
const reply = (page: Page) => page.locator('.msg-assistant[data-turn="5"]')
const controlCalls = (page: Page) => page.evaluate(() => window.__e2eCalls.filter(c =>
  ['CancelToolCall', 'StopMessage', 'StopCodexTurn'].includes(c.method)))

for (const transport of ['wails', 'web'] as const) {
  test.describe(`stop recovery ${transport}`, () => {
    const fixture = `/e2e/app.html?transport=${transport}&switchSessions&fourTurns=short`

    test('stop failure and acknowledgement keep the turn live until done', async ({ page }) => {
      await page.goto(fixture)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      await page.evaluate(() => {
        let failed = false
        window.__e2eHandlers.StopMessage = async () => {
          if (!failed) { failed = true; throw new Error('停止未受理') }
        }
        const sessionId = 'e2e-session'
        window.__e2eEmit('agent:user', { sessionId, seq: 9, messageId: 'u9', content: '运行工具' })
        window.__e2eEmit('agent:tool', { sessionId, userSeq: 9, index: 0, callId: 'cmd', toolName: 'bash', status: 'running' })
        window.__e2eEmit('agent:approval', { sessionId, requestId: 'parent', callId: 'cmd', toolName: 'bash', policy: 'exec', arguments: '{"command":"echo sample"}' })
        window.__e2eEmit('agent:ask', { sessionId, requestId: 'ask', callId: 'other', question: '仍在等待回答' })
      })
      const group = reply(page).locator('.tool-group-title')
      await expect(group).toContainText('1 个运行中')
      await stop(page).click()
      await expect(page.locator('.ant-message-error')).toContainText('停止失败：停止未受理')
      await expect(page.locator('.approval-inline')).toHaveCount(1)
      await expect(page.locator('.ask-inline')).toHaveCount(1)
      await expect(group).toContainText('1 个运行中')
      await stop(page).click()
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StopMessage').map(c => c.args)))
        .toEqual([['e2e-session'], ['e2e-session']])
      await expect(stop(page)).toBeVisible()
      await expect(page.locator('.approval-inline, .ask-inline')).toHaveCount(2)
      await expect(group).toContainText('1 个运行中')
      await page.evaluate(() => {
        const turn = { sessionId: 'e2e-session', userSeq: 9 }
        window.__e2eEmit('agent:done', { ...turn, messageId: 'a10', seq: 10, content: '保留部分回复', stopped: true, queueRevision: 3 })
        window.__e2eEmit('agent:tool', { ...turn, index: 0, callId: 'cmd', toolName: 'bash', status: 'interrupted' })
        window.__e2eEmit('agent:delta', { ...turn, content: '迟到的增量' })
        window.__e2eEmit('agent:tool', { ...turn, index: 0, callId: 'cmd', toolName: 'bash', status: 'running' })
      })
      await expect(reply(page)).toHaveCount(1)
      await expect(reply(page)).toContainText('保留部分回复')
      await expect(reply(page)).not.toContainText('迟到的增量')
      await expect(reply(page).locator('.turn-status')).toContainText('已停止')
      await expect(group).toHaveText('1 次工具调用 · 1 个已中断')
      await expect(page.locator('.approval-inline, .ask-inline, .caret')).toHaveCount(0)
      await expect(stop(page)).toHaveCount(0)
    })

    test('single cancellation preserves parallel tools and a normal reply', async ({ page }) => {
      await page.goto(fixture)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      await page.evaluate(() => {
        const sessionId = 'e2e-session'
        window.__e2eHandlers.CancelToolCall = async () => undefined
        window.__e2eEmit('agent:user', { sessionId, seq: 9, messageId: 'u9', content: '并行提问' })
        for (const [index, callId] of ['first', 'second'].entries()) {
          window.__e2eEmit('agent:tool', { sessionId, userSeq: 9, index, callId, toolName: 'ask_user', status: 'running' })
          window.__e2eEmit('agent:ask', { sessionId, requestId: `ask-${index}`, callId, question: `问题：${callId}` })
        }
      })
      const group = reply(page).locator('.tool-group-title')
      await expect(group).toContainText('2 个运行中')
      await reply(page).locator('.tool-group-head').click()
      await reply(page).locator('.tool-cancel').first().click()
      await expect(reply(page).locator('.tool-card.running')).toHaveCount(2)
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => /^(CancelToolCall|StopMessage)$/.test(c.method))))
        .toEqual([{ method: 'CancelToolCall', args: ['e2e-session', 'first'] }])
      await page.evaluate(() => window.__e2eEmit('agent:tool', { sessionId: 'e2e-session', userSeq: 9, index: 1,
        callId: 'first', toolName: 'ask_user', status: 'cancelled', content: '用户手动取消' }))
      await expect(page.locator('.ask-inline')).toHaveCount(1)
      await expect(page.locator('.ask-inline')).toContainText('问题：second')
      await expect(reply(page).locator('.tool-card.cancelled')).toHaveCount(1)
      await expect(reply(page).locator('.tool-cancel')).toHaveCount(1)
      await expect(stop(page)).toBeVisible()
      await page.evaluate(() => {
        const turn = { sessionId: 'e2e-session', userSeq: 9 }
        window.__e2eEmit('agent:tool', { ...turn, index: 0, callId: 'second', toolName: 'ask_user', status: 'ok', content: '回答' })
        window.__e2eEmit('agent:done', { ...turn, messageId: 'a10', seq: 10, content: '继续并完成', queueRevision: 3 })
      })
      await expect(reply(page).locator('.turn-status')).toHaveText('完成')
      await expect(reply(page)).toContainText('继续并完成')
      await expect(group).toHaveText('2 次工具调用 · 1 个已取消')
      await expect(page.locator('.ask-inline')).toHaveCount(0)
    })

    test('Codex cancels only the selected native terminal and keeps the reply running', async ({ page }) => {
      await page.goto(`${fixture}&nativeCodex`)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      const turn = { sessionId: 'e2e-session', userSeq: 9 }
      const target = { ...turn, callId: 'codex:native:cmd', index: 0, toolName: 'codex_command', status: 'running',
        arguments: '{"command":"long fixture"}', codex: { turnId: 'native', action: 'cancel' } }
      await page.evaluate(target => {
        window.__e2eHandlers.CancelToolCall = async () => new Promise<void>(resolve =>
          window.addEventListener('cancel-resolved', () => resolve(), { once: true }))
        window.__e2eEmit('agent:user', { sessionId: target.sessionId, seq: 9, messageId: 'u9', content: '两条原生命令' })
        window.__e2eEmit('agent:tool', target)
        window.__e2eEmit('agent:tool', { ...target, callId: 'codex:native:peer', index: 1 })
      }, target)
      const group = reply(page).locator('.tool-group-head')
      await group.click()
      const cards = reply(page).locator('.tool-card')
      const button = cards.first().locator('.tool-cancel')
      await expect(button).toHaveText('取消')
      await button.click()
      await expect(button).toHaveText('正在取消')
      await expect(button).toBeDisabled()
      await expect(cards.nth(1).locator('.tool-cancel')).toBeEnabled()
      await page.evaluate(target => window.__e2eEmit('agent:tool', {
        ...target, codex: { ...target.codex, action: 'cancelling' }, content: 'partial output',
      }), target)
      await group.click()
      await group.click()
      await expect(button).toBeDisabled()
      await expect(stop(page)).toBeVisible()
      expect(await controlCalls(page)).toEqual([{ method: 'CancelToolCall', args: [turn.sessionId, target.callId] }])
      await page.evaluate(target => {
        window.__e2eEmit('agent:tool', { ...target, codex: undefined, status: 'cancelled', content: 'actual terminal output' })
        window.dispatchEvent(new Event('cancel-resolved'))
      }, target)
      await expect(cards.first()).toContainText('已取消')
      await expect(group).toContainText('1 个运行中 · 1 个已取消')
      await cards.first().locator('.tool-head').click()
      await expect(cards.first()).toContainText('actual terminal output')
      await page.evaluate(({ target, turn }) => {
        window.__e2eEmit('agent:tool', { ...target, index: 1, callId: 'codex:native:peer', status: 'ok', codex: undefined })
        window.__e2eEmit('agent:done', { ...turn, messageId: 'a10', seq: 10, content: '模型继续完成', queueRevision: 3 })
      }, { target, turn })
      await expect(reply(page)).toContainText('模型继续完成')
      await expect(group).toHaveText('2 次工具调用 · 1 个已取消')
      await expect(stop(page)).toHaveCount(0)
    })

    test('Codex unsupported operations require explicit full-turn confirmation, never escalate a failed cancel', async ({ page }) => {
      await page.goto(`${fixture}&nativeCodex`)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      const turn = { sessionId: 'e2e-session', userSeq: 9 }
      const cmd = { ...turn, index: 0, callId: 'codex:turn:cmd', toolName: 'codex_command', status: 'running' }
      const codex = { turnId: 'turn', action: 'stopTurn' }
      await page.evaluate(({ cmd, codex }) => {
        window.__e2eHandlers.CancelToolCall = async () => {
          window.__e2eEmit('agent:tool', { ...cmd, codex })
          throw new Error('无法确认命令的活动终端')
        }
        window.__e2eHandlers.StopCodexTurn = async () => undefined
        window.__e2eEmit('agent:user', { sessionId: cmd.sessionId, seq: 9, messageId: 'user', content: '原生操作' })
        window.__e2eEmit('agent:tool', { ...cmd, codex: { ...codex, action: 'cancel' } })
        window.__e2eEmit('agent:tool', { ...cmd, callId: 'codex:turn:patch', toolName: 'codex_patch', index: 1, codex })
      }, { cmd, codex })
      await reply(page).locator('.tool-group-head').click()
      const buttons = reply(page).locator('.tool-stop-turn')
      await expect(buttons).toHaveCount(1)
      await reply(page).locator('.tool-cancel').click()
      await expect(page.locator('.ant-message')).toContainText('取消失败')
      await expect(buttons).toHaveCount(2)
      await expect(reply(page).locator('.tool-card.cancelled')).toHaveCount(0)
      expect(await controlCalls(page)).toEqual([{ method: 'CancelToolCall', args: [turn.sessionId, cmd.callId] }])
      const dialog = page.getByRole('dialog')
      await buttons.first().click()
      await expect(dialog).toContainText('不能单独取消')
      await dialog.getByRole('button', { name: '继续执行' }).click()
      await expect(dialog).toHaveCount(0)
      await buttons.last().click()
      await expect(dialog).toContainText('其他正在执行的工具')
      expect(await controlCalls(page)).toHaveLength(1)
      await dialog.getByRole('button', { name: '停止本轮' }).click()
      await expect(dialog).toHaveCount(0)
      expect((await controlCalls(page)).slice(1)).toEqual([{ method: 'StopCodexTurn', args: [turn.sessionId, 'turn', 'codex:turn:patch'] }])
      await expect(stop(page)).toBeVisible()
      await page.evaluate(turn => window.__e2eEmit('agent:done', { ...turn, stopped: true, queueRevision: 3 }), turn)
      await expect(stop(page)).toHaveCount(0)
      const owner = page.locator('.msg-user').filter({ hasText: '原生操作' })
      await expect(owner.locator('.tool-group-title')).toContainText('2 个已中断')
      await owner.locator('.tool-group-head').click()
      await expect(owner.locator('.tool-stop-turn,.tool-cancel')).toHaveCount(0)
      await page.evaluate(cmd => window.__e2eEmit('agent:tool', { ...cmd, status: 'ok', content: '停止前已完成' }), cmd)
      await expect(owner.locator('.tool-group-title')).toContainText('1 个已中断')
      await expect(owner.locator('.tool-card.ok')).toHaveCount(1)
      await expect(reply(page)).toHaveCount(0)
    })

    test('Codex merges live and persisted tools when switching back before the first text', async ({ page }) => {
      await page.goto(`${fixture}&nativeCodex`)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      await page.evaluate(() => {
        const api = window.__e2eHandlers
        const list = api.ListMessagePage
        const sessionId = 'second-session'
        const cmd = { sessionId, userSeq: 7, callId: 'codex:live:cmd', index: 0, toolName: 'codex_command', status: 'running' }
        api.ListMessagePage = async (...args) => {
          const result = await list(...args) as { messages: Record<string, unknown>[] }
          if (args[0] === sessionId) result.messages = result.messages.filter(m => m.seq !== 8).map(m =>
            m.seq === 7 ? { ...m, nativeItems: [cmd] } : m)
          return result
        }
        api.SessionRunState = async id => {
          if (id !== sessionId) return { running: false, activeUserSeq: 0, queueRevision: 1, pending: 0 }
          const other = { ...cmd, index: 1, toolName: 'read_audio', callId: 'audio' }
          window.__e2eEmit('agent:tool', { ...other, status: 'ok', content: '音频已读' })
          return { running: true, activeUserSeq: 7, queueRevision: 2, pending: 0,
            codexTools: [{ ...cmd, content: '切换前的最新输出' }, other, { ...cmd, userSeq: 5, callId: 'old' },
              { ...cmd, sessionId: 'e2e-session', callId: 'foreign' }] }
        }
      })
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      const active = page.locator('.msg-assistant[data-turn="4"]')
      await expect(active).toHaveCount(1)
      await expect(active.locator('.tool-group-title')).toContainText('2 次工具调用')
      await active.locator('.tool-group-head').click()
      await expect(active.locator('.tool-card.running')).toHaveCount(1)
      await expect(active.locator('.tool-card.ok')).toHaveCount(1)
      await active.locator('.tool-card.running .tool-head').click()
      await expect(active).toContainText('切换前的最新输出')
      await page.evaluate(() => {
        const turn = { sessionId: 'second-session', userSeq: 7 }
        window.__e2eEmit('agent:tool', { ...turn, callId: 'codex:live:cmd', index: 0, toolName: 'codex_command', status: 'ok', content: '最终输出' })
        window.__e2eEmit('agent:done', { ...turn, messageId: 'last', seq: 8, content: '完成', queueRevision: 3 })
      })
      await expect(active.locator('.tool-card.ok')).toHaveCount(2)
      await expect(active).toContainText('最终输出')
    })

    for (const scenario of ['late turn', 'failed snapshot', 'handoff'] as const) test(`Codex rejoins the whole tool group after switching: ${scenario}`, async ({ page }) => {
      await page.goto(`${fixture}&nativeCodex`)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      const mixed = scenario === 'failed snapshot'
      const turn = { sessionId: 'e2e-session', userSeq: 9 }
      const cmd = { ...turn, callId: 'codex:live:cmd', index: 0, toolName: 'codex_command', status: 'ok', content: '命令结果' }
      const other = { ...turn, index: 1, callId: mixed ? 'ask' : 'codex:live:image',
        toolName: mixed ? 'ask_user' : 'codex_view_image', status: 'ok', content: '第二个结果' }
      await page.evaluate(({ turn, cmd, other, scenario }) => {
        const api = window.__e2eHandlers, list = api.ListMessagePage, state = api.SessionRunState
        const input = { sessionId: turn.sessionId, seq: turn.userSeq, messageId: 'u9', content: '切换前执行工具' }
        window.__e2eEmit('agent:user', input)
        window.__e2eEmit('agent:delta', { ...turn, revision: 1, content: '已有正文' })
        window.__e2eEmit('agent:tool', cmd)
        window.__e2eEmit('agent:tool', other)
        api.SessionRunState = async id => {
          if (id !== turn.sessionId) return state(id)
          if (scenario === 'failed snapshot') throw new Error('运行快照暂不可用')
          if (scenario === 'handoff') return { running: true, activeUserSeq: turn.userSeq, queueRevision: 3, pending: 0,
            preview: { ...turn, revision: 1, content: '已有正文' }, codexTools: [cmd, other] }
          return { running: true, activeUserSeq: 0, queueRevision: 3, pending: 0 }
        }
        api.ListMessagePage = async (...args) => {
          const result = await list(...args) as { messages: Record<string, unknown>[] }
          if (args[0] !== turn.sessionId) return result
          const base = result.messages[0]
          const mixed = scenario === 'failed snapshot'
          if (scenario === 'handoff') window.__e2eEmit('agent:queued', {
            sessionId: turn.sessionId, running: true, activeUserSeq: 0, queueRevision: 4, pending: 0,
          })
          result.messages.push({ ...base, ...input, id: input.messageId, nativeItems: mixed ? [cmd] : [cmd, other] })
          if (mixed) result.messages.push(
            { ...base, seq: 10, id: 'a10', role: 'assistant', content: '已有正文',
              toolCalls: [{ id: other.callId, name: other.toolName, arguments: '{}' }] },
            { ...base, seq: 11, id: 't11', role: 'tool', toolCallId: other.callId, toolName: other.toolName, content: other.content },
          )
          return result
        }
      }, { turn, cmd, other, scenario })
      const group = reply(page).locator('.tool-group-head')
      await expect(group).toContainText('2 次工具调用')
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      await expect(reply(page)).toHaveCount(0)
      await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
      const owner = page.locator('.msg-user').filter({ hasText: '切换前执行工具' })
      await expect(owner).toBeVisible()
      if (mixed) await expect(page.locator('.ant-message-error')).toContainText('运行快照暂不可用')
      if (scenario === 'late turn') {
        await page.evaluate(turn => window.__e2eEmit('agent:queued', {
          sessionId: turn.sessionId, running: true, activeUserSeq: turn.userSeq, queueRevision: 4, pending: 0,
        }), turn)
        await expect(group).toContainText('2 次工具调用')
      }
      await page.evaluate(turn => {
        window.__e2eEmit('agent:delta', { ...turn, revision: 2, replace: true, content: '已有正文，继续输出' })
      }, turn)
      await expect(reply(page).locator('.caret')).toBeVisible()
      await expect(reply(page)).toHaveCount(1)
      await expect(reply(page).locator('.md-body')).toHaveText('已有正文，继续输出')
      await expect(group).toContainText('2 次工具调用')
      await expect(owner.locator('.tool-group')).toHaveCount(0)
      await group.click()
      await expect(reply(page).locator('.tool-card.ok')).toHaveCount(2)
      await reply(page).locator('.tool-head').first().click()
      await expect(reply(page)).toContainText('命令结果')
      await page.evaluate(({ turn, cmd }) => {
        window.__e2eEmit('agent:tool', { ...cmd, index: 99, content: '更新后的结果' })
        window.__e2eEmit('agent:done', { ...turn, messageId: 'final', seq: 12, content: '本轮已完成', queueRevision: 5 })
      }, { turn, cmd })
      await expect(reply(page)).toHaveCount(1)
      await expect(reply(page)).toContainText('本轮已完成')
      await expect(reply(page)).toContainText('更新后的结果')
      await expect(reply(page).locator('.tool-card.ok')).toHaveCount(2)
      await expect(reply(page).locator('.caret')).toHaveCount(0)
    })

    test('Codex only revives unpaired calls when the active turn arrives after history', async ({ page }) => {
      await page.goto(`${fixture}&nativeCodex`)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      const turn = { sessionId: 'second-session', userSeq: 7 }
      const cmd = { ...turn, callId: 'codex:live:cmd', index: 0, toolName: 'codex_command', status: 'running',
        codex: { turnId: 'live', action: 'cancel' } }
      await page.evaluate(cmd => {
        const api = window.__e2eHandlers, list = api.ListMessagePage
        api.SessionRunState = async () => ({ running: true, activeUserSeq: 0, queueRevision: 2, pending: 0 })
        api.ListMessagePage = async (...args) => {
          const page = await list(...args) as { messages: Record<string, unknown>[] }
          const calls = [cmd, { ...cmd, callId: 'codex:live:stopped', index: 1, codex: undefined, status: 'interrupted' }]
          page.messages = page.messages.filter(m => m.seq !== 8).map(m => m.seq === 7 ? { ...m, nativeItems: calls } : m)
          return page
        }
      }, cmd)
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      await expect(page.locator('.msg-user .tool-group-title')).toContainText('2 个已中断')
      await page.evaluate(turn => window.__e2eEmit('agent:queued', {
        sessionId: turn.sessionId, running: true, activeUserSeq: turn.userSeq, queueRevision: 3, pending: 0,
      }), turn)
      const current = page.locator('.msg-assistant[data-turn="4"]')
      await expect(current.locator('.tool-group-title')).toHaveText('2 次工具调用 · 1 个运行中 · 1 个已中断')
      await current.locator('.tool-group-head').click()
      await expect(current.locator('.tool-cancel')).toHaveCount(0)
      await page.evaluate(cmd => {
        window.__e2eEmit('agent:tool', { ...cmd, callId: 'codex:live:stopped' })
        window.__e2eEmit('agent:tool', { ...cmd, content: '最新输出' })
      }, cmd)
      await expect(current.locator('.tool-cancel')).toHaveCount(1)
      await expect(current.locator('.tool-card.interrupted')).toHaveCount(1)
      await page.evaluate(turn => window.__e2eEmit('agent:done', { ...turn, stopped: true, queueRevision: 4 }), turn)
      await expect(current).toHaveCount(0)
      await expect(page.locator('.msg-user .tool-group-title')).toContainText('2 个已中断')
    })

    test('Codex restores pre-text controls, rejects a delayed search confirmation and displays history', async ({ page }) => {
      await page.goto(`${fixture}&nativeCodex`)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      await page.evaluate(() => {
        const api = window.__e2eHandlers
        const list = api.ListMessagePage
        const cmd = { sessionId: 'second-session', userSeq: 7, index: 0, callId: 'codex:old:cmd', toolName: 'codex_command' }
        const codex = { turnId: 'old', action: 'cancelling' }
        api.ListMessagePage = async (...args) => {
          const result = await list(...args) as { messages: Record<string, unknown>[] }
          const active = args[0] === 'second-session'
          result.messages = result.messages.filter(m => !active || m.seq !== 8).map(m => m.seq !== 7 ? m : {
            ...m, nativeItems: active ? [{ ...cmd, status: 'running', codex }] : [
              { ...cmd, sessionId: args[0], status: 'cancelled', content: '历史终止输出' },
              { ...cmd, sessionId: args[0], index: 1, callId: 'codex:old:orphan', status: 'running', codex },
            ],
          })
          return result
        }
        api.SessionRunState = async id => ({ running: id === 'second-session', activeUserSeq: id === 'second-session' ? 7 : 0,
          queueRevision: 2, pending: 0, searches: id === 'second-session' ? [{ sessionId: id, userSeq: 7,
            search: { id: 'codex:lookup', revision: 1, status: 'running', codex: { turnId: 'old', action: 'stopTurn' } } }] : [] })
      })
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      const old = page.locator('.msg-assistant[data-turn="4"]')
      await expect(old).toHaveCount(1)
      await old.locator('.tool-group > .tool-group-head').click()
      await expect(old.locator('.tool-cancel')).toHaveText('正在取消')
      await expect(old.locator('.tool-cancel')).toBeDisabled()
      const search = old.locator('.search-card')
      await expect(search.locator('.tool-cancel')).toHaveCount(0)
      await search.locator('.tool-stop-turn').click()
      const dialog = page.getByRole('dialog')
      await expect(dialog).toContainText('停止本轮对话')
      await page.evaluate(() => {
        const sessionId = 'second-session'
        window.__e2eEmit('agent:done', { sessionId, userSeq: 7, seq: 8, messageId: 'final', content: '上一轮已结束',
          searches: [{ id: 'codex:lookup', revision: 2, status: 'ok' }], queueRevision: 3, more: true })
        window.__e2eEmit('agent:user', { sessionId, seq: 9, messageId: 'next', content: '新的回合' })
        window.__e2eEmit('agent:search', { sessionId, userSeq: 9, search: { id: 'codex:lookup', status: 'running', revision: 1,
          codex: { turnId: 'new', action: 'stopTurn' } } })
      })
      await expect(reply(page).locator('.tool-stop-turn')).toHaveCount(1)
      await dialog.getByRole('button', { name: '停止本轮' }).click()
      await expect(dialog).toHaveCount(0)
      expect(await controlCalls(page)).toEqual([])
      await reply(page).locator('.tool-stop-turn').click()
      await dialog.getByRole('button', { name: '停止本轮' }).click()
      await expect(dialog).toHaveCount(0)
      expect(await controlCalls(page)).toEqual([{ method: 'StopCodexTurn', args: ['second-session', 'new', 'codex:lookup'] }])
      await page.locator('.session-row-title').filter({ hasText: 'E2E 会话' }).click()
      await expect(old.locator('.tool-group-title')).toHaveText('2 次工具调用 · 1 个已中断 · 1 个已取消')
      await old.locator('.tool-group-head').click()
      await expect(old).toContainText('历史终止输出')
      await expect(old.locator('.tool-cancel,.tool-stop-turn')).toHaveCount(0)
    })

    test('Codex grouped searches and command controls fit a phone viewport', async ({ page }) => {
      await page.setViewportSize({ width: 390, height: 844 })
      await page.goto(`${fixture}&nativeCodex`)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      await page.evaluate(() => {
        const turn = { sessionId: 'e2e-session', userSeq: 9 }
        const codex = { turnId: 'phone', action: 'stopTurn' }
        window.__e2eEmit('agent:user', { ...turn, seq: 9, messageId: 'phone', content: '检查窄屏' })
        for (const id of ['codex:s1', 'codex:s2']) {
          window.__e2eEmit('agent:search', { ...turn, search: { id, codex, revision: 1, status: 'running',
            steps: [{ kind: 'search', query: '很长的查询'.repeat(50) }] } })
        }
        window.__e2eEmit('agent:tool', { ...turn, callId: 'codex:phone:c', toolName: 'codex_command', index: 0,
          status: 'running', arguments: JSON.stringify({ command: 'fixture'.repeat(60) }), codex: { ...codex, action: 'cancelling' } })
      })
      await reply(page).locator('.search-group .activity-group-head').click()
      await reply(page).locator('.tool-group > .tool-group-head').click()
      const rows = reply(page).locator('.tool-head-row')
      await expect(rows).toHaveCount(3)
      await expect(rows.locator('.tool-stop-turn')).toHaveCount(2)
      await expect(rows.locator('.tool-cancel')).toBeDisabled()
      for (const row of await rows.all()) {
        expect(await row.evaluate(el => {
          const head = el.children[0].getBoundingClientRect(), action = el.children[1].getBoundingClientRect()
          return el.scrollWidth <= el.clientWidth + 1 && head.right <= action.left + 1 && action.right <= innerWidth
        })).toBe(true)
      }
    })

    test('switching restores the active tool; old events and delayed interactions cannot affect its successor', async ({ page }) => {
      await page.goto(`${fixture}&running&splitTurn`)
      await expect(page.locator('.composer textarea')).toBeVisible()
      await page.evaluate(() => {
        window.__e2eHandlers.PendingInteractions = async sessionId => {
          if (sessionId !== 'second-session') return { sessionId }
          await new Promise<void>(resolve => window.addEventListener('release-old-requests', () => resolve(), { once: true }))
          const prior = { sessionId, callId: 'pending', toolName: 'bash', policy: 'exec', arguments: '{"command":"echo previous"}' }
          return { sessionId, asks: [{ sessionId, requestId: 'prior', callId: 'pending', question: '旧提问' }],
            approvals: [{ ...prior, requestId: 'main' }, { ...prior, requestId: 'separate', subagentName: 'reviewer' }] }
        }
      })
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      const previous = page.locator('.msg-assistant[data-turn="2"]')
      await expect(previous.locator('.tool-group-title')).toHaveText('82 次工具调用 · 1 个运行中')
      await expect(stop(page)).toBeVisible()
      await page.evaluate(() => {
        const sessionId = 'second-session'
        window.__e2eEmit('agent:done', { sessionId, userSeq: 3, seq: 166, messageId: 'split-166', stopped: true, more: true, content: '已停止旧任务', queueRevision: 2 })
        window.__e2eEmit('agent:user', { sessionId, seq: 167, messageId: 'next', content: '新任务' })
        window.__e2eEmit('agent:tool', { sessionId, userSeq: 167, index: 0, callId: 'pending', toolName: 'ask_user', status: 'running' })
        window.__e2eEmit('agent:ask', { sessionId, requestId: 'current', callId: 'pending', question: '新提问' })
        window.__e2eEmit('agent:tool', { sessionId, userSeq: 3, index: 0, toolName: 'glob', callId: 'pending', status: 'interrupted' })
        window.dispatchEvent(new Event('release-old-requests'))
      })
      await expect(page.locator('.approval-inline')).toContainText('reviewer')
      await expect(page.locator('.approval-inline')).toHaveCount(1)
      await expect(page.locator('.ask-inline')).toHaveCount(1)
      await expect(page.locator('.ask-inline')).toContainText('新提问')
      await expect(previous).toHaveCount(1)
      await expect(previous.locator('.tool-group-title')).toHaveText('82 次工具调用 · 1 个已中断')
      await expect(page.locator('.msg-assistant[data-turn="3"] .tool-group-title')).toContainText('1 个运行中')
      await expect(stop(page)).toBeVisible()
    })

    test('重启恢复多题，多选按原序提交，失败保留输入，取消清理', async ({ page }) => {
      await page.goto(fixture)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      await page.evaluate(() => {
        const api = window.__e2eHandlers
        api.PendingInteractions = async sessionId => ({ sessionId, approvals: [], asks: [
          { sessionId, requestId: 'ask-one', callId: 'a', question: '选颜色', multiple: true, options: ['红', '绿'], restored: true },
          { sessionId, requestId: 'ask-two', callId: 'b', question: '补充说明', restored: true },
        ] })
        api.ResolveAsk = async id => {
          if (id === 'ask-two') {
            window.__e2eEmit('agent:queued', { sessionId: 'second-session', running: false, items: [], pending: 0 })
            throw new Error('请切回原模型再回答')
          }
        }
        api.StopMessage = async () => {}
      })
      await page.locator('.session-row-title').filter({ hasText: '另一段长对话' }).click()
      const cards = page.locator('.ask-inline')
      await expect(cards).toHaveCount(2)
      for (const name of ['绿', '红', '回答']) await cards.first().getByRole('button', { name, exact: true }).click()
      await expect(cards).toHaveCount(1)
      expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'ResolveAsk')?.args)).toEqual(['ask-one', '["红","绿"]'])
      await cards.locator('textarea').first().fill('保留这份回答')
      await cards.getByRole('button', { name: '回答', exact: true }).click()
      await expect(page.locator('.ant-message')).toContainText('请切回原模型再回答')
      await expect(cards.locator('textarea').first()).toHaveValue('保留这份回答')
      await page.getByRole('button', { name: /取消问答/ }).click()
      await expect(cards).toHaveCount(0)
      expect(await page.evaluate(() => window.__e2eCalls.find(c => c.method === 'StopMessage')?.args)).toEqual(['second-session'])
    })

    test('stopping manual compaction is not a failure', async ({ page }) => {
      await page.goto(fixture)
      await expect(page.locator('.msg-assistant')).toHaveCount(4)
      await page.evaluate(() => {
        window.__e2eHandlers.CompactSession = async sessionId => {
          const progress = { sessionId, startedAt: Date.now(), manual: true, runes: 0, model: 'summary' }
          window.__e2eEmit('agent:compacting', progress)
          await new Promise<void>(resolve => window.addEventListener('stop-compact', () => resolve(), { once: true }))
          window.__e2eEmit('agent:compacting', { ...progress, finished: true })
          throw new Error('context canceled')
        }
        window.__e2eHandlers.StopMessage = async () => { window.dispatchEvent(new Event('stop-compact')) }
      })
      await page.locator('.composer textarea').fill('/compact')
      await page.locator('.composer-cmd-item').filter({ hasText: '压缩历史' }).click()
      await expect(page.locator('.status-chip.working')).toContainText('summary')
      await stop(page).click()
      await expect(page.getByText('已停止手动压缩')).toBeVisible()
      await expect(page.locator('.ant-message-error')).toHaveCount(0)
      await expect(stop(page)).toHaveCount(0)
    })
  })
}
