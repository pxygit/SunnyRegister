import { useLayoutEffect, useRef } from 'react'
import type { ReactNode, RefObject } from 'react'
import { PagePortal } from '@/lib/page-cache'

interface FloatingPanelProps {
  anchor: RefObject<HTMLElement | null>
  onClose: () => void
  children: ReactNode
  label: string
  className: string
  width?: number
  maxHeight?: number
  align?: 'start' | 'end' | 'center'
  role?: 'dialog' | 'listbox'
  id?: string
  autoFocus?: boolean
  closeOnAction?: boolean
}

// Place popovers outside overflow and sticky stacking contexts. Measuring the actual
// panel also handles wrapped labels, empty option lists and the bottom pagination row.
export function FloatingPanel({ anchor, onClose, children, label, className, width, maxHeight = 360, align = 'start', role = 'dialog', id, autoFocus = true, closeOnAction }: FloatingPanelProps) {
  const ref = useRef<HTMLDivElement>(null)
  const close = useRef(onClose)
  useLayoutEffect(() => { close.current = onClose })
  useLayoutEffect(() => {
    const trigger = anchor.current, panel = ref.current
    if (!trigger || !panel) return
    const edge = 10, gap = 6
    const cell = trigger.closest('td, th')
    const position = () => {
      const rect = trigger.getBoundingClientRect()
      if (!rect.width || rect.bottom < 0 || rect.top > window.innerHeight || rect.right < 0 || rect.left > window.innerWidth) {
        close.current()
        return
      }
      // A sticky header or pinned column can hide the trigger even while its
      // coordinates are inside the window. Never float actions over another row.
      if (cell) {
        const stack = document.elementsFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2)
        if (stack.find(node => node.matches('td, th')) !== cell) {
          close.current()
          return
        }
      }
      const w = Math.min(width ?? rect.width, document.documentElement.clientWidth - 2 * edge)
      const desired = align === 'end' ? rect.right - w : align === 'center' ? rect.left + (rect.width - w) / 2 : rect.left
      const left = Math.max(edge, Math.min(desired, document.documentElement.clientWidth - w - edge))
      panel.style.width = `${w}px`
      panel.style.left = `${left}px`
      const below = window.innerHeight - rect.bottom - gap - edge
      const above = rect.top - gap - edge
      const up = below < Math.min(panel.scrollHeight + 2, maxHeight) && above > below
      const available = Math.max(0, up ? above : below)
      panel.style.maxHeight = `${Math.min(maxHeight, available)}px`
      panel.style.top = `${up ? Math.max(edge, rect.top - gap - panel.offsetHeight) : rect.bottom + gap}px`
    }
    position()
    const focusable = () => Array.from(panel.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), [href]'))
    if (autoFocus) {
      const initial = panel.querySelector<HTMLElement>('input[type="search"], [aria-selected="true"]') ?? focusable()[0] ?? panel
      initial.focus({ preventScroll: true })
      if (initial.offsetTop + initial.offsetHeight > panel.clientHeight) panel.scrollTop = initial.offsetTop - panel.clientHeight / 2
    }
    let frame = 0
    const reposition = (event?: Event) => {
      if (event?.target instanceof Node && panel.contains(event.target)) return
      if (!frame) frame = requestAnimationFrame(() => { frame = 0; position() })
    }
    const outside = (event: Event) => {
      const target = event.target
      if (!(target instanceof Element) || trigger.contains(target) || panel.contains(target) || target.closest('.confirm-bubble')) return
      close.current()
    }
    const keyboard = (event: KeyboardEvent) => {
      if (event.isComposing || document.querySelector('.confirm-bubble')) return
      if (event.key === 'Escape') {
        event.preventDefault()
        event.stopPropagation()
        close.current()
        trigger.focus({ preventScroll: true })
      } else if (event.key === 'Tab') {
        const items = focusable()
        if (document.activeElement === panel || document.activeElement === (event.shiftKey ? items[0] : items.at(-1))) {
          // Let native Tab continue beside the trigger, not at the end of the portal.
          close.current()
          trigger.focus({ preventScroll: true })
        }
      } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
        const items = focusable()
        if (!items.length) return
        event.preventDefault()
        const current = items.indexOf(document.activeElement as HTMLElement)
        const next = current + (event.key === 'ArrowUp' ? -1 : 1)
        items[(next + items.length) % items.length].focus()
      }
    }
    const observer = new ResizeObserver(() => reposition())
    observer.observe(trigger)
    observer.observe(panel)
    const visibility = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting) close.current()
    })
    visibility.observe(trigger)
    const controller = new AbortController()
    const options = { signal: controller.signal, capture: true }
    document.addEventListener('pointerdown', outside, options)
    document.addEventListener('focusin', outside, options)
    document.addEventListener('keydown', keyboard, options)
    window.addEventListener('scroll', reposition, options)
    window.addEventListener('resize', reposition, options)
    return () => {
      cancelAnimationFrame(frame)
      controller.abort()
      observer.disconnect()
      visibility.disconnect()
    }
  }, [anchor, width, maxHeight, align, autoFocus])
  return <PagePortal>
    <div ref={ref} id={id} role={role} tabIndex={-1} aria-label={label} className={`sr-floating-panel ${className}`}
      onClick={event => {
        const button = event.target instanceof Element && event.target.closest('button')
        if (closeOnAction && button && !button.disabled && button.getAttribute('aria-haspopup') !== 'dialog' && !button.closest('.confirm-bubble')) onClose()
      }}>
      {children}
    </div>
  </PagePortal>
}
