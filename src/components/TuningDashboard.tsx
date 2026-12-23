import { ReactNode } from 'react'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { Progress } from '@/components/ui/progress'
import { LiveStates, StaleNotice } from '@/components/LiveStates'
import { LiveState } from '@/hooks/useLiveResource'
import { PageHeader, Stat, StatGrid } from '@/components/Primitives'
import { Tone, TONE_TEXT } from '@/lib/thresholds'
import { cn } from '@/lib/utils'
import { fixed } from '@/i18n'
import { useListWindow } from '@/components/ListWindow'

/**
 * Shared shell for the tuning dashboards (KV-Cache, MPS, PTP Sync, Burst
 * Buffer, KSM…).
 *
 * They were copies of the same three cards — summary stats, a per-entity grid,
 * and a config `<pre>` — each re-deriving the same tile markup and colour
 * ladder. This is that structure, once.
 *
 * It originally modelled only those three cards, which is why nothing adopted
 * it: every real view also needs the refresh button and the loading/error/empty
 * chrome, and a shell that forced you to hand-roll those around it saved
 * nothing. It now owns them, plus a `trend` slot for Prometheus history.
 */

export interface StatTile {
  label: string
  value: ReactNode
  tone?: Tone
  /** `sm` for text values ("Ollama / vLLM"), `lg` (default) for numbers. */
  size?: 'sm' | 'lg'
}

export interface TuningDashboardProps<T> {
  /** Optional badge on the summary card (backend, strategy…). */
  badge?: ReactNode
  /** One sentence in the header, e.g. where the readings come from. */
  summary?: ReactNode
  stats: StatTile[]
  /** Full-width bar under the stat grid, with a caption row beneath it. */
  progress?: {
    value: number
    captionLeft?: ReactNode
    captionRight?: ReactNode
  }
  /**
   * Free slot between the summary and the entity grid — the pipeline diagram,
   * the draft/target model panel, the "how it works" note.
   */
  note?: ReactNode
  /**
   * Prometheus history for this screen's key metrics, rendered under the stat
   * grid. A snapshot says where a metric is; this says where it is heading,
   * which is the difference between a number and a reading.
   */
  trend?: ReactNode
  /** Its read, so a chart kept through a failed refresh says so. */
  trendState?: LiveState<unknown>

  entitiesTitle: string
  entities: T[]
  renderEntity: (entity: T, index: number) => ReactNode
  entityKey: (entity: T, index: number) => string
  /** Above 0 is a problem; such entities come first once the list is long enough to filter. */
  entityRank?: (entity: T) => number
  /** `grid` (default) tiles side by side; `stack` is one full-width row each. */
  entityLayout?: 'grid' | 'stack'
  /** Widest breakpoint column count for the grid layout. */
  entityColumns?: 2 | 3 | 4

  /** Omit both to drop the config card — not every screen documents knobs. */
  configTitle?: string
  config?: string

  /**
   * Live-fetch state. Given it, the shell renders the refresh button and the
   * loading/error/empty chrome, so a view never hand-rolls that again.
   */
  state?: LiveState<unknown>
  onReload?: () => void
  /** Shown when the fetch succeeded but returned nothing. */
  emptyLabel?: string
}

const COLUMN_CLASS: Record<2 | 3 | 4, string> = {
  2: 'grid grid-cols-1 sm:grid-cols-2 gap-3',
  3: 'grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3',
  4: 'grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3',
}

export function TuningDashboard<T>({
  badge,
  summary,
  stats,
  progress,
  note,
  entitiesTitle,
  entities,
  renderEntity,
  entityKey,
  entityRank,
  entityLayout = 'grid',
  entityColumns = 3,
  configTitle,
  config,
  trend,
  trendState,
  state,
  onReload,
  emptyLabel,
}: TuningDashboardProps<T>) {
  // The original index travels with the entity: renderEntity and entityKey are given it.
  const list = useListWindow(entities.map((entity, i) => ({ entity, i })), {
    label: 'list.filterNode',
    text: ({ entity, i }) => [entityKey(entity, i)],
    rank: entityRank && (({ entity }) => entityRank(entity)),
  })
  return (
    <div className="space-y-6">
      {/* ── Summary ─────────────────────────────────────────────────────── */}
      <PageHeader state={state} onReload={onReload} actions={badge} summary={summary}>
        {(stats.length > 0 || progress || trend || note) && (
          <CardContent className="space-y-4">
            {stats.length > 0 && (
              <StatGrid count={stats.length}>
                {stats.map((stat) => (
                  <Stat
                    key={stat.label}
                    label={stat.label}
                    value={stat.value}
                    tone={stat.tone}
                    size={stat.size === 'sm' ? 'sm' : 'lg'}
                  />
                ))}
              </StatGrid>
            )}

            {progress && (
              <div className="space-y-1">
                <Progress value={progress.value} className="h-3" />
                {(progress.captionLeft || progress.captionRight) && (
                  <div className="flex justify-between text-xs text-muted-foreground">
                    <span>{progress.captionLeft}</span>
                    <span>{progress.captionRight}</span>
                  </div>
                )}
              </div>
            )}

            {trendState && <StaleNotice state={trendState} />}

            {trend && <div className="space-y-4 pt-2 border-t border-border">{trend}</div>}

            {note}
          </CardContent>
        )}
      </PageHeader>

      {state && emptyLabel && <LiveStates state={state} emptyLabel={emptyLabel} />}

      {/* ── Per-entity ──────────────────────────────────────────────────── */}
      {entities.length > 0 && (
        <Card>
          <CardHeader>
            <CardTitle className="text-lg">{entitiesTitle}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3">
            {list.filter}
            <div className={entityLayout === 'stack' ? 'space-y-3' : COLUMN_CLASS[entityColumns]}>
              {list.rows.map(({ entity, i }) => (
                <div key={entityKey(entity, i)}>{renderEntity(entity, i)}</div>
              ))}
            </div>
            {list.more}
          </CardContent>
        </Card>
      )}

      {/* ── Config reference ────────────────────────────────────────────── */}
      {config && (
        <Card>
          <CardHeader>
            <CardTitle className="text-lg">{configTitle}</CardTitle>
          </CardHeader>
          <CardContent>
            <pre className="text-xs font-mono bg-secondary/40 rounded-lg p-4 overflow-x-auto text-muted-foreground leading-relaxed">
              {config}
            </pre>
          </CardContent>
        </Card>
      )}
    </div>
  )
}

/**
 * The tile shape every per-entity grid re-implemented: a bordered card with a
 * name + badge header row, then arbitrary body content.
 */
export function EntityTile({
  name,
  badge,
  children,
  className,
}: {
  name: ReactNode
  badge?: ReactNode
  children?: ReactNode
  /** Overrides the default border/background — used to dim disabled entities
   *  and tint faulted ones, which the badge alone under-signals. */
  className?: string
}) {
  return (
    <div
      className={cn(
        'p-3 rounded-lg border border-border bg-secondary/30 space-y-2 h-full',
        className,
      )}
    >
      <div className="flex items-center justify-between gap-2">
        <span className="font-mono text-xs font-bold truncate">{name}</span>
        {badge}
      </div>
      {children}
    </div>
  )
}

/** The `grid-cols-3 text-xs` micro-stat triplet under most entity tiles. */
export function MicroStats({
  items,
}: {
  items: { value: ReactNode; label: string; tone?: Tone }[]
}) {
  return (
    <div
      className={cn(
        'grid gap-2 text-xs text-muted-foreground',
        items.length === 4 ? 'grid-cols-4' : items.length === 2 ? 'grid-cols-2' : 'grid-cols-3',
      )}
    >
      {items.map((item) => (
        <div key={item.label}>
          <span className={cn('font-bold', TONE_TEXT[item.tone ?? 'foreground'])}>
            {item.value}
          </span>
          <div>{item.label}</div>
        </div>
      ))}
    </div>
  )
}

/** Labelled bar used inside entity tiles ("Merge ratio 87%" + bar). */
export function TileMeter({
  label,
  value,
  display,
  tone = 'accent',
}: {
  label: string
  /** 0–100. */
  value: number
  /** Defaults to `{value}%`. */
  display?: ReactNode
  tone?: Tone
}) {
  return (
    <div className="space-y-1">
      <div className="flex justify-between text-xs">
        <span className="text-muted-foreground">{label}</span>
        <span className={cn('font-bold', TONE_TEXT[tone])}>
          {display ?? `${fixed(value, 0)}%`}
        </span>
      </div>
      <Progress value={Math.max(0, Math.min(100, value))} className="h-1" />
    </div>
  )
}
