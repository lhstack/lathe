import { expect, test, type Page } from '@playwright/test'
import type { SkillPackageEntry, SkillStatus, SkillView } from '../src/api/backend'

async function openApp(page: Page, transport: 'wails' | 'web') {
  await page.setViewportSize({ width: 1360, height: 820 })
  await page.goto(`/e2e/app.html?fourTurns=short&transport=${transport}`)
  await expect(page.locator('.msg-assistant[data-turn="4"]')).toBeVisible()
}

test('global skill creation opens a directory editor with independent drafts and file actions', async ({ page }) => {
  await openApp(page, 'wails')
  const entry = '---\nname: release-guide\ndescription: Review\nmetadata: preserved\n---\n\n# Check\n'
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const base = api.SkillStatus
    let skill: SkillView | undefined
    const files = new Map<string, { kind: SkillPackageEntry['kind']; content: string; revision: string }>()
    api.SkillStatus = async dir => {
      const status = await base(dir) as SkillStatus
      if (skill) status.skills!.push(skill)
      return status
    }
    api.CreateSkillPackage = async (_, scope, directory, content) => {
      files.set('SKILL.md', { kind: 'text', content: String(content), revision: 'entry-r1' })
      skill = { name: 'release-guide', directory: String(directory), scope: String(scope), description: 'Review',
        path: `/tmp/lathe-e2e/skills/${directory}/SKILL.md`, body: '# Check', active: true,
        enabled: true, defaultEnabled: true, mode: 'inherit' }
    }
    api.ListSkillFiles = async () => [...files].map(([path, { kind }]) => ({ path, kind }))
    api.ReadSkillFile = async (_, _scope, _directory, path) => files.get(String(path))
    api.SaveSkillFile = async (_, _scope, _directory, path, content, revision) => {
      const file = files.get(String(path))!
      if (file.revision !== revision) throw new Error('版本已变更')
      file.content = String(content)
      file.revision += '-saved'
      return file.revision
    }
    api.CreateSkillEntry = async (_, _scope, _directory, path, folder) => {
      files.set(String(path), { kind: folder ? 'directory' : 'text', content: '', revision: 'asset-r1' })
    }
    api.DeleteSkillEntry = async (_, _scope, _directory, path) => { files.delete(String(path)) }
  })
  await page.getByRole('button', { name: '技能（全局）', exact: true }).click()
  await page.getByRole('button', { name: '新建技能' }).click()
  const create = page.getByRole('dialog', { name: '新建技能' })
  await create.getByRole('textbox', { name: '技能目录名称' }).fill('release-pack')
  await create.getByRole('textbox', { name: 'SKILL.md' }).fill(entry)
  await create.getByRole('button', { name: '创建并编辑' }).click()
  const editor = page.getByRole('dialog', { name: '编辑技能目录「release-pack」' })
  const tree = editor.getByRole('complementary', { name: '技能文件列表' })
  const field = editor.getByRole('textbox', { name: '文件内容' })
  await expect(field).toHaveValue(entry)
  await field.fill(entry + '保留入口草稿\n')
  const createChild = async (folder: boolean, name: string) => {
    const kind = folder ? '文件夹' : '文件'
    await tree.getByRole('button', { name: `新建${kind}`, exact: true }).click()
    const dialog = page.getByRole('dialog').filter({ has: page.locator('.ant-modal-confirm-title').getByText(`新建${kind}`, { exact: true }) })
    await dialog.getByRole('textbox', { name: `${kind}名称` }).fill(name)
    await dialog.getByRole('button', { name: /创\s*建/ }).click()
    await expect(dialog).toBeHidden()
  }
  await createChild(true, 'references')
  await createChild(false, 'guide.md')
  await expect(field).toHaveValue('')
  await field.fill('配套说明\n')
  await tree.getByText(/^SKILL\.md/).click()
  await expect(field).toHaveValue(entry + '保留入口草稿\n')
  await expect(editor.getByRole('status')).toHaveText('2 个未保存')
  await tree.getByText(/^guide\.md/).click()
  await expect(field).toHaveValue('配套说明\n')
  await editor.getByRole('button', { name: '保存文件' }).click()
  await expect(editor.getByRole('status')).toHaveText('1 个未保存')
  await editor.getByRole('button', { name: '删除条目' }).click()
  await page.getByRole('dialog').filter({ hasText: '删除「references/guide.md」？' }).getByRole('button', { name: /删\s*除/ }).click()
  await expect(tree.getByText('guide.md')).toHaveCount(0)
  await expect(field).toHaveValue(entry + '保留入口草稿\n')
  await editor.getByRole('button', { name: 'Close' }).click()
  await page.getByRole('dialog').filter({ hasText: '放弃未保存的修改？' }).getByRole('button', { name: '放弃修改' }).click()
  await expect(editor).toBeHidden()
  await page.getByRole('button', { name: '编辑技能 release-guide' }).click()
  await expect(field).toHaveValue(entry)
  expect(await page.evaluate(() => window.__e2eCalls.filter(call =>
    ['CreateSkillPackage', 'CreateSkillEntry', 'SaveSkillFile', 'DeleteSkillEntry'].includes(call.method))))
    .toEqual([
      { method: 'CreateSkillPackage', args: ['', 'global', 'release-pack', entry] },
      { method: 'CreateSkillEntry', args: ['', 'global', 'release-pack', 'references', true] },
      { method: 'CreateSkillEntry', args: ['', 'global', 'release-pack', 'references/guide.md', false] },
      { method: 'SaveSkillFile', args: ['', 'global', 'release-pack', 'references/guide.md', '配套说明\n', 'asset-r1'] },
      { method: 'DeleteSkillEntry', args: ['', 'global', 'release-pack', 'references/guide.md'] },
    ])
})

test('project skill editor fits a phone and retains a draft after a failed save', async ({ page }, info) => {
  await openApp(page, 'web')
  await page.evaluate(() => {
    const api = window.__e2eHandlers
    const base = api.SkillStatus
    api.SkillStatus = async dir => {
      const status = await base(dir) as SkillStatus
      if (!dir) return status
      status.projectDir = `${dir}/.lathe/skills`
      status.skills!.push({ ...status.skills![0], name: 'local-skill', directory: 'imported-pack', scope: 'project',
        path: `${status.projectDir}/imported-pack/SKILL.md` })
      return status
    }
    api.ListSkillFiles = async () => [{ path: 'SKILL.md', kind: 'text' }, { path: 'guide.md', kind: 'text' }]
    api.ReadSkillFile = async (_, _scope, _dir, path) => ({ content: `# ${path}\n`, revision: 'r1' })
    let fail = true
    api.SaveSkillFile = async () => {
      if (fail) {
        fail = false
        throw new Error('文件已被外部修改')
      }
      return 'r2'
    }
  })
  await page.getByRole('button', { name: '这个项目的技能包' }).click()
  await page.setViewportSize({ width: 320, height: 720 })
  await page.getByRole('button', { name: '编辑技能 local-skill' }).click()
  const editor = page.getByRole('dialog', { name: '编辑技能目录「imported-pack」' })
  const tree = editor.getByRole('complementary', { name: '技能文件列表' })
  const field = editor.getByRole('textbox', { name: '文件内容' })
  await tree.getByText('guide.md').click()
  await expect(tree).toBeHidden()
  await expect(field).toHaveValue('# guide.md\n')
  const chooseFile = editor.getByRole('button', { name: '选择文件' })
  await chooseFile.click()
  await expect(tree).toBeVisible()
  await expect(editor.locator('.skill-editor-tree-toggle')).toHaveAttribute('aria-expanded', 'true')
  await editor.screenshot({ path: info.outputPath('mobile-files.png'), animations: 'disabled' })
  await editor.getByRole('button', { name: '收起文件列表' }).click()
  await expect(tree).toBeHidden()
  await expect(chooseFile).toHaveAttribute('aria-expanded', 'false')
  await field.fill('# 编辑后的说明\n')
  await expect(editor.locator('.skill-editor-selection code')).toHaveText('guide.md')
  await expect(editor.getByRole('status')).toHaveText('1 个未保存')
  await editor.screenshot({ path: info.outputPath('mobile-draft.png'), animations: 'disabled' })
  const save = editor.getByRole('button', { name: '保存文件' })
  await save.click()
  await expect(page.getByText(/保存技能文件失败/)).toBeVisible()
  await expect(field).toHaveValue('# 编辑后的说明\n')
  const bounds = await editor.evaluate(modal => {
    const field = modal.querySelector('.skill-editor-content textarea')!.getBoundingClientRect()
    const title = modal.querySelector<HTMLElement>('.skill-editor-modal-title-text')!
    const save = modal.querySelector('.skill-editor-save')!.getBoundingClientRect()
    const fileToggle = modal.querySelector('.skill-editor-tree-toggle')!.getBoundingClientRect()
    return {
      left: modal.getBoundingClientRect().left, right: modal.getBoundingClientRect().right,
      fieldWidth: field.width, fieldHeight: field.height, saveHeight: save.height, fileToggleHeight: fileToggle.height,
      overflow: Array.from(modal.querySelectorAll('.skill-editor, .skill-editor-toolbar, .skill-editor-layout, .skill-editor-content'))
        .map(el => el.scrollWidth - el.clientWidth),
      titleSingleLine: title.scrollHeight <= title.clientHeight + 1,
    }
  })
  expect(bounds.left).toBeGreaterThanOrEqual(0)
  expect(bounds.right).toBeLessThanOrEqual(320)
  expect(bounds.fieldWidth).toBeGreaterThan(220)
  expect(bounds.fieldHeight).toBeGreaterThan(180)
  expect(bounds.saveHeight).toBeGreaterThanOrEqual(32)
  expect(bounds.fileToggleHeight).toBeGreaterThanOrEqual(32)
  expect(bounds.titleSingleLine).toBe(true)
  expect(Math.max(...bounds.overflow)).toBeLessThanOrEqual(1)
  await save.click()
  await expect(save).toBeDisabled()
  await expect(editor.getByRole('status')).toBeEmpty()
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveSkillFile').map(c => c.args)))
    .toEqual(Array(2).fill(['/workspace/e2e', 'project', 'imported-pack', 'guide.md', '# 编辑后的说明\n', 'r1']))
})
