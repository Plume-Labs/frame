import { ReactNode } from 'react'
import { Card, CardHeader } from '@/components/ui/card'
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { isBusy, LiveState } from '@/hooks/useLiveResource'
import { useNow } from '@/hooks/useNow'
import { useI18n } from '@/i18n/context'
import { Tone, TONE_TEXT, formatAge } from '@/lib/thresholds'
import { cn } from '@/lib/utils'
import { ArrowClockwise } from '@phosphor-icons/react'
import { fixed } from '@/i18n'

/**
 * The three blocks every screen draws and each one had redefined: a labelled
 * number, a labelled bar, and the refresh row.
 *
 * There were six private `Stat`s and three `Meter`s, differing only in which
 * font size and which subset of the colour ladder they happened to support —
 * so the same reading rendered slightly differently depending on which screen
 * you were looking at. These are those, once.
 */

const SIZE_CLASS = {
  sm: 'text-sm',
  md: 'text-base',
  lg: 'text-2xl',
} as const

export function Stat({
  label,
  value,
  tone = 'foreground',
  size = 'lg',
  icon,
}: {
  label: ReactNode
  /** A node, not just a string — some callers render a badge or a unit here. */
  value: ReactNode
  tone?: Tone
  size?: keyof typeof SIZE_CLASS
  icon?: ReactNode
}) {
  return (
    <div className="space-y-1">
      <div className="text-xs text-muted-foreground uppercase tracking-wide flex items-center gap-1">
        {icon}
        {label}
      </div>
      <div className={cn('font-mono font-bold', SIZE_CLASS[size], TONE_TEXT[tone])}>{value}</div>
    </div>
  )
}

/** Column count follows the tile count rather than being chosen per screen. */
export function StatGrid({ children, count }: { children: ReactNode; count: number }) {
  return (
    <div
      className={
        count <= 2
          ? 'grid grid-cols-2 gap-4'
          : count === 3
            ? 'grid grid-cols-2 sm:grid-cols-3 gap-4'
            : count === 4
              ? 'grid grid-cols-2 sm:grid-cols-4 gap-4'
              : 'grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-5 gap-4'
      }
    >
      {children}
    </div>
  )
}

export function Meter({
  label,
  pct,
  detail,
  tone,
}: {
  label: ReactNode
  pct: number
  /** Right-hand caption. Defaults to the percentage the bar already shows. */
  detail?: ReactNode
  tone?: Tone
}) {
  return (
    <div className="space-y-1">
      <div className="flex justify-between text-xs font-mono">
        <span className="text-muted-foreground">{label}</span>
        <span className={tone ? TONE_TEXT[tone] : 'text-foreground'}>{detail ?? `${fixed(pct, 0)}%`}</span>
      </div>
      <Progress value={Math.max(0, Math.min(100, pct))} className="h-2" />
    </div>
  )
}

/** "read 12s ago", ticking on its own so only this line re-renders. */
function ReadAgo({ at }: { at: number }) {
  const { t } = useI18n()
  const now = useNow()
  return (
    <span className="font-mono text-xs text-muted-foreground">
      {t('common.readAgo', { age: formatAge(at, Math.max(at, now)) })}
    </span>
  )
}

/**
 * Top card of a screen: what state it is in, how old the reading is, and the
 * refresh button. No title: the shell already prints the screen name. Passing
 * `state` disables the button while a fetch is in flight and dates the reading.
 */
export function PageHeader({
  state,
  onReload,
  actions,
  summary,
  children,
}: {
  state?: LiveState<unknown>
  onReload?: () => void
  /** Extra controls, placed before the refresh button. */
  actions?: ReactNode
  /** One sentence on the state of what the screen shows. */
  summary?: ReactNode
  /** Body under the row: a description, badges, a stat grid. */
  children?: ReactNode
}) {
  const { t } = useI18n()
  const loading = !!state && isBusy(state)
  // A watched read is current until the next change, so its age would mislead.
  const lastRead = state?.phase === 'ready' && !state.live ? state.lastRead : undefined
  const hasRow = Boolean(summary || lastRead || actions || onReload)
  if (!hasRow && !children) return null
  return (
    <Card>
      {hasRow && (
        <CardHeader>
          <div className="flex flex-wrap items-center gap-2">
            {summary && <div className="text-sm">{summary}</div>}
            <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
              {lastRead && <ReadAgo at={lastRead} />}
              {actions}
              {onReload && (
                <Button variant="outline" size="sm" className="font-mono gap-1.5" onClick={onReload} disabled={loading}>
                  <ArrowClockwise className={loading ? 'animate-spin' : ''} />
                  {t('common.refresh')}
                </Button>
              )}
            </div>
          </div>
        </CardHeader>
      )}
      {children}
    </Card>
  )
}
