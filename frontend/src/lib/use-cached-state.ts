import { useEffect, useState, type Dispatch, type SetStateAction } from "react";

const sunnyStateCache = new Map<string, unknown>();
const SUNNY_STATE_STORAGE_PREFIX = "sunnyregister.state.";
const persistedWorkbenchKeys = new Set([
  "workbench.activeTaskId",
  "workbench.activeTaskMailboxIds",
  "workbench.globalLogs",
  "workbench.selectedLogs",
  "workbench.registrationProgress",
  "workbench.globalCardView",
  "workbench.accountCardView",
  "workbench.currentLogEmail",
  "workbench.taskEventCursor",
  "mailbox.remail.expanded",
  "mailbox.domain.expanded",
  "session.paymentProbeCountries",
]);

function persistedStateKey(key: string) {
  return `${SUNNY_STATE_STORAGE_PREFIX}${key}`;
}

export function clearSunnyRegisterTaskHistory() {
  for (const key of persistedWorkbenchKeys) {
    if (key.startsWith("mailbox.")) continue;
    sunnyStateCache.delete(key);
    try { window.localStorage.removeItem(persistedStateKey(key)); } catch { /* storage may be unavailable */ }
  }
}

export function useCachedState<T>(key: string, initial: T | (() => T)): [T, Dispatch<SetStateAction<T>>] {
  const [value, setValue] = useState<T>(() => {
    if (sunnyStateCache.has(key)) return sunnyStateCache.get(key) as T;
    if (persistedWorkbenchKeys.has(key)) {
      try {
        const saved = window.localStorage.getItem(persistedStateKey(key));
        if (saved !== null) {
          const parsed = JSON.parse(saved) as T;
          sunnyStateCache.set(key, parsed);
          return parsed;
        }
      } catch { /* use the initial value when persisted state is invalid */ }
    }
    return typeof initial === "function" ? (initial as () => T)() : initial;
  });
  const setCachedValue: Dispatch<SetStateAction<T>> = (next) => {
    const prev = (sunnyStateCache.has(key) ? sunnyStateCache.get(key) : value) as T;
    const resolved = typeof next === "function" ? (next as (old: T) => T)(prev) : next;
    sunnyStateCache.set(key, resolved);
    if (persistedWorkbenchKeys.has(key)) {
      try { window.localStorage.setItem(persistedStateKey(key), JSON.stringify(resolved)); } catch { /* in-memory cache still works */ }
    }
    setValue(resolved);
  };
  useEffect(() => {
    sunnyStateCache.set(key, value);
    if (persistedWorkbenchKeys.has(key)) {
      try { window.localStorage.setItem(persistedStateKey(key), JSON.stringify(value)); } catch { /* in-memory cache still works */ }
    }
  }, [key, value]);
  return [value, setCachedValue];
}
