import { expect, test } from '@playwright/test'
import type { BackgroundTaskView } from '../src/api/backend'

const task: BackgroundTaskView = {
  sessionId: 'e2e-session', id: 'test-deepseek', originId: 'input-9', revision: 1,
  command: 'gofmt -w internal/textfile/textfile_test.go; go test ./internal/provider -run TestDeepSeek -v',
  shellId: 'windows-pwsh', status: 'running', startedAt: Date.UTC(2026, 4, 12, 3, 14, 53),
  finishedAt: 0, exitCode: 0, output: '',
}

for (const [mode, width] of [['wails', 1440], ['web', 390]] as const) {
  test(`${mode}: compact background tasks and live output in details`, async ({ page }, testInfo) => {
    const errors: string[] = []
    page.on('pageerror', err => errors.push(err.message))
    const mobile = mode === 'web'
    await page.setViewportSize({ width, height: mobile ? 844 : 900 })
    if (mobile) await page.addInitScript(() => localStorage.setItem('lathe.theme', 'light'))
    await page.goto(`/e2e/app.html?fourTurns=1&transport=${mode}`)
    await expect(page.locator('.msg-assistant')).toHaveCount(4)
    await page.getByRole('button', { name: mobile ? '打开会话状态面板' : '展开会话状态栏' }).click()
    const panel = page.getByRole('region', { name: '后台任务', exact: true })
    await expect(panel).toContainText('暂无后台命令')
    await page.evaluate(task => {
      const commands = ['npm run build', 'go test ./...', 'npm run dev', 'git status', 'npm run lint', 'go vet ./...']
      const history = commands.map((command, i) => ({
        ...task, command, id: `history-${i}`, startedAt: task.startedAt + 2000 - i * 1000,
        finishedAt: task.startedAt + 3100 - i * 1000, status: i === 1 ? 'failed' : i === 2 ? 'stopped' : 'success',
        exitCode: i === 1 ? 1 : 0, output: `历史输出 ${i}`,
      }))
      window.__e2eHandlers.BackgroundTasks = async () => [...history, task]
      window.__e2eHandlers.StopBackgroundTask = async () => {}
    }, task)
    await panel.getByRole('button', { name: '刷新后台任务' }).click()
    await page.mouse.move(0, 0)
    const rows = panel.getByRole('listitem')
    await expect(rows).toHaveCount(7)
    await expect(rows.first()).toHaveText(task.command)
    await expect(rows.first().getByRole('img', { name: '运行中' })).toBeVisible()
    await expect(panel.locator('pre')).toHaveCount(0)
    await expect(panel.getByRole('button', { name: '停止后台任务' })).toHaveCount(1)
    await expect(panel.getByRole('button', { name: '查看任务详情' })).toHaveCount(7)
    await panel.screenshot({ path: testInfo.outputPath('tasks.png'), animations: 'disabled' })
    const layout = await panel.evaluate(el => {
      const list = el.querySelector('ul')!
      const row = list.querySelector('li')!
      const command = row.querySelector('.bg-task-command')!
      const [stop, details] = Array.from(row.querySelectorAll('button'), b => b.getBoundingClientRect())
      const side = el.closest('.context-panel')!
      const title = side.querySelector('.context-panel-title')!.getBoundingClientRect()
      const bounds = side.getBoundingClientRect()
      const main = document.querySelector('.main-pane')!.getBoundingClientRect()
      return {
        clipped: command.scrollWidth > command.clientWidth && command.clientWidth > 80,
        scrollable: list.scrollHeight > list.clientHeight && list.getBoundingClientRect().height <= 168,
        aligned: command.getBoundingClientRect().right <= stop.left && stop.right < details.left &&
          Math.abs(details.top - stop.top) < 1 && details.right <= row.getBoundingClientRect().right,
        inside: bounds.left <= title.left && title.right <= bounds.right && bounds.right <= innerWidth + 1 &&
          main.left >= 0 && main.right <= innerWidth + 1 && el.getBoundingClientRect().right <= bounds.right,
        overflow: [document.documentElement, document.querySelector('.shell')!, side, el, list, row]
          .filter(node => node.scrollWidth > node.clientWidth + 1).map(node => node.className || node.tagName),
      }
    })
    expect(layout).toEqual({ clipped: true, scrollable: true, aligned: true, inside: true, overflow: [] })

    const row = rows.filter({ hasText: 'gofmt -w' })
    const open = row.getByRole('button', { name: '查看任务详情' })
    await open.hover()
    const tip = page.getByRole('tooltip', { name: '查看任务详情' })
    await expect(tip).toBeVisible()
    expect(await tip.evaluate(el => {
      const { left, right } = el.getBoundingClientRect()
      return left >= 0 && right <= innerWidth && document.documentElement.scrollWidth <= innerWidth + 1
    })).toBe(true)
    const dialog = page.getByRole('dialog', { name: '后台任务详情' })
    const output = dialog.locator('.bg-task-output')
    const gap = () => output.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)
    const emit = (change: Partial<BackgroundTaskView>) => page.evaluate(
      snapshot => window.__e2eEmit('agent:command', snapshot), { ...task, ...change })
    await open.click()
    await expect(dialog).toContainText('PowerShell 7')
    await expect(dialog.locator('.bg-task-script')).toHaveText(task.command)
    await expect(output).toHaveText('等待输出…')
    await expect(dialog).not.toContainText('退出码')
    const log = Array.from({ length: 60 }, (_, i) => `--- PASS: TestDeepSeekRequests/case-${i} (0.02s)`).join('\n')
    await emit({ revision: 2, output: log })
    await expect(output).toHaveText(log)
    await expect.poll(gap).toBeLessThanOrEqual(2)
    await dialog.screenshot({ path: testInfo.outputPath('details.png'), animations: 'disabled' })
    await output.evaluate(el => { el.scrollTop = 80 })
    const latest = dialog.getByRole('button', { name: '回到最新输出' })
    await expect(latest).toBeVisible()
    const next = `${log}\n<strong>原样显示</strong>\n${'x'.repeat(300)}`
    await emit({ revision: 3, output: next })
    await emit({ revision: 2, output: '旧快照' })
    await emit({ sessionId: 'another', revision: 4, output: '其他会话的内容' })
    await expect(output).toHaveText(next)
    expect(await output.evaluate(el => el.scrollTop)).toBe(80)
    await latest.click()
    await expect(output).toBeFocused()
    await expect.poll(gap).toBeLessThanOrEqual(2)
    expect(await dialog.evaluate(el => {
      const { left, right, top, bottom } = el.getBoundingClientRect()
      return left >= 0 && right <= innerWidth && top >= 0 && bottom <= innerHeight &&
        [el, ...el.querySelectorAll('pre')].every(node => node.scrollWidth <= node.clientWidth + 1)
    })).toBe(true)

    if (!mobile) {
      await page.keyboard.press('Escape')
      await expect(page.locator('.bg-task-output')).toHaveCount(0)
      await row.getByRole('button', { name: '停止后台任务' }).click()
      await open.click()
    } else {
      await dialog.getByRole('button', { name: '停止后台任务' }).click()
      await expect(output).toBeFocused()
    }
    await expect(dialog.getByRole('button', { name: '停止后台任务' })).toBeDisabled()
    await expect(dialog).toContainText('正在停止')
    await expect(output).toHaveText(next)
    await expect.poll(gap).toBeLessThanOrEqual(2)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'StopBackgroundTask').map(c => c.args)))
      .toEqual([[task.sessionId, task.id]])
    await emit({ revision: 4, status: 'stopped', finishedAt: task.startedAt + 7500, output: `${next}\n最终输出` })
    await expect(dialog).toContainText('已停止')
    await expect(dialog).toContainText('耗时 7.5s')
    await expect(output).toContainText('最终输出')
    await expect.poll(gap).toBeLessThanOrEqual(2)
    await expect(dialog.getByRole('button', { name: '停止后台任务' })).toHaveCount(0)
    if (mobile) await page.keyboard.press('Escape')
    else await dialog.locator('.ant-modal-close').click()
    await expect(page.locator('.bg-task-output')).toHaveCount(0)
    await expect(row.getByRole('img', { name: '已停止' })).toBeVisible()
    await expect(row).toHaveText(task.command)
    await rows.filter({ hasText: 'go test ./...' }).getByRole('button', { name: '查看任务详情' }).click()
    await expect(dialog).toContainText('执行失败')
    await expect(dialog).toContainText('退出码 1')
    await expect(output).toHaveText('历史输出 1')
    expect(errors).toEqual([])
  })
}
