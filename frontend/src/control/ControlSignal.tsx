import { memo } from 'react'

// 静态光纤在模块加载时生成一次；只有中心电平随采集刷新。
const filaments = Array.from({ length: 26 }, (_, i) => {
  const offset = i * Math.PI / 13
  const points = Array.from({ length: 144 }, (_, j) => {
    const a = j * Math.PI / 72
    const r = 78 + 13 * Math.sin(3 * a + offset) + 6 * Math.cos(5 * a - offset) + 4 * Math.cos(offset)
    return `${(r * Math.cos(a)).toFixed(2)},${(r * Math.sin(a)).toFixed(2)}`
  })
  return <polygon key={i} points={points.join(' ')} opacity={0.22 + 0.14 * Math.cos(offset)} />
})

const dial = <svg viewBox="-160 -160 320 320" fill="none" stroke="currentColor" aria-hidden="true">
  <circle r="152" opacity=".14" />
  <circle r="145" strokeWidth="5" strokeDasharray="1 5" pathLength="900" opacity=".48" />
  <circle r="142" strokeWidth="10" strokeDasharray="1 29" pathLength="900" />
  <g className="cc-rotor">
    <circle r="132" opacity=".3" />
    <circle r="132" strokeWidth="2" strokeDasharray="76 8 4 12 12 158" pathLength="810" />
    <circle r="121" strokeWidth="4" strokeDasharray="2 60 2 3 2 3 2 126" pathLength="800" opacity=".7" />
    <circle cx="0" cy="-132" r="3" fill="currentColor" />
  </g>
  <circle r="110" strokeDasharray="2 5" opacity=".42" />
  <g className="cc-fibres" strokeWidth=".8">{filaments}</g>
  <circle r="47" strokeDasharray="1 3" opacity=".7" />
  <circle r="40" opacity=".27" />
</svg>

export default memo(function ControlSignal({ level }: { level?: number }) {
  return <div className="cc-sphere" aria-hidden="true">
    {dial}
    {level === undefined ? <i /> : <div className="cc-wave">
      {[0.28, 0.6, 0.43, 0.85, 1, 0.65, 0.83, 0.51, 0.28].map((weight, i) =>
        <b key={i} style={{ height: `${6 + weight * level * 0.94}%` }} />)}
    </div>}
  </div>
})
