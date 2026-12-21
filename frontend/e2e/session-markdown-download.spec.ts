import { expect, test } from '@playwright/test'

const filename = '会话摘要.md'
const markdown = '# 会话摘要\n\n## 用户\n\n你好\n'

for (const transport of ['wails', 'web'] as const) {
  test(`chat header exports Markdown through shared downloads (${transport})`, async ({ page }) => {
    const errors: string[] = []
    page.on('pageerror', (err) => errors.push(err.message))
    await page.setViewportSize({ width: 1280, height: 840 })
    await page.goto(`/e2e/app.html?fourTurns=short&transport=${transport}`)
    await page.evaluate(({ filename, data }) => {
      const api = window.__e2eHandlers
      api.DownloadSessionMarkdown = async () => ({ name: filename, mimeType: 'text/markdown;charset=utf-8', data })
      api.SaveSessionMarkdownDownload = async (_id, directory) => `${directory}/${filename}`
      api.BrowseDirectories = async (path) => ({
        path: path || '/home/test', parent: '/', dirs: [{ name: 'Downloads', path: '/home/test/Downloads' }],
      })
    }, { filename, data: Buffer.from(markdown).toString('base64') })

    const button = page.getByRole('button', { name: '导出为 Markdown', exact: true })
    const picker = page.getByRole('dialog', { name: '选择下载目录' })
    const calls = () => page.evaluate(() => window.__e2eCalls.filter((c) => /SessionMarkdown/.test(c.method)))
    if (transport === 'wails') {
      await button.click()
      await expect(picker).toBeVisible()
      await picker.getByRole('button', { name: /取\s*消/ }).click()
      expect(await calls()).toEqual([])
      await button.click()
      await picker.getByRole('button', { name: /Downloads$/ }).click()
      await picker.getByRole('button', { name: '保存到此目录' }).click()
      await expect(picker).toBeHidden()
      await expect(page.getByText(`已保存到：/home/test/Downloads/${filename}`)).toBeVisible()
      expect(await calls()).toEqual([{ method: 'SaveSessionMarkdownDownload', args: ['e2e-session', '/home/test/Downloads'] }])
    } else {
      const [download] = await Promise.all([page.waitForEvent('download'), button.click()])
      expect(download.suggestedFilename()).toBe(filename)
      const chunks: Buffer[] = []
      for await (const chunk of await download.createReadStream()) chunks.push(Buffer.from(chunk))
      expect(Buffer.concat(chunks).toString('utf8')).toBe(markdown)
      await expect(picker).toHaveCount(0)
      expect(await calls()).toEqual([{ method: 'DownloadSessionMarkdown', args: ['e2e-session'] }])
    }
    expect(errors).toEqual([])
  })
}
