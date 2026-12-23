/** Below this many rows a list is shown as it always was: no filter, no reordering, no fold. */
export const FILTER_FROM = 10
/** Rows rendered per step of "show more". */
export const PAGE = 50

export interface ListWindowOptions<T> {
  query: string
  limit: number
  /** The strings the filter matches, case-insensitively, as substrings. */
  text: (item: T) => Array<string | undefined>
  /** Above 0 is a problem; higher sorts first. Only rows the list already rates have one. */
  rank?: (item: T) => number
  /** The filter is shown even under FILTER_FROM rows (a screen that already had one). */
  always?: boolean
}

export interface ListWindow<T> {
  /** Whether the filter input is shown. */
  active: boolean
  rows: T[]
  total: number
  matched: number
  /** Matches past the limit, not rendered. */
  folded: number
  /** Rows with a problem that the query does not match. */
  hiddenProblems: number
}

/**
 * Filters, ranks problems first and folds a list that grows with the cluster.
 * Activation is decided on the unfiltered total, so the input never vanishes as one types.
 */
export function windowList<T>(items: T[], { query, limit, text, rank, always }: ListWindowOptions<T>): ListWindow<T> {
  const large = items.length >= FILTER_FROM
  const active = large || !!always
  const q = active ? query.trim().toLowerCase() : ''
  const matches = q ? items.filter((i) => text(i).some((s) => s?.toLowerCase().includes(q))) : items
  // Each rank once: on a large cluster a rank can be a whole verdict computation.
  const ranks = rank && new Map(items.map((i) => [i, rank(i)]))
  // Array sort is stable: equal ranks keep the list's own order.
  const ordered = large && ranks ? [...matches].sort((a, b) => ranks.get(b)! - ranks.get(a)!) : matches
  const rows = large ? ordered.slice(0, limit) : ordered
  const kept = new Set(matches)
  return {
    active,
    rows,
    total: items.length,
    matched: matches.length,
    folded: matches.length - rows.length,
    hiddenProblems: ranks ? items.filter((i) => !kept.has(i) && ranks.get(i)! > 0).length : 0,
  }
}
