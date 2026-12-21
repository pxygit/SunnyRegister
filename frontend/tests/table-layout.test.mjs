import test from 'node:test'
import assert from 'node:assert/strict'
import { columnMax, editColumn, fitColumns, readColumnEdits, selectionColumn, sumWidths, tableScrollTarget } from '../src/lib/table-layout.ts'

const columns = [
  selectionColumn,
  { width: 248, minWidth: 192, grow: 3 },
  { width: 226, minWidth: 168, grow: 3 },
  { width: 114, minWidth: 96 },
  { width: 132, minWidth: 108, maxWidth: 360 },
]
const fit = (size, edits = []) => fitColumns(columns, size, edits, 4)

test('narrow tables scroll at the sum of the minimum widths', () => {
  assert.deepEqual(fit(0), columns.map(c => c.width))
  assert.deepEqual(fit(320), columns.map(c => c.minWidth))
  assert.deepEqual(fit(766), columns.map(c => c.width))
})

test('whole pixels fill every viewport between the minimum widths and a 4K screen', () => {
  for (let size = 320; size <= 4096; size++) {
    const widths = fit(size)
    if (size < 610) assert.ok(sumWidths(widths) >= 610)
    else assert.equal(sumWidths(widths), size)
    assert.equal(widths[0], 46)
    assert.ok(widths.every((value, i) => Number.isInteger(value) && value >= columns[i].minWidth && value <= columnMax(columns[i])))
    if (size >= 766) assert.deepEqual(widths.slice(3), [114, 132])
  }
})

test('a pinned action never leaves a partial header when there is room to grow visible fields', () => {
  const visible = fit(446)
  assert.deepEqual(visible, [46, 292, 168, 96, 108])
  assert.equal(visible[0] + visible[1] + visible[4], 446)
  assert.deepEqual(fit(609), columns.map(c => c.minWidth))
  assert.equal(fit(446, editColumn([], 1, 305))[1], 305)
  assert.deepEqual(fitColumns(columns, 446, [], -1), columns.map(c => c.minWidth))
})

test('dragging the penultimate separator past the action minimum never moves earlier columns', () => {
  const initial = fit(850)
  const edits = editColumn([], 3, initial[3] + 65)
  const moved = fit(850, edits)
  assert.deepEqual(moved.slice(0, 3), initial.slice(0, 3))
  assert.equal(sumWidths(moved.slice(0, 4)) - sumWidths(initial.slice(0, 4)), 65)
  assert.equal(moved[4], 108)
  assert.deepEqual(fit(850, editColumn(edits, 3, null)), initial)
})

test('consecutive edits preserve the other manual widths and work in either order', () => {
  const initial = fit(1100)
  const first = editColumn([], 1, 460)
  const second = editColumn(first, 2, 350)
  assert.equal(fit(1100, first)[2], initial[2] - (460 - initial[1]))
  assert.deepEqual(fit(1100, second), fit(1100, [...second].reverse()))
  assert.deepEqual(fit(1100, editColumn(second, 1, 472)).slice(1, 3), [472, 350])
  assert.deepEqual(fit(320, second).slice(1, 3), [460, 350])
  assert.deepEqual(fit(1100, second).slice(1, 3), [460, 350])
  assert.deepEqual(first, [{ index: 1, width: 460 }])
})

test('a left-edge action handle resizes from the right and retains desktop edits in compact mode', () => {
  const edits = editColumn([], 4, 224)
  assert.equal(fit(1200, edits)[4], 224)
  assert.equal(sumWidths(fit(1200, edits)), 1200)
  const compact = [...columns.slice(0, 4), { width: 62, minWidth: 62, maxWidth: 62 }]
  assert.equal(fitColumns(compact, 380, edits, 4)[4], 62)
  assert.equal(fit(1200, edits)[4], 224)
})

test('no-action tables and all-locked layouts fill unused space without a blank strip', () => {
  assert.equal(sumWidths(fitColumns(columns, 1570, [], -1)), 1570)
  const edits = columns.map((c, index) => ({ index, width: c.minWidth }))
  assert.equal(sumWidths(fit(1570, edits)), 1570)
  assert.equal(fit(1570, edits)[0], 46)
})

test('storage rejects incompatible data, invalid indices and duplicate or non-numeric widths', () => {
  for (const raw of [null, '[]', 'invalid', '{"count":2,"edits":[{"index":1,"width":400}]}']) {
    assert.deepEqual(readColumnEdits(columns, raw), [])
  }
  const raw = JSON.stringify({ count: 5, edits: [null, {}, { index: -1, width: 50 }, { index: 5, width: 60 },
    { index: 0, width: 99 }, { index: 1, width: 15 }, { index: 1, width: 212 }, { index: 2, width: '500' },
    { index: 4, width: 780 }, { index: 3, width: 140.8 }] })
  assert.deepEqual(readColumnEdits(columns, raw), [{ index: 1, width: 192 }, { index: 4, width: 360 }, { index: 3, width: 141 }])
})

test('horizontal navigation aligns to visible separators and crosses oversized columns', () => {
  const widths = [46, 236, 164, 106, 610, 72, 62]
  const go = (offset, direction) => tableScrollTarget(widths, 344, 46, 62, offset, direction)
  assert.equal(go(0, -1), 0)
  assert.equal(go(0, 1), 236)
  assert.equal(go(236, -1), 0)
  assert.equal(go(236, 1), 400)
  assert.equal(go(400, 1), 506)
  assert.equal(go(506, 1), 742)
  const end = sumWidths(widths) - 344
  assert.equal(go(742, 1), end)
  assert.equal(go(end, 1), end)
  assert.ok(go(end, -1) < end)
})
