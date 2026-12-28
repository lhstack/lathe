// 单一 16 kHz、单声道输入。采集和截段在同一音频线程顺序执行，不把连续原音发给页面。
class ListeningProcessor extends AudioWorkletProcessor {
  constructor({ processorOptions: { source } }) {
    super()
    this.direct = source === 'direct'
    this.capacity = sampleRate * (this.direct ? 60 : 30)
    this.samples = source === 'local' ? null : new Float32Array(this.capacity)
    this.muted = false
    this.taken = this.floor = 0
    this.resetPhrase()
    this.frames = this.level = 0
    this.port.onmessage = ({ data }) => this.read(data)
  }

  resetPhrase() {
    this.size = this.silent = this.window = 0
    this.block = this.sum = this.energy = 0
    this.speech = false
  }

  process(inputs, outputs) {
    const input = inputs[0]?.[0]
    if (!input?.length) return true
    this.frames++
    if (this.muted) return true
    // 浏览器听写自带分句，计量窗口到上限也不能切断其离线音轨。
    if (!this.samples) outputs[0][0].set(input)
    const capacity = this.capacity - this.taken
    const count = Math.min(input.length, capacity - this.size)
    if (!count) return true
    let energy = 0
    for (let i = 0; i < count; i++) {
      const value = input[i]
      if (this.samples) this.samples[this.size] = value
      this.size++
      this.sum += value
      this.energy += value * value
      energy += value * value
      if (++this.block === sampleRate * 0.02 || this.size === capacity) this.trackSpeech(capacity)
    }
    if (!Number.isFinite(energy)) throw new Error('Invalid microphone samples')
    const rms = Math.sqrt(energy / count)
    this.level = Math.max(this.level, Math.min(100, Math.round(100 + 40 * Math.log10(rms))))
    return true
  }

  // 与 control_pcm_darwin.m 使用相同的 20 ms 窗口、起伏判断和噪声底。
  trackSpeech(capacity) {
    const mean = this.sum / this.block
    const rms = Math.sqrt(Math.max(0, this.energy / this.block - mean * mean))
    const gate = this.speech ? Math.max(0.003, this.floor * 1.4) : Math.max(0.0045, this.floor * 2)
    if (rms < gate) {
      this.floor += (rms - this.floor) * 0.08
      this.silent += this.block
      this.window = 0
    } else {
      this.window++
      if (this.window === 2) this.low = this.high = rms
      if (this.window > 2) {
        this.low = Math.min(this.low, rms)
        this.high = Math.max(this.high, rms)
      }
      if (this.window >= 4 && this.high > this.low * 1.35) {
        this.speech = true
        this.window = 0
      } else if (this.window >= (this.speech ? 15 : 7)) {
        this.floor = (this.low + this.high) / 2
        this.window = 0
      }
      this.silent = 0
    }
    this.block = this.sum = this.energy = 0
    if (!this.speech && !this.window) {
      const keep = Math.min(sampleRate * 0.18, capacity >> 1)
      if (this.size > keep) {
        this.samples?.copyWithin(0, this.size - keep, this.size)
        this.size = keep
      }
      this.silent = Math.min(this.silent, keep)
    }
  }

  read(action) {
    if (action === 'mute') this.muted = true
    if (action === 'resume') this.muted = false
    let pcm
    const limit = this.size + this.taken === this.capacity
    const cut = action === 'cut', discard = action === 'discard'
    const speech = this.speech || (limit && this.window && this.taken && this.size < sampleRate * 0.08)
    const length = this.size - Math.max(0, this.silent - sampleRate * 0.2)
    if (this.samples) {
      if (!discard && speech && (cut || this.muted || limit || this.silent >= sampleRate)) {
        pcm = this.samples.slice(0, length)
        if (this.direct) this.taken += pcm.length
      }
    }
    if (pcm || discard || cut || this.muted || limit || (!this.samples && this.silent >= sampleRate)) this.resetPhrase()
    if (discard || cut) this.taken = 0
    this.port.postMessage({ pcm, frames: this.frames, level: this.muted ? 0 : this.level,
      full: this.direct && this.taken === this.capacity,
      activeMs: this.speech ? Math.ceil(length * 1000 / sampleRate) : 0,
    }, pcm ? [pcm.buffer] : [])
    this.level = 0
  }
}
registerProcessor('lathe-listening', ListeningProcessor)
