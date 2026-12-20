import { spawn, execFileSync } from 'node:child_process'
import { mkdir, mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium, expect } from '@playwright/test'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const frontendDir = path.resolve(scriptDir, '..')
const repositoryDir = path.resolve(frontendDir, '..')
const screenshotDir = path.join(repositoryDir, 'docs', 'screenshots')
const baseURL = 'http://127.0.0.1:4187'
const viteEntry = path.join(frontendDir, 'node_modules', 'vite', 'bin', 'vite.js')
const browserPath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE

const pages = [
  { key: 'chat', heading: '后台回归测试' },
  { key: 'providers', label: '供应商', heading: '供应商' },
  { key: 'mcp', label: 'MCP（全局）', heading: 'MCP（全局）' },
  { key: 'skills', label: '技能（全局）', heading: '技能（全局）' },
  { key: 'tasks', label: '任务与审批', heading: '任务与审批' },
  { key: 'usage', label: '用量', heading: '用量' },
  { key: 'terminal', label: '终端', heading: '终端' },
  { key: 'files', label: '文件', heading: '文件' },
  { key: 'settings', label: '设置', heading: '设置' },
]
const searchPage = { key: 'search', heading: '查阅 Go 官方文档' }
const representativePages = new Set(['chat', 'files', 'settings'])
const captures = [
  { mode: 'desktop', width: 1600, height: 1000, transport: 'wails' },
  { mode: 'web', width: 1440, height: 960, transport: 'web' },
  { mode: 'tablet', width: 900, height: 1180, transport: 'wails', mobile: true },
  { mode: 'mobile', width: 390, height: 844, transport: 'wails', mobile: true },
]
const themes = ['dark', 'light']

function launchVite() {
  const server = spawn(process.execPath, [viteEntry, '--host', '127.0.0.1', '--port', '4187', '--strictPort'], {
    cwd: frontendDir,
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  let serverOutput = ''
  server.stdout.on('data', (chunk) => { serverOutput += chunk.toString() })
  server.stderr.on('data', (chunk) => { serverOutput += chunk.toString() })
  server.output = () => serverOutput
  return server
}

async function waitForVite(server) {
  for (let attempt = 0; attempt < 60; attempt += 1) {
    if (server.exitCode !== null) throw new Error(`Vite exited early:\n${server.output()}`)
    try {
      const response = await fetch(`${baseURL}/e2e/app.html`)
      if (response.ok) return
    } catch {
      // The development server is still starting.
    }
    await new Promise((resolve) => setTimeout(resolve, 250))
  }
  throw new Error(`Timed out waiting for Vite:\n${server.output()}`)
}

async function waitForPage(page, item) {
  if (item.key === 'chat' || item.key === 'search') {
    await expect(page.locator('.chat-head-title')).toHaveText(item.heading)
    await page.locator('.msg-assistant .md-body').last().waitFor({ state: 'visible' })
    return
  }
  await expect(page.locator('.page-title')).toHaveText(item.heading)
  if (item.key === 'terminal') await page.locator('.terminal-host .xterm-screen').waitFor({ state: 'visible' })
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

async function showWebSearch(page, item) {
  await page.getByRole('button', { name: '对话', exact: true }).click()
  await page.locator('.session-row-title').filter({ hasText: item.heading }).click()
  await waitForPage(page, item)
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

async function capturePage(page, capture, theme, item, temporaryDir, pageErrors) {
  if (item.key === 'chat') {
    await waitForPage(page, item)
    if (capture.mode === 'mobile') {
      // 手机保留任务摘要和结果，把待办收成一行，让提问与回复同屏。
      await page.locator('.todo-head').click()
      await expect(page.locator('.msg-user-bubble').first()).toBeInViewport({ ratio: 1 })
      await expect(page.getByText('回归测试通过。', { exact: true })).toBeInViewport()
    } else {
      await showBackgroundTasks(page, !capture.mobile)
    }
  } else if (item.key === 'search') {
    await showWebSearch(page, item)
  } else {
    await page.getByRole('button', { name: item.label, exact: true }).click()
    await waitForPage(page, item)
  }
  await page.evaluate(() => document.activeElement instanceof HTMLElement && document.activeElement.blur())
  await page.mouse.move(capture.width - 4, capture.height - 4)
  await page.evaluate(async () => { await document.fonts.ready })
  await checkLayout(page)

  if (pageErrors.length) throw new Error(`${capture.mode}/${item.key}/${theme}: ${pageErrors.join('; ')}`)

  const pngPath = path.join(temporaryDir, `${capture.mode}-${item.key}-${theme}.png`)
  const webpPath = path.join(screenshotDir, `${capture.mode}-${item.key}-${theme}.webp`)
  await page.screenshot({ path: pngPath, animations: 'disabled' })
  execFileSync('cwebp', ['-quiet', '-mt', '-q', '86', '-m', '6', '-sharp_yuv', pngPath, '-o', webpPath])
  process.stdout.write(`created ${path.relative(repositoryDir, webpPath)}\n`)
}

async function main() {
  await mkdir(screenshotDir, { recursive: true })
  const temporaryDir = await mkdtemp(path.join(tmpdir(), 'lathe-readme-shots-'))
  const vite = launchVite()
  let browser
  try {
    await waitForVite(vite)
    browser = await chromium.launch({ headless: true, ...(browserPath ? { executablePath: browserPath } : {}) })

    for (const capture of captures) {
      for (const theme of themes) {
        const context = await browser.newContext({
          viewport: { width: capture.width, height: capture.height },
          deviceScaleFactor: 1,
          locale: 'zh-CN',
          timezoneId: 'Asia/Shanghai',
          ...(capture.mobile ? { isMobile: true, hasTouch: true } : {}),
        })
        await context.route('**/*', route => new URL(route.request().url()).origin === baseURL ? route.continue() : route.abort())
        await context.addInitScript((mode) => localStorage.setItem('lathe.theme', mode), theme)
        const page = await context.newPage()
        const pageErrors = []
        page.on('pageerror', (error) => pageErrors.push(error.message))
        await page.exposeFunction('__recordScreenshotPageError', (message) => pageErrors.push(String(message)))
        await page.addInitScript(() => {
          window.addEventListener('error', (event) => {
            window.__recordScreenshotPageError(event.message)
          })
        })
        const params = new URLSearchParams({ readmeDemo: '1', transport: capture.transport })
        await page.goto(`${baseURL}/e2e/app.html?${params}`, { waitUntil: 'domcontentloaded' })
        const items = capture.mode === 'web' ? [...pages, searchPage] : pages

        for (const item of items) {
          if ((capture.mode === 'tablet' || capture.mode === 'mobile') && !representativePages.has(item.key)) continue
          await capturePage(page, capture, theme, item, temporaryDir, pageErrors)
        }
        await context.close()
      }
    }
  } finally {
    await browser?.close()
    if (vite.exitCode === null) {
      vite.kill('SIGTERM')
      await new Promise((resolve) => {
        const timeout = setTimeout(resolve, 3000)
        vite.once('exit', () => { clearTimeout(timeout); resolve() })
      })
    }
    await rm(temporaryDir, { recursive: true, force: true })
  }
}

void main().catch((error) => {
  console.error(error)
  process.exitCode = 1
})
