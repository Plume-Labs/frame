import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useI18n } from '@/i18n/context'
import type { MessageKey } from '@/i18n'
import { PAGE, windowList, type ListWindowOptions } from '@/lib/list-window'

/**
 * A list that grows with the cluster: a labelled filter, "x of y", problems first, and a fold.
 * Under FILTER_FROM rows `rows` is the list untouched and `filter`/`more` render nothing.
 */
export function useListWindow<T>(
  items: T[],
  { label, className, ...opts }: Omit<ListWindowOptions<T>, 'query' | 'limit'> & { label: MessageKey; className?: string },
) {
  const { t, tn } = useI18n()
  const [query, setQuery] = useState('')
  const [limit, setLimit] = useState(PAGE)
  const w = windowList(items, { ...opts, query, limit })
  const filter = w.active && (
    <div className="space-y-1">
      <Input
        type="search"
        value={query}
        onChange={(e) => { setQuery(e.target.value); setLimit(PAGE) }}
        placeholder={t(label)}
        aria-label={t(label)}
        className={className ?? 'max-w-xs text-xs'}
      />
      <p role="status" className="text-xs text-muted-foreground">
        {w.rows.length < w.total && t('list.count', { shown: w.rows.length, total: w.total })}
        {w.hiddenProblems > 0 && <span className="text-warning"> · {tn('list.hiddenProblems', w.hiddenProblems)}</span>}
      </p>
    </div>
  )
  const more = w.folded > 0 && (
    <Button variant="outline" size="sm" onClick={() => setLimit(limit + PAGE)}>
      {t('list.more', { count: Math.min(PAGE, w.folded), left: w.folded })}
    </Button>
  )
  return { rows: w.rows, filter, more }
}
