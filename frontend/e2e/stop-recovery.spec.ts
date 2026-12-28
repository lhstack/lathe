import { expect, test, type Page } from '@playwright/test'

const stop = (page: Page) => page.locator('.composer-actions .stop-btn').filter({ hasText: '停止' })
const reply = (page: Page) => page.locator('.msg-assistant[data-turn="5"]')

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
