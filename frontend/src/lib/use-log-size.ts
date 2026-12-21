import { useState } from 'react'
import type { KeyboardEvent, PointerEvent as ReactPointerEvent } from 'react'
import { usePointerDrag } from './use-pointer-drag'

type Size = { width: number; height: number }

export function useLogSize(defaults: Size, minimum: Size, maximum: Size, storageKey?: string) {
  const bound = ({ width, height }: Size) => ({
    width: Math.min(maximum.width, Math.max(minimum.width, Number(width) || defaults.width)),
    height: Math.min(maximum.height, Math.max(minimum.height, Number(height) || defaults.height)),
  })
  const [size, setSize] = useState(() => {
    try { return storageKey ? bound(JSON.parse(localStorage.getItem(storageKey) || '{}')) : defaults }
    catch { return defaults }
  })
  const start = usePointerDrag()
  const commit = (next: Size) => {
    setSize(next)
    if (storageKey) {
      try { localStorage.setItem(storageKey, JSON.stringify(next)) } catch { /* Storage is optional. */ }
    }
  }
  const onPointerDown = (event: ReactPointerEvent<HTMLButtonElement>) => {
    const panel = event.currentTarget.parentElement!
    const { offsetWidth, offsetHeight } = panel
    let next = size
    start(event, {
      move(dx, dy) {
        next = bound({ width: offsetWidth - dx, height: offsetHeight - dy })
        panel.style.width = `${next.width}px`
        panel.style.height = `${next.height}px`
      },
      finish(cancelled) {
        if (cancelled) {
          panel.style.width = `${size.width}px`
          panel.style.height = `${size.height}px`
          return
        }
        commit(next)
      },
    })
  }
  const onKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (event.key === 'Home') { event.preventDefault(); commit(defaults); return }
    const step = event.shiftKey ? 32 : 8
    const dx = event.key === 'ArrowLeft' ? step : event.key === 'ArrowRight' ? -step : 0
    const dy = event.key === 'ArrowUp' ? step : event.key === 'ArrowDown' ? -step : 0
    if (!dx && !dy) return
    event.preventDefault()
    const panel = event.currentTarget.parentElement!
    commit(bound({ width: panel.offsetWidth + dx, height: panel.offsetHeight + dy }))
  }
  return { size, resizeProps: { onPointerDown, onKeyDown, onDoubleClick: () => commit(defaults) } }
}
