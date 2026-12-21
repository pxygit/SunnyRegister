import { Children, createContext, useContext, useId, useLayoutEffect, useRef, useState } from 'react'
import type { CSSProperties, ChangeEventHandler, ReactNode } from 'react'
import { ArrowLeft, ArrowRight, Ellipsis, Loader2, RotateCcw } from 'lucide-react'
import { useI18n } from '@/lib/i18n-context'
import { columnMax, editColumn, fitColumns, readColumnEdits, sumWidths, tableScrollTarget } from '@/lib/table-layout'
import type { ColumnEdits, TableColumn } from '@/lib/table-layout'
import { usePointerDrag } from '@/lib/use-pointer-drag'
import { FloatingPanel } from './floating-panel'

const CompactActions = createContext(false)

export function PageCheckbox({ checked, mixed, disabled, onChange }: {
  checked: boolean
  mixed: boolean
  disabled: boolean
  onChange: ChangeEventHandler<HTMLInputElement>
}) {
  const { language } = useI18n()
  const label = language === 'zh-CN' ? '全选本页' : 'Select this page'
  return <input type="checkbox" checked={checked} disabled={disabled} aria-label={label} title={label}
    ref={element => { if (element) element.indeterminate = mixed && !checked }} onChange={onChange} />
}

export function RowActions({ label, children, visible = 2, busy }: { label: string; children: ReactNode; visible?: number; busy?: boolean }) {
  const { language } = useI18n()
  const compact = useContext(CompactActions)
  const [open, setOpen] = useState(false)
  const anchor = useRef<HTMLButtonElement>(null)
  const id = useId()
  const actions = Children.toArray(children)
  const count = compact ? 0 : visible
  const more = language === 'zh-CN' ? '更多操作' : 'More actions'
  return <div className="sr-row-actions">
    {actions.slice(0, count)}
    {actions.length > count && <>
      <button ref={anchor} type="button" className="sr-row-more" aria-controls={open ? id : undefined} aria-haspopup="dialog"
        title={more} aria-label={`${more} · ${label}`} aria-expanded={open} aria-busy={busy} onClick={() => setOpen(!open)}>
          {busy ? <Loader2 size={16} className="animate-spin"/> : <Ellipsis size={18} />}
        </button>
      {open && <FloatingPanel anchor={anchor} align="end" id={id} label={more} className="sr-row-menu" width={232} maxHeight={580} closeOnAction onClose={() => setOpen(false)}>
        <div className="sr-row-menu-title" title={label}>{label}</div>
        {actions.slice(count)}
      </FloatingPanel>}
    </>}
  </div>
}

export function CountryValues({ results, positive, negative, fallback }: {
  results?: Record<string, string>
  positive: string
  negative: string
  fallback: ReactNode
}) {
  const anchor = useRef<HTMLButtonElement>(null)
  const [open, setOpen] = useState(false)
  const entries = Object.entries(results ?? {})
  const lines = (['eligible', 'ineligible'] as const).map(status => ({
    status,
    label: status === 'eligible' ? positive : negative,
    codes: entries.filter(([, value]) => value === status).map(([code]) => code).sort(),
  })).filter(line => line.codes.length)
  if (!lines.length) return fallback
  const description = lines.map(({ label, codes }) => `${label} · ${codes.join(', ')}`).join('\n')
  return <>
    <button ref={anchor} type="button" title={description} aria-label={description} className="sr-country-values"
      aria-expanded={open} aria-haspopup="dialog" onClick={() => setOpen(!open)}>
      {lines.map(({ status, label, codes }) => <span key={status} className={status}>{label} · {codes.join(',')}</span>)}
    </button>
    {open && <FloatingPanel anchor={anchor} align="center" width={268} className="sr-country-popover" label={description} onClose={() => setOpen(false)}>
      {lines.map(({ status, label, codes }) => <div key={status}><b className={status}>{label}</b><p>{codes.join(', ')}</p></div>)}
    </FloatingPanel>}
  </>
}

interface TableProps {
  tableKey: string
  viewKey?: string
  columns: TableColumn[]
  headers: ReactNode[]
  children: ReactNode
  className?: string
  label: string
  pinIdentity?: boolean
  actions?: 'sticky' | 'compact' | 'none'
}

export function ResizableDataTable({ tableKey, viewKey, columns, headers, children, label, className = '', pinIdentity = false, actions = 'sticky' }: TableProps) {
  const { language } = useI18n()
  const zh = language === 'zh-CN'
  const id = useId()
  const viewport = useRef<HTMLDivElement>(null)
  const backward = useRef<HTMLButtonElement>(null)
  const forward = useRef<HTMLButtonElement>(null)
  const [size, setSize] = useState(0)
  const storageKey = `sunnyregister.table-layout.v2.${tableKey}`
  const [edits, setEdits] = useState<ColumnEdits>(() => {
    try { return readColumnEdits(columns, localStorage.getItem(storageKey)) } catch { return [] }
  })
  const [preview, setPreview] = useState<ColumnEdits | null>(null)
  const startDrag = usePointerDrag()
  const actionIndex = actions === 'none' ? -1 : columns.length - 1
  const compact = actions === 'compact' && size > 0 && size < 640
  const actionLimit = Math.max(82, Math.floor(size * .36))
  const layout = columns.map((column, index) => {
    if (index !== actionIndex) return column
    if (compact) return { width: 62, minWidth: 62, maxWidth: 62 }
    if (actionLimit < column.minWidth) return column
    return { ...column, maxWidth: Math.min(columnMax(column), actionLimit) }
  })
  const current = preview ?? edits
  const fixedFirst = columns[0].minWidth === columnMax(columns[0])
  const primary = fixedFirst ? 1 : 0
  const slot = size - (fixedFirst ? layout[0].width : 0) - (layout[actionIndex]?.minWidth ?? 0)
  // Avoid showing a few stray letters of the next field on phone screens.
  const fitPrimary = size < 640 && actionIndex > primary && slot >= 128 &&
    slot < layout[primary].minWidth + layout[primary + 1].minWidth * .6
  if (fitPrimary) layout[primary] = { ...layout[primary], minWidth: Math.min(slot, layout[primary].minWidth) }
  const widths = fitColumns(layout, size, current, actionIndex)
  if (fitPrimary && !current.some(edit => edit.index === primary)) widths[primary] = slot
  const totalWidth = sumWidths(widths)
  const overflow = size > 0 && totalWidth > size
  const pinRight = actionIndex !== -1 && widths[actionIndex] <= actionLimit
  const pinFirst = fixedFirst && size >= 320
  const pinSecond = pinFirst && pinIdentity && size - widths[0] - widths[1] - (pinRight ? widths[actionIndex] : 0) >= Math.max(300, size * .4)
  const leftInset = (pinFirst ? widths[0] : 0) + (pinSecond ? widths[1] : 0)
  const rightInset = pinRight ? widths[actionIndex] : 0
  const resizeTitle = zh ? '拖动调整列宽，双击或按 Home 复原，方向键微调' : 'Drag to resize, double-click or Home to reset, arrows to adjust'

  // Preserve the horizontal context and keep the reading position on a refresh.
  useLayoutEffect(() => {
    if (viewport.current) viewport.current.scrollTop = 0
  }, [viewKey])

  useLayoutEffect(() => {
    const element = viewport.current!
    const measure = () => { if (element.clientWidth) setSize(element.clientWidth) }
    const observer = new ResizeObserver(measure)
    observer.observe(element)
    measure()
    return () => observer.disconnect()
  }, [])

  useLayoutEffect(() => {
    const element = viewport.current!
    const updateEdges = () => {
      const left = element.scrollLeft > 1
      const right = element.scrollWidth - element.clientWidth - element.scrollLeft > 1
      element.toggleAttribute('data-left', left)
      element.toggleAttribute('data-right', right)
      if (backward.current) backward.current.disabled = !left
      if (forward.current) forward.current.disabled = !right
    }
    updateEdges()
    element.addEventListener('scroll', updateEdges, { passive: true })
    return () => element.removeEventListener('scroll', updateEdges)
  }, [totalWidth, size])

  const commit = (next: ColumnEdits) => {
    setEdits(next)
    try {
      if (next.length) localStorage.setItem(storageKey, JSON.stringify({ count: columns.length, edits: next }))
      else localStorage.removeItem(storageKey)
    } catch { /* The table remains usable when storage is blocked. */ }
  }
  const scroll = (direction: 1 | -1) => {
    const element = viewport.current
    if (element) element.scrollLeft = tableScrollTarget(widths, size, leftInset, rightInset, element.scrollLeft, direction)
  }
  return <div className="sr-table-shell" style={{ '--sr-viewport': `${size}px`, '--sr-select-width': `${widths[0]}px` } as CSSProperties}>
    <div ref={viewport} className="sr-table-scroll" role="region" aria-label={label} tabIndex={overflow ? 0 : undefined}
      style={{ '--sr-left-inset': `${leftInset}px`, '--sr-right-inset': `${rightInset}px` } as CSSProperties}>
      <table className={`sr-resizable-table ${className}`} aria-label={label} style={{ width: totalWidth }}
        data-identity={pinIdentity || undefined} data-pin-first={pinFirst || undefined} data-pin-identity={pinSecond || undefined} data-pin-actions={pinRight || undefined}>
        <colgroup>{widths.map((width, i) => <col key={i} style={{ width }} />)}</colgroup>
        <thead><tr>{headers.map((header, i) => {
          const column = layout[i]
          const reverse = i === columns.length - 1
          const change = (dx: number) => {
            const width = Math.max(column.minWidth, Math.min(columnMax(column), widths[i] + Math.round(reverse ? -dx : dx)))
            return width === widths[i] ? edits : editColumn(edits, i, width)
          }
          const reset = () => commit(editColumn(edits, i, null))
          return <th scope="col" key={i}>
            <span id={`${id}-${i}`} className="sr-table-header-content" title={typeof header === 'string' ? header : undefined}>{header}</span>
            {column.minWidth !== columnMax(column) && <span className={`sr-column-resizer${reverse ? ' is-last' : ''}`}
              role="separator" aria-orientation="vertical" tabIndex={0} title={resizeTitle} aria-labelledby={`${id}-${i}`}
              aria-valuenow={widths[i]} aria-valuemin={column.minWidth} aria-valuemax={columnMax(column)}
              onPointerDown={event => {
                let next = edits
                startDrag(event, {
                  move: dx => {
                    const updated = change(dx)
                    if (next.at(-1)?.width === updated.at(-1)?.width && next.at(-1)?.index === updated.at(-1)?.index) return
                    next = updated
                    setPreview(next)
                  },
                  finish: cancelled => {
                    setPreview(null)
                    if (!cancelled && next !== edits) commit(next)
                  },
                })
              }}
              onDoubleClick={reset}
              onKeyDown={event => {
                if (event.key === 'Home') { event.preventDefault(); reset() }
                if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
                  event.preventDefault()
                  commit(change((event.key === 'ArrowRight' ? 1 : -1) * (event.shiftKey ? 24 : 8)))
                }
              }} />}
          </th>
        })}</tr></thead>
        <CompactActions.Provider value={compact}>{children}</CompactActions.Provider>
      </table>
    </div>
    {(overflow || edits.length > 0) && <div className="sr-table-tools">
      {overflow && <>
        <button ref={backward} type="button" aria-label={zh ? '向左滚动表格' : 'Scroll table left'} onClick={() => scroll(-1)}><ArrowLeft size={15} /></button>
        <span>{zh ? '左右滑动查看更多' : 'Scroll for more'}</span>
        <button ref={forward} type="button" aria-label={zh ? '向右滚动表格' : 'Scroll table right'} onClick={() => scroll(1)}><ArrowRight size={15} /></button>
      </>}
      {edits.length > 0 && <button type="button" className="sr-column-reset" onClick={() => commit([])}><RotateCcw size={13} />{zh ? '恢复列宽' : 'Reset widths'}</button>}
    </div>}
  </div>
}
