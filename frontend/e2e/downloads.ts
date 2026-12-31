import { expect, type Page } from '@playwright/test'

// Only the ticket is fetched by the SPA. The second request must come from an
// actual browser download, not an RPC, blob: or data: URL.
export async function serveWebDownloads(page: Page, files: Record<string, { name: string; body: string } | { error: string }>) {
  await page.route('**/api/download', async route => {
    const req = route.request()
    expect(req.method()).toBe('POST')
    expect(req.headers().authorization).toMatch(/^Bearer .+/)
    const file = files[req.postDataJSON().scope]
    if (!file || 'error' in file) return route.fulfill({ status: 400, body: file?.error || 'unexpected scope' })
    const response = await route.fetch({ postData: file })
    await route.fulfill({ response })
  })
}
