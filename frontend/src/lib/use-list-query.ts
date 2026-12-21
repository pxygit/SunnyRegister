import { useCallback, useEffect, useEffectEvent, useRef, useState } from 'react'
import { apiFetch } from './utils'

export function useDebouncedValue<T>(value: T, delay = 200): T {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const timer = window.setTimeout(() => setDebounced(value), delay)
    return () => window.clearTimeout(timer)
  }, [value, delay])
  return debounced
}

/** Only a list read supersedes a previous list read. Never cancel edits or row actions. */
export function useLatestList() {
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [])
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
  const filterKey = JSON.stringify(filters)
  const previous = useRef(filterKey)
  const update = useEffectEvent((changed: boolean) => {
    if (changed && page !== 1) setPage(1)
    else void load().catch(error => notify('fail', error instanceof Error ? error.message : String(error)))
  })
  useEffect(() => {
    const changed = previous.current !== filterKey
    previous.current = filterKey
    update(changed)
  }, [filterKey, page])
  return `${page}:${filterKey}`
}
