import { useCallback, useContext, useEffect, useEffectEvent, useRef, useState } from 'react'
import type { Dispatch, SetStateAction } from 'react'
import { apiFetch } from './utils'
import { PageActivityContext } from './page-cache-hooks'
import { shouldResetSelectionOnFilterChange } from './selection'

export function useDebouncedValue<T>(value: T, delay = 200): T {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const timer = window.setTimeout(() => setDebounced(value), delay)
    return () => window.clearTimeout(timer)
  }, [value, delay])
  return debounced
}

/** Only a list read supersedes a previous list read. Never cancel edits or row actions. */
export function useLatestList(scope = '') {
  const active = useContext(PageActivityContext)
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [active, scope])
  return useCallback(async (path: string) => {
    pending.current?.abort()
    const request = new AbortController()
    pending.current = request
    try {
      const data = await apiFetch(path, { signal: request.signal })
      return request.signal.aborted ? null : data
    } catch (error) {
      if (request.signal.aborted) return null
      throw error
    } finally {
      if (pending.current === request) pending.current = null
    }
  }, [])
}

// Resolve a filter change before loading a page. Fetching both the old page and
// page 1 caused duplicate requests and a brief jump in the visible rows.
export function useListView(page: number, setPage: (page: number) => void, filters: unknown[],
  load: () => Promise<void>, notify: (kind: 'fail', message: string) => void) {
  const active = useContext(PageActivityContext)
  const filterKey = JSON.stringify(filters)
  const previous = useRef(filterKey)
  const update = useEffectEvent((changed: boolean) => {
    if (changed && page !== 1) setPage(1)
    else void load().catch(error => notify('fail', error instanceof Error ? error.message : String(error)))
  })
  useEffect(() => {
    if (!active) return
    const changed = previous.current !== filterKey
    previous.current = filterKey
    update(changed)
  }, [active, filterKey, page])
  return `${page}:${filterKey}`
}

type SelectionOptions = {
  selected: number[]
  setSelected: Dispatch<SetStateAction<number[]>>
  path: () => string
  onError: (message: string) => void
  onItems?: (items: { id: number; email: string }[]) => void
  preserveSelectionOnFilterChange?: boolean
}

// Page changes keep a multi-page selection. On return from another screen,
// intersect the previous selection with IDs that still match the filters.
export function useSelectionRequest(filters: unknown[], options: SelectionOptions) {
  const active = useContext(PageActivityContext)
  const key = JSON.stringify(filters)
  const previous = useRef(key)
  const read = useLatestList(key)
  const { selected, setSelected, path, onError, onItems } = options
  const preserveSelectionOnFilterChange = options.preserveSelectionOnFilterChange === true
  const reset = useEffectEvent(() => {
    setSelected([])
    onItems?.([])
  })
  const revalidate = useEffectEvent(async () => {
    if (!selected.length) return
    const url = path()
    if (!url) return
    const previousIDs = new Set(selected)
    try {
      // Small selections only need a bounded ID check. Avoid long query strings for large sets.
      const data = await read(selected.length <= 200 ? `${url}&selection_ids=${selected.join(',')}` : url)
      if (!data) return
      const available = new Set<number>(data.ids)
      setSelected(current => current.filter(id => !previousIDs.has(id) || available.has(id)))
      onItems?.((data.items || []).filter((item: { id: number }) => previousIDs.has(item.id)))
    } catch (error) {
      setSelected(current => current.filter(id => !previousIDs.has(id)))
      onError(error instanceof Error ? error.message : String(error))
    }
  })
  useEffect(() => {
    if (shouldResetSelectionOnFilterChange(previous.current !== key, preserveSelectionOnFilterChange)) {
      reset()
    } else if (active && !preserveSelectionOnFilterChange) {
      void revalidate()
    }
    previous.current = key
  }, [active, key, preserveSelectionOnFilterChange])
  return () => read(path())
}

// Cached screens stay mounted. Refresh group labels, counts and deleted IDs
// on activation, and avoid applying an older request after a local change.
export function useMailboxGroups<T>(onGroups: (groups: T[]) => void, onError: (message: string) => void) {
  const active = useContext(PageActivityContext)
  const getGroups = useLatestList()
  async function refresh() {
    try {
      const result = await getGroups('/sunny/mailbox-groups')
      if (result) onGroups(result.items || [])
    } catch (error) {
      onError(error instanceof Error ? error.message : String(error))
    }
  }
  const reload = useEffectEvent(refresh)
  useEffect(() => { if (active) void reload() }, [active])
  return refresh
}
