/** 只平滑大步滚轮。触控板的细粒度输入、缩放、横滚、键盘和触摸继续交给浏览器。 */
export function wheelScroll(el: HTMLElement, accepts: (target: Element, down: boolean) => boolean) {
  let frame = 0
  let remaining = 0
  let carry = 0
  let started = 0
  let previous = 0
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)')
  const cancel = () => {
    if (frame) cancelAnimationFrame(frame)
    frame = remaining = carry = started = previous = 0
  }
  const advance = (now: number) => {
    // 按相对增量走，不能用手势开始时的绝对 scrollTop 覆盖分页/流式布局的锚点补偿。
    if (!started) started = now - 12
    const progress = Math.min(1, (now - started) / 105)
    const portion = Math.min(1, (progress - previous) / (1 - previous))
    const step = remaining * portion
    remaining -= step
    previous = progress
    const top = el.scrollTop
    el.scrollTop += step + carry
    carry += step - (el.scrollTop - top)
    if (progress >= 1 || Math.abs(carry) > 1) cancel()
    else frame = requestAnimationFrame(advance)
  }
  const wheel = (event: WheelEvent) => {
    // 触控板纵滚通常也有亚像素横移。先通知外层纵向意图，再决定是否接管动画。
    if (event.defaultPrevented || event.ctrlKey || event.shiftKey || !event.deltaY ||
        Math.abs(event.deltaX) > Math.abs(event.deltaY) || !(event.target instanceof Element)) {
      cancel()
      return
    }
    if (!accepts(event.target, event.deltaY > 0)) {
      cancel()
      return
    }
    const dy = event.deltaY * (event.deltaMode === WheelEvent.DOM_DELTA_LINE ? 16 : 1)
    if (event.deltaX !== 0 || !event.cancelable || reduced.matches || event.deltaMode === WheelEvent.DOM_DELTA_PAGE || Math.abs(dy) < 40) {
      cancel()
      return
    }
    const range = el.scrollHeight - el.clientHeight
    if (range <= 0) return
    event.preventDefault()
    // 换向马上刹车；同向连滚保留剩余距离，不累积超出物理边界的惯性。
    if (remaining * dy < 0) cancel()
    remaining = Math.max(-el.scrollTop, Math.min(range - el.scrollTop, remaining + dy))
    started = previous = 0
    if (!frame && remaining) frame = requestAnimationFrame(advance)
  }
  el.addEventListener('wheel', wheel, { passive: false })
  el.addEventListener('pointerdown', cancel, true)
  el.addEventListener('keydown', cancel, true)
  el.addEventListener('touchstart', cancel, { passive: true })
  return {
    cancel,
    active: () => !!frame,
    dispose() {
      cancel()
      el.removeEventListener('wheel', wheel)
      el.removeEventListener('pointerdown', cancel, true)
      el.removeEventListener('keydown', cancel, true)
      el.removeEventListener('touchstart', cancel)
    },
  }
}
