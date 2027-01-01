import { execFileSync } from 'node:child_process'
import { copyFile, mkdir, mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium, expect } from '@playwright/test'
import { createServer } from 'vite'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const frontendDir = path.resolve(scriptDir, '..')
const repositoryDir = path.resolve(frontendDir, '..')
const screenshotDir = path.join(repositoryDir, 'docs', 'screenshots')
const host = '127.0.0.1'
const port = 4187
const baseURL = `http://${host}:${port}`
const browserPath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE

const pages = {
  control: '主控中心', chat: '对话', providers: '供应商', catalog: '模型能力库', prompts: '提示词管理',
  mcp: 'MCP（全局）', skills: '技能（全局）', tasks: '任务与审批', usage: '用量', terminal: '终端', files: '文件', settings: '设置',
}
const captures = [
  { mode: 'desktop', width: 1600, height: 1000, transport: 'wails' },
  { mode: 'web', width: 1440, height: 960, transport: 'web' },
  { mode: 'tablet', width: 900, height: 1180, transport: 'web', touch: true },
  { mode: 'mobile', width: 390, height: 844, transport: 'web', touch: true },
]
const compactCases = [
  { mode: 'narrow', width: 360, height: 740 },
  { mode: 'landscape', width: 844, height: 390 },
  { mode: 'short', width: 667, height: 375 },
  { mode: 'split', width: 1024, height: 620 },
  { mode: 'wide-tablet', width: 1180, height: 900 },
]
const themes = ['dark', 'light']
const button = (scope, name) => scope.getByRole('button', { name, exact: true })
const openMore = page => page.locator('nav.rail').getByText('更多', { exact: true }).click()

async function navigate(page, key) {
  const label = pages[key]
  const rail = page.locator('nav.rail')
  if (await button(rail, label).count()) {
    await button(rail, label).click()
  } else {
    await openMore(page)
    await button(page.locator('nav.more-nav'), label).click()
    await expect(page.locator('nav.more-nav')).toBeHidden()
  }
  if (key === 'chat') {
    await expect(page.locator('.chat-head-title')).toHaveText('后台回归测试')
    await expect(page.locator('.msg-assistant .md-body').last()).toContainText('回归测试通过')
  } else {
    await expect(page.locator('.page-title')).toHaveText(label)
  }
}

async function showBackgroundTasks(page, withContext) {
  if (withContext) await page.getByRole('button', { name: '展开会话状态栏', exact: true }).click()
  await page.locator('.task-group > .activity-group-head').click()
  const task = page.locator('[data-task-id="demo-tests"]')
  await task.locator('.msg-task-head').click()
  await expect(task.locator('pre')).toContainText('lathe/internal/chat')
  await expect(task.locator('pre')).toBeInViewport({ ratio: 1 })
  await expect(page.locator('[data-task-id="demo-review"]')).toContainText('子代理运行中')
  await expect(page.getByText('回归测试通过。', { exact: true })).toBeInViewport()
}

async function showSession(page, title) {
  await page.locator('.session-row-title').filter({ hasText: title }).click()
  await expect(page.locator('.chat-head-title')).toHaveText(title)
  await expect(page.locator('.msg-assistant .md-body').last()).toBeVisible()
}

async function showWebSearch(page) {
  await showSession(page, '查阅 Go 官方文档')
  await expect(page.getByRole('button', { name: '联网搜索', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await page.locator('.search-card .tool-group-head').click()
  const detail = page.locator('.search-detail')
  await expect(detail).toContainText('引用来源 · 2')
  await expect(detail).toBeInViewport({ ratio: 1 })
}

async function checkLayout(page) {
  const layout = await page.evaluate(() => {
    const shell = document.querySelector('.shell')
    const pane = document.querySelector('.main-pane, .page-pane')
    const heading = pane.querySelector('.chat-head, .page-head')
    return {
      viewport: window.innerWidth,
      document: document.documentElement.scrollWidth,
      shellOverflow: shell.scrollWidth - shell.clientWidth,
      pane: pane.getBoundingClientRect().toJSON(),
      heading: heading.getBoundingClientRect().toJSON(),
    }
  })
  expect(layout.document).toBeLessThanOrEqual(layout.viewport)
  expect(layout.shellOverflow).toBeLessThanOrEqual(1)
  expect(layout.pane.left).toBeGreaterThanOrEqual(-1)
  expect(layout.pane.right).toBeLessThanOrEqual(layout.viewport + 1)
  expect(layout.heading.left).toBeGreaterThanOrEqual(layout.pane.left - 1)
  expect(layout.heading.right).toBeLessThanOrEqual(layout.pane.right + 1)
  expect(layout.heading.top).toBeGreaterThanOrEqual(layout.pane.top - 1)
  expect(layout.heading.bottom).toBeLessThanOrEqual(layout.pane.bottom + 1)
}

async function openHome(page, transport, history = false) {
  const params = new URLSearchParams({ home: '1', readmeDemo: '1', transport })
  if (history) params.set('history', '1')
  await page.goto(`${baseURL}/e2e/app.html?${params}`, { waitUntil: 'domcontentloaded' })
  await expect(page.locator('.page-title')).toHaveText(pages.control)
  await expect(page.locator('.cc-decision')).toContainText('2 项待你处理')
  // 关闭真实通知，不让浮层挡住手机底栏和主控输入框。
  await expect(page.locator('.ant-notification-notice')).toHaveCount(2)
  for (const close of await page.locator('.ant-notification-notice-close').all()) await close.click()
  await expect(page.locator('.ant-notification-notice')).toHaveCount(0)
  if (!history) await page.getByLabel('主控输入', { exact: true }).fill('汇总回归进度，标出还需要我确认的事项。')
}

async function closeDialog(page) {
  const dialog = page.getByRole('dialog')
  const close = dialog.locator('.ant-modal-close, .ant-drawer-close')
  if (await close.isVisible()) await close.click()
  else await dialog.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
}

async function showControlDraft(page, mode, shoot) {
  const input = page.getByLabel('主控输入', { exact: true })
  if (mode === 'desktop') {
    await input.fill('对照发布清单和测试结果，列出还需要人工核对的项目。')
    const chooser = page.waitForEvent('filechooser')
    await button(page, '添加主控附件').click()
    await (await chooser).setFiles([
      { name: '发布清单.md', mimeType: 'text/markdown', buffer: Buffer.from('# 发布清单\n- 命令行工具\n- 移动端布局\n- 发布说明') },
      { name: '回归结果.txt', mimeType: 'text/plain', buffer: Buffer.from('ok  lathe/internal/cli\nok  lathe/internal/shell') },
    ])
    await shoot('attachments', button(page, '预览 回归结果.txt'))
    return
  }
  // Web 的本地指令只打开表单；不送审，不运行命令。
  await input.fill('执行命令')
  await input.press('Enter')
  const dialog = page.getByRole('dialog')
  await dialog.locator('.ant-select').filter({ has: page.getByLabel('目标会话', { exact: true }) }).click()
  await page.locator('.ant-select-item-option:visible').filter({ hasText: '后台回归测试' }).click()
  await dialog.getByLabel('待审批命令').fill('go test ./internal/cli ./internal/shell')
  const submit = button(dialog, '送交会话审批')
  await expect(submit).toBeEnabled()
  await shoot('command', submit)
  await closeDialog(page)
}

async function controlScenes(page, capture, shoot) {
  const { mode, transport } = capture
  const dialog = page.getByRole('dialog')
  if (capture.touch) {
    await page.locator('.cc-expand').click()
    await shoot('details', page.locator('.cc-right'))
    if (mode === 'mobile') {
      await page.locator('.cc-right button').filter({ hasText: '查看并回答' }).click()
      await shoot('question', dialog.getByText('平板横屏和竖屏'))
      await closeDialog(page)
    }
    await page.locator('.cc-expand').click()
  } else {
    await button(page, '语音设置').click()
    const choice = mode === 'desktop' ? /音频直发/ : /本地模型 · Whisper/
    await dialog.getByRole('radio', { name: choice }).click()
    await shoot('voice', dialog.getByText(mode === 'desktop' ? /最长 60 秒/ : /Whisper Tiny/).first())
    await closeDialog(page)
    if (mode === 'desktop') {
      await page.locator('.cc-right button').filter({ hasText: '查看并审批' }).click()
      await shoot('approval', dialog.getByText(/git diff --stat/).first())
    } else {
      await button(page, '润色').click()
      await expect(dialog.getByRole('tab')).toHaveCount(5)
      await shoot('polish', dialog.locator('.polish-result:visible'))
    }
    await closeDialog(page)
    await showControlDraft(page, mode, shoot)
  }
  await openHome(page, transport, true)
  const reply = page.locator('.cc-log .msg-assistant').last()
  await expect(reply).toContainText('两组测试都通过了')
  if (mode === 'desktop') {
    await reply.locator('.tool-group-head').click()
    await reply.locator('.tool-head').click()
    await expect(reply).toContainText('lathe/internal/shell')
  }
  await shoot('history', reply.locator('.md-body').last())
  if (mode === 'desktop' || mode === 'mobile') {
    await button(page, '长期记忆').click()
    await shoot('memory', dialog.getByText('回归测试范围'))
    await closeDialog(page)
  }
}

async function showGenerationPicker(page, shoot, session) {
  await button(page, session ? '会话生成模型' : '配置生成模型').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('.gen-choice')).toHaveCount(3)
  await expect(dialog).toContainText('画布 · 插图')
  await shoot(session ? 'generation-session' : 'generation-global', dialog)
  await closeDialog(page)
}

async function collapseTodos(page) {
  await page.locator('.todo-head').click()
  const reply = page.locator('.msg-assistant .md-body').last()
  await reply.hover()
  await page.mouse.wheel(0, -page.viewportSize().height)
  await expect(page.locator('.msg-user-bubble').first()).toBeInViewport({ ratio: 1 })
  await expect(reply).toBeInViewport({ ratio: 1 })
}

async function chatScenes(page, capture, shoot) {
  if (capture.mode === 'mobile') {
    await collapseTodos(page)
  } else {
    await showBackgroundTasks(page, !capture.touch)
  }
  await shoot('chat', page.getByText('回归测试通过。', { exact: true }))
  if (capture.mode === 'desktop') await showGenerationPicker(page, shoot, true)
  if (!capture.touch) return
  await button(page, '打开会话列表').click()
  await shoot('sessions', page.locator('.session-row-title').first())
  await closeDialog(page)
  await button(page, '打开会话状态面板').click()
  const collapse = button(page.getByRole('dialog'), '收起会话状态栏')
  await shoot('context', collapse)
  await collapse.click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  if (capture.mode === 'mobile') {
    await openMore(page)
    await shoot('more', page.locator('.more-nav'))
    await closeDialog(page)
  }
}

async function libraryScenes(page, capture, shoot, key) {
  const ready = {
    providers: 'gpt-6.3-astra', catalog: 'Astra · 代码', prompts: '变更审查', mcp: 'project-tools', skills: 'code-review',
    tasks: 'run_command_background', usage: '后台回归测试', files: 'README.md', settings: 'Codex CLI',
  }
  const pane = page.locator('.page-pane')
  if (key === 'terminal') {
    await expect(pane.locator('.terminal-host .xterm-screen')).toBeVisible()
  } else {
    await expect(pane).toContainText(ready[key])
  }
  if (key === 'mcp') {
    const first = pane.locator('.mcp-row').first()
    await first.locator('summary').click()
    await expect(first).toContainText('读取项目文档')
  }
  await shoot(key, pane.locator('.page-title'))
  if (key === 'providers' && !capture.touch) {
    const codex = capture.mode === 'desktop'
    const row = pane.locator('.provider-row').filter({ hasText: codex ? '代码助手' : '通用助手' })
    await button(row, '编辑供应商').click()
    const dialog = page.getByRole('dialog')
    await expect(dialog).toContainText(codex ? '示例团队' : 'WebSocket')
    await shoot(codex ? 'accounts' : 'responses', dialog)
    await closeDialog(page)
  }
  if (key === 'providers' && capture.mode === 'desktop') {
    await pane.getByRole('tab', { name: '生成供应商' }).click()
    await shoot('generation-providers', pane.getByText('演示工作室', { exact: true }))
  }
  if (key === 'catalog' && ['web', 'mobile'].includes(capture.mode)) {
    await pane.getByRole('tab', { name: '生成模型' }).click()
    await expect(pane.locator('.gen-row')).toHaveCount(3)
    await shoot('generation-catalog', pane.getByText('画布 · 插图', { exact: true }))
  }
  if (key === 'settings' && capture.mode === 'tablet') await showGenerationPicker(page, shoot, false)
  if (key === 'files' && (capture.mode === 'web' || capture.mode === 'mobile')) {
    const file = pane.locator('.fs-entry-name').filter({ hasText: /^发布清单\.md/ })
    if (capture.mode === 'mobile') {
      await file.tap()
    } else {
      await file.click({ button: 'right' })
      await shoot('file-menu', page.locator('.filesystem-context-menu'))
      await page.locator('.filesystem-context-menu').getByText('快速预览', { exact: true }).click()
    }
    await expect(page.locator('.filesystem-preview')).toContainText('命令行工具')
    await shoot('preview', page.locator('.filesystem-preview'))
    await closeDialog(page)
  }
  if (key === 'settings' && !capture.touch) {
    const cli = page.getByRole('region', { name: /CLI 客户端/ })
    await cli.locator('.ant-select').click()
    await page.locator('.ant-select-item-option-content').filter({ hasText: /^pnpm ·/ }).click()
    if (capture.mode === 'web') {
      await button(cli, '安装 pnpm').click()
      await shoot('install', page.getByRole('dialog').getByText('npm install -g pnpm@latest'))
      await closeDialog(page)
    } else {
      await shoot('cli', cli.getByText(/pnpm 全局命令目录未加入 PATH/))
    }
  }
}

async function captureViews(page, capture, shoot) {
  await openHome(page, capture.transport)
  await shoot('control', button(page, '发送主控消息'))
  await controlScenes(page, capture, shoot)
  for (const key of Object.keys(pages).slice(1)) {
    await navigate(page, key)
    if (key === 'chat') await chatScenes(page, capture, shoot)
    else await libraryScenes(page, capture, shoot, key)
  }
  if (capture.touch) return
  await navigate(page, 'chat')
  if (capture.mode === 'web') {
    await showWebSearch(page)
    await shoot('search', page.locator('.search-detail'))
  }
  await showSession(page, '追加测试范围')
  const expand = button(page, '展开会话状态栏')
  if (await expand.isVisible()) await expand.click()
  await expect(page.getByRole('switch', { name: 'Codex 沙箱' })).toBeChecked()
  await expect(page.locator('.msg-assistant .tool-group-head')).toHaveCount(2)
  await shoot('codex', page.getByText(/也覆盖没有 #!/).first())
}

async function captureCompact(page, capture, shoot) {
  await openHome(page, 'web')
  await shoot('control', button(page, '发送主控消息'))
  if (capture.mode === 'wide-tablet' || capture.mode === 'split') {
    await navigate(page, 'chat')
    if (capture.mode === 'split') await collapseTodos(page)
    await shoot('chat', page.locator('.chat-head-title'))
  }
}

async function capturePage(page, capture, theme, key, anchor, temporaryDir, pageErrors) {
  await expect(anchor).toBeVisible()
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
  await expect(page.locator('.ant-message-error, .ant-spin-spinning, .ant-notification-notice')).toHaveCount(0)
  await page.evaluate(() => {
    const el = document.activeElement
    if (el instanceof HTMLElement && !el.closest('[role=dialog]')) el.blur()
  })
  await page.mouse.move(capture.width - 4, capture.height - 4)
  await page.evaluate(async () => {
    await document.fonts.ready
    // 弹窗挂载后下一帧才进入过渡，不能在透明的初始帧就收集动画。
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))
    await Promise.allSettled(document.getAnimations().filter(a => a.effect?.getTiming().iterations !== Infinity).map(a => a.finished))
  })
  await expect(anchor).toBeInViewport()
  await expect.poll(() => anchor.evaluate(el => {
    if (!el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) return false
    const dialog = el.closest('[role="dialog"]')
    if (!dialog) return true
    for (let node = dialog; node; node = node.parentElement) {
      if (getComputedStyle(node).opacity !== '1') return false
    }
    const rect = dialog.getBoundingClientRect()
    return dialog.contains(document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2))
  }), { message: `${capture.mode}/${key}/${theme}: 截图内容未显示或弹窗被遮挡` }).toBe(true)
  await checkLayout(page)

  if (pageErrors.length) throw new Error(`${capture.mode}/${key}/${theme}: ${pageErrors.join('; ')}`)
  const name = `${capture.mode}-${key}-${theme}.webp`
  if (process.argv.includes('--check')) return name
  const pngPath = path.join(temporaryDir, 'screen.png')
  await page.screenshot({ path: pngPath, animations: 'disabled' })
  execFileSync('cwebp', ['-quiet', '-mt', '-q', '86', '-m', '6', '-sharp_yuv', pngPath, '-o', path.join(temporaryDir, name)])
  return name
}

async function captureSet(browser, capture, theme, temporaryDir) {
  const context = await browser.newContext({
    viewport: { width: capture.width, height: capture.height }, deviceScaleFactor: 1, locale: 'zh-CN',
    timezoneId: 'Asia/Shanghai', reducedMotion: 'reduce', isMobile: capture.touch, hasTouch: capture.touch,
  })
  try {
    await context.route('**/*', route => new URL(route.request().url()).origin === baseURL ? route.continue() : route.abort())
    await context.addInitScript(mode => localStorage.setItem('lathe.theme', mode), theme)
    const page = await context.newPage()
    page.setDefaultTimeout(8000)
    // 让不同视口下的时刻和相对时间可比较，保留真实计时器与交互。
    await page.clock.setFixedTime(new Date('2027-01-01T10:30:00+08:00'))
    const errors = []
    page.on('pageerror', err => errors.push(err.message))
    const files = []
    const shoot = async (key, anchor) => {
      if (process.argv.includes('--check')) process.stdout.write(`${key} `)
      files.push(await capturePage(page, capture, theme, key, anchor, temporaryDir, errors))
    }
    if (capture.transport) await captureViews(page, capture, shoot)
    else await captureCompact(page, capture, shoot)
    console.log(`→ ${capture.mode}/${theme}: ${files.length} views`)
    return files
  } finally {
    await context.close()
  }
}

async function main() {
  const temporaryDir = await mkdtemp(path.join(tmpdir(), 'lathe-readme-shots-'))
  const files = new Set()
  let browser, vite
  try {
    vite = await createServer({ root: frontendDir, server: { host, port, strictPort: true }, logLevel: 'error' })
    await vite.listen()
    browser = await chromium.launch({ headless: true, ...(browserPath ? { executablePath: browserPath } : {}) })

    const viewports = [...captures, ...compactCases.map(item => ({ ...item, touch: true }))]
    if (process.argv.includes('--check')) {
      const failures = []
      for (const capture of viewports) {
        try {
          await captureSet(browser, capture, 'dark', temporaryDir)
        } catch (error) {
          failures.push(capture.mode)
          console.error(`${capture.mode}: ${error.message}`)
        }
      }
      if (failures.length) throw new Error(`Layout check failed: ${failures.join(', ')}`)
      return
    }
    for (const capture of viewports) {
      for (const theme of themes) {
        console.log(`capturing ${capture.mode}/${theme}`)
        for (const name of await captureSet(browser, capture, theme, temporaryDir)) {
          if (files.has(name)) throw new Error(`Duplicate screenshot: ${name}`)
          files.add(name)
        }
      }
    }
    // A failed layout check must not leave a half-refreshed gallery.
    await mkdir(screenshotDir, { recursive: true })
    for (const file of files) await copyFile(path.join(temporaryDir, file), path.join(screenshotDir, file))
  } finally {
    await browser?.close()
    await vite?.close()
    await rm(temporaryDir, { recursive: true, force: true })
  }
}

void main().catch((error) => {
  console.error(error.stack ?? error)
  process.exitCode = 1
})
