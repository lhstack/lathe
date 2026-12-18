import { spawn, execFileSync } from 'node:child_process'
import { mkdir, mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from '@playwright/test'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const frontendDir = path.resolve(scriptDir, '..')
const repositoryDir = path.resolve(frontendDir, '..')
const screenshotDir = path.join(repositoryDir, 'docs', 'screenshots')
const baseURL = 'http://127.0.0.1:4187'
const viteEntry = path.join(frontendDir, 'node_modules', 'vite', 'bin', 'vite.js')
const browserPath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE

const pages = [
  { key: 'chat', label: '对话', heading: 'E2E 会话' },
  { key: 'providers', label: '供应商', heading: '供应商' },
  { key: 'mcp', label: 'MCP（全局）', heading: 'MCP（全局）' },
  { key: 'skills', label: '技能（全局）', heading: '技能（全局）' },
  { key: 'tasks', label: '任务与审批', heading: '任务与审批' },
  { key: 'usage', label: '用量', heading: '用量' },
  { key: 'terminal', label: '终端', heading: '终端' },
  { key: 'files', label: '文件', heading: '文件' },
  { key: 'settings', label: '设置', heading: '设置' },
]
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
  if (item.key === 'chat') {
    await page.locator('.chat-turn-label').waitFor({ state: 'visible' })
    await page.locator('.msg-assistant').first().waitFor({ state: 'visible' })
    await page.waitForFunction(() => document.querySelector('.chat-turn-label')?.textContent?.includes('/ 100 轮'))
    return
  }
  await page.locator('.page-title').waitFor({ state: 'visible' })
  const title = await page.locator('.page-title').innerText()
  if (title !== item.heading) throw new Error(`${item.key}: expected heading ${item.heading}, received ${title}`)
  if (item.key === 'terminal') await page.locator('.terminal-host .xterm-screen').waitFor({ state: 'visible' })
}

async function capturePage(page, capture, theme, item, temporaryDir, pageErrors) {
  if (item.key !== 'chat') {
    await page.getByRole('button', { name: item.label, exact: true }).click()
    await waitForPage(page, item)
  } else {
    await waitForPage(page, item)
  }
  await page.evaluate(() => document.activeElement instanceof HTMLElement && document.activeElement.blur())
  await page.mouse.move(capture.width - 4, capture.height - 4)
  await page.evaluate(async () => { await document.fonts.ready })
  await page.waitForTimeout(120)

  if (pageErrors.length) throw new Error(`${capture.mode}/${item.key}/${theme}: ${pageErrors.join('; ')}`)

  const jpegPath = path.join(temporaryDir, `${capture.mode}-${item.key}-${theme}.jpg`)
  const webpPath = path.join(screenshotDir, `${capture.mode}-${item.key}-${theme}.webp`)
  await page.screenshot({ path: jpegPath, type: 'jpeg', quality: 92, animations: 'disabled' })
  execFileSync('cwebp', ['-quiet', '-mt', '-q', '84', '-m', '6', jpegPath, '-o', webpPath])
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
          ...(capture.mobile ? { isMobile: true, hasTouch: true } : {}),
        })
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
        const transport = capture.transport === 'web' ? '?transport=web' : ''
        await page.goto(`${baseURL}/e2e/app.html${transport}`, { waitUntil: 'domcontentloaded' })
        await waitForPage(page, pages[0])

        for (const item of pages) {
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
