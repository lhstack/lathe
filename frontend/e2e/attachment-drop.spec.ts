import { expect, test, type Page } from '@playwright/test'

const png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII='
const dataUrl = `data:image/png;base64,${png}`
const file = { name: '截图.png', mimeType: 'image/png', buffer: Buffer.from(png, 'base64') }

async function open(page: Page, query: string) {
  await page.setViewportSize({ width: 1360, height: 960 })
  await page.goto(`/e2e/app.html?fourTurns=1&${query}`)
  await expect(page.locator('.chat-turn-label')).toContainText('/ 4 轮')
  const input = page.locator('.composer textarea')
  await input.fill('保留这段正文')
  return input
}

for (const transport of ['web', 'wails']) {
  test(`${transport}: dragging generated, attached and Markdown images sends bytes without inserting URLs`, async ({ page }) => {
    const input = await open(page, `generatedFixture=1&transport=${transport}`)
    const generated = page.locator('.gen-output img')
    const generatedUrl = await generated.getAttribute('src')
    // 真实鼠标拖动，覆盖预览遮罩；拖放数据中不能再携带长地址或 HTML 副本。
    await page.evaluate(() => {
      window.addEventListener('dragstart', event => {
        const data = event.dataTransfer!
        document.body.dataset.dragTypes = data.types.join(',')
        document.body.dataset.dragSize = String(data.types.reduce((n, type) => n + data.getData(type).length, 0))
      })
    })
    await generated.dragTo(input)
    const drafts = page.locator('.composer-draft img')
    await expect(drafts).toHaveCount(1)
    await expect(page.locator('body')).toHaveAttribute('data-drag-types', 'application/x-lathe-image')
    expect(Number(await page.locator('body').getAttribute('data-drag-size'))).toBeLessThan(64)
    await page.evaluate(url => {
      const sessionId = 'e2e-session'
      window.__e2eHandlers.ReadAttachment = async () => url
      window.__e2eHandlers.ReadWorkspaceBinary = async () => ({ dataUrl: url, truncated: false })
      window.__e2eEmit('agent:user', { sessionId, seq: 21, messageId: 'photo', content: '原图',
        attachments: [{ id: 'img', name: '原图.png', path: 'attachments/p.png', mimeType: 'image/png', bytes: 68 }] })
      window.__e2eEmit('agent:done', { sessionId, seq: 22, userSeq: 21, messageId: 'reply', content: '![示例](图集/结果.png)' })
    }, dataUrl)
    await page.locator('.msg-attachments .ant-image').dragTo(input)
    await expect(drafts).toHaveCount(2)
    await page.locator('.md-media-image-frame').dragTo(input)
    await expect(drafts).toHaveCount(3)
    await expect(input).toHaveValue('保留这段正文')
    const files = [
      { name: '01234567-aaaa-bbbb-cccc-0123456789ab-01.png', mimeType: 'image/png', base64Data: generatedUrl },
      { name: '原图.png', mimeType: 'image/png', base64Data: dataUrl },
      { name: '结果.png', mimeType: 'image/png', base64Data: dataUrl },
    ]
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'SaveComposerDraft').at(-1)?.args[1]))
      .toMatchObject({ text: '保留这段正文', files })
    await input.press('Enter')
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SendTrackedMessage')?.args))
      .toEqual(['e2e-session', '保留这段正文', '', expect.any(String), files])
  })

  test(`${transport}: dropped system files take precedence over paths and HTML in both editors`, async ({ page }) => {
    const input = await open(page, `queueSmoke&transport=${transport}`)
    const drop = {
      files: [file, { name: '说明.txt', mimeType: 'text/plain', buffer: Buffer.from('ok') }],
      data: { 'text/plain': '/tmp/截图.png', 'text/uri-list': 'file:///tmp/截图.png', 'text/html': `<img src="${dataUrl}">` },
    }
    const files = [
      { name: file.name, mimeType: file.mimeType, base64Data: dataUrl },
      { name: '说明.txt', mimeType: 'text/plain', base64Data: 'data:text/plain;base64,b2s=' },
    ]
    await input.drop(drop)
    await expect(page.locator('.composer-draft')).toHaveCount(2)
    await expect(page.locator('.composer-draft img')).toHaveAttribute('alt', file.name)
    await expect(input).toHaveValue('保留这段正文')
    await input.press('Enter')
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'SendTrackedMessage')?.args))
      .toEqual(['e2e-session', '保留这段正文', '', expect.any(String), files])
    await page.evaluate(() => window.__seedQueue([{ localId: 'edit', content: '待修改' }]))
    await page.locator('.queue-head').click()
    await page.locator('.queue-edit').click()
    const editor = page.locator('.queued-editor textarea')
    await expect(editor).toHaveValue('待修改')
    await editor.drop(drop)
    await expect(page.locator('.queued-editor .composer-draft')).toHaveCount(2)
    await page.getByRole('dialog').locator('.ant-btn-primary').click()
    await expect.poll(() => page.evaluate(() => window.__e2eCalls.find(c => c.method === 'EditQueuedMessage')?.args))
      .toEqual(['e2e-session', 'edit', '待修改', files])
  })
}

test('drop retains native plain text editing but never inserts image data or reads an untrusted path', async ({ page }) => {
  const input = await open(page, 'transport=wails')
  const prevented = await input.evaluate((el, url) => ['普通文本', 'https://example.invalid', 'file:///tmp/a.png', url].map(value => {
    const dataTransfer = new DataTransfer()
    dataTransfer.setData('text/plain', value)
    return !el.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer }))
  }), dataUrl)
  expect(prevented).toEqual([false, false, true, true])
  await expect(input).toHaveValue('保留这段正文')
  await expect(page.locator('.composer-draft img')).toHaveAttribute('src', dataUrl)
  await input.drop({ files: { ...file, buffer: Buffer.alloc(0) } })
  await expect(page.locator('.ant-message-warning').filter({ hasText: '文件内容为空' })).toBeVisible()
  await expect(page.locator('.composer-draft')).toHaveCount(1)
  await input.drop({ data: { 'text/uri-list': dataUrl } })
  await input.drop({ data: { 'text/html': `<img src="${dataUrl}">` } })
  await input.drop({ data: { 'text/html': '<img src="file:///tmp/other.png">' } })
  await expect(page.locator('.composer-draft')).toHaveCount(3)
  await expect(input).toHaveValue('保留这段正文')
  expect(await page.evaluate(() => window.__e2eCalls.filter(c => /^(ReadWorkspace|ReadAttachment|ReadClipboard)/.test(c.method)))).toEqual([])
})

test('dropping a reference in the polish dialog does not attach it to the underlying composer', async ({ page }) => {
  const input = await open(page, 'transport=web&polish')
  await page.getByRole('button', { name: '润色', exact: true }).click()
  const dialog = page.locator('.polish-modal')
  const extra = dialog.getByRole('textbox')
  await expect(extra).toBeEditable()
  await extra.drop({ files: file })
  await expect(dialog.locator('.composer-draft img')).toHaveAttribute('alt', file.name)
  await expect(page.locator('.composer .composer-draft')).toHaveCount(0)
  await expect(input).toHaveValue('保留这段正文')
  await dialog.getByRole('button', { name: '重新生成' }).click()
  await expect.poll(() => page.evaluate(() => window.__e2eCalls.filter(c => c.method === 'PolishDraft').at(-1)?.args[1]))
    .toMatchObject({ files: [{ name: file.name, mimeType: file.mimeType, base64Data: dataUrl }] })
})
