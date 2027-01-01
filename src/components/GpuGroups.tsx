import { ReactNode, useState } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import type { GpuInfo } from '@/lib/hearthrack-sdk'
import { groupGpus } from '@/lib/gpus'
import { useI18n } from '@/i18n/context'

const PAGE = 12

/** GPUs by node, searchable, worst first; what is past the page is not rendered. */
export function GpuGroups({ gpus, render, className }: {
  gpus: GpuInfo[]
  render: (gpu: GpuInfo) => ReactNode
  className: string
}) {
  const { t, locale } = useI18n()
  const [query, setQuery] = useState('')
  const [limit, setLimit] = useState(PAGE)
  const { groups, matched, folded } = groupGpus(gpus, query, limit)

  return (
    <div className="space-y-4">
      <Input
        type="search"
        value={query}
        onChange={(e) => { setQuery(e.target.value); setLimit(PAGE) }}
        placeholder={t('gpu.search')}
        aria-label={t('gpu.search')}
      />
      {matched === 0 && <p className="text-sm text-muted-foreground">{t('gpu.noMatch')}</p>}
      {groups.map((group) => (
        <section key={group.node} className="space-y-2">
          <h3 className="flex flex-wrap items-baseline gap-x-3 [overflow-wrap:anywhere]">
            <span className="font-mono text-sm font-bold">{group.node}</span>
            <span className="text-xs text-muted-foreground">
              {t('gpu.nodeSummary', { count: group.total, util: group.meanUtil === undefined
                ? '—'
                : (group.meanUtil / 100).toLocaleString(locale, { style: 'percent', maximumFractionDigits: 0 }) })}
            </span>
          </h3>
          <div className={className}>
            {group.shown.map((g) => <div key={g.index}>{render(g)}</div>)}
          </div>
        </section>
      ))}
      {folded > 0 && (
        <Button variant="outline" size="sm" onClick={() => setLimit(limit + PAGE * 2)}>
          {t('gpu.more', { count: folded })}
        </Button>
      )}
    </div>
  )
}
