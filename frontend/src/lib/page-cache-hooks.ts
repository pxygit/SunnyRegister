import { createContext, useContext, useLayoutEffect, useRef, useState } from "react";

export const PageActivityContext = createContext(true);

export function useVisitedPageKeys<T extends string>(activeKey: T) {
  // A hidden parent can observe a route belonging to another section. Its
  // fallback page should not mount and start loading data in the background.
  const active = useContext(PageActivityContext);
  const [visited, setVisited] = useState<Set<T>>(() => new Set(active ? [activeKey] : []));
  if (active && !visited.has(activeKey)) {
    const next = new Set(visited);
    next.add(activeKey);
    setVisited(next);
    return next;
  }
  return visited;
}

export function usePageScrollCache(activeKey: string) {
  const activeRef = useRef(activeKey);
  const positionsRef = useRef(new Map<string, number>());

  useLayoutEffect(() => {
    const previousKey = activeRef.current;
    if (previousKey === activeKey) return;
    positionsRef.current.set(previousKey, window.scrollY);
    activeRef.current = activeKey;
    window.scrollTo({ top: positionsRef.current.get(activeKey) || 0, behavior: "auto" });
  }, [activeKey]);
}
