import { expect, test } from '@playwright/test'

const onePixelPng = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jLZsAAAAASUVORK5CYII='

function silentWavDataURL() {
  const sampleRate = 8000
  const samples = 800
  const buffer = Buffer.alloc(44 + samples)
  buffer.write('RIFF', 0)
  buffer.writeUInt32LE(buffer.length - 8, 4)
  buffer.write('WAVEfmt ', 8)
  buffer.writeUInt32LE(16, 16)
  buffer.writeUInt16LE(1, 20)
  buffer.writeUInt16LE(1, 22)
  buffer.writeUInt32LE(sampleRate, 24)
  buffer.writeUInt32LE(sampleRate, 28)
  buffer.writeUInt16LE(1, 32)
  buffer.writeUInt16LE(8, 34)
  buffer.write('data', 36)
  buffer.writeUInt32LE(samples, 40)
  buffer.fill(128, 44)
  return `data:audio/wav;base64,${buffer.toString('base64')}`
}

const networkRequests = new WeakMap<object, string[]>()

test.beforeEach(async ({ page }) => {
  const requests: string[] = []
  networkRequests.set(page, requests)
  page.on('request', (request) => {
    if (request.url().startsWith('https://media.test/')) requests.push(request.url())
  })
  await page.route('**/api/media/*', route => route.fulfill({
    contentType: 'audio/wav', body: Buffer.from(silentWavDataURL().split(',')[1], 'base64'),
  }))
  await page.addInitScript(() => {
    const requests: string[] = []
    Object.defineProperty(window, '__mediaReadRequests', { value: requests, configurable: true })
    Object.defineProperty(window, 'go', {
      configurable: true,
      value: {
        main: {
          App: {
            OpenMediaPreview: async ({ path }: { path: string }) => {
              requests.push(path)
              return {
                path,
                streamUrl: `/api/media/${path}`,
                mimeType: path.toLowerCase().endsWith('.mp4') ? 'video/mp4' : 'audio/wav',
                size: 844,
              }
            },
          },
        },
      },
    })
  })

  await page.route('https://media.test/**', async (route) => {
    const url = route.request().url()
    const isVideo = url.endsWith('.mp4')
    if (url.endsWith('.png')) {
      await route.fulfill({
        status: 200,
        contentType: 'image/png',
        body: Buffer.from(onePixelPng.split(',')[1], 'base64'),
      })
      return
    }
    await route.fulfill({
      status: 200,
      contentType: isVideo ? 'video/mp4' : 'audio/wav',
      body: isVideo ? Buffer.from([0, 0, 0, 16, 102, 116, 121, 112]) : Buffer.from(silentWavDataURL().split(',')[1], 'base64'),
    })
  })
  await page.goto('/e2e/media.html')
  await expect(page.getByTestId('media-e2e-ready')).toBeAttached()
})

test('inline image hover mask exactly covers the rendered image frame', async ({ page }) => {
  const image = page.locator('.md-media-image')
  await expect(image).toBeVisible()
  const imageBounds = await image.boundingBox()
  if (!imageBounds) throw new Error('inline image has no rendered bounds')
  await page.mouse.move(imageBounds.x + imageBounds.width / 2, imageBounds.y + imageBounds.height / 2)
  const mask = page.locator('.md-media-image-frame .ant-image-mask')
  await expect.poll(() => mask.evaluate((element) => Number(getComputedStyle(element).opacity))).toBeGreaterThan(0)
  const geometry = await page.evaluate(() => {
    const image = document.querySelector('.md-media-image')!
    const frame = image.closest('.md-media-image-frame')!
    const antImage = image.parentElement!
    const mask = antImage.querySelector('.ant-image-mask')!
    const rect = (element: Element) => {
      const { x, y, width, height, right, bottom } = element.getBoundingClientRect()
      return { x, y, width, height, right, bottom }
    }
    return { image: rect(image), frame: rect(frame), antImage: rect(antImage), mask: rect(mask) }
  })
  const { image: imageRect, frame, antImage, mask: maskRect } = geometry
  for (const edge of ['x', 'y', 'right', 'bottom'] as const) {
    expect(Math.abs(maskRect[edge] - antImage[edge]), `mask/Image wrapper ${edge}`).toBeLessThanOrEqual(1)
    expect(Math.abs(imageRect[edge] - antImage[edge]), `image/Image wrapper ${edge}`).toBeLessThanOrEqual(1)
    expect(Math.abs(antImage[edge] - frame[edge]), `Image wrapper/frame ${edge}`).toBeLessThanOrEqual(1)
  }
})

test('HTML audio and video retain network URLs and request them', async ({ page }) => {
  const directAudio = page.locator('audio[src="https://media.test/network.mp3"]')
  const sourceAudio = page.locator('audio').filter({ has: page.locator('source[src="https://media.test/source.wav"]') })
  const directVideo = page.locator('video[src="https://media.test/network.mp4"]')
  await expect(directAudio).toHaveAttribute('preload', 'auto')
  await expect(sourceAudio.locator('source')).toHaveAttribute('src', 'https://media.test/source.wav')
  await expect(directVideo).toHaveAttribute('width', '320')
  await expect(directVideo).toHaveAttribute('height', '180')
  await page.evaluate(() => document.querySelectorAll('audio,video').forEach((element) => element.load()))
  await expect.poll(() => networkRequests.get(page) ?? []).toEqual(expect.arrayContaining([
    'https://media.test/network.mp3',
    'https://media.test/source.wav',
    'https://media.test/network.mp4',
  ]))
})

test('local HTML audio/video are read through the session workspace API', async ({ page }) => {
  const audio = page.locator('audio.preview-audio')
  const video = page.locator('video.preview-video')
  await expect(audio.locator('source')).toHaveAttribute('src', '/api/media/local.wav')
  await expect(video).toHaveAttribute('width', '320')
  await expect(video).toHaveAttribute('height', '180')
  await expect(video.locator('source')).toHaveAttribute('src', '/api/media/local.mp4')
  await expect.poll(() => page.evaluate(() => (window as unknown as { __mediaReadRequests: string[] }).__mediaReadRequests)).toEqual(
    expect.arrayContaining(['local.wav', 'local.mp4']),
  )
})
