import { useLayoutEffect, useRef } from 'react'

type ListSearchProps = {
  value: string
  onCommit: (value: string) => void
  delay?: number
  className?: string
  placeholder?: string
  label?: string
  type?: 'search' | 'email'
}

// Keep keystrokes in the field. A 100-row table should only render for a
// committed filter, never for an intermediate IME composition or every letter.
export function ListSearchInput({ value, onCommit, className, placeholder, label, delay = 200, type = 'search' }: ListSearchProps) {
  const field = useRef<HTMLInputElement>(null)
  const composing = useRef(false)
  const timer = useRef<number | undefined>(undefined)
  const commit = useRef(onCommit)
  useLayoutEffect(() => { commit.current = onCommit })
  useLayoutEffect(() => {
    if (field.current && field.current.value !== value) field.current.value = value
    return () => window.clearTimeout(timer.current)
  }, [value])

  const flush = () => {
    window.clearTimeout(timer.current)
    const next = field.current?.value
    if (!composing.current && next !== undefined && next !== value) commit.current(next)
  }
  const schedule = () => {
    window.clearTimeout(timer.current)
    if (composing.current) return
    if (!field.current?.value) flush()
    else timer.current = window.setTimeout(flush, delay)
  }
  return <input ref={field} type={type} className={className} defaultValue={value} placeholder={placeholder} aria-label={label ?? placeholder}
    onCompositionStart={() => { composing.current = true; window.clearTimeout(timer.current) }}
    onCompositionEnd={() => { composing.current = false; schedule() }} onChange={schedule} onBlur={flush}
    onKeyDown={event => { if (event.key === 'Enter' && !event.nativeEvent.isComposing && !composing.current) { event.preventDefault(); flush() } }} />
}
