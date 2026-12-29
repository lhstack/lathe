import { readFile } from 'node:fs/promises'
import { join } from 'node:path'
import { modelFiles, revision } from '../src/control/whisperModel'
import { enhanceSpeech } from '../src/control/speechEnhancement'
import { expect, test, type Page } from '@playwright/test'
import { chooseControlModel } from './control-picker'

const toggle = (page: Page, name: string) => page.getByRole('switch', { name, exact: true })
const button = (page: Page, name: string) => page.getByRole('button', { name, exact: true })
const input = (page: Page) => page.getByLabel('主控输入')
const speech = (page: Page) => page.evaluate(() => (window as any).voiceTest.spoken)
const nav = (page: Page, name: string) => page.locator('nav.rail').getByRole('button', { name, exact: true })

async function start(page: Page, transport = 'wails', params = '') {
  await page.addInitScript(() => {
    const w = window as any
    const state = w.voiceTest = { spoken: [] as string[], mode: 'ok', hold: false, aborts: 0, cancels: 0, starts: 0, recorders: 0, releases: 0, requests: [] as any[] }
    class Recognition {
      private local = false
      get processLocally() { return this.local }
      set processLocally(v: boolean) { this.local = v }
      static async available(opts: any) { return opts.processLocally && state.mode !== 'offline' ? 'available' : 'unavailable' }
      start() {
        state.starts++
        if (!this.local) throw new Error('remote recognizer used')
        if (state.mode === 'deny') { (this as any).onerror({ error: 'not-allowed' }); return }
        ;(this as any).onstart()
      }
      abort() { state.aborts++ }
      stop() { (this as any).onresult({ results: [[{ transcript: '语音草稿' }]] }) }
    }
    Object.defineProperty(window, 'SpeechRecognition', { value: Recognition, configurable: true })
    Object.defineProperty(window, 'webkitSpeechRecognition', { value: undefined, configurable: true })
    Object.defineProperty(window, 'SpeechSynthesisUtterance', { value: class { constructor(public text: string) {} } })
    Object.defineProperty(window, 'speechSynthesis', { value: {
      getVoices: () => [{ lang: 'zh-CN', localService: false }, { lang: 'zh-CN', localService: true }],
      speak: (item: any) => {
        w.currentSpeech = item
        state.spoken.push(item.voice.localService ? item.text : 'REMOTE')
        if (!state.hold) queueMicrotask(() => item.onend())
      },
      cancel: () => { state.cancels++ },
    } })
    Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: { getUserMedia: async (constraints: MediaStreamConstraints) => {
      state.requests.push(constraints)
      state.starts++
      if (state.mode.startsWith('device:')) throw new DOMException('device', state.mode.slice(7))
      if (state.mode === 'native') {
        const context = new AudioContext()
        const destination = context.createMediaStreamDestination()
        w.syntheticOutput = destination
        const silence = context.createConstantSource()
        silence.offset.value = 0
        silence.connect(destination)
        silence.start()
        const tone = context.createOscillator(), volume = context.createGain()
        tone.frequency.value = 200
        volume.gain.value = 0
        tone.connect(volume).connect(destination)
        tone.start()
        w.setVoice = (level: number) => {
          const now = context.currentTime
          volume.gain.cancelScheduledValues(now)
          for (let i = 0; i < (level ? 500 : 1); i++) volume.gain.setValueAtTime(level * (i % 2 ? 0.38 : 1), now + i * 0.04)
        }
        w.steady = volume.gain
        await context.resume()
        w.silentContext = context
        w.synthetic = silence
        w.silentTrack = destination.stream.getAudioTracks()[0]
        return destination.stream
      }
      if (state.mode === 'waiting') await new Promise<void>(resolve => { w.resumeMic = resolve })
      const track = w.track = Object.assign(new EventTarget(), { kind: 'audio', readyState: 'live', stop() { this.readyState = 'ended'; state.releases++ } })
      return { getTracks: () => [track], getAudioTracks: () => [track] }
    } } })
    // 8 kHz 静音，经真实浏览器解码和重采样后应为 16 kHz WAV。
    const silence = new ArrayBuffer(16044)
    const bytes = new Uint8Array(silence)
    const header = new DataView(silence)
    bytes.set(new TextEncoder().encode('RIFF....WAVEfmt '))
    header.setUint32(4, silence.byteLength - 8, true)
    header.setUint32(16, 16, true)
    header.setUint16(20, 1, true)
    header.setUint16(22, 1, true)
    header.setUint32(24, 8000, true)
    header.setUint32(28, 16000, true)
    header.setUint16(32, 2, true)
    header.setUint16(34, 16, true)
    bytes.set(new TextEncoder().encode('data'), 36)
    header.setUint32(40, silence.byteLength - 44, true)
    // Web 测试页会替换 fetch 模拟 RPC。试听只读本页创建的本地 WAV，不能把 404 文本当音频。
    const readBlob = window.fetch.bind(window)
    w.readAudition = async (url: string) => {
      if (!url.startsWith('blob:')) throw new Error('试听地址不是本地 Blob')
      const response = await readBlob(url)
      if (!response.ok || response.headers.get('content-type') !== 'audio/wav') throw new Error('无法读取试听 WAV')
      return new Uint8Array(await response.arrayBuffer())
    }
    const revoke = URL.revokeObjectURL.bind(URL)
    w.revoked = []
    URL.revokeObjectURL = url => { w.revoked.push(url); revoke(url) }
    if (new URLSearchParams(location.search).has('nativeRecorder')) {
      state.mode = 'native'
      const start = MediaRecorder.prototype.start
      MediaRecorder.prototype.start = function (interval) {
        this.addEventListener('dataavailable', e => { if (e.data.size) w.codec = e.data.type })
        start.call(this, interval)
      }
      return
    }
    Object.defineProperty(window, 'MediaRecorder', { value: class {
      constructor() {
        state.recorders++
        if (state.mode === 'unsupported') throw new DOMException('codec', 'NotSupportedError')
      }
      state = 'inactive'
      mimeType = 'audio/wav'
      start() {
        if (state.mode === 'startError') throw new DOMException('start', 'InvalidStateError')
        this.state = 'recording'
      }
      stop() {
        this.state = 'inactive'
        const source = state.mode === 'broken' ? 'fake-audio' : state.mode === 'large' ? new ArrayBuffer(8 * 1024 * 1024 + 1) : w.sample || silence
        ;(this as any).ondataavailable({ data: new Blob([source], { type: this.mimeType }) })
        ;(this as any).onstop()
      }
    } })
  })
  await page.goto(`/e2e/app.html?home&switchSessions&transport=${transport}&${params}`)
  if (transport === 'wails') await page.evaluate(() => {
    const w = window as any, api = w.__e2eHandlers
    const clips = w.windowsClips = [] as { lang: string; rate: number; released: boolean }[]
    // Windows 只在本地桥接完整的 PCM16 WAV。禁用浏览器识别以防意外绕过接口。
    Object.defineProperty(window, 'SpeechRecognition', { configurable: true, value: undefined })
    api.ControlVoiceInfo = async () => ({ native: true, wavInput: true, onDevice: true })
    api.StartControlWAVDictation = async (lang: string, encoded: string) => {
      const data = Uint8Array.from(atob(encoded), c => c.charCodeAt(0))
      const view = new DataView(data.buffer)
      if (String.fromCharCode(...data.slice(0, 4)) !== 'RIFF' || view.getUint16(20, true) !== 1 ||
          view.getUint16(22, true) !== 1 || view.getUint16(34, true) !== 16 ||
          data.length <= 44 || view.getUint32(40, true) !== data.length - 44) throw new Error('invalid WAV')
      clips.push({ lang, rate: view.getUint32(24, true), released: (w.track ?? w.silentTrack).readyState === 'ended' })
      return { id: clips.length, phase: 'transcribing' }
    }
    api.PollControlVoice = async (id: number) => ({ id, phase: 'finished', text: '语音草稿' })
    api.CancelControlVoice = async () => {}
  })
  await expect(input(page)).toBeVisible()
  await expect(toggle(page, '语音对话')).not.toBeChecked()
  await expect(toggle(page, '完成播报')).not.toBeChecked()
}

for (const transport of ['wails', 'web']) {
  test(`${transport} 设备端听写需校对，语音可打断，关闭后文字可用`, async ({ page }) => {
    await start(page, transport)
    await toggle(page, '语音对话').click()
    await button(page, '开始语音输入').click()
    await expect(page.locator('.cc-orbit')).toContainText('聆听中')
    await button(page, '结束识别').click()
    await expect(input(page)).toHaveValue('语音草稿')
    expect(await page.evaluate(() => (window as any).__e2eCalls.some((c: any) => c.method === 'ControlChat'))).toBe(false)
    await page.evaluate(() => { (window as any).voiceTest.hold = true })
    await input(page).fill('已校对')
    await button(page, '发送主控消息').click()
    await expect.poll(() => speech(page)).toEqual(['主控回答：已校对'])
    await button(page, '停止播报').click()
    expect(await page.evaluate(() => (window as any).voiceTest.cancels)).toBe(1)
    await page.evaluate(() => { (window as any).voiceTest.hold = false })
    await input(page).fill('密钥 sk-PRIVATE')
    await input(page).press('Enter')
    await expect.poll(() => speech(page)).toEqual(['主控回答：已校对', '主控已回复，请在屏幕上查看。'])
    await toggle(page, '语音对话').click()
    await input(page).fill('纯文字')
    await input(page).press('Enter')
    await expect(page.getByRole('log')).toContainText('主控回答：纯文字')
    expect(await speech(page)).toHaveLength(2)
  })

  test(`${transport} 非当前会话跨页完成、失败和主动停止各播一次，任务、续跑和排队交接静音`, async ({ page }) => {
    await start(page, transport)
    await toggle(page, '完成播报').click()
    await nav(page, '设置').click()
    await page.evaluate(() => {
      const emit = (window as any).__e2eEmit
      const sessionId = 'second-session'
      const done = { sessionId, userSeq: 1, queueRevision: 2, messageId: 'm1', title: 'PRIVATE', content: 'PRIVATE' }
      const ignored = [{ more: true }, { more: true, stopped: true }, { more: true, error: 'PRIVATE' },
        { taskTurn: true }, { taskTurn: true, stopped: true }, { taskTurn: true, error: 'PRIVATE' }]
      ignored.forEach((patch, i) => emit('agent:done', { ...done, messageId: 'handoff-' + i, ...patch }))
      const states = [done, { sessionId, userSeq: 2, queueRevision: 3, stopped: true },
        { sessionId, userSeq: 3, queueRevision: 4, error: 'PRIVATE' },
        { ...done, messageId: 'm4', compactionError: 'PRIVATE' }]
      const task = { sessionId, id: 't1', originId: 'u1', revision: 3, status: 'success', command: 'PRIVATE', name: 'PRIVATE', output: 'PRIVATE', exitCode: 0 }
      for (let i = 0; i < 2; i++) {
        for (const state of states) emit('agent:done', state)
        emit('agent:command', task)
        emit('agent:subagent', task)
        emit('agent:task', { sessionId, task, seq: 8, messageId: 'result' })
      }
      emit('agent:command', { ...task, id: 't2', status: 'failed', exitCode: 1 })
      emit('agent:subagent', { ...task, id: 't3', status: 'stopped' })
      emit('agent:subagent', { ...task, id: 't4', removed: true })
      emit('agent:subagent', { ...task, id: 't5', messageId: 'old-message' })
    })
    await expect.poll(() => speech(page)).toEqual(['会话回复完成', '会话已停止', '会话处理失败', '会话处理失败'])
    await page.reload()
    await expect(toggle(page, '完成播报')).toBeChecked()
    await expect(toggle(page, '语音对话')).not.toBeChecked()
    await page.evaluate(() => {
      const emit = (window as any).__e2eEmit
      emit('agent:done', { sessionId: 'second-session', userSeq: 1, queueRevision: 2, messageId: 'm1' })
      emit('agent:done', { sessionId: 'second-session', userSeq: 2, queueRevision: 3, stopped: true })
      emit('agent:done', { sessionId: 'second-session', userSeq: 3, queueRevision: 4, error: 'PRIVATE' })
      emit('agent:command', { sessionId: 'second-session', id: 't1', status: 'success', exitCode: 0 })
      emit('agent:command', { sessionId: 'e2e-session', id: 't1', status: 'success', exitCode: 0 })
      emit('agent:subagent', { sessionId: 'e2e-session', id: 'sub-2', status: 'success' })
    })
    await expect(page.locator('.cc-right')).toContainText('后台命令任务已完成')
    await expect(page.locator('.cc-right')).toContainText('子代理任务已完成')
    expect(await speech(page)).toEqual([])
    await toggle(page, '完成播报').click()
    await page.evaluate(() => (window as any).__e2eEmit('agent:done', { sessionId: 'e2e-session', userSeq: 6, queueRevision: 7, stopped: true }))
    await expect(page.locator('.cc-right')).toContainText('会话已停止')
    expect(await speech(page)).toEqual([])
  })
}

test('缺离线包、权限拒绝和旧识别实现绝不隐式上传', async ({ page }) => {
  await start(page, 'web')
  await toggle(page, '语音对话').click()
  await page.evaluate(() => { (window as any).voiceTest.mode = 'offline' })
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('alert')).toContainText('离线识别语言包')
  await expect(page.locator('.cc-orbit')).toContainText('麦克风可用 · 听写不可用')
  await expect(button(page, '配置本地 Whisper')).toBeVisible()
  await expect(button(page, '切换到音频直发')).toHaveCount(0)
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 1, releases: 1, recorders: 0, requests: [{ audio: true }] })
  await page.evaluate(() => { (window as any).voiceTest.mode = 'deny' })
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('alert')).toContainText('离线听写服务不可用')
  await expect(page.getByRole('alert')).not.toContainText('浏览器站点权限')
  await page.evaluate(() => { Object.defineProperty(window, 'SpeechRecognition', { value: class { start() { (window as any).voiceTest.starts++ } } }) })
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('alert')).toContainText('不支持设备端')
  // 三次设备请求，只启动过一次支持本机模式的听写器。旧识别器绝不能启动。
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 4, releases: 3, recorders: 0, requests: Array(3).fill({ audio: true }) })
  expect(await sent(page)).toEqual([])
  expect(await micRequests(page)).toEqual([])
  expect(await voiceCalls(page)).toEqual([])
  await input(page).fill('打开设置')
  await input(page).press('Enter')
  await expect(nav(page, '设置')).toHaveAttribute('aria-current', 'page')
})

const micRequests = (page: Page) => page.evaluate(() => (window as any).__e2eCalls
  .filter((c: any) => ['ConfirmMicrophoneAccess', 'OpenMicrophoneSettings'].includes(c.method))
  .map((c: any) => [c.method, ...c.args]))

test('Web 单次听写只使用本次授权的音轨，停止后等待文字时已释放设备', async ({ page }) => {
  await start(page, 'web')
  await page.evaluate(() => {
    const w = window as any
    const proto = w.SpeechRecognition.prototype
    const begin = proto.start
    proto.start = function(track: MediaStreamTrack) {
      if (!track || track !== w.track || track.readyState !== 'live') throw new Error('wrong track')
      begin.call(this)
    }
    proto.stop = function() { w.finishSpeech = () => this.onresult({ results: [[{ transcript: '校对内容' }]] }) }
  })
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await button(page, '结束识别').click()
  await expect(page.locator('.cc-orbit')).toContainText('识别中')
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ requests: [{ audio: true }], releases: 1, recorders: 0 })
  await page.evaluate(() => (window as any).finishSpeech())
  await expect(input(page)).toHaveValue('校对内容')
  expect(await page.evaluate(() => (window as any).voiceTest.releases)).toBe(1)
  expect(await sent(page)).toEqual([])
  expect(await micRequests(page)).toEqual([])
})

test.describe('手机 Web 麦克风', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true })

  test('离线听写不可用时先请求设备，站点拒绝后能重试，直发必须手动切换', async ({ page }) => {
    await start(page, 'web', 'controlAudio')
    await page.evaluate(() => {
      Object.defineProperty(window, 'SpeechRecognition', { value: undefined })
      ;(window as any).voiceTest.mode = 'device:NotAllowedError'
    })
    await toggle(page, '语音对话').tap()
    await expect(page.locator('.cc-orbit')).toContainText('点击录音可检查麦克风')
    expect(await page.evaluate(() => (window as any).voiceTest.requests)).toEqual([])
    await button(page, '开始语音输入').tap()
    await expect(page.locator('.cc-orbit')).toContainText('麦克风权限受限')
    await expect(page.getByRole('alert')).toContainText('浏览器站点权限')
    await expect(button(page, '打开 Windows 麦克风设置')).toHaveCount(0)
    await expect(button(page, '切换到音频直发')).toHaveCount(0)
    await page.evaluate(() => { (window as any).voiceTest.mode = 'ok' })
    await button(page, '开启常驻麦克风').tap()
    await expect(page.locator('.cc-orbit')).toContainText('麦克风可用 · 听写不可用')
    await expect(page.getByRole('alert')).toContainText('未保存或上传')
    await expect(button(page, '配置本地 Whisper')).toBeVisible()
    await expect(page.locator('.cc-source')).toContainText('系统听写 · 本机')
    expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ requests: [{ audio: true }, { audio: true }], releases: 1, recorders: 0 })
    expect(await page.locator('.cc-core').evaluate(el => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(1)
    await button(page, '切换到音频直发').tap()
    await button(page, '开始语音输入').tap()
    await expect(button(page, '结束录音')).toBeEnabled()
    await button(page, '取消录音').tap()
    expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 3, releases: 2, recorders: 1 })
    expect(await sent(page)).toEqual([])
    expect(await micRequests(page)).toEqual([])
    expect(await voiceCalls(page)).toEqual([])
  })

  test('安全页面缺少录音接口时，提示更换浏览器而不是拒绝授权', async ({ page }) => {
    await start(page, 'web')
    await page.evaluate(() => Object.defineProperty(navigator, 'mediaDevices', { value: undefined }))
    await toggle(page, '语音对话').tap()
    await button(page, '开始语音输入').tap()
    await expect(page.locator('.cc-orbit')).toContainText('浏览器不支持录音')
    await expect(page.getByRole('alert')).toContainText('系统浏览器')
    expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
    expect(await micRequests(page)).toEqual([])
  })

  test('非安全连接优先提示 HTTPS，单次、常驻和直发都不申请设备', async ({ page }) => {
    await start(page, 'web', 'controlAudio')
    await page.evaluate(() => {
      Object.defineProperty(window, 'isSecureContext', { value: false })
      Object.defineProperty(window, 'SpeechRecognition', { value: undefined })
    })
    await toggle(page, '语音对话').tap()
    for (const source of ['系统听写', '音频直发']) {
      if (source === '音频直发') {
        await page.locator('.cc-source .ant-select').tap()
        await page.locator('.ant-select-item-option:visible').filter({ hasText: source }).tap()
      }
      await expect(page.locator('.cc-source')).toContainText(source)
      for (const action of ['开始语音输入', '开启常驻麦克风']) {
        await button(page, action).tap()
        await expect(page.locator('.cc-orbit')).toContainText('录音需要安全连接')
        await expect(page.getByRole('alert')).toContainText('HTTPS')
        await expect(page.getByRole('alert')).not.toContainText('离线听写')
      }
    }
    expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 0, requests: [], recorders: 0 })
    expect(await micRequests(page)).toEqual([])
  })

  test('取消单次、隐藏常驻后，迟到的授权只释放音轨，不重启听写', async ({ page }) => {
    await start(page, 'web')
    await page.evaluate(() => { (window as any).voiceTest.mode = 'waiting' })
    await toggle(page, '语音对话').tap()
    await button(page, '开始语音输入').tap()
    await page.waitForFunction(() => !!(window as any).resumeMic)
    await button(page, '取消识别').tap()
    await page.evaluate(() => { const w = window as any; w.resumeMic(); delete w.resumeMic })
    await expect.poll(() => page.evaluate(() => (window as any).voiceTest.releases)).toBe(1)
    await button(page, '开启常驻麦克风').tap()
    await page.waitForFunction(() => !!(window as any).resumeMic)
    await page.evaluate(() => {
      Object.defineProperty(document, 'hidden', { configurable: true, value: true })
      document.dispatchEvent(new Event('visibilitychange'))
      ;(window as any).resumeMic()
      Reflect.deleteProperty(document, 'hidden')
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await expect(page.getByRole('alert')).toContainText('页面已隐藏')
    await expect(button(page, '开启常驻麦克风')).toBeVisible()
    expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 2, releases: 2, recorders: 0 })
    expect(await sent(page)).toEqual([])
  })
})

test('Windows 无系统听写时先确认并验证麦克风，可明确切换到音频直发，绝不隐式上传', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.ControlVoiceInfo = async () => ({ native: true, wavInput: true, onDevice: false, issue: '未找到 zh-CN 的 Windows 桌面听写引擎' })
    w.__e2eHandlers.ConfirmMicrophoneAccess = async () => w.allow === true
  })
  await toggle(page, '语音对话').click()
  await expect(page.getByRole('alert')).toContainText('未找到 zh-CN')
  expect(await micRequests(page)).toEqual([])
  await button(page, '开始语音输入').click()
  await expect(page.locator('.cc-orbit')).toContainText('未授权使用麦克风')
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
  await page.evaluate(() => { (window as any).allow = true })
  await button(page, '开启常驻麦克风').click()
  await expect(page.locator('.cc-orbit')).toContainText('听写不可用')
  await expect(page.getByRole('alert')).toContainText('未找到 zh-CN')
  expect(await page.evaluate(() => (window as any).windowsClips)).toEqual([])
  await expect(button(page, '配置本地 Whisper')).toBeVisible()
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 1, releases: 1, recorders: 0 })
  await button(page, '切换到音频直发').click()
  await record(page)
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 2, releases: 2, recorders: 1 })
  expect(await micRequests(page)).toEqual([['ConfirmMicrophoneAccess'], ['ConfirmMicrophoneAccess']])
  await toggle(page, '语音对话').click()
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  await button(page, '取消录音').click()
  expect(await micRequests(page)).toHaveLength(3)
  expect(await sent(page)).toEqual([])
})

test('Windows 允许后系统仍拒绝：只在手动点击时打开隐私设置，再次点击重试设备', async ({ page }) => {
  await start(page)
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.ControlVoiceInfo = async () => ({ native: true, wavInput: true, onDevice: false, issue: '缺少语音包' })
    w.voiceTest.mode = 'device:NotAllowedError'
  })
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  await expect(page.locator('.cc-orbit')).toContainText('麦克风权限受限')
  await expect(page.getByRole('alert')).toContainText('允许桌面应用访问麦克风')
  expect(await micRequests(page)).toEqual([['ConfirmMicrophoneAccess']])
  await button(page, '打开 Windows 麦克风设置').click()
  expect(await micRequests(page)).toEqual([['ConfirmMicrophoneAccess'], ['OpenMicrophoneSettings']])
  await page.evaluate(() => { (window as any).voiceTest.mode = 'ok' })
  await button(page, '开始语音输入').click()
  await expect(page.locator('.cc-orbit')).toContainText('麦克风可用')
  await expect(button(page, '打开 Windows 麦克风设置')).toHaveCount(0)
  await expect(button(page, '切换到音频直发')).toHaveCount(0)
  await button(page, '配置本地 Whisper').click()
  await expect(page.getByRole('radio', { name: /^本地模型 · Whisper/ })).toBeChecked()
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 2, releases: 1, recorders: 0 })
  expect(await sent(page)).toEqual([])
})

test('Windows 确认框晚于托盘隐藏返回不启动录音；重开后离线听写沿用授权音轨', async ({ page }) => {
  await start(page)
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.ConfirmMicrophoneAccess = () => new Promise(resolve => { w.confirmMic = resolve })
  })
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  await page.waitForFunction(() => !!(window as any).confirmMic)
  await page.evaluate(() => {
    const w = window as any
    w.__e2eEmit('control:window-hidden', {})
    w.confirmMic(true)
    w.__e2eHandlers.ConfirmMicrophoneAccess = async () => true
  })
  await expect(page.getByRole('alert')).toContainText('页面已隐藏')
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
  await button(page, '开始语音输入').click()
  await button(page, '结束识别').click()
  await expect(input(page)).toHaveValue('语音草稿')
  expect(await page.evaluate(() => (window as any).voiceTest.releases)).toBe(1)
  expect(await page.evaluate(() => (window as any).windowsClips)).toEqual([{ lang: 'zh-CN', rate: 16000, released: true }])
  expect(await micRequests(page)).toEqual([['ConfirmMicrophoneAccess'], ['ConfirmMicrophoneAccess']])
  expect(await sent(page)).toEqual([])
})

test('Windows 英语选择传给原生引擎，取消录音不提交音频', async ({ page }) => {
  await start(page)
  await toggle(page, '语音对话').click()
  await button(page, '语音设置').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('Windows 离线听写')
  await dialog.locator('.ant-select').last().click()
  await page.locator('.ant-select-item-option:visible').filter({ hasText: 'English' }).click()
  await dialog.getByRole('button', { name: /^保\s*存$/ }).click()
  await button(page, '开始语音输入').click()
  await expect(button(page, '结束识别')).toBeEnabled()
  await button(page, '取消识别').click()
  expect(await page.evaluate(() => (window as any).windowsClips)).toEqual([])
  await button(page, '开始语音输入').click()
  await button(page, '结束识别').click()
  await expect(input(page)).toHaveValue('语音草稿')
  expect(await page.evaluate(() => (window as any).windowsClips)).toEqual([{ lang: 'en-US', rate: 16000, released: true }])
  expect(await sent(page)).toEqual([])
})

test('Windows 离线能力查询挂起不阻塞麦克风授权；取消后迟到的听写结果不能启动设备', async ({ page }) => {
  await start(page)
  await toggle(page, '语音对话').click()
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.ControlVoiceInfo = () => new Promise(resolve => { w.resolveAvailability = resolve })
  })
  await button(page, '开始语音输入').click()
  await page.waitForFunction(() => !!(window as any).resolveAvailability)
  expect(await micRequests(page)).toEqual([['ConfirmMicrophoneAccess']])
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 1, releases: 0 })
  await button(page, '取消识别').click()
  await page.evaluate(() => (window as any).resolveAvailability({ native: true, wavInput: true, onDevice: true }))
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 1, releases: 1, recorders: 0 })
  await button(page, '开始语音输入').click()
  await expect(page.locator('.cc-orbit')).toContainText('麦克风可用 · 听写不可用')
  await expect(page.getByRole('alert')).toContainText('未能及时确认')
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 2, releases: 2, recorders: 0 })
  expect(await sent(page)).toEqual([])
})

test('Windows 已取得音轨但听写服务拒绝时，提供替代输入，不误报设备权限或自动上传', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await page.evaluate(() => {
    ;(window as any).__e2eHandlers.PollControlVoice = async (id: number) => ({ id, phase: 'error', issue: 'Windows 本机听写失败' })
  })
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  await button(page, '结束识别').click()
  await expect(page.getByRole('alert')).toContainText('Windows 本机听写失败')
  await expect(button(page, '打开 Windows 麦克风设置')).toHaveCount(0)
  await expect(button(page, '配置本地 Whisper')).toBeVisible()
  await expect(page.locator('.cc-source')).toContainText('系统听写 · 本机')
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 1, releases: 1, recorders: 1 })
  expect(await micRequests(page)).toEqual([['ConfirmMicrophoneAccess']])
  expect(await sent(page)).toEqual([])
})

test('Windows 常驻听写使用同一音轨按停顿转写，第二段失败立即释放，不直发', async ({ page }) => {
  await start(page, 'wails', 'nativeRecorder')
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.PollControlVoice = async (id: number) => id === 1
      ? { id, phase: 'finished', text: '第一段' } : { id, phase: 'error', issue: 'Windows 本机听写失败' }
  })
  await toggle(page, '语音对话').click()
  await startLive(page)
  const phrase = async () => {
    await page.evaluate(() => (window as any).setVoice(0.2))
    await expect(page.getByRole('meter')).not.toHaveAttribute('aria-valuenow', '0')
    const end = await page.evaluate(() => (window as any).silentContext.currentTime + 0.5)
    await page.waitForFunction(time => (window as any).silentContext.currentTime > time, end)
    await page.evaluate(() => (window as any).setVoice(0))
  }
  await phrase()
  await expect(input(page)).toHaveValue('第一段')
  await expect(preview(page)).toHaveCount(0)
  await phrase()
  await expect(page.locator('.cc-orbit')).toContainText('麦克风可用 · 听写不可用')
  await expect(button(page, '配置本地 Whisper')).toBeVisible()
  await expect(button(page, '打开 Windows 麦克风设置')).toHaveCount(0)
  await expect(input(page)).toHaveValue('第一段')
  expect(await page.evaluate(() => {
    const w = window as any
    return [w.voiceTest.starts, w.silentTrack.readyState, w.windowsClips]
  })).toEqual([1, 'ended', Array(2).fill({ lang: 'zh-CN', rate: 16000, released: false })])
  expect(await micRequests(page)).toEqual([['ConfirmMicrophoneAccess']])
  expect(await sent(page)).toEqual([])
  await page.evaluate(() => (window as any).silentContext.close())
})

test('Windows 单次识别取消：迟到的任务编号仍取消，迟到文字不能写回', async ({ page }) => {
  await start(page)
  await page.evaluate(() => {
    const w = window as any, api = w.__e2eHandlers
    const start = api.StartControlWAVDictation
    api.StartControlWAVDictation = async (...args: any[]) => {
      const task = await start(...args)
      if (task.id === 1) await new Promise(resolve => { w.acceptTask = resolve })
      return task
    }
    api.PollControlVoice = (id: number) => new Promise(resolve => {
      w.lateSpeech = () => resolve({ id, phase: 'finished', text: '迟到文字' })
    })
  })
  await toggle(page, '语音对话').click()
  await input(page).fill('保留草稿')
  for (const [id, release] of [[1, 'acceptTask'], [2, 'lateSpeech']] as const) {
    await button(page, '开始语音输入').click()
    await button(page, '结束识别').click()
    await page.waitForFunction(key => !!(window as any)[key], release)
    await button(page, '取消识别').click()
    await page.evaluate(key => (window as any)[key](), release)
    await expect.poll(() => voiceCalls(page)).toContainEqual(['CancelControlVoice', id])
    await expect(input(page)).toHaveValue('保留草稿')
  }
  expect(await sent(page)).toEqual([])
})

test('自定义识别只在明确提交后上传，不记录音频或令牌，离开页面释放麦克风', async ({ page }) => {
  await start(page)
  const requests: unknown[] = []
  const url = 'https://voice.example.test/asr'
  await page.context().addCookies([{ name: 'private', value: 'never', url, secure: true, sameSite: 'None' }])
  let redirect = false
  await page.context().route('https://voice.example.test/**', async route => {
    const r = route.request()
    const headers = { 'access-control-allow-origin': '*', 'access-control-allow-headers': 'authorization', 'access-control-allow-methods': 'POST' }
    if (r.method() === 'OPTIONS') return route.fulfill({ headers, status: 204 })
    requests.push([r.url(), r.method(), r.postDataBuffer()?.includes('name="file"'), (await r.headerValue('authorization')) === 'Bearer test-only', await r.headerValue('cookie')])
    if (redirect) return route.fulfill({ status: 307, headers: { ...headers, location: url + '/redirect' } })
    await route.fulfill({ headers, json: { text: '远端草稿' } })
  })
  await button(page, '语音设置').click()
  await page.getByRole('radio', { name: /远程识别/ }).click()
  await page.getByPlaceholder('https://…/audio/transcriptions').fill('http://voice.example.test/asr')
  await page.getByRole('button', { name: /保\s*存/ }).click()
  await expect(page.getByText(/请输入 HTTPS/)).toBeVisible()
  await page.getByPlaceholder('https://…/audio/transcriptions').fill('https://voice.example.test/asr')
  await page.getByText(/高级选项 · 模型/).click()
  await page.locator('input[type=password]').fill('test-only')
  await page.getByRole('button', { name: /保\s*存/ }).click()
  await toggle(page, '语音对话').click()
  await expect(button(page, '开启常驻麦克风')).toHaveCount(0)
  await button(page, '开始语音输入').click()
  await button(page, '取消识别').click()
  await button(page, '开始语音输入').click()
  await nav(page, '对话').click()
  await expect.poll(() => page.evaluate(() => (window as any).voiceTest.releases)).toBe(2)
  await nav(page, '主控中心').click()
  await button(page, '开始语音输入').click()
  expect(requests).toEqual([])
  await button(page, '结束并上传识别').click()
  await expect(input(page)).toHaveValue('远端草稿')
  expect(requests).toEqual([[url, 'POST', true, true, null]])
  redirect = true
  await button(page, '开始语音输入').click()
  await button(page, '结束并上传识别').click()
  await expect(page.getByRole('alert')).toContainText('无法识别录音')
  expect(requests).toEqual([[url, 'POST', true, true, null], [url, 'POST', true, true, null]])
  expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, (window as any).__e2eCalls]))).not.toMatch(/test-only|fake-audio/)
})

const preview = (page: Page) => page.getByLabel('试听录音')
const sent = (page: Page) => page.evaluate(() => (window as any).__e2eCalls.filter((c: any) => c.method === 'ControlChat').map((c: any) => {
  const { audio, ...rest } = c.args[0]
  if (!audio) return rest
  const { base64Data, ...target } = audio
  const raw = atob(base64Data)
  const view = new DataView(Uint8Array.from(raw, c => c.charCodeAt(0)).buffer)
  return { ...rest, audio: { ...target, riff: raw.slice(0, 4), rate: view.getUint32(24, true), size: raw.length } }
}))

async function enableDirect(page: Page) {
  await button(page, '语音设置').click()
  await expect(page.getByRole('radio', { name: /系统听写/ })).toBeChecked()
  await expect(page.getByRole('dialog').getByRole('radio')).toHaveCount(4)
  const direct = page.getByRole('radio', { name: /音频直发/ })
  await direct.click()
  await expect(direct).toBeChecked()
  await page.getByRole('dialog').getByRole('button', { name: /^保\s*存$/ }).press('Enter')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  await toggle(page, '语音对话').click()
}

async function record(page: Page) {
  await button(page, '开始语音输入').click()
  await button(page, '结束录音').click()
  await expect(preview(page)).toBeVisible()
  const url = await preview(page).getAttribute('src')
  expect(url).toMatch(/^blob:/)
  return url
}

// 宿主固定返回 44 字节 WAV 头；合成的 Whisper 样本可能含有额外的 FLLR 块。
function nativeWAV(sample?: Buffer) {
  const data = sample ? sample.indexOf('data', 36) : 0
  if (sample && data < 36) throw new Error('合成样本缺少音频块')
  const pcm = sample ? sample.subarray(data + 8, data + 8 + sample.readUInt32LE(data + 4)) : Buffer.alloc(32000)
  const header = Buffer.from('524946460000000057415645666d74201000000001000100803e0000007d0000020010006461746100000000', 'hex')
  header.writeUInt32LE(pcm.length + 36, 4)
  header.writeUInt32LE(pcm.length, 40)
  return Buffer.concat([header, pcm]).toString('base64')
}

// 固定种子：60 Hz 嗡声、宽带底噪，中间夹一段音量起伏的轻声。无须外部录音。
function quietSpeech(withVoice = true) {
  let seed = 53
  return Float32Array.from({ length: 32000 }, (_, i) => {
    seed = (Math.imul(1664525, seed) + 1013904223) >>> 0
    const t = i / 16000
    const noise = 0.003 * Math.sin(2 * Math.PI * 60 * t) + 0.0015 * (seed / 2147483648 - 1)
    if (!withVoice || t < 0.5 || t >= 1.5) return noise
    return noise + (0.003 + 0.002 * Math.sin(2 * Math.PI * 6 * t)) * Math.sin(2 * Math.PI * 320 * t)
  })
}

test('本机降噪保留轻声时长、压低稳定底噪，不放大静音、短脉冲或削波', () => {
  const rms = (a: Float32Array) => Math.sqrt(a.reduce((s, x) => s + x * x, 0) / a.length)
  const peak = (a: Float32Array) => a.reduce((p, x) => Math.max(p, Math.abs(x)), 0)
  const mixed = quietSpeech(), output = enhanceSpeech([mixed])
  expect(output.length).toBe(mixed.length)
  expect(rms(output.subarray(1000, 6000))).toBeLessThan(rms(mixed.subarray(1000, 6000)) * 0.6)
  expect(rms(output.subarray(10000, 22000))).toBeGreaterThan(rms(mixed.subarray(10000, 22000)) * 2)
  const noise = quietSpeech(false)
  expect(rms(enhanceSpeech([noise]))).toBeLessThan(rms(noise) * 0.2)
  // 没有 60 Hz 嗡声时，不能靠高通降低总能量来掩盖停顿中的宽带噪声被放大。
  const hiss = mixed.map((v, i) => v - 0.003 * Math.sin(2 * Math.PI * 60 * i / 16000))
  const cleaned = enhanceSpeech([hiss])
  expect(rms(cleaned.subarray(1000, 6000))).toBeLessThan(rms(hiss.subarray(1000, 6000)))
  expect(rms(cleaned.subarray(10000, 22000))).toBeGreaterThan(rms(hiss.subarray(10000, 22000)) * 2)
  const silence = new Float32Array(32000)
  expect(peak(enhanceSpeech([silence]))).toBe(0)
  silence[4500] = 0.02
  expect(peak(enhanceSpeech([silence]))).toBeLessThanOrEqual(0.021)
  expect(peak(enhanceSpeech([mixed.map(x => x * 110)]))).toBeLessThanOrEqual(0.941)
  expect(() => enhanceSpeech([Float32Array.of(NaN)])).toThrow()
  expect(() => enhanceSpeech([new Float32Array(16000 * 60 + 1)])).toThrow()
})

test('Windows 常驻三种输入保留很轻的句首，稳定噪声和单次敲击不触发分句', async () => {
  const { runInNewContext } = await import('node:vm')
  const worklet = await readFile(join(process.cwd(), 'src/control/listening.worklet.js'), 'utf8')
  type Processor = { process(input: Float32Array[][], output: never[]): boolean; read(action: string): void }
  type Constructor = new (args: { processorOptions: { source: string; enhance: boolean } }) => Processor
  let Process!: Constructor
  const chunks: Float32Array[] = []
  runInNewContext(worklet, {
    sampleRate: 16000,
    AudioWorkletProcessor: class { port = { postMessage: ({ pcm }: { pcm?: Float32Array }) => { if (pcm) chunks.push(pcm) } } },
    registerProcessor: (_: string, ctor: Constructor) => { Process = ctor },
  })
  for (const source of ['windows-sapi', 'whisper', 'direct']) {
    const processor = new Process({ processorOptions: { source, enhance: true } })
    const feed = (samples: Float32Array) => {
      for (let i = 0; i < samples.length; i += 128) {
        processor.process([[samples.subarray(i, i + 128)]], [])
        if ((i + 128) % 1920 === 0) processor.read('read')
      }
      processor.read('read')
    }
    const noise = quietSpeech(false)
    noise[9000] += 0.7
    feed(noise)
    expect(chunks).toHaveLength(0)
    const phrase = quietSpeech(false)
    for (let i = 0; i < phrase.length; i++) {
      const t = i / 16000
      if (t > 0.1 && t < 0.25) phrase[i] += 0.00035 * Math.sin(t * 2 * Math.PI * 220)
      if (t > 0.8 && t < 1.5) phrase[i] += (0.003 + 0.002 * Math.sin(t * 2 * Math.PI * 6)) * Math.sin(t * 2 * Math.PI * 320)
    }
    feed(phrase)
    feed(quietSpeech(false))
    expect(chunks).toHaveLength(1)
    const chunk = chunks.pop()!
    // 首字的实际采样值必须在识别前的分段中，不能仅依据时长推断。
    const start = chunk.indexOf(phrase[2400])
    expect(start).toBeGreaterThanOrEqual(0)
    expect(chunk.subarray(start, start + 320).every((v, i) => v === phrase[2400 + i])).toBe(true)
  }
})

test('Windows 单次听写、Whisper 输入和直发试听共用一次增强的 WAV，发送不再处理', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  const pcm = quietSpeech().subarray(0, 16000)
  const wav = Buffer.from(nativeWAV(), 'base64')
  pcm.forEach((x, i) => wav.writeInt16LE(Math.round(x * 32767), 44 + 2 * i))
  await page.evaluate(encoded => {
    const w = window as any
    w.sample = Uint8Array.from(atob(encoded), c => c.charCodeAt(0))
    const original = Worker.prototype.postMessage
    w.enhancements = 0
    Worker.prototype.postMessage = function (data, transfer) {
      if (Array.isArray(data) && data[0] instanceof Float32Array) w.enhancements++
      // 只拦截推理入口，读取交给 Whisper 的真实音频；不下载或伪称运行过模型。
      if (data.wav instanceof ArrayBuffer && data.language === 'zh') {
        w.whisperInput = data.wav
        this.dispatchEvent(new MessageEvent('message', { data: { result: '测试接收' } }))
        return
      }
      return original.call(this, data, transfer)
    }
  }, wav.toString('base64'))
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  await button(page, '结束识别').click()
  await expect(input(page)).toHaveValue('语音草稿')
  await input(page).fill('')
  await page.evaluate(async () => {
    const path = '/src/control/capture.ts'
    const { capture } = await import(path)
    await new Promise<void>((resolve, reject) => {
      const session = capture({ source: 'whisper', lang: 'zh-CN', voice: true, notice: false, token: '', model: '', endpoint: '' },
        { confirmed: true }, (phase: string) => { if (phase === 'listening') session.submit() },
        (_: string, error: unknown) => error ? reject(error) : resolve(), reject, () => {})
    })
  })
  await toggle(page, '语音对话').click()
  await enableDirect(page)
  const url = await record(page)
  const summary = await page.evaluate(async url => {
    const w = window as any
    const system = w.__e2eCalls.find((c: any) => c.method === 'StartControlWAVDictation').args[1]
    const bytes: Uint8Array = await w.readAudition(url)
    const same = (data: Uint8Array) => data.length === bytes.length && data.every((v, i) => bytes[i] === v)
    w.audition = bytes
    return { system: same(Uint8Array.from(atob(system), c => c.charCodeAt(0))), whisper: same(new Uint8Array(w.whisperInput)),
      modified: !same(w.sample), count: w.enhancements, requests: w.voiceTest.requests }
  }, url)
  expect(summary).toEqual({ system: true, whisper: true, modified: true, count: 3,
    requests: Array(3).fill({ audio: { noiseSuppression: { ideal: true }, echoCancellation: { ideal: true }, autoGainControl: { ideal: true } } }) })
  expect(await sent(page)).toEqual([])
  await button(page, '发送录音').click()
  await expect.poll(() => sent(page)).toHaveLength(1)
  expect(await page.evaluate(() => {
    const w = window as any
    const data = atob(w.__e2eCalls.find((c: any) => c.method === 'ControlChat').args[0].audio.base64Data)
    return w.enhancements === 3 && data.length === w.audition.length && w.audition.every((v: number, i: number) => data.charCodeAt(i) === v)
  })).toBe(true)
})

test('Windows 降噪失败或取消都不能回退到直发未处理的音频', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await enableDirect(page)
  await page.evaluate(() => {
    const w = window as any, post = Worker.prototype.postMessage
    Worker.prototype.postMessage = function (data, transfer) {
      if (!Array.isArray(data) || !(data[0] instanceof Float32Array)) return post.call(this, data, transfer)
      if (!w.holdFilter) this.dispatchEvent(new MessageEvent('message', { data: { error: '处理失败' } }))
      else w.lateFilter = () => this.dispatchEvent(new MessageEvent('message', { data: { result: data[0] } }))
    }
  })
  await button(page, '开始语音输入').click()
  await button(page, '结束录音').click()
  await expect(page.getByRole('alert')).toContainText('降噪失败')
  await expect(preview(page)).toHaveCount(0)
  await page.evaluate(() => { (window as any).holdFilter = true })
  await button(page, '开始语音输入').click()
  await button(page, '结束录音').click()
  await page.waitForFunction(() => !!(window as any).lateFilter)
  await button(page, '取消录音').click()
  await page.evaluate(() => (window as any).lateFilter())
  await expect(preview(page)).toHaveCount(0)
  expect(await sent(page)).toEqual([])
  expect(await page.evaluate(() => (window as any).voiceTest.releases)).toBe(2)
})

async function macRecording(page: Page, wav = nativeWAV()) {
  await page.evaluate(wav => {
    const w = window as any, api = w.__e2eHandlers
    let id = 0
    api.ControlMicrophoneInfo = async () => ({ platform: 'darwin', native: true })
    api.ControlVoiceInfo = async () => ({ native: true, onDevice: false, issue: '系统听写未获授权' })
    api.StartControlRecording = async () => ({ id: ++id, phase: 'starting' })
    api.PollControlVoice = async (id: number) => ({ id, phase: 'listening', level: w.level ?? 43 })
    api.CancelControlVoice = async () => {}
    api.FinishControlVoice = async (id: number) => ({ id, phase: 'finished', wav })
  }, wav)
}

const voiceCalls = (page: Page) => page.evaluate(() => (window as any).__e2eCalls
  .filter((c: any) => /ControlVoice|ControlMicrophone|ControlRecording|ControlListening|ControlWAVDictation/.test(c.method))
  .map((c: any) => c.method === 'StartControlWAVDictation' ? [c.method, c.args[0]] : [c.method, ...c.args]))

test('macOS 录音不依赖听写或 WebView，显示实时输入，原音试听后才发送一次', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macRecording(page)
  await enableDirect(page)
  await button(page, '开始语音输入').click()
  const meter = page.getByRole('meter', { name: '麦克风输入音量' })
  await expect(meter).toHaveAttribute('aria-valuenow', '43')
  await page.evaluate(() => { (window as any).level = 0 })
  await expect(meter).toHaveAttribute('aria-valuenow', '0')
  await button(page, '结束录音').click()
  await expect(meter).toHaveCount(0)
  await expect(preview(page)).toBeVisible()
  await preview(page).evaluate(async (el: HTMLAudioElement) => { await el.play(); el.pause() })
  expect(await sent(page)).toEqual([])
  await button(page, '发送录音').click()
  await expect(page.locator('.cc-clip')).toContainText('1.0 秒')
  expect(await sent(page)).toMatchObject([{ audio: { rate: 16000, size: 32044, mimeType: 'audio/wav' } }])
  expect((await voiceCalls(page)).filter(([method]: string[]) => /Start|Finish|Cancel/.test(method))).toEqual([['StartControlRecording'], ['FinishControlVoice', 1]])
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 0, recorders: 0 })
})

test('macOS 麦克风拒绝、失效标识、设备中断与损坏音频均不改用浏览器或上传', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macRecording(page)
  await enableDirect(page)
  await page.evaluate(() => {
    const api = (window as any).__e2eHandlers
    api.ControlMicrophoneInfo = async () => ({ platform: 'darwin', native: true, issue: '麦克风权限已关闭' })
  })
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('alert')).toContainText('麦克风权限已关闭')
  expect(await voiceCalls(page)).not.toContainEqual(['StartControlRecording'])
  const bad = Buffer.from(nativeWAV(), 'base64')
  bad.writeUInt32LE(44100, 24)
  await macRecording(page, bad.toString('base64'))
  await page.evaluate(() => {
    const api = (window as any).__e2eHandlers
    api.PollControlVoice = async (id: number) => id === 1 ? { id: 901, phase: 'listening' }
      : id === 2 ? { id, phase: 'error', issue: '录音设备发生变化，语音输入已中断。' } : { id, phase: 'listening' }
  })
  for (const issue of ['语音输入已失效', '录音设备发生变化']) {
    await button(page, '开始语音输入').click()
    await expect(page.getByRole('alert')).toContainText(issue)
  }
  await button(page, '开始语音输入').click()
  await button(page, '结束录音').click()
  await expect(page.getByRole('alert')).toContainText('格式无效')
  await expect(preview(page)).toHaveCount(0)
  expect((await voiceCalls(page)).filter(([method]: string[]) => method === 'CancelControlVoice')).toEqual([['CancelControlVoice', 1], ['CancelControlVoice', 2]])
  expect(await sent(page)).toEqual([])
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 0, recorders: 0 })
})

test('macOS 远程识别：取消授权、离开页面及转换晚到均不上传，明确提交才发送 WAV', async ({ page }) => {
  await start(page)
  await macRecording(page)
  const requests: boolean[] = []
  const url = 'https://voice.example.test/asr'
  await page.context().route(url, async route => {
    const body = route.request().postDataBuffer()
    requests.push(!!body?.includes('filename="voice.wav"') && body.includes('audio/wav') && body.includes('RIFF'))
    await route.fulfill({ headers: { 'access-control-allow-origin': '*' }, json: { text: '本次识别' } })
  })
  await button(page, '设置语音对话').click()
  await page.getByRole('radio', { name: /远程识别/ }).click()
  await page.getByPlaceholder('https://…/audio/transcriptions').fill(url)
  await button(page, '启用语音对话').click()
  await page.evaluate(() => {
    const w = window as any, api = w.__e2eHandlers
    const start = api.StartControlRecording, finish = api.FinishControlVoice
    api.StartControlRecording = () => new Promise(resolve => {
      api.StartControlRecording = start
      w.allow = () => resolve({ id: 99, phase: 'authorizing' })
    })
    api.FinishControlVoice = (id: number) => new Promise(resolve => {
      api.FinishControlVoice = finish
      w.complete = () => resolve(finish(id))
    })
  })
  await button(page, '开始语音输入').click()
  await expect.poll(() => voiceCalls(page)).toContainEqual(['StartControlRecording'])
  await button(page, '取消识别').click()
  await page.evaluate(() => (window as any).allow())
  await expect.poll(() => voiceCalls(page)).toContainEqual(['CancelControlVoice', 99])
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('meter')).toBeVisible()
  await nav(page, '对话').click()
  await expect.poll(() => voiceCalls(page)).toContainEqual(['CancelControlVoice', 1])
  await nav(page, '主控中心').click()
  await button(page, '开始语音输入').click()
  await button(page, '结束并上传识别').click()
  await expect.poll(() => voiceCalls(page)).toContainEqual(['FinishControlVoice', 2])
  await button(page, '取消识别').click()
  await page.evaluate(() => (window as any).complete())
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('meter')).toBeVisible()
  expect(requests).toEqual([])
  await button(page, '结束并上传识别').click()
  await expect(input(page)).toHaveValue('本次识别')
  expect(requests).toEqual([true])
  expect(await sent(page)).toEqual([])
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 0, recorders: 0 })
})

for (const [platform, denied] of [['windows', 'Windows'], ['linux', '桌面 WebView'], ['web', '浏览器站点权限']]) {
  test(`${platform} 录音区分设备和权限问题，录音器失败、断开和取消均释放音轨`, async ({ page }) => {
    await start(page, platform === 'web' ? 'web' : 'wails', 'controlAudio')
    await page.evaluate(platform => {
      ;(window as any).__e2eHandlers.ControlMicrophoneInfo = async () => ({ platform, native: false })
    }, platform)
    await enableDirect(page)
    for (const [mode, issue] of [
      ['device:NotAllowedError', denied], ['device:NotFoundError', '没有找到可用的麦克风'], ['device:NotReadableError', '设备可能被占用'],
      ['device:OverconstrainedError', '采集参数'], ['device:AbortError', '启动中断'], ['unsupported', '录音器不支持'], ['startError', '录音器无法启动'],
    ]) {
      await page.evaluate(mode => { (window as any).voiceTest.mode = mode }, mode)
      await button(page, '开始语音输入').click()
      await expect(page.getByRole('alert')).toContainText(issue)
      if (mode === 'device:NotFoundError' || mode === 'device:NotReadableError') {
        await expect(page.locator('.cc-orbit')).toContainText('麦克风不可用')
        await expect(button(page, '打开 Windows 麦克风设置')).toHaveCount(0)
      }
    }
    expect(await page.evaluate(() => (window as any).voiceTest.releases)).toBe(2)
    await page.evaluate(() => { (window as any).voiceTest.mode = 'ok' })
    await button(page, '开始语音输入').click()
    await expect(button(page, '结束录音')).toBeEnabled()
    await page.evaluate(() => (window as any).track.dispatchEvent(new Event('ended')))
    await expect(page.getByRole('alert')).toContainText('麦克风已断开')
    await button(page, '开始语音输入').click()
    await button(page, '取消录音').click()
    expect(await page.evaluate(() => (window as any).voiceTest.releases)).toBe(4)
    await expect(preview(page)).toHaveCount(0)
    expect(await sent(page)).toEqual([])
    const calls = await voiceCalls(page)
    expect(await micRequests(page)).toEqual(platform === 'windows' ? [['ConfirmMicrophoneAccess']] : [])
    if (platform === 'web') expect(calls).toEqual([])
    else expect(calls.every(([method]: string[]) => ['ControlMicrophoneInfo', 'ControlVoiceInfo'].includes(method))).toBe(true)
  })
}

for (const transport of ['wails', 'web']) {
  test(`${transport} 主控润色不带入待发送的录音，应用后仍需手动发送`, async ({ page }) => {
    await start(page, transport, 'controlAudio&polish')
    await enableDirect(page)
    await record(page)
    await input(page).fill('补充说明')
    await button(page, '润色').click()
    await button(page, '使用此版本').click()
    await expect(input(page)).toHaveValue('主控候选1 补充说明')
    expect(await page.evaluate(() => (window as any).__e2eCalls.filter((c: any) => c.method === 'PolishControlDraft').map((c: any) => c.args))).toEqual([
      [{ modelId: 'model-1', text: '补充说明', extra: '', files: [] }],
    ])
    await expect(preview(page)).toBeVisible()
    await input(page).press('Enter')
    expect(await sent(page)).toEqual([])
    await button(page, '发送录音').click()
    await expect.poll(() => sent(page)).toMatchObject([{ audio: { riff: 'RIFF' }, text: '主控候选1 补充说明' }])
  })

  test(`${transport} 直发只上传确认试听的 WAV，纯音频与补充文字均不重发原音`, async ({ page }) => {
    await start(page, transport, 'controlAudio')
    await enableDirect(page)
    const first = await record(page)
    await expect(page.locator('.cc-recording')).toContainText('E2E Provider · e2e-model（https://api.example.test/v1）')
    await preview(page).evaluate(async (el: HTMLAudioElement) => { await el.play(); el.pause() })
    await input(page).press('Enter')
    expect(await sent(page)).toEqual([])
    await button(page, '发送录音').click()
    await expect(preview(page)).toHaveCount(0)
    await expect(page.getByRole('log')).toContainText('［录音］')
    expect(await page.evaluate(() => (window as any).revoked)).toContain(first)
    const replay = page.getByLabel('回放录音').first()
    await expect(page.locator('.cc-clip')).toContainText('1.0 秒')
    await replay.evaluate(async (el: HTMLAudioElement) => { await el.play(); el.pause() })
    const url = await replay.getAttribute('src')
    expect(url).toMatch(/^blob:/)
    await button(page, '转文字 · 本机 Whisper').click()
    await expect(page.locator('.cc-clip')).toContainText('未安装本地 Whisper')
    expect(await page.evaluate(() => (window as any).revoked)).not.toContain(url)
    const audio = { providerId: 'provider-1', providerName: 'E2E Provider', modelName: 'e2e-model', protocol: 'openai-chat',
      baseURL: 'https://api.example.test/v1', mimeType: 'audio/wav', riff: 'RIFF', rate: 16000, size: 32044 }
    expect(await sent(page)).toEqual([{ progressId: expect.stringMatching(/^[0-9a-f]{32}$/), modelId: 'model-1', text: '', history: [], audio }])
    await record(page)
    await input(page).fill('执行命令 echo no')
    await input(page).press('Enter')
    expect(await sent(page)).toHaveLength(1)
    await button(page, '发送录音').click()
    await expect(page.getByRole('log').locator('.md-body').nth(1)).toHaveText('主控回答：执行命令 echo no')
    await expect(page.getByRole('dialog')).toHaveCount(0)
    await input(page).fill('继续对话')
    await input(page).press('Enter')
    await expect(page.getByRole('log')).toContainText('主控回答：继续对话')
    const calls = await sent(page)
    expect(calls).toHaveLength(3)
    expect(calls[1]).toMatchObject({ audio, text: '执行命令 echo no' })
    expect(calls[2]).not.toHaveProperty('audio')
    expect(calls[2].history).toEqual([])
    await button(page, '清空主控记录').click()
    await expect(replay).toHaveCount(0)
    await expect.poll(() => page.evaluate(() => (window as any).revoked)).toContain(url)
    expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, document.body.innerText]))).not.toMatch(/UklGR|base64Data|blob:/)
    expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(2)
    expect(await page.evaluate(() => (window as any).__e2eCalls.some((c: any) => c.method === 'RequestControlCommand'))).toBe(false)
  })
}

test('待发录音在重录、删除、禁用、清空及离开时释放，窄屏不横向溢出', async ({ page }) => {
  await start(page, 'web', 'controlAudio')
  await enableDirect(page)
  const first = await record(page)
  for (const [width, height] of [[360, 780], [320, 568], [740, 320], [1280, 800]]) {
    await page.setViewportSize({ width, height })
    await expect.poll(() => page.locator('.cc-console').evaluate(el => {
      const submit = el.querySelector('.cc-send-audio')!.getBoundingClientRect()
      return el.scrollWidth <= el.clientWidth + 1 && submit.right <= innerWidth && submit.left >= 0
    })).toBe(true)
  }
  const released = (url: string | null) => expect.poll(() => page.evaluate(() => (window as any).revoked)).toContain(url)
  await button(page, '重新录制').click()
  await released(first)
  await button(page, '结束录音').click()
  const second = await preview(page).getAttribute('src')
  expect(second).not.toBe(first)
  await button(page, '删除录音').click()
  await released(second)
  const third = await record(page)
  await button(page, '清空主控记录').click()
  await released(third)
  const fourth = await record(page)
  await toggle(page, '语音对话').click()
  await released(fourth)
  await toggle(page, '语音对话').click()
  const fifth = await record(page)
  await nav(page, '对话').click()
  await released(fifth)
  await nav(page, '主控中心').click()
  await expect(preview(page)).toHaveCount(0)
  expect(await sent(page)).toEqual([])
})

test('模型变更丢弃录音；协议不支持时即使模型声明音频也不录制', async ({ page }) => {
  await start(page, 'wails', 'controlAudio&defaultSessionModel')
  await enableDirect(page)
  await chooseControlModel(page, 'E2E Model')
  const url = await record(page)
  await chooseControlModel(page, 'Claude 测试')
  await expect(preview(page)).toHaveCount(0)
  expect(await page.evaluate(() => (window as any).revoked)).toContain(url)
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('alert')).toContainText('协议不支持音频直发')
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(1)
  expect(await sent(page)).toEqual([])
})

test('未声明音频能力时不打开麦克风，也不影响文字操作', async ({ page }) => {
  await start(page)
  await enableDirect(page)
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('alert')).toContainText('支持音频输入')
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
  await input(page).fill('查看运行状态')
  await input(page).press('Enter')
  await expect(page.getByRole('log')).toContainText('运行中的会话')
  expect(await sent(page)).toEqual([])
})

test('取消权限等待、损坏或超限录音不发布、不上传', async ({ page }) => {
  await start(page, 'web', 'controlAudio')
  await enableDirect(page)
  const mode = (value: string) => page.evaluate(v => { (window as any).voiceTest.mode = v }, value)
  await mode('waiting')
  await button(page, '开始语音输入').click()
  await button(page, '取消录音').click()
  await page.evaluate(() => (window as any).resumeMic())
  await expect.poll(() => page.evaluate(() => (window as any).voiceTest.releases)).toBe(1)
  for (const [value, error] of [['broken', '无法在本机转换'], ['large', '8 MiB']]) {
    await mode(value)
    await button(page, '开始语音输入').click()
    await button(page, '结束录音').click()
    await expect(page.getByRole('alert')).toContainText(error)
    await expect(preview(page)).toHaveCount(0)
  }
  expect(await sent(page)).toEqual([])
})

test('Chrome 原生录制合成静音轨，在本机解码为可试听的 WAV 后才允许发送', async ({ page }) => {
  await start(page, 'web', 'controlAudio&nativeRecorder')
  await enableDirect(page)
  await button(page, '开始语音输入').click()
  await expect.poll(() => page.evaluate(() => (window as any).codec)).toMatch(/^audio\//)
  await expect(page.getByRole('meter')).toHaveAttribute('aria-valuenow', '0')
  await button(page, '结束录音').click()
  await expect(preview(page)).toBeVisible()
  expect(await page.evaluate(() => (window as any).silentTrack.readyState)).toBe('ended')
  await expect(page.getByRole('meter')).toHaveCount(0)
  expect(await voiceCalls(page)).toEqual([])
  await page.evaluate(() => (window as any).silentContext.close())
  expect(await sent(page)).toEqual([])
  await button(page, '发送录音').click()
  await expect.poll(() => sent(page)).toMatchObject([{ audio: { rate: 16000, riff: 'RIFF', mimeType: 'audio/wav' } }])
})

test('直发失败销毁录音，保留补充文字，不自动重试或改走识别接口', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await enableDirect(page)
  await page.evaluate(() => { (window as any).__e2eHandlers.ControlChat = async () => { throw new Error('录音接收方已变更') } })
  const url = await record(page)
  await input(page).fill('补充说明')
  await button(page, '发送录音').click()
  await expect(page.getByRole('log')).toContainText('录音接收方已变更')
  await expect(input(page)).toHaveValue('补充说明')
  await expect(preview(page)).toHaveCount(0)
  expect(await page.evaluate(() => (window as any).revoked)).toContain(url)
  expect(await sent(page)).toHaveLength(1)
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(1)
})

test('麦克风入口可启用本机听写，但不自动采集，方式选择器随时可改', async ({ page }) => {
  await start(page, 'web')
  await button(page, '设置语音对话').click()
  await expect(page.getByRole('radio', { name: /系统听写/ })).toBeChecked()
  await button(page, '启用语音对话').click()
  await expect(toggle(page, '语音对话')).toBeChecked()
  await expect(page.locator('.cc-source')).toContainText('系统听写 · 本机')
  await page.locator('.cc-source .ant-select').click()
  await page.locator('.ant-select-item-option:visible').filter({ hasText: '远程识别' }).click()
  await expect(page.getByPlaceholder('https://…/audio/transcriptions')).toBeVisible()
  await page.getByRole('button', { name: /取\s*消/ }).click()
  await expect(page.locator('.cc-source')).toContainText('系统听写 · 本机')
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
})

test('macOS 强制使用宿主听写，权限拒绝和晚到的授权不触发浏览器或上传', async ({ page }) => {
  await start(page)
  await page.evaluate(() => {
    const w = window as any
    const api = w.__e2eHandlers
    api.ControlMicrophoneInfo = async () => ({ platform: 'darwin', native: true })
    api.ControlVoiceInfo = async () => ({ native: true, onDevice: true })
    api.StartControlVoice = async () => ({ id: 1, phase: 'error', issue: '语音识别权限未获允许' })
  })
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  await expect(page.getByRole('alert')).toContainText('权限未获允许')
  await page.evaluate(() => {
    const w = window as any
    const api = w.__e2eHandlers
    api.StartControlVoice = () => new Promise(resolve => { w.allow = () => resolve({ id: 2, phase: 'listening' }) })
    api.PollControlVoice = async (id: number) => ({ id, phase: 'listening' })
    api.FinishControlVoice = async (id: number) => ({ id, phase: 'finished', text: '本机听写' })
  })
  await button(page, '开始语音输入').click()
  await button(page, '取消识别').click()
  await page.evaluate(() => {
    const w = window as any
    w.allow()
    w.__e2eHandlers.StartControlVoice = async () => ({ id: 3, phase: 'starting' })
  })
  const canceled = () => page.evaluate(() => (window as any).__e2eCalls.filter((c: any) => c.method === 'CancelControlVoice').map((c: any) => c.args[0]))
  await expect.poll(canceled).toContain(2)
  await button(page, '开始语音输入').click()
  await button(page, '结束识别').click()
  await expect(input(page)).toHaveValue('本机听写')
  await page.evaluate(() => { (window as any).__e2eHandlers.StartControlVoice = async () => ({ id: 4, phase: 'listening' }) })
  await button(page, '开始语音输入').click()
  await nav(page, '对话').click()
  await expect.poll(canceled).toContain(4)
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
  expect(await micRequests(page)).toEqual([])
  expect(await sent(page)).toEqual([])
})

test('本地模型仅手动下载，取消和校验失败不启用、不录音', async ({ page }) => {
  await start(page, 'web')
  let count = 0
  let release: () => void
  const hold = new Promise<void>(r => { release = r })
  await page.context().route('https://huggingface.co/**', async route => {
    count++
    if (count === 1) await hold
    await route.fulfill({ headers: { 'access-control-allow-origin': '*' }, body: Buffer.alloc(2243) })
  })
  await button(page, '语音设置').click()
  await page.getByRole('radio', { name: /本地模型/ }).click()
  const download = button(page, '下载并启用语音')
  await expect(download).toBeEnabled()
  expect(count).toBe(0)
  await download.click()
  await expect.poll(() => count).toBe(1)
  await button(page, '取消下载').click()
  release!()
  await download.click()
  await expect(page.getByRole('dialog')).toContainText('校验失败')
  await expect(toggle(page, '语音对话')).not.toBeChecked()
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
  expect(await page.evaluate(() => (window as any).__e2eCalls.some((c: any) => c.method.includes('ControlVoice')))).toBe(false)
})

for (const transport of ['web', 'wails']) {
  test(`${transport} Whisper Tiny 固定权重与合成样本：下载、刷新、离线推理、校对、删除`, async ({ page }) => {
    const dir = process.env.LATHE_ASR_FIXTURE
    test.skip(!dir, '需指定隔离的 Whisper Tiny 模型和 16 kHz 合成 sample.wav 目录')
    test.setTimeout(150000)
    const requests: string[] = []
    const root = `https://huggingface.co/onnx-community/whisper-tiny/resolve/${revision}/`
    await page.context().route(url => url.origin !== 'http://127.0.0.1:4179', async route => {
      const url = route.request().url()
      requests.push(url)
      const file = modelFiles.find(([path]) => url === root + path)
      if (!file || route.request().method() !== 'GET') return route.abort()
      await route.fulfill({ headers: { 'access-control-allow-origin': '*' }, body: await readFile(join(dir!, file[0])) })
    })
    await start(page, transport, 'controlAudio')
    await button(page, '语音设置').click()
    await page.getByRole('radio', { name: /本地模型/ }).click()
    await page.getByRole('dialog').locator('.ant-select').last().click()
    await page.locator('.ant-select-item-option:visible').filter({ hasText: 'English' }).click()
    await button(page, '下载并启用语音').click()
    await expect(toggle(page, '语音对话')).toBeChecked({ timeout: 20000 })
    expect(requests).toEqual(modelFiles.map(([path]) => root + path))
    await page.reload()
    await expect(page.locator('.cc-source')).toContainText('本地模型')
    const sample = await readFile(join(dir!, 'sample.wav'))
    if (transport === 'wails') await macRecording(page, nativeWAV(sample))
    else await page.evaluate(data => { (window as any).sample = Uint8Array.from(atob(data), c => c.charCodeAt(0)) }, sample.toString('base64'))
    await button(page, '开始语音输入').click()
    await button(page, '结束识别').click()
    await expect(input(page)).toHaveValue(/hello world[\s\S]*test[\s\S]*speech recognition/i, { timeout: 120000 })
    await expect(page.locator('.cc-orbit')).toContainText('待机')
    await expect(page.getByRole('alert')).toContainText('请校对后发送')
    expect(requests).toHaveLength(modelFiles.length)
    expect(await sent(page)).toEqual([])
    if (transport === 'wails') {
      expect(await voiceCalls(page)).toContainEqual(['FinishControlVoice', 1])
      expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 0, recorders: 0 })
      await macListening(page)
      await input(page).fill('已有草稿')
      await page.evaluate(() => {
        const w = window as any, OriginalWorker = Worker
        w.threads = { starts: 0, stops: 0, jobs: 0 }
        w.Worker = class extends OriginalWorker {
          constructor(url: string, opts: WorkerOptions) { super(url, opts); w.threads.starts++ }
          terminate() { w.threads.stops++; super.terminate() }
          postMessage(data: any, transfer: Transferable[]) { w.threads.jobs++; super.postMessage(data, transfer) }
        }
      })
      await startLive(page)
      await segments(page, { wav: nativeWAV() }, { wav: nativeWAV(sample) }, { wav: nativeWAV() }, { wav: nativeWAV(sample) })
      await expect(input(page)).toHaveValue(/^已有草稿[\s\S]*hello world[\s\S]*speech recognition[\s\S]*hello world[\s\S]*speech recognition/i, { timeout: 120000 })
      expect(await page.evaluate(() => (window as any).threads)).toEqual({ starts: 1, stops: 0, jobs: 2 })
      await button(page, '关闭常驻麦克风').click()
      expect(await page.evaluate(() => (window as any).threads.stops)).toBe(1)
      expect(await sent(page)).toEqual([])
      expect(requests).toHaveLength(modelFiles.length)
    } else {
      expect(await page.evaluate(() => (window as any).voiceTest.releases)).toBe(1)
      expect(await voiceCalls(page)).toEqual([])
      // 不向页面注入识别结果：将同一合成样本通过真实 Worklet 分段后交给本地模型。
      await input(page).fill('')
      await page.evaluate(() => { (window as any).voiceTest.mode = 'native' })
      await startLive(page)
      await page.evaluate(async () => {
        const w = window as any, context: AudioContext = w.silentContext
        const source = context.createBufferSource()
        source.buffer = await context.decodeAudioData(w.sample.buffer.slice(0))
        source.connect(w.syntheticOutput)
        source.start()
      })
      await expect(input(page)).toHaveValue(/hello world[\s\S]*speech recognition/i, { timeout: 30000 })
      expect(await sent(page)).toEqual([])
      await button(page, '关闭常驻麦克风').click()
      await page.evaluate(() => { (window as any).voiceTest.mode = 'ok'; return (window as any).silentContext.close() })
    }
    await input(page).fill('')
    await page.locator('.cc-source .ant-select').click()
    await page.locator('.ant-select-item-option:visible').filter({ hasText: '音频直发' }).click()
    await record(page)
    await button(page, '发送录音').click()
    await button(page, '转文字 · 本机 Whisper').click()
    await expect(page.locator('.cc-clip')).toContainText(/hello world[\s\S]*speech recognition/i, { timeout: 120000 })
    await expect(input(page)).toHaveValue('')
    await page.getByLabel('回放录音').evaluate(async (el: HTMLAudioElement) => { await el.play(); el.pause() })
    await button(page, '转写结果加入草稿').click()
    await expect(input(page)).toHaveValue(/hello world/i)
    expect(await sent(page)).toHaveLength(1)
    expect(requests).toHaveLength(modelFiles.length)
    await page.locator('.cc-source .ant-select').click()
    await page.locator('.ant-select-item-option:visible').filter({ hasText: '本地模型' }).click()
    await page.getByRole('button', { name: /保\s*存/ }).click()
    await button(page, '管理本地模型').click()
    await button(page, '删除模型').click()
    await button(page, '确认删除').click()
    await expect(button(page, '下载并启用语音')).toBeEnabled()
    await page.getByRole('button', { name: /取\s*消/ }).click()
    await page.reload()
    await expect(page.getByRole('alert')).toContainText('请先在语音设置中下载')
    await button(page, '开始语音输入').click()
    expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(0)
    expect(requests).toHaveLength(modelFiles.length)
  })
}

test('宿主听写区分权限、启动换设备、收音和中断，空识别不发送', async ({ page }) => {
  await start(page)
  await page.evaluate(() => {
    const w = window as any
    const api = w.__e2eHandlers
    api.ControlMicrophoneInfo = async () => ({ platform: 'darwin', native: true })
    api.ControlVoiceInfo = async () => ({ native: true, onDevice: true })
    api.StartControlVoice = async () => ({ id: 8, phase: 'authorizing' })
    api.PollControlVoice = async () => ({ id: 8, phase: w.phase ?? 'authorizing', issue: '输入设备中断（测试原因 17）' })
    api.FinishControlVoice = async () => ({ id: 8, phase: 'finished', text: '' })
    api.CancelControlVoice = async () => {}
  })
  await toggle(page, '语音对话').click()
  await button(page, '开始语音输入').click()
  const status = page.locator('.cc-orbit')
  await expect(status).toContainText('等待权限')
  for (const [phase, label] of [['starting', '正在启动'], ['restarting', '正在重试启动'], ['listening', '聆听中']]) {
    await page.evaluate(p => { (window as any).phase = p }, phase)
    await expect(status).toContainText(label)
  }
  await page.evaluate(() => { (window as any).phase = 'error' })
  await expect(page.getByRole('alert')).toContainText('测试原因 17')
  await page.evaluate(() => { (window as any).phase = 'listening' })
  await button(page, '开始语音输入').click()
  await button(page, '结束识别').click()
  await expect(page.getByRole('alert')).toContainText('未识别到文字')
  await expect(input(page)).toHaveValue('')
  expect(await sent(page)).toEqual([])
})

// 常驻宿主夹具只提供一次性分段。使用不同的合成 PCM 样本区分重发、漏发和错误拼头。
function phrase(value: number, seconds = 1) {
  const pcm = Buffer.alloc(32000 * seconds)
  for (let i = 0; i < pcm.length; i += 2) pcm.writeInt16LE(i % 32 < 16 ? value : -value, i)
  const header = Buffer.from(nativeWAV(), 'base64').subarray(0, 44)
  header.writeUInt32LE(pcm.length + 36, 4)
  header.writeUInt32LE(pcm.length, 40)
  return Buffer.concat([header, pcm]).toString('base64')
}

async function macListening(page: Page) {
  await page.evaluate(() => {
    const w = window as any, api = w.__e2eHandlers
    const state = w.listening = { queue: [] as any[], activeMs: 0, final: '', muted: false, full: false, starts: 0, pending: 0, overlap: 0 }
    api.ControlMicrophoneInfo = async () => ({ platform: 'darwin', native: true })
    api.ControlVoiceInfo = async () => ({ native: true, onDevice: true })
    api.StartControlListening = async () => ({ id: ++state.starts, phase: 'starting' })
    api.CancelControlVoice = async () => {}
    api.ReadControlListening = async (id: number, action: string) => {
      if (state.pending++) state.overlap++
      try {
        if (action === 'read' && w.blockRead) {
          w.blockRead = false
          await new Promise(resolve => { w.releaseRead = resolve })
        }
        if (action === 'cut' && w.blockCut) await new Promise(resolve => { w.releaseCut = resolve })
        let part: any
        if (action === 'read' && !state.muted && !state.full) {
          part = state.queue.shift()
          if (part?.full) state.full = true
        }
        if (action === 'mute') {
          state.muted = true
          if (state.final) {
            part = { wav: state.final }
            state.final = ''
            state.activeMs = 0
          }
        }
        if (action === 'resume') state.muted = false
        if (action === 'cut' || action === 'discard') {
          if (state.final && action === 'cut') part = { wav: state.final }
          state.activeMs = 0
          state.final = ''
          state.full = false
        }
        return { id, phase: 'listening', level: 42, activeMs: state.activeMs, full: state.full, ...part }
      } finally { state.pending-- }
    }
  })
}
const segments = (page: Page, ...parts: object[]) => page.evaluate(parts => { (window as any).listening.queue.push(...parts) }, parts)
async function startLive(page: Page) {
  await button(page, '开启常驻麦克风').click()
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await expect(button(page, '关闭常驻麦克风')).toBeEnabled()
}
const liveCalls = async (page: Page) => (await voiceCalls(page)).filter(([method, , action]: any[]) =>
  /StartControlListening|CancelControlVoice/.test(method) || method === 'ReadControlListening' && action !== 'read')
const detail = (page: Page) => page.evaluate(() => (window as any).__e2eCalls.filter((c: any) => c.method === 'ControlChat' && c.args[0].audio).map((c: any) => {
  const bytes = Uint8Array.from(atob(c.args[0].audio.base64Data), x => x.charCodeAt(0))
  const view = new DataView(bytes.buffer)
  if (view.getUint32(4, true) !== bytes.length - 8 || view.getUint32(40, true) !== bytes.length - 44) throw new Error('WAV 长度错误')
  const samples = []
  for (let i = 44; i < bytes.length; i += 32000) samples.push(view.getInt16(i, true))
  return samples
}))

test('常驻系统听写：只开一次，分句追加草稿，手动发送，不代执行，播报前静音并恢复', async ({ page }) => {
  await start(page)
  await macListening(page)
  await toggle(page, '语音对话').click()
  await input(page).fill('草稿')
  await startLive(page)
  await segments(page, { text: '第一句' }, { text: '第二句' })
  await expect(input(page)).toHaveValue('草稿 第一句 第二句')
  expect(await sent(page)).toEqual([])
  await page.evaluate(() => { (window as any).voiceTest.hold = true })
  await button(page, '发送主控消息').click()
  await expect(page.locator('.cc-orbit')).toContainText('播放中 · 暂停收音')
  await expect.poll(() => speech(page)).toHaveLength(1)
  await button(page, '停止播报').click()
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await segments(page, { text: '打开设置' })
  await expect(input(page)).toHaveValue('打开设置')
  expect(await sent(page)).toMatchObject([{ text: '草稿 第一句 第二句' }])
  await button(page, '关闭常驻麦克风').click()
  await expect.poll(() => liveCalls(page)).toEqual([['StartControlListening', 'local', 'zh-CN'],
    ['ReadControlListening', 1, 'mute'], ['ReadControlListening', 1, 'resume'], ['CancelControlVoice', 1]])
  await button(page, '发送主控消息').click()
  await expect.poll(() => sent(page)).toMatchObject([{ text: '草稿 第一句 第二句' }, { text: '打开设置' }])
  await expect(input(page)).toBeVisible()
  await page.reload()
  await expect(button(page, '开启常驻麦克风')).toBeVisible()
  expect(await liveCalls(page)).toEqual([])
})

test('常驻音频直发：两段加上点击时在说的部分，下一条独立，试听、回放、清空和重录不重开设备', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macListening(page)
  await enableDirect(page)
  await startLive(page)
  const send = button(page, '发送录音')
  await expect(send).toBeDisabled()
  await expect(page.locator('.cc-orbit')).toContainText('等待说话')
  await expect(page.locator('.cc-core')).not.toContainText('https://api.example.test')
  await expect(button(page, '添加主控附件')).toHaveCount(0)
  await segments(page, { wav: phrase(1111) }, { wav: phrase(2222) })
  await expect(page.locator('.cc-recording')).toContainText('2.0 / 60 秒')
  const url = await preview(page).getAttribute('src')
  await preview(page).evaluate((el: HTMLAudioElement) => el.play())
  await expect(page.locator('.cc-orbit')).toContainText('暂停收音')
  await preview(page).evaluate((el: HTMLAudioElement) => el.pause())
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await input(page).fill('附言')
  await input(page).press('Enter')
  expect(await sent(page)).toEqual([])
  await page.evaluate(final => Object.assign((window as any).listening, { activeMs: 1000, final }), phrase(3333))
  await expect(page.locator('.cc-recording')).toContainText('3.0 / 60 秒')
  await expect(page.locator('.cc-orbit')).toContainText('正在录入')
  await send.click()
  await expect.poll(() => detail(page)).toEqual([[1111, 2222, 3333]])
  await expect(send).toBeDisabled()
  await expect(preview(page)).toHaveCount(0)
  expect(await page.evaluate(() => (window as any).revoked)).toContain(url)
  await page.getByLabel('回放录音').evaluate((el: HTMLAudioElement) => el.play())
  await expect(page.locator('.cc-orbit')).toContainText('暂停收音')
  await page.getByLabel('回放录音').evaluate((el: HTMLAudioElement) => { el.currentTime = el.duration - 0.05 })
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await segments(page, { wav: phrase(4444) })
  await button(page, '清空录音').click()
  await expect(send).toBeDisabled()
  await page.evaluate(final => { Object.assign((window as any).listening, { activeMs: 1000, final }) }, phrase(5555))
  await send.click()
  await expect.poll(() => detail(page)).toEqual([[1111, 2222, 3333], [5555]])
  expect(await sent(page)).toMatchObject([{ history: [], text: '附言', audio: { size: 96044 } }, { history: [], text: '', audio: { size: 32044 } }])
  await button(page, '关闭常驻麦克风').click()
  const actions = await liveCalls(page)
  expect(actions.filter(([name]: string[]) => name !== 'ReadControlListening')).toEqual([['StartControlListening', 'direct', 'zh-CN'], ['CancelControlVoice', 1]])
  expect(actions.filter((call: string[]) => call[2] === 'cut')).toHaveLength(2)
  expect(actions.filter((call: string[]) => call[2] === 'discard')).toHaveLength(1)
  expect(await page.evaluate(() => (window as any).listening.overlap)).toBe(0)
  expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))).not.toMatch(/base64Data|UklGR|blob:/)
})

test('常驻发送与在途读取串行；发送中继续录下一段；关闭时取消在途截段', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macListening(page)
  await enableDirect(page)
  await startLive(page)
  await segments(page, { wav: phrase(1000) })
  await expect(preview(page)).toBeVisible()
  await page.evaluate(() => {
    const w = window as any
    w.blockRead = true
    w.__e2eHandlers.ControlChat = async () => new Promise(resolve => { w.done = () => resolve({ text: '好的' }) })
  })
  await page.waitForFunction(() => !!(window as any).releaseRead)
  await segments(page, { wav: phrase(2000) })
  await button(page, '发送录音').click()
  expect(await sent(page)).toEqual([])
  await page.evaluate(() => (window as any).releaseRead())
  await expect.poll(() => detail(page)).toEqual([[1000, 2000]])
  await segments(page, { wav: phrase(3000) })
  await expect(page.locator('.cc-recording')).toContainText('1.0 / 60 秒')
  await expect(button(page, '发送录音')).toBeDisabled()
  await page.evaluate(() => { const w = window as any; w.blockCut = true; w.done() })
  await button(page, '发送录音').click()
  await page.waitForFunction(() => !!(window as any).releaseCut)
  await button(page, '关闭常驻麦克风').click()
  await page.evaluate(() => (window as any).releaseCut())
  await expect(button(page, '开始语音输入')).toBeEnabled()
  expect(await detail(page)).toEqual([[1000, 2000]])
  expect(await page.evaluate(() => (window as any).listening.overlap)).toBe(0)
})

test('常驻静音段不占额度、不替换试听；截图式失焦与漏报暂停后仍可续录', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macListening(page)
  await enableDirect(page)
  await startLive(page)
  await segments(page, { wav: nativeWAV() }, { wav: phrase(1234, 3) })
  await expect(preview(page)).toBeVisible()
  const url = await preview(page).getAttribute('src')
  await segments(page, { wav: phrase(0) })
  await page.waitForFunction(() => !(window as any).listening.queue.length)
  await expect(preview(page)).toHaveAttribute('src', url!)
  await preview(page).evaluate((el: HTMLAudioElement) => el.play())
  await expect(page.locator('.cc-orbit')).toContainText('暂停收音')
  await preview(page).evaluate((el: HTMLAudioElement) => {
    window.dispatchEvent(new Event('blur'))
    el.addEventListener('pause', e => e.stopImmediatePropagation(), { capture: true, once: true })
    el.pause()
    window.dispatchEvent(new Event('focus'))
  })
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await segments(page, { wav: phrase(4321) })
  await expect(page.locator('.cc-recording')).toContainText('4.0 / 60 秒')
  expect(await liveCalls(page)).toEqual([['StartControlListening', 'direct', 'zh-CN'], ['ReadControlListening', 1, 'mute'], ['ReadControlListening', 1, 'resume']])
  expect(await sent(page)).toEqual([])
  await button(page, '发送录音').click()
  await expect.poll(() => detail(page)).toEqual([[1234, 1234, 1234, 4321]])
})

test('常驻录音 60 秒暂停追加，可清空继续；无效、静音、已过期分段不能上传', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macListening(page)
  await enableDirect(page)
  await startLive(page)
  await segments(page, { wav: phrase(1280, 30) }, { wav: phrase(2560, 30), full: true })
  await expect(page.locator('.cc-recording')).toContainText('60.0 / 60 秒 · 已满')
  await expect(page.locator('.cc-orbit')).toContainText('暂停追加')
  await button(page, '清空录音').click()
  await expect(button(page, '发送录音')).toBeDisabled()
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  for (const bad of [{ wav: 'broken' }, { id: 99, wav: phrase(4000) }, { phase: 'error', issue: '设备断开' }]) {
    await segments(page, bad)
    await expect(button(page, '开启常驻麦克风')).toBeVisible()
    await expect(page.getByRole('alert')).toContainText(/格式无效|失效|设备断开/)
    await expect(preview(page)).toHaveCount(0)
    await startLive(page)
  }
  await segments(page, { wav: phrase(1111) })
  await expect(preview(page)).toBeVisible()
  await page.evaluate(() => { Object.defineProperty(document, 'hidden', { value: true }); document.dispatchEvent(new Event('visibilitychange')) })
  await expect(preview(page)).toHaveCount(0)
  await expect(button(page, '开启常驻麦克风')).toBeVisible()
  expect(await sent(page)).toEqual([])
})

test('常驻晚到授权、旧回调、切页、进入语音设置均不会激活已关闭的麦克风', async ({ page }) => {
  await start(page)
  await macListening(page)
  await toggle(page, '语音对话').click()
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.StartControlListening = () => new Promise(resolve => { w.authorize = () => resolve({ id: 86, phase: 'listening' }) })
  })
  await button(page, '开启常驻麦克风').click()
  await page.waitForFunction(() => !!(window as any).authorize)
  await button(page, '关闭常驻麦克风').click()
  await page.evaluate(() => (window as any).authorize())
  await expect.poll(() => liveCalls(page)).toContainEqual(['CancelControlVoice', 86])
  await macListening(page)
  await startLive(page)
  await page.evaluate(() => { (window as any).blockRead = true })
  await page.waitForFunction(() => !!(window as any).releaseRead)
  await nav(page, '对话').click()
  await segments(page, { text: '不能出现' })
  await page.evaluate(() => (window as any).releaseRead())
  await nav(page, '主控中心').click()
  await expect(input(page)).toHaveValue('')
  await startLive(page)
  await button(page, '语音设置').click()
  await expect.poll(() => liveCalls(page)).toContainEqual(['CancelControlVoice', 2])
  expect(await sent(page)).toEqual([])
})

for (const transport of ['web', 'wails']) {
  test(`${transport} 常驻 Web Audio：合成音轨自动分句、持续追加、说话中发送、断开即释放`, async ({ page }) => {
    await start(page, transport, 'controlAudio&nativeRecorder')
    await enableDirect(page)
    const previous = (await voiceCalls(page)).length
    await startLive(page)
    const send = button(page, '发送录音')
    const tone = (level: number) => page.evaluate(value => (window as any).setVoice(value), level)
    await page.evaluate(() => {
      const w = window as any, now = w.silentContext.currentTime
      w.steady.setValueAtTime(0.028, now)
      w.steady.setValueAtTime(0, now + 1.3)
      w.synthetic.offset.setValueAtTime(0.8, now + 1.4)
      w.synthetic.offset.setValueAtTime(0, now + 1.401)
      w.afterPulse = now + 1.9
    })
    await page.waitForFunction(() => (window as any).silentContext.currentTime > (window as any).afterPulse)
    await expect(send).toBeDisabled()
    await expect(preview(page)).toHaveCount(0)
    await tone(0.14)
    await expect(send).toBeEnabled()
    await tone(0)
    await expect(preview(page)).toBeVisible()
    const first = await preview(page).getAttribute('src')
    await tone(0.18)
    await expect(page.getByRole('meter')).not.toHaveAttribute('aria-valuenow', '0')
    await page.waitForFunction(() => (document.querySelector('.cc-recording strong')?.textContent || '').match(/^[1-9]/))
    await tone(0)
    await expect(preview(page)).not.toHaveAttribute('src', first!)
    await expect.poll(() => page.evaluate(() => (window as any).revoked)).toContain(first)
    expect(await sent(page)).toEqual([])
    // 两段都已封存，发送时没有新尾段，不能在拼接或发送时二次处理试听音频。
    await preview(page).evaluate(async (el: HTMLAudioElement) => {
      const w = window as any
      w.audition = await w.readAudition(el.src)
    })
    await send.click()
    await expect.poll(() => sent(page)).toMatchObject([{ audio: { riff: 'RIFF', rate: 16000 } }])
    expect(await page.evaluate(() => {
      const w = window as any
      const data = atob(w.__e2eCalls.find((c: any) => c.method === 'ControlChat').args[0].audio.base64Data)
      return data.length === w.audition.length && w.audition.every((v: number, i: number) => data.charCodeAt(i) === v)
    })).toBe(true)
    await expect(send).toBeDisabled()
    await expect(page.locator('.cc-orbit')).toContainText('聆听中')
    await tone(0.12)
    await expect(send).toBeEnabled()
    await expect(preview(page)).toHaveCount(0)
    await send.click()
    await tone(0)
    await expect.poll(() => sent(page)).toHaveLength(2)
    expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(1)
    await page.evaluate(() => (window as any).silentTrack.dispatchEvent(new Event('ended')))
    await expect(page.getByRole('alert')).toContainText('断开')
    expect(await page.evaluate(() => (window as any).silentTrack.readyState)).toBe('ended')
    await expect(preview(page)).toHaveCount(0)
    if (transport === 'web') expect(await voiceCalls(page)).toEqual([])
    else expect((await voiceCalls(page)).slice(previous)).toEqual([['ControlMicrophoneInfo']])
    expect(await micRequests(page)).toEqual(transport === 'web' ? [] : [['ConfirmMicrophoneAccess']])
    await page.evaluate(() => (window as any).silentContext.close())
  })
}

test('Web 常驻听写缺少能力或离线包仍检查设备，每次仅打开一次并立即释放', async ({ page }) => {
  await start(page, 'web')
  await toggle(page, '语音对话').click()
  await button(page, '开启常驻麦克风').click()
  await expect(page.getByRole('alert')).toContainText('不支持本机连续听写')
  await expect(page.locator('.cc-orbit')).toContainText('麦克风可用 · 听写不可用')
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 1, releases: 1, recorders: 0 })
  await page.evaluate(() => {
    const w = window as any
    Object.defineProperty(w.SpeechRecognition.prototype, 'continuous', { writable: true, value: false })
    w.voiceTest.mode = 'offline'
  })
  await button(page, '开启常驻麦克风').click()
  await expect(page.getByRole('alert')).toContainText('离线语言包不可用')
  expect(await page.evaluate(() => (window as any).voiceTest)).toMatchObject({ starts: 2, releases: 2, recorders: 0, requests: [{ audio: true }, { audio: true }] })
  expect(await sent(page)).toEqual([])
  expect(await micRequests(page)).toEqual([])
  expect(await voiceCalls(page)).toEqual([])
})

async function startOfflineDictation(page: Page) {
  await start(page, 'web', 'nativeRecorder')
  await toggle(page, '语音对话').click()
  await page.evaluate(() => {
    const w = window as any
    Object.defineProperty(w.SpeechRecognition.prototype, 'continuous', { writable: true, value: false })
    w.engines = []
    w.SpeechRecognition.available = async (options: any) => options.processLocally && w.offlineOK ? 'available' : 'unavailable'
    w.SpeechRecognition.prototype.start = function(track: MediaStreamTrack) {
      if (!this.processLocally || !this.continuous || !track || track === w.silentTrack || track.readyState !== 'live') throw new Error('invalid local track')
      if (w.localTrack && w.localTrack !== track) throw new Error('replaced track')
      w.engines.push(this)
      w.localEngine = this
      w.localTrack = track
      this.onstart()
    }
  })
  await page.evaluate(() => { (window as any).offlineOK = true })
  await startLive(page)
}

test('Web 离线听写反复无人说话不算应用中断；之后仍接收同条音轨上的第一句', async ({ page }) => {
  await startOfflineDictation(page)
  for (let i = 0; i < 5; i++) {
    await page.evaluate(() => (window as any).localEngine.onerror({ error: 'no-speech' }))
    await expect.poll(() => page.evaluate(() => (window as any).engines.length)).toBe(i + 2)
  }
  await page.evaluate(() => (window as any).localEngine.onresult({ resultIndex: 0, results: [{ isFinal: true, 0: { transcript: '还在吗' } }] }))
  await expect(input(page)).toHaveValue('还在吗')
  expect(await sent(page)).toEqual([])
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(1)
  await button(page, '关闭常驻麦克风').click()
  await page.evaluate(() => (window as any).silentContext.close())
})

test('Web 常驻本机听写仅使用离线、连续、已确认可用的音轨，不重复写入最终结果', async ({ page }) => {
  await startOfflineDictation(page)
  await page.evaluate(() => {
    const w = window as any, engine = w.localEngine
    const results = [{ isFinal: true, 0: { transcript: '你好' } }, { isFinal: false, 0: { transcript: '不要写' } }]
    engine.onresult({ resultIndex: 0, results })
    results[1] = { isFinal: true, 0: { transcript: '第二句' } }
    engine.onresult({ resultIndex: 0, results })
  })
  await expect(input(page)).toHaveValue('你好 第二句')
  for (const [index, reason] of ['end', 'no-speech', 'aborted'].entries()) {
    await page.evaluate(reason => {
      const engine = (window as any).localEngine
      if (reason !== 'end') engine.onerror({ error: reason })
      engine.onend()
    }, reason)
    await expect.poll(() => page.evaluate(() => (window as any).engines.length)).toBe(index + 2)
  }
  await page.evaluate(() => {
    const w = window as any
    const result = (transcript: string) => ({ resultIndex: 0, results: [{ isFinal: true, 0: { transcript } }] })
    w.engines[1].onresult(result('旧回调'))
    w.engines[2].onerror({ error: 'not-allowed' })
    w.localEngine.onresult(result('第三句'))
  })
  await expect(input(page)).toHaveValue('你好 第二句 第三句')
  expect(await page.evaluate(() => (window as any).voiceTest.starts)).toBe(1)
  await button(page, '关闭常驻麦克风').click()
  expect(await page.evaluate(() => { const w = window as any; return [w.silentTrack.readyState, w.localTrack.readyState, w.voiceTest.aborts] })).toEqual(['ended', 'ended', 1])
  expect(await sent(page)).toEqual([])
  expect(await voiceCalls(page)).toEqual([])
  await page.evaluate(() => (window as any).silentContext.close())
})

test('常驻权限被拒或授权晚到时不录音、不提交；Windows 使用 WebView 提示', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await enableDirect(page)
  await page.evaluate(() => { (window as any).voiceTest.mode = 'device:NotAllowedError' })
  await button(page, '开启常驻麦克风').click()
  await expect(page.getByRole('alert')).toContainText('Windows')
  await expect(button(page, '打开 Windows 麦克风设置')).toBeVisible()
  await page.evaluate(() => { (window as any).voiceTest.mode = 'waiting' })
  await button(page, '开启常驻麦克风').click()
  await page.waitForFunction(() => !!(window as any).resumeMic)
  await toggle(page, '语音对话').click()
  await page.evaluate(() => (window as any).resumeMic())
  await expect.poll(() => page.evaluate(() => (window as any).voiceTest.releases)).toBe(1)
  expect(await sent(page)).toEqual([])
})

test('常驻 WebView 隐藏到托盘主动释放音轨，不依赖页面可见性变化', async ({ page }) => {
  await start(page, 'wails', 'controlAudio&nativeRecorder')
  await enableDirect(page)
  await startLive(page)
  await page.evaluate(() => (window as any).__e2eEmit('control:window-hidden', {}))
  await expect(button(page, '开启常驻麦克风')).toBeVisible()
  expect(await page.evaluate(() => (window as any).silentTrack.readyState)).toBe('ended')
  await expect(page.getByRole('alert')).toContainText('页面已隐藏')
  await page.evaluate(() => (window as any).silentContext.close())
  expect(await sent(page)).toEqual([])
})

test('常驻直发显示接收方、窄屏可关闭和手动发送；切换模型丢弃未发录音', async ({ page }, info) => {
  await start(page, 'wails', 'controlAudio&defaultSessionModel')
  await macListening(page)
  await enableDirect(page)
  await chooseControlModel(page, 'E2E Model')
  await startLive(page)
  await segments(page, { wav: phrase(1199) })
  await expect(page.locator('.cc-recording')).toContainText('接收方：E2E Provider · e2e-model（https://api.example.test/v1）')
  await expect(preview(page)).toBeVisible()
  const url = await preview(page).getAttribute('src')
  for (const [width, height] of [[320, 568], [360, 780], [740, 320], [1280, 800]]) {
    await page.setViewportSize({ width, height })
    await expect.poll(() => page.locator('.cc-console').evaluate(el => {
      const core = el.querySelector('.cc-core')!
      const controls = ['.cc-send-audio', '.cc-source button', '.cc-recording audio'].map(s => el.querySelector(s)!.getBoundingClientRect())
      const rect = core.getBoundingClientRect()
      return el.scrollWidth <= el.clientWidth + 1 && core.scrollWidth <= core.clientWidth + 1 &&
        controls.every(r => r.left >= 0 && r.right <= innerWidth + 1 && r.top >= rect.top - 1 && r.bottom <= rect.bottom + 1)
    })).toBe(true)
    if (width === 320 || width === 1280 || height === 320) await page.screenshot({ path: info.outputPath(`live-${width}.png`) })
  }
  await chooseControlModel(page, 'Claude 测试')
  await expect(preview(page)).toHaveCount(0)
  await expect(button(page, '开启常驻麦克风')).toBeVisible()
  expect(await page.evaluate(() => (window as any).revoked)).toContain(url)
  expect(await liveCalls(page)).toContainEqual(['CancelControlVoice', 1])
  expect(await sent(page)).toEqual([])
})

test('常驻听写和录音仅手动发送时携带已开启的 Bash，语音不会自动提交命令申请', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macListening(page)
  await page.evaluate(() => {
    const w = window as any
    w.__e2eHandlers.EnableControlBash = async () => ({ shell: 'zsh', workDir: '/mock', id: 'mock-only' })
    w.__e2eHandlers.DisableControlBash = async () => {}
    w.__e2eHandlers.ControlChatWithBash = async () => ({ text: '已收到' })
  })
  await toggle(page, '主控 Bash').click()
  await button(page, '开启免审批 Bash').click()
  await expect(toggle(page, '主控 Bash')).toBeChecked()
  await toggle(page, '语音对话').click()
  await startLive(page)
  await segments(page, { text: '执行命令 printf test' })
  await expect(input(page)).toHaveValue('执行命令 printf test')
  const requests = () => page.evaluate(() => (window as any).__e2eCalls.filter((c: any) => c.method === 'ControlChatWithBash').map((c: any) => c.args))
  await expect(page.locator('.cc-core')).not.toContainText('听写草稿')
  expect(await requests()).toEqual([])
  await button(page, '发送主控消息').click()
  await expect.poll(requests).toMatchObject([['mock-only', { text: '执行命令 printf test' }]])
  await button(page, '关闭常驻麦克风').click()
  await page.locator('.cc-source .ant-select').click()
  await page.locator('.ant-select-item-option:visible').filter({ hasText: '音频直发' }).click()
  await startLive(page)
  await segments(page, { wav: phrase(2299) })
  expect(await requests()).toHaveLength(1)
  await button(page, '发送录音').click()
  await expect.poll(requests).toHaveLength(2)
  const [grant, req] = (await requests())[1]
  expect(grant).toBe('mock-only')
  expect(Buffer.from(req.audio.base64Data, 'base64').readInt16LE(44)).toBe(2299)
  expect(await page.evaluate(() => (window as any).__e2eCalls.filter((c: any) => /^(ControlChat|RequestControlCommand)$/.test(c.method)))).toEqual([])
})

test('常驻试听封存说话中的尾段，不打断播放；暂停后试听和发送均含新段', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macListening(page)
  await enableDirect(page)
  await startLive(page)
  await segments(page, { wav: phrase(1200, 3) })
  await expect(preview(page)).toBeVisible()
  const original = await preview(page).getAttribute('src')
  await page.evaluate(final => { Object.assign((window as any).listening, { activeMs: 1000, final }) }, phrase(2400))
  await expect(page.locator('.cc-recording')).toContainText('4.0 / 60 秒')
  await preview(page).evaluate((el: HTMLAudioElement) => el.play())
  await expect(page.locator('.cc-orbit')).toContainText('暂停收音')
  await expect(preview(page)).toHaveAttribute('src', original!)
  await expect(preview(page)).toHaveJSProperty('paused', false)
  await preview(page).evaluate((el: HTMLAudioElement) => el.pause())
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await expect(preview(page)).not.toHaveAttribute('src', original!)
  await expect(preview(page)).toHaveJSProperty('duration', 4)
  expect(await page.evaluate(() => (window as any).revoked)).toContain(original)
  expect(await sent(page)).toEqual([])
  await button(page, '发送录音').click()
  await expect.poll(() => detail(page)).toEqual([[1200, 1200, 1200, 2400]])
  await button(page, '关闭常驻麦克风').click()
  expect(await page.evaluate(() => (window as any).listening.starts)).toBe(1)
})

test('Web 常驻快速中断和空白结果有限重试，服务不稳定时明确停止', async ({ page }) => {
  await startOfflineDictation(page)
  for (let i = 1; i <= 4; i++) {
    await expect.poll(() => page.evaluate(() => (window as any).engines.length)).toBe(i)
    await page.evaluate(() => {
      const engine = (window as any).localEngine
      engine.onresult({ resultIndex: 0, results: [{ isFinal: true, 0: { transcript: ' ' } }] })
      engine.onerror({ error: 'aborted' })
      engine.onend()
    })
  }
  await expect(page.getByRole('alert')).toContainText('反复中断')
  await expect(input(page)).toHaveValue('')
  expect(await page.evaluate(() => { const w = window as any; return [w.engines.length, w.voiceTest.starts, w.silentTrack.readyState] })).toEqual([4, 1, 'ended'])
  await page.evaluate(() => (window as any).silentContext.close())
})

for (const mode of ['取消', '离线能力撤销', '权限撤销']) {
  test(`Web 常驻${mode}阻止再次激活或转入云端`, async ({ page }) => {
    await startOfflineDictation(page)
    await page.evaluate(mode => {
      const w = window as any
      if (mode === '取消') {
        w.localEngine.onend()
        document.querySelector<HTMLButtonElement>('.cc-source button.ant-btn-dangerous')!.click()
      } else if (mode === '离线能力撤销') {
        w.offlineOK = false
        w.localEngine.onerror({ error: 'no-speech' })
      } else w.localEngine.onerror({ error: 'not-allowed' })
      w.localEngine.onend()
    }, mode)
    await expect(button(page, '开启常驻麦克风')).toBeVisible()
    if (mode !== '取消') await expect(page.getByRole('alert')).toBeVisible()
    await page.waitForTimeout(450) // 覆盖第一次重连延时，验证没有迟到的重新启动。
    expect(await page.evaluate(() => { const w = window as any; return [w.engines.length, w.voiceTest.starts, w.silentTrack.readyState, w.localTrack.readyState] })).toEqual([1, 1, 'ended', 'ended'])
    expect(await sent(page)).toEqual([])
    await page.evaluate(() => (window as any).silentContext.close())
  })
}

test('常驻面板和播报互不提前恢复；运行详情收起或变宽后沿用同一设备', async ({ page }) => {
  await start(page)
  await macListening(page)
  await toggle(page, '语音对话').click()
  await startLive(page)
  await page.evaluate(() => {
    const w = window as any
    w.voiceTest.hold = true
    w.__e2eHandlers.ControlChat = async () => ({ proposal: 'sessions' })
  })
  await input(page).fill('请回答这个问题')
  await button(page, '发送主控消息').click()
  await expect.poll(() => speech(page)).toHaveLength(1)
  await page.getByRole('log').getByRole('button', { name: /切换会话/ }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('.cc-mic-pause')).toContainText('暂停收音')
  await page.evaluate(() => (window as any).currentSpeech.onend())
  await expect(button(page, '停止播报')).toHaveCount(0)
  await segments(page, { text: '恢复后' })
  await expect(input(page)).toHaveValue('')
  await dialog.locator('.ant-modal-close').click()
  await expect(dialog).toHaveCount(0)
  await expect(input(page)).toHaveValue('恢复后')
  await page.setViewportSize({ width: 660, height: 820 })
  const details = page.locator('.cc-expand')
  await details.click()
  await expect(page.locator('.cc-mic-pause')).toContainText('暂停收音')
  await details.click()
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await details.click()
  await expect(page.locator('.cc-mic-pause')).toContainText('暂停收音')
  await page.setViewportSize({ width: 1440, height: 900 })
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  const actions = await liveCalls(page)
  expect(actions.map((a: any[]) => a[0] === 'ReadControlListening' ? a[2] : a[0])).toEqual(['StartControlListening', 'mute', 'resume', 'mute', 'resume', 'mute', 'resume'])
  await button(page, '关闭常驻麦克风').click()
})

test('常驻查看审批与回答时暂停，可在弹窗直接关闭，退出弹窗不重新激活', async ({ page }) => {
  await start(page)
  await macListening(page)
  await toggle(page, '语音对话').click()
  await startLive(page)
  await page.evaluate(() => {
    const w = window as any, sessionId = 'e2e-session'
    const approvals = [{ sessionId, requestId: 'a1', toolName: 'write' }]
    const asks = [{ sessionId, requestId: 'q1' }]
    w.__e2eHandlers.ControlStatus = async () => ({ running: 0, queued: 0, tasks: [], approvals, asks })
    w.__e2eHandlers.PendingInteractions = async () => ({ sessionId, approvals: [{ ...approvals[0], policy: 'write', arguments: '{}' }], asks: [{ ...asks[0], question: '示例问题', options: ['甲'] }] })
  })
  await button(page, '刷新运行状态').click()
  const dialog = page.getByRole('dialog')
  const right = page.locator('.cc-right')
  await right.getByRole('button', { name: /查看并审批/ }).click()
  await expect(dialog.locator('.cc-mic-pause')).toContainText('暂停收音')
  await dialog.locator('.ant-modal-close').click()
  await expect(dialog).toHaveCount(0)
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await right.getByRole('button', { name: /查看并回答/ }).click()
  await expect(dialog.locator('.cc-mic-pause')).toContainText('暂停收音')
  await dialog.getByRole('button', { name: '关闭常驻麦克风' }).click()
  await dialog.locator('.ant-modal-close').click()
  await expect(button(page, '开启常驻麦克风')).toBeVisible()
  expect(await liveCalls(page)).toEqual([['StartControlListening', 'local', 'zh-CN'], ['ReadControlListening', 1, 'mute'], ['ReadControlListening', 1, 'resume'], ['ReadControlListening', 1, 'mute'], ['CancelControlVoice', 1]])
  expect(await page.evaluate(() => (window as any).__e2eCalls.some((c: any) => /ResolveAsk|ResolveApproval|ControlChat/.test(c.method)))).toBe(false)
})

test('会话工具二级弹窗保留暂停状态和关麦入口，关闭不改会话设置', async ({ page }) => {
  await start(page)
  await macListening(page)
  await toggle(page, '语音对话').click()
  await startLive(page)
  await input(page).fill('管理会话工具')
  await input(page).press('Enter')
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('.cc-mic-pause')).toContainText('暂停收音')
  await dialog.locator('.ant-select').filter({ has: page.getByLabel('目标会话', { exact: true }) }).click()
  await page.locator('.ant-select-item-option:visible').filter({ hasText: 'E2E 会话' }).click()
  await expect(dialog).toContainText('系统工具管理')
  await expect(dialog.locator('.cc-mic-pause')).toContainText('暂停收音')
  await dialog.getByRole('button', { name: '关闭常驻麦克风' }).click()
  await dialog.locator('.ant-modal-close').click()
  await expect(dialog).toHaveCount(0)
  await expect(button(page, '开启常驻麦克风')).toBeVisible()
  expect(await liveCalls(page)).toEqual([['StartControlListening', 'local', 'zh-CN'], ['ReadControlListening', 1, 'mute'], ['CancelControlVoice', 1]])
  expect(await page.evaluate(() => (window as any).__e2eCalls.some((c: any) => /SaveSessionPreferences/.test(c.method)))).toBe(false)
})

test('常驻试听在主控面板内结束，只有关闭面板才恢复收音', async ({ page }) => {
  await start(page, 'wails', 'controlAudio')
  await macListening(page)
  await input(page).fill('运行状态')
  await input(page).press('Enter')
  const status = page.getByRole('log').getByRole('button', { name: /运行状态/ })
  await expect(status).toBeVisible()
  await enableDirect(page)
  await startLive(page)
  await segments(page, { wav: phrase(1200, 8) })
  await preview(page).evaluate((el: HTMLAudioElement) => el.play())
  await expect(page.locator('.cc-orbit')).toContainText('播放中 · 暂停收音')
  await status.click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('.cc-mic-pause')).toContainText('暂停收音')
  await page.locator('.cc-recording audio').evaluate((el: HTMLAudioElement) => {
    el.pause()
    el.dispatchEvent(new Event('ended'))
  })
  await expect(dialog.locator('.cc-mic-pause')).toContainText('暂停收音')
  await dialog.locator('.ant-modal-close').click()
  await expect(page.locator('.cc-orbit')).toContainText('聆听中')
  await button(page, '关闭常驻麦克风').click()
  expect(await liveCalls(page)).toEqual([['StartControlListening', 'direct', 'zh-CN'], ['ReadControlListening', 1, 'mute'], ['ReadControlListening', 1, 'resume'], ['CancelControlVoice', 1]])
  expect(await sent(page)).toEqual([])
})
