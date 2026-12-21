import { useEffect, useRef } from 'react'
import type { PointerEvent as ReactPointerEvent } from 'react'

type Drag = {
  move: (dx: number, dy: number) => void
  finish: (cancelled: boolean) => void
}

/** Coalesce pointer samples, but always apply the final coordinate before committing. */
export function usePointerDrag() {
  const cancelDrag = useRef<(() => void) | null>(null)
  useEffect(() => () => cancelDrag.current?.(), [])

  return (event: ReactPointerEvent<HTMLElement>, drag: Drag) => {
    if (event.button !== 0 || !event.isPrimary) return
    event.preventDefault()
    event.stopPropagation()
    cancelDrag.current?.()
    const target: HTMLElement = event.currentTarget
    const { pointerId, clientX, clientY } = event
    target.setPointerCapture(pointerId)
    const listeners = new AbortController()
    const options = { signal: listeners.signal }
    let frame = 0
    let lastX = clientX, lastY = clientY
    const paint = () => {
      frame = 0
      drag.move(lastX - clientX, lastY - clientY)
    }
    const end = (cancelled: boolean) => {
      listeners.abort()
      cancelAnimationFrame(frame)
      if (target.hasPointerCapture(pointerId)) target.releasePointerCapture(pointerId)
      target.removeAttribute('data-dragging')
      cancelDrag.current = null
      if (!cancelled) paint()
      drag.finish(cancelled)
    }
    const cancel = () => end(true)
    cancelDrag.current = cancel
    target.dataset.dragging = 'true'
    target.addEventListener('pointermove', e => {
      if (e.pointerId !== pointerId) return
      lastX = e.clientX
      lastY = e.clientY
      if (!frame) frame = requestAnimationFrame(paint)
    }, options)
    target.addEventListener('pointerup', e => {
      if (e.pointerId !== pointerId) return
      lastX = e.clientX
      lastY = e.clientY
      end(false)
    }, options)
    target.addEventListener('lostpointercapture', e => { if (e.pointerId === pointerId) cancel() }, options)
    target.addEventListener('pointercancel', e => { if (e.pointerId === pointerId) cancel() }, options)
    window.addEventListener('blur', cancel, options)
    window.addEventListener('keydown', e => {
      if (e.key === 'Escape') { e.preventDefault(); cancel() }
    }, options)
  }
}
