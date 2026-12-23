import { expect, test, type Locator, type Page } from '@playwright/test'

const redirected = 'D:\\OneDrive - Example\\桌面'

async function openSettingsPicker(page: Page) {
  await page.getByRole('button', { name: '设置', exact: true }).click()
  const card = page.locator('.settings-card').filter({ hasText: '新建会话的默认工作目录' })
  await card.getByRole('button', { name: /浏\s*览/ }).click()
  return { card, picker: page.getByRole('dialog', { name: '选择默认工作目录' }) }
}

async function checkToolbar(picker: Locator) {
  const bounds = await picker.evaluate(el => {
    const bar = el.querySelector('.dir-picker-crumbs')!
    const buttons = [...bar.querySelectorAll('.dir-picker-crumb-btn')]
    const [up, home, desktop, refresh] = buttons.map(b => b.getBoundingClientRect())
    const path = bar.querySelector('.dir-picker-crumb-list')!.getBoundingClientRect()
    const modal = el.getBoundingClientRect()
    const title = el.querySelector('.ant-modal-title')!.getBoundingClientRect()
    return {
      labels: buttons.slice(1, 3).map(b => b.getAttribute('aria-label')),
      aligned: up.right <= home.left && home.right <= desktop.left && desktop.right <= path.left &&
        path.width > 0 && path.right <= refresh.left && home.top === desktop.top && home.width === desktop.width,
      fits: modal.left >= 0 && modal.right <= innerWidth && title.left >= modal.left && title.right <= modal.right &&
        up.left >= modal.left && refresh.right <= modal.right,
      overflow: Math.max(...[document.documentElement, document.querySelector('.app-shell')!, el, bar].map(n => n.scrollWidth - n.clientWidth)),
    }
  })
  expect(bounds.labels).toEqual(['用户主目录', expect.stringMatching(/桌面$/)])
  expect(bounds.aligned).toBe(true)
  expect(bounds.fits).toBe(true)
  expect(bounds.overflow).toBeLessThanOrEqual(1)
}

for (const transport of ['wails', 'web'] as const) {
  test(`directory picker: desktop shortcut navigates before confirmation (${transport})`, async ({ page }, info) => {
    const errors: string[] = []
    page.on('pageerror', e => errors.push(e.message))
    const web = transport === 'web'
    const desktop = web ? '/data/示例用户/桌面' : redirected
    await page.setViewportSize({ width: web ? 320 : 1280, height: 800 })
    await page.goto(`/e2e/app.html?fourTurns=short&transport=${transport}`)
    await page.evaluate(dir => {
      const api = window.__e2eHandlers
      api.DesktopDirectory = async () => dir
      api.BrowseDirectories = async path => ({ path: path || '/home/test', parent: '/',
        dirs: path === dir ? [{ name: '项目资料', path: `${dir}/项目资料` }] : [] })
    }, desktop)
    const { picker, card } = await openSettingsPicker(page)
    const shortcut = picker.getByRole('button', { name: web ? '服务器桌面' : '桌面', exact: true })
    await shortcut.click()
    await expect(picker.getByRole('textbox')).toHaveValue(desktop)
    await expect(picker.getByRole('button', { name: '项目资料' })).toBeVisible()
    await expect(card.getByRole('textbox')).not.toHaveValue(desktop)
    await picker.screenshot({ path: info.outputPath('directory-picker.png'), animations: 'disabled' })
    await checkToolbar(picker)
    await picker.getByRole('button', { name: web ? '示例用户' : 'OneDrive - Example', exact: true }).click()
    await expect(picker.getByRole('textbox')).toHaveValue(web ? '/data/示例用户' : 'D:\\OneDrive - Example')
    await picker.getByRole('button', { name: web ? 'data' : 'D:', exact: true }).click()
    await expect(picker.getByRole('textbox')).toHaveValue(web ? '/data' : 'D:\\')
    await picker.getByRole('button', { name: '用户主目录' }).click()
    await expect(picker.getByRole('textbox')).toHaveValue('/home/test')
    await shortcut.press('Enter')
    await expect(picker.getByRole('textbox')).toHaveValue(desktop)
    await picker.getByRole('button', { name: '用作默认目录' }).click()
    await expect(picker).toBeHidden()
    await expect(card.getByRole('textbox')).toHaveValue(desktop)
    expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'BrowseDirectories').slice(-2).map(c => c.args)))
      .toEqual([[desktop], [desktop]])
    expect(errors).toEqual([])
  })

  for (const scope of ['global', 'project'] as const) {
    test(`skills: import from a confirmed directory (${transport}, ${scope})`, async ({ page }) => {
      const web = transport === 'web'
      const project = scope === 'project'
      const workDir = project ? '/workspace/e2e' : ''
      const source = web ? '/srv/技能合集' : 'D:\\资料\\技能合集'
      await page.setViewportSize({ width: 1280, height: 840 })
      await page.goto(`/e2e/app.html?fourTurns=short&transport=${transport}`)
      await page.evaluate(({ source, scope }) => {
        const api = window.__e2eHandlers
        api.BrowseDirectories = async path => ({ path: path || '/home/test', parent: '/',
          dirs: path === source ? [] : [{ name: '技能合集', path: source }] })
        api.PickDirectory = async () => source
        let attempts = 0
        api.ImportSkills = async () => {
          if (++attempts === 1) throw new Error('permission denied')
          return [
            { name: 'review', status: 'imported', source: `${source}/review` },
            { name: 'docs', status: 'skipped', source: `${source}/docs`, reason: '同名技能' },
            { name: 'broken', status: 'failed', source: `${source}/broken`, reason: '格式错误' },
          ]
        }
        api.SkillStatus = async dir => {
          const globalDir = '/data/skills', projectDir = dir ? `${dir}/.lathe/skills` : ''
          return { workDir: dir, globalDir, projectDir, errors: [], skills: attempts < 2 ? [] : [
            { name: 'review', scope, body: 'Review', path: `${projectDir || globalDir}/review/SKILL.md`, active: true, enabled: true },
          ] }
        }
      }, { source, scope })

      await page.getByRole('button', { name: project ? '这个项目的技能包' : '技能（全局）', exact: true }).click()
      const start = page.getByRole('button', { name: '批量导入' })
      const picker = page.getByRole('dialog', { name: '选择技能来源目录' })
      const path = picker.getByRole('textbox')
      const native = picker.getByRole('button', { name: '系统选择框' })
      const confirm = picker.getByRole('button', { name: project ? '导入到当前项目' : '导入到全局' })
      const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => c.method.startsWith('Pick') || c.method === 'ImportSkills'))
      await start.click()
      await expect(path).toHaveValue(workDir || '/home/test')
      await expect(picker).toContainText(web ? '服务器上的技能目录' : '本机上的技能目录')
      await picker.getByRole('button', { name: /取\s*消/ }).click()
      await expect(picker).toBeHidden()
      expect(await calls()).toEqual([])

      await start.click()
      if (web) {
        await expect(native).toHaveCount(0)
        await picker.getByRole('button', { name: '技能合集' }).click()
      } else {
        await native.click()
      }
      await expect(path).toHaveValue(source)
      expect(await calls()).toEqual(web ? [] : [{ method: 'PickDirectory', args: [] }])
      await confirm.click()
      await expect(picker).toContainText('批量导入失败：没有访问权限')
      await expect(path).toHaveValue(source)
      await confirm.click()
      await expect(picker).toBeHidden()
      const result = page.getByRole('dialog', { name: '批量导入结果' })
      await expect(result).toContainText('导入 1 · 跳过 1 · 失败 1')
      await result.getByRole('button', { name: '知道了' }).click()
      await expect(page.locator('.skill-row-name')).toHaveText('review')
      expect(await page.evaluate(() => window.__e2eCalls.filter(c => ['BrowseDirectories', 'ImportSkills'].includes(c.method)).slice(-4)))
        .toEqual(Array(2).fill([
          { method: 'BrowseDirectories', args: [source] },
          { method: 'ImportSkills', args: [workDir, scope, source] },
        ]).flat())
    })
  }
}

test('directory picker: redirected desktop keeps its network share root in breadcrumbs', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: 1280, height: 840 })
  await page.goto('/e2e/app.html?fourTurns=short')
  const root = '\\\\files.example.test\\shared'
  await page.evaluate(root => {
    const api = window.__e2eHandlers
    api.DesktopDirectory = async () => `${root}\\test\\Desktop`
    api.BrowseDirectories = async path => ({ path, parent: '', dirs: [] })
  }, root)
  const { picker } = await openSettingsPicker(page)
  await picker.getByRole('button', { name: '桌面', exact: true }).click()
  await expect(picker.getByRole('textbox')).toHaveValue(`${root}\\test\\Desktop`)
  await picker.getByRole('button', { name: 'test', exact: true }).click()
  await expect(picker.getByRole('textbox')).toHaveValue(`${root}\\test`)
  await picker.getByRole('button', { name: root, exact: true }).click()
  await expect(picker.getByRole('textbox')).toHaveValue(`${root}\\`)
  expect(errors).toEqual([])
})

test('directory picker: home wins while the desktop location is still resolving', async ({ page }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: 1280, height: 840 })
  await page.goto('/e2e/app.html?fourTurns=short')
  await page.evaluate(dir => {
    const api = window.__e2eHandlers
    let finish: (() => void) | undefined
    api.DesktopDirectory = () => new Promise(resolve => { finish = () => resolve(dir) })
    api.BrowseDirectories = async path => {
      if (path === '') finish?.()
      return { path: path || '/home/test', parent: '/', dirs: [] }
    }
  }, redirected)
  const { picker } = await openSettingsPicker(page)
  await picker.getByRole('button', { name: '桌面', exact: true }).click()
  await expect(picker.getByRole('button', { name: '用作默认目录' })).toBeDisabled()
  await picker.getByRole('button', { name: '用户主目录' }).click()
  await expect(picker.getByRole('textbox')).toHaveValue('/home/test')
  await expect(picker.getByRole('button', { name: '用作默认目录' })).toBeEnabled()
  expect(await page.evaluate(dir => window.__e2eCalls.some(c => c.method === 'BrowseDirectories' && c.args[0] === dir), redirected)).toBe(false)
  expect(errors).toEqual([])
})

test('file picker: failed desktop jump preserves selection, success clears it and only browses CSVs', async ({ page }, info) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.setViewportSize({ width: 1280, height: 840 })
  await page.goto('/e2e/app.html?fourTurns=short')
  await page.evaluate(dir => {
    const api = window.__e2eHandlers
    let offline = true
    api.DesktopDirectory = async () => dir
    api.BrowseModelCapabilityCSV = async path => {
      if (path === dir && offline) { offline = false; throw new Error('permission denied') }
      const current = path || 'C:\\Users\\test'
      const name = path === dir ? 'desktop.csv' : 'home.csv'
      return { path: current, parent: '', dirs: [], files: [{ name, path: `${current}\\${name}` }] }
    }
    api.ImportModelCapabilityPresetFile = async () => ({ added: 1, updated: 0 })
  }, redirected)
  await page.getByRole('button', { name: '模型能力库', exact: true }).click()
  await page.getByRole('button', { name: '批量导入' }).click()
  const dialog = page.getByRole('dialog', { name: '批量导入模型预设' })
  await dialog.getByRole('button', { name: '选择 CSV 文件' }).click()
  const picker = page.getByRole('dialog', { name: '选择 CSV 文件' })
  const shortcut = picker.getByRole('button', { name: '桌面', exact: true })
  const choose = picker.getByRole('button', { name: '选择此文件' })
  await picker.getByRole('button', { name: 'home.csv' }).click()
  await shortcut.click()
  await expect(picker).toContainText('打开桌面失败：没有访问权限')
  await expect(picker.getByRole('textbox')).toHaveValue('C:\\Users\\test')
  await expect(picker.getByRole('button', { name: 'home.csv', pressed: true })).toBeVisible()
  await shortcut.click()
  await expect(picker.getByRole('textbox')).toHaveValue(redirected)
  await expect(picker.locator('.dir-picker-error')).toHaveCount(0)
  await expect(choose).toBeDisabled()
  await picker.getByRole('button', { name: 'desktop.csv' }).click()
  await picker.screenshot({ path: info.outputPath('file-picker.png'), animations: 'disabled' })
  await checkToolbar(picker)
  await choose.click()
  await expect(dialog.getByText('desktop.csv', { exact: true })).toBeVisible()
  const calls = () => page.evaluate(() => window.__e2eCalls.filter(c => ['ImportModelCapabilityPresetFile', 'PickDirectory', 'BrowseDirectories'].includes(c.method)))
  expect(await calls()).toEqual([])
  await dialog.getByRole('button', { name: '开始导入' }).click()
  await expect(dialog).toBeHidden()
  expect(await calls()).toEqual([{ method: 'ImportModelCapabilityPresetFile', args: [`${redirected}\\desktop.csv`] }])
  expect(errors).toEqual([])
})
