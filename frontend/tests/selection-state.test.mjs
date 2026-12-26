import test from 'node:test'
import assert from 'node:assert/strict'
import { mergeSelectionIds, shouldResetSelectionOnFilterChange } from '../src/lib/selection.ts'

test('switching groups preserves account selection when configured', () => {
  assert.equal(shouldResetSelectionOnFilterChange(true, true), false)
  assert.equal(shouldResetSelectionOnFilterChange(false, true), false)
})

test('selection resets on filter changes for default lists', () => {
  assert.equal(shouldResetSelectionOnFilterChange(true, false), true)
})

test('select all in another group accumulates IDs', () => {
  assert.deepEqual(mergeSelectionIds([11, 12], [21, 22]), [11, 12, 21, 22])
  assert.deepEqual(mergeSelectionIds([11, 12], [12, 21]), [11, 12, 21])
})
