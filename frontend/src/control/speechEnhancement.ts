// 只处理已重采样的 16 kHz 录音，不裁剪时间轴。每段独立估计噪声，不能跨会话沿用。
const rate = 16000
const size = 512 // 32 ms，半帧交叠
const hop = size / 2
const windowFn = Float64Array.from({ length: size }, (_, i) => Math.sin(Math.PI * (i + 0.5) / size))
const cosine = Float64Array.from({ length: hop }, (_, i) => Math.cos(2 * Math.PI * i / size))
const sine = Float64Array.from({ length: hop }, (_, i) => Math.sin(2 * Math.PI * i / size))

export function enhanceSpeech(channels: Float32Array[]) {
  const length = channels[0]?.length
  if (!length || length > rate * 60 || channels.some(c => !(c instanceof Float32Array) || c.length !== length)) {
    throw new Error('无效的麦克风声道或录音时长。')
  }
  const mono = highPass(channels, length)
  // 用整段中较安静的完整帧，不能假定用户开始讲话前留了静音。
  const frames = frameLevels(mono)
  const quiet = frames.slice(0, Math.floor(frames.length / 5))
  const floor = quiet.length ? quiet[quiet.length - 1].rms : 0
  // 静音或极短的片段不足以建立噪声谱，不做频谱扣减。
  const output = floor > 0.00003 ? suppressNoise(mono, quiet) : mono

  // 以持续的响度而非单个峰值确定增益。均匀噪声、静音和短促点击不应被放大。
  const clean = output === mono ? frames : frameLevels(output)
  const loud = clean[clean.length - 3]?.rms ?? 0
  const background = clean[quiet.length - 1]?.rms ?? 0
  const varied = loud > Math.max(0.0007, background * 1.8) &&
    clean.some(f => f.rms > loud * 0.15 && f.rms < loud * 0.7)
  const boost = varied ? Math.min(8, Math.max(1, 0.08 / loud)) : 1
  let peak = 0
  for (const value of output) peak = Math.max(peak, Math.abs(value))
  if (!Number.isFinite(peak)) throw new Error('录音包含无效的采样值。')
  // 最高约 +18 dB；即使出现突发峰值，也始终为 PCM16 留出余量。
  const gain = peak * boost > 0.94 ? 0.94 / peak : boost
  if (gain > 1 && background > 0) boostVoice(output, clean, background, gain)
  else if (gain !== 1) {
    for (let i = 0; i < length; i++) output[i] *= gain
  }
  return output
}

// 仅在有语音的部分施加额外增益。前看保护句首，缓慢释放保护尾音，帧间插值避免音量跳变。
function boostVoice(samples: Float32Array, levels: { start: number; rms: number }[], background: number, gain: number) {
  const envelope = new Float32Array(levels.length + 1)
  for (const { start, rms } of levels) {
    envelope[start / size] = Math.max(0, Math.min(1, (rms / background - 1.35) / 1.65))
  }
  for (let i = 1; i < envelope.length; i++) envelope[i] = Math.max(envelope[i], 0.82 * envelope[i - 1])
  for (let i = envelope.length - 2; i >= 0; i--) envelope[i] = Math.max(envelope[i], 0.75 * envelope[i + 1])
  for (let i = 0; i < samples.length; i++) {
    const frame = Math.floor(i / size)
    const next = Math.min(frame + 1, envelope.length - 1)
    const weight = envelope[frame] + (envelope[next] - envelope[frame]) * (i / size - frame)
    samples[i] *= 1 + (gain - 1) * weight
  }
}

function frameLevels(samples: Float32Array) {
  const frames: { start: number; rms: number }[] = []
  for (let start = 0; start + size <= samples.length; start += size) {
    let power = 0
    for (let i = start; i < start + size; i++) power += samples[i] * samples[i]
    frames.push({ start, rms: Math.sqrt(power / size) })
  }
  return frames.sort((a, b) => a.rms - b.rms)
}

// 四阶 Butterworth 高通：较陡的过渡带压低 50/60 Hz 嗡声，同时保留更多低音人声。
function highPass(channels: Float32Array[], length: number) {
  const output = new Float32Array(length)
  for (const channel of channels) {
    for (let i = 0; i < length; i++) output[i] += channel[i] / channels.length
  }
  const k = Math.tan(Math.PI * 95 / rate)
  for (const damping of [Math.sqrt(2 + Math.SQRT2), Math.sqrt(2 - Math.SQRT2)]) {
    const b = 1 / (1 + damping * k + k * k)
    const a1 = 2 * (1 - k * k) * b, a2 = (1 - damping * k + k * k) * b
    let x1 = output[0], x2 = x1, y1 = 0, y2 = 0
    for (let i = 0; i < length; i++) {
      const x = output[i]
      const y = b * (x - 2 * x1 + x2) + a1 * y1 - a2 * y2
      output[i] = y
      x2 = x1; x1 = x; y2 = y1; y1 = y
    }
  }
  return output
}

function suppressNoise(input: Float32Array, quiet: { start: number }[]) {
  const output = new Float32Array(input.length)
  const real = new Float64Array(size), imag = new Float64Array(size)
  const noise = new Float64Array(hop + 1), power = new Float64Array(hop + 1)
  const previous = new Float64Array(hop + 1)
  const estimate = new Float64Array(hop + 1)
  function analyse(start: number) {
    for (let i = 0; i < size; i++) {
      const sample = input[start + i] ?? 0
      real[i] = windowFn[i] * sample
    }
    imag.fill(0)
    fft(real, imag, false)
    for (let i = 0; i <= hop; i++) power[i] = real[i] * real[i] + imag[i] * imag[i]
  }
  for (const { start } of quiet) {
    analyse(start)
    for (let i = 0; i <= hop; i++) noise[i] += power[i] / quiet.length
  }
  // 按频带估计信噪比，结合上一帧保留下来的信号，避免整帧压低轻声或逐个频点硬切。
  for (let start = -hop; start < input.length; start += hop) {
    analyse(start)
    for (let i = 0; i <= hop; i++) {
      const left = Math.max(0, i - 1), right = Math.min(hop, i + 1)
      const p = power[left] + 2 * power[i] + power[right]
      const n = noise[left] + 2 * noise[i] + noise[right]
      const ratio = p / (n + 1e-16)
      const snr = 0.78 * estimate[i] + 0.22 * Math.max(0, ratio - 1)
      const mask = Math.max(0.12, snr / (1 + snr))
      estimate[i] = mask * mask * ratio
      const gain = previous[i] = Math.max(mask, 0.55 * previous[i] + 0.45 * mask)
      real[i] *= gain; imag[i] *= gain
      if (i > 0 && i < hop) {
        real[size - i] *= gain; imag[size - i] *= gain
      }
    }
    fft(real, imag, true)
    // 正反变换使用同一正弦窗，半帧错开的窗平方相加为 1。首尾补零，不丢字、不延长。
    for (let i = Math.max(0, -start); i < size && start + i < input.length; i++) {
      output[start + i] += real[i] * windowFn[i] / size
    }
  }
  return output
}

// 固定长度、原地基 2 FFT；反变换的 1/size 在叠加时处理。
function fft(real: Float64Array, imag: Float64Array, inverse: boolean) {
  for (let i = 1, j = 0; i < size; i++) {
    let bit = hop
    while (j & bit) { j ^= bit; bit >>= 1 }
    j ^= bit
    if (i < j) {
      const r = real[i], x = imag[i]
      real[i] = real[j]; imag[i] = imag[j]
      real[j] = r; imag[j] = x
    }
  }
  for (let half = 1; half < size; half *= 2) {
    const step = hop / half
    for (let start = 0; start < size; start += half * 2) {
      for (let i = start, k = 0; i < start + half; i++, k += step) {
        const j = i + half, c = cosine[k], s = inverse ? sine[k] : -sine[k]
        const r = c * real[j] - s * imag[j], x = c * imag[j] + s * real[j]
        real[j] = real[i] - r; imag[j] = imag[i] - x
        real[i] += r; imag[i] += x
      }
    }
  }
}
