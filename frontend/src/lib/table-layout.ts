export type TableColumn = {
  width: number
  minWidth: number
  maxWidth?: number
  grow?: number
}

// Only explicit edits are persisted. Fitting a wide viewport must be reversible.
export type ColumnEdits = { index: number; width: number }[]

export const selectionColumn: TableColumn = { width: 46, minWidth: 46, maxWidth: 46 }
export const columnMax = (column: TableColumn) => column.maxWidth ?? (column.grow ? 4096 : 960)
export const sumWidths = (widths: number[]) => widths.reduce((sum, width) => sum + width, 0)

function clamp(column: TableColumn, width: number) {
  return Math.max(column.minWidth, Math.min(columnMax(column), Math.round(width)))
}

export function readColumnEdits(columns: TableColumn[], raw: string | null): ColumnEdits {
  if (!raw) return []
  try {
    const data = JSON.parse(raw)
    if (data?.count !== columns.length || !Array.isArray(data.edits)) return []
    const edits: ColumnEdits = []
    for (const entry of data.edits) {
      const column = columns[entry?.index]
      if (!column || !Number.isInteger(entry.index) || !Number.isFinite(entry.width) || column.minWidth === columnMax(column)) continue
      if (!edits.some(edit => edit.index === entry.index)) edits.push({ index: entry.index, width: clamp(column, entry.width) })
    }
    return edits
  } catch { return [] }
}

// Distribute whole pixels, recycling the share of a column once it reaches a bound.
function distribute(widths: number[], delta: number, weights: number[], limits: number[]) {
  while (delta) {
    const active = weights.map((weight, i) => widths[i] === limits[i] ? 0 : weight)
    let total = sumWidths(active)
    if (!total) break
    for (const [i, weight] of active.entries()) {
      if (!weight) continue
      const change = Math.min(Math.abs(limits[i] - widths[i]), Math.round(Math.abs(delta) * weight / total)) * Math.sign(delta)
      widths[i] += change
      delta -= change
      total -= weight
    }
  }
  return delta
}

export function fitColumns(columns: TableColumn[], viewport: number, edits: ColumnEdits, actionIndex: number) {
  const target = Math.max(0, Math.floor(viewport))
  const manual = new Map(edits.map(({ index, width }) => [index, width]))
  // The last column has a left-edge handle. Reserve its edited size before
  // distributing the remaining space, including when compact actions are fixed.
  const last = columns.length - 1
  const fixedEnd = manual.has(last)
  const widths = columns.map((column, i) => clamp(column, i === last ? manual.get(i) ?? column.width : column.width))
  const delta = target - sumWidths(widths)
  if (target && delta < 0) {
    distribute(widths, delta, columns.map((c, i) => fixedEnd && i === last ? 0 : widths[i] - c.minWidth), columns.map(c => c.minWidth))
  } else if (target && delta > 0) {
    const available = columns.map((c, i) => i !== actionIndex && !(fixedEnd && i === last) && c.minWidth < columnMax(c))
    const remaining = distribute(widths, delta, columns.map((c, i) => available[i] ? c.grow ?? 0 : 0), columns.map(columnMax))
    if (remaining) distribute(widths, remaining, available.map(Number), columns.map(columnMax))
  }

  // If the action column covers part of a field, use its visible sliver for
  // longer values on the left. Leave nearly complete fields in place so that
  // a few pixels of overflow never turn into a whole extra column of scrolling.
  if (target && actionIndex > 0 && sumWidths(widths) > target) {
    let space = target - widths[actionIndex]
    for (let i = 0; i < actionIndex; i++) {
      if (widths[i] > space) {
        if (space > 0 && widths[i] - space >= 12) {
          const grow = columns.map((c, j) => j < i ? c.grow ?? 0 : 0)
          distribute(widths, space, grow, columns.map(columnMax))
        }
        break
      }
      space -= widths[i]
    }
  }

  // Apply overrides left to right, independent of edit order. A separator may
  // borrow only from its right, otherwise its own left edge jumps during drag.
  let carry = 0
  for (const [i, column] of columns.entries()) {
    const previous = widths[i]
    const edited = manual.get(i)
    if (edited !== undefined) widths[i] = clamp(column, edited)
    else if (carry) widths[i] = clamp(column, previous + carry)
    carry += previous - widths[i]
  }
  // When every neighbour on the right was locked, fill unused space with a
  // flexible column. Never reduce a previously laid out column to avoid overflow.
  let gap = target - sumWidths(widths)
  if (gap > 0) {
    const weights = columns.map((c, i) => manual.has(i) ? 0 : c.grow ?? 0)
    gap = distribute(widths, gap, weights, columns.map(columnMax))
    if (gap) distribute(widths, gap, columns.map(c => c.grow ?? 1), columns.map(columnMax))
  }
  return widths
}

export function editColumn(edits: ColumnEdits, index: number, width: number | null) {
  const remaining = edits.filter(edit => edit.index !== index)
  return width === null ? remaining : [...remaining, { index, width }]
}

// Page through whole columns. A column wider than the unpinned area remains
// readable in consecutive steps, even when no separator is visible.
export function tableScrollTarget(widths: number[], viewport: number, left: number, right: number, offset: number, direction: 1 | -1) {
  const max = Math.max(0, sumWidths(widths) - viewport)
  const span = Math.max(1, viewport - left - right)
  const limit = Math.max(0, Math.min(max, offset + direction * span))
  if (limit === 0 || limit === max) return limit
  let edge = -left
  let target = offset
  for (const width of widths) {
    edge += width
    if (direction * (edge - target) > 1 && direction * (edge - limit) <= 0) target = edge
  }
  return target === offset ? limit : target
}
