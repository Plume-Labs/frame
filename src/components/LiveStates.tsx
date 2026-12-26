import { Card, CardContent } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { Warning } from '@phosphor-icons/react'
import { LiveState } from '@/hooks/useLiveResource'
import { describeLoadError } from '@/lib/load-error'
import { useI18n } from '@/i18n/context'

/**
 * Renders the loading / error / stale / empty chrome for a live cluster view.
 * Once data is ready and non-empty only the (silent unless stale) notice is
 * left, and the caller renders its own content.
 */
export function LiveStates<T>({
  state,
  emptyLabel,
  technical,
}: {
  state: LiveState<T>
  emptyLabel: string
  /** The resource kind behind an empty state, folded away: an identifier, never translated. */
  technical?: string
}) {
  const { t } = useI18n()
  if (state.phase === 'loading') {
    return (
      <Card role="status" aria-busy="true">
        <CardContent className="py-6 space-y-3">
          <span className="sr-only">{t('live.loading')}</span>
          <Skeleton className="h-4 w-1/3" />
          <Skeleton className="h-16 w-full" />
          <Skeleton className="h-4 w-2/3" />
        </CardContent>
      </Card>
    )
  }

  if (state.phase === 'error') {
    const copy = describeLoadError(state.status)
    return (
      <Card className="border-destructive/40" role="alert">
        <CardContent className="py-8 space-y-3 text-center">
          <Warning className="mx-auto text-destructive" size={28} />
          <div className="text-sm text-foreground">{t(copy.title)}</div>
          <div className="text-xs text-muted-foreground max-w-md mx-auto">{state.message}</div>
          <div className="text-xs text-muted-foreground max-w-md mx-auto">{t(copy.hint, copy.params)}</div>
        </CardContent>
      </Card>
    )
  }

  return (
    <>
      <StaleNotice state={state} />
      {Array.isArray(state.data) && state.data.length === 0 && (
        <Card>
          <CardContent className="py-10 text-center text-sm text-muted-foreground">
            {emptyLabel}
            {technical && (
              <details className="mt-2 text-xs">
                <summary className="cursor-pointer">{t('stg.technical')}</summary>
                <span className="font-mono">{technical}</span>
              </details>
            )}
          </CardContent>
        </Card>
      )}
    </>
  )
}

/**
 * Shown above a view whose last refresh failed but which still has data: the
 * numbers below are the last good read, and the view says so. `label` names the
 * source when a screen shows several. The live region stays mounted (empty when
 * all is well) so screen readers announce the text when it appears.
 */
export function StaleNotice({
  state,
  label,
}: {
  state: { phase: string; staleError?: string; lastRead?: number }
  label?: string
}) {
  const { t, locale } = useI18n()
  const stale = state.phase === 'ready' && state.staleError ? state : null
  // Out of flow while empty, so a parent's `space-y` leaves no gap.
  return (
    <div role="status" aria-live="polite" className="empty:absolute">
      {stale && (
        <div className="flex items-start gap-2 rounded-lg border border-warning/40 bg-warning/10 p-3 text-xs">
          <Warning size={16} aria-hidden="true" className="mt-0.5 shrink-0 text-warning" />
          <span>
            {t('live.stale', {
              source: label ? `${label}: ` : '',
              at: stale.lastRead ? ` (${new Date(stale.lastRead).toLocaleTimeString(locale)})` : '',
              error: stale.staleError ?? '',
            })}
          </span>
        </div>
      )}
    </div>
  )
}

/** Says that the GPUs listed are those of one node only. */
export function OneNodeNotice({ gpus }: { gpus: { oneNode?: boolean }[] }) {
  const { t } = useI18n()
  if (!gpus.some((g) => g.oneNode)) return null
  return <p className="rounded-lg border border-warning/40 bg-warning/10 p-3 text-xs">{t('gpu.oneNode')}</p>
}
