export function mergeSelectionIds(current: number[], incoming: number[]): number[] {
  return Array.from(new Set([...current, ...incoming]));
}

export function shouldResetSelectionOnFilterChange(changed: boolean, preserveSelection: boolean): boolean {
  return changed && !preserveSelection;
}
