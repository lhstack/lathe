import { env, pipeline } from '@huggingface/transformers'
import { modelFiles, loadModel, repo, verified } from './whisperModel'

// Worker 生命周期由调用方持有。常驻分段串行复用同一次校验和推理管线，不缓存输入音频。
let model: ReturnType<typeof initialize> | undefined

async function initialize() {
  const files = await loadModel()
  for (const [path, size, hash] of modelFiles) {
    if (!files || !await verified(files[path], size, hash)) return
  }
  env.allowRemoteModels = false
  env.allowLocalModels = true
  env.useBrowserCache = false
  env.useCustomCache = true
  env.localModelPath = '/whisper/'
  const root = `${env.localModelPath}${repo}/`
  env.customCache = {
    match: async (path: string) => {
      const file = path.startsWith(root) && files?.[path.slice(root.length)]
      return file ? new Response(file) : new Response(null, { status: 404 })
    },
    put: async () => { throw new Error('只读模型') },
  }
  const wasm = env.backends.onnx.wasm!
  wasm.numThreads = 1
  wasm.proxy = false
  // WKWebView 自定义协议不能依赖 ORT 的同源推断，模块和二进制均显式指向构建资源。
  wasm.wasmPaths = {
    mjs: new URL('../../node_modules/onnxruntime-web/dist/ort-wasm-simd-threaded.mjs', import.meta.url).href,
    wasm: new URL('../../node_modules/onnxruntime-web/dist/ort-wasm-simd-threaded.wasm', import.meta.url).href,
  }
  return pipeline('automatic-speech-recognition', repo, { device: 'wasm', dtype: 'q8', local_files_only: true })
}

self.onmessage = async ({ data }: MessageEvent<{ wav: ArrayBuffer; language: 'zh' | 'en' }>) => {
  try {
    const asr = await (model ??= initialize())
    if (!asr) {
      self.postMessage({ error: '本地模型缺失或校验失败，请在语音设置中重新下载。' })
      return
    }
    // 这里只接收 capture.ts 生成的 44 字节头、16 kHz 单声道 PCM16 WAV。
    const pcm = new DataView(data.wav, 44)
    const samples = new Float32Array(pcm.byteLength / 2)
    for (let i = 0; i < samples.length; i++) samples[i] = pcm.getInt16(i * 2, true) / 32768
    const output = await asr(samples, { language: data.language, task: 'transcribe', chunk_length_s: 30, stride_length_s: 4 })
    self.postMessage({ result: Array.isArray(output) ? output.map(line => line.text).join(' ') : output.text })
  } catch {
    self.postMessage({ error: '本机 Whisper 识别失败，请检查浏览器 WebAssembly 支持和可用内存。录音未上传。' })
  }
}
