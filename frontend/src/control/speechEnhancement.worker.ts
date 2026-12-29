import { enhanceSpeech } from './speechEnhancement'

self.onmessage = ({ data }: MessageEvent<Float32Array[]>) => {
  try {
    const result = enhanceSpeech(data)
    self.postMessage({ result }, { transfer: [result.buffer] })
  } catch (error) {
    self.postMessage({ error: error instanceof Error ? error.message : '无法处理录音。' })
  }
}
